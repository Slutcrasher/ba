// Package dbbackup provides orchestration for MySQL/MariaDB database backups.
// It supports multiple named storage locations, streaming compression, and full restore.
package dbbackup

import (
	"archive/tar"
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/joho/godotenv"
)

// Storage represents a named directory that holds backup archives.
type Storage struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// Config holds all persisted configuration for the backup manager.
type Config struct {
	Storages        []Storage `json:"storages"`
	DefaultStorage  string    `json:"default_storage"`
}

// Manager orchestrates backup creation, restoration, and storage management.
type Manager struct {
	mu         sync.RWMutex
	config     Config
	configPath string
	logger     *log.Logger
	dsn        string // MySQL DSN for existence checks
}

// NewManager creates a Manager, loading config from configPath.
// If configPath does not exist, a default config is created with a single
// "default" storage at defaultStorageDir.
func NewManager(configPath, defaultStorageDir, dsn string, logger *log.Logger) (*Manager, error) {
	_ = godotenv.Load()

	if logger == nil {
		logger = log.New(os.Stdout, "[dbbackup] ", log.LstdFlags)
	}

	m := &Manager{
		configPath: configPath,
		logger:     logger,
		dsn:        dsn,
	}

	if err := m.loadConfig(); err != nil {
		// Bootstrap default config
		m.config = Config{
			DefaultStorage: "default",
			Storages: []Storage{
				{Name: "default", Path: defaultStorageDir},
			},
		}
		if err2 := os.MkdirAll(defaultStorageDir, 0755); err2 != nil {
			return nil, fmt.Errorf("create default storage dir: %w", err2)
		}
		if err2 := m.saveConfig(); err2 != nil {
			return nil, fmt.Errorf("save initial config: %w", err2)
		}
	}

	return m, nil
}

// ListStorages returns a snapshot of all active storages.
func (m *Manager) ListStorages() []Storage {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := make([]Storage, len(m.config.Storages))
	copy(result, m.config.Storages)
	return result
}

// AddStorage adds a new named storage directory. Creates the directory if needed.
func (m *Manager) AddStorage(name, path string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, s := range m.config.Storages {
		if s.Name == name {
			return fmt.Errorf("storage %q already exists", name)
		}
	}

	if err := os.MkdirAll(path, 0755); err != nil {
		return fmt.Errorf("create storage dir: %w", err)
	}

	m.config.Storages = append(m.config.Storages, Storage{Name: name, Path: path})
	if err := m.saveConfig(); err != nil {
		return err
	}

	m.logger.Printf("storage added: name=%q path=%q", name, path)
	return nil
}

// RemoveStorage removes a named storage from the manager (does NOT delete files on disk).
func (m *Manager) RemoveStorage(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	found := false
	var storages []Storage
	for _, s := range m.config.Storages {
		if s.Name == name {
			found = true
			continue
		}
		storages = append(storages, s)
	}
	if !found {
		return fmt.Errorf("storage %q not found", name)
	}

	m.config.Storages = storages
	if m.config.DefaultStorage == name {
		m.config.DefaultStorage = ""
		if len(storages) > 0 {
			m.config.DefaultStorage = storages[0].Name
		}
	}
	if err := m.saveConfig(); err != nil {
		return err
	}

	m.logger.Printf("storage removed: name=%q", name)
	return nil
}

// Backup creates a compressed tar.gz dump of the given MySQL database and
// saves it to the named storage. If storageName is empty, the default storage is used.
// Returns the path to the created archive.
func (m *Manager) Backup(database, storageName string) (string, error) {
	storage, err := m.resolveStorage(storageName)
	if err != nil {
		return "", err
	}

	archiveName := buildArchiveName(database)
	archivePath := filepath.Join(storage.Path, archiveName+".tar.gz")

	m.logger.Printf("backup start: db=%q archive=%q storage=%q", database, archiveName, storage.Name)

	if err := os.MkdirAll(storage.Path, 0755); err != nil {
		return "", fmt.Errorf("ensure storage dir: %w", err)
	}

	outFile, err := os.Create(archivePath)
	if err != nil {
		return "", fmt.Errorf("create archive file: %w", err)
	}
	defer func() {
		outFile.Close()
		if err != nil {
			os.Remove(archivePath)
		}
	}()

	gw := gzip.NewWriter(outFile)
	tw := tar.NewWriter(gw)

	// Stream mysqldump via pipe into tar.gz
	dumpCmd, dumpArgs := buildDumpCommand(database)
	cmd := exec.Command(dumpCmd, dumpArgs...)

	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = os.Stderr

	var dumpErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer pw.Close()
		dumpErr = cmd.Run()
	}()

	// Buffer the entire stream to get size for tar header.
	// For large DBs we write to a temp file to avoid OOM.
	tmpFile, err := os.CreateTemp("", "dbdump-*.sql")
	if err != nil {
		pw.CloseWithError(fmt.Errorf("create temp file: %w", err))
		<-done
		return "", fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath)

	if _, err = io.Copy(tmpFile, pr); err != nil {
		<-done
		return "", fmt.Errorf("buffer dump: %w", err)
	}
	<-done

	if dumpErr != nil {
		m.logger.Printf("backup error: %v", dumpErr)
		return "", fmt.Errorf("mysqldump failed: %w", dumpErr)
	}

	fi, err := tmpFile.Stat()
	if err != nil {
		return "", err
	}
	tmpFile.Seek(0, 0)

	hdr := &tar.Header{
		Name:    archiveName + ".sql",
		Size:    fi.Size(),
		Mode:    0644,
		ModTime: time.Now(),
	}
	if err = tw.WriteHeader(hdr); err != nil {
		return "", fmt.Errorf("write tar header: %w", err)
	}
	if _, err = io.Copy(tw, tmpFile); err != nil {
		return "", fmt.Errorf("write tar body: %w", err)
	}
	tmpFile.Close()

	if err = tw.Close(); err != nil {
		return "", fmt.Errorf("close tar: %w", err)
	}
	if err = gw.Close(); err != nil {
		return "", fmt.Errorf("close gzip: %w", err)
	}

	m.logger.Printf("backup done: db=%q archive=%q", database, archivePath)
	return archivePath, nil
}

// Restore restores a MySQL database from the given tar.gz archive path.
// The database name is extracted from the dump file inside the archive.
// Returns an error if the target database does not exist.
func (m *Manager) Restore(archivePath string) error {
	m.logger.Printf("restore start: archive=%q", archivePath)

	f, err := os.Open(archivePath)
	if err != nil {
		return fmt.Errorf("open archive: %w", err)
	}
	defer f.Close()

	gr, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("gzip reader: %w", err)
	}
	defer gr.Close()

	tr := tar.NewReader(gr)
	hdr, err := tr.Next()
	if err != nil {
		return fmt.Errorf("read tar: %w", err)
	}

	// Extract database name from dump file
	dbName, err := extractDatabaseName(tr, hdr.Size)
	if err != nil {
		return fmt.Errorf("extract db name: %w", err)
	}

	// Re-open archive for actual restore
	f.Seek(0, 0)
	gr2, _ := gzip.NewReader(f)
	defer gr2.Close()
	tr2 := tar.NewReader(gr2)
	tr2.Next()

	if err := m.ensureDatabaseExists(dbName); err != nil {
		m.logger.Printf("restore error: database check failed: %v", err)
		return err
	}

	restoreCmd, restoreArgs := buildRestoreCommand(dbName)
	cmd := exec.Command(restoreCmd, restoreArgs...)
	cmd.Stdin = tr2
	cmd.Stderr = os.Stderr

	if err := cmd.Run(); err != nil {
		m.logger.Printf("restore error: %v", err)
		return fmt.Errorf("mysql restore failed: %w", err)
	}

	m.logger.Printf("restore done: db=%q archive=%q", dbName, archivePath)
	return nil
}

// DeleteBackup removes a backup archive from a storage by filename.
func (m *Manager) DeleteBackup(storageName, filename string) error {
	storage, err := m.resolveStorage(storageName)
	if err != nil {
		return err
	}

	archivePath := filepath.Join(storage.Path, filename)
	// Prevent path traversal
	if !strings.HasPrefix(filepath.Clean(archivePath), filepath.Clean(storage.Path)) {
		return fmt.Errorf("invalid filename")
	}

	if err := os.Remove(archivePath); err != nil {
		return fmt.Errorf("delete backup: %w", err)
	}

	m.logger.Printf("backup deleted: storage=%q file=%q", storageName, filename)
	return nil
}

// ListBackups returns all .tar.gz files in the given storage.
func (m *Manager) ListBackups(storageName string) ([]string, error) {
	storage, err := m.resolveStorage(storageName)
	if err != nil {
		return nil, err
	}

	entries, err := os.ReadDir(storage.Path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".tar.gz") {
			files = append(files, e.Name())
		}
	}
	return files, nil
}

// ---- internal helpers ----

func (m *Manager) resolveStorage(name string) (Storage, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if name == "" {
		name = m.config.DefaultStorage
	}
	for _, s := range m.config.Storages {
		if s.Name == name {
			return s, nil
		}
	}
	return Storage{}, fmt.Errorf("storage %q not found", name)
}

func (m *Manager) loadConfig() error {
	data, err := os.ReadFile(m.configPath)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, &m.config)
}

func (m *Manager) saveConfig() error {
	data, err := json.MarshalIndent(m.config, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(m.configPath, data, 0644)
}

func (m *Manager) ensureDatabaseExists(name string) error {
	if m.dsn == "" {
		return fmt.Errorf("no DSN configured — cannot verify database %q exists", name)
	}
	db, err := sql.Open("mysql", m.dsn)
	if err != nil {
		return fmt.Errorf("open db connection: %w", err)
	}
	defer db.Close()

	var count int
	row := db.QueryRow("SELECT COUNT(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = ?", name)
	if err := row.Scan(&count); err != nil {
		return fmt.Errorf("query schemata: %w", err)
	}
	if count == 0 {
		return fmt.Errorf("database %q does not exist — create it before restoring", name)
	}
	return nil
}

// buildArchiveName returns a unique name containing timestamp + random factor.
func buildArchiveName(database string) string {
	ts := time.Now().UTC().Format("20060102_150405")
	r := rand.New(rand.NewSource(time.Now().UnixNano()))
	randPart := fmt.Sprintf("%06d", r.Intn(1000000))
	return fmt.Sprintf("%s_%s_%s", database, ts, randPart)
}

// buildDumpCommand returns the mysqldump command and args.
// Credentials are read from env vars MYSQL_HOST, MYSQL_PORT, MYSQL_USER, MYSQL_PASSWORD.
func buildDumpCommand(database string) (string, []string) {
	host := getenv("MYSQL_HOST", "127.0.0.1")
	port := getenv("MYSQL_PORT", "3306")
	user := getenv("MYSQL_USER", "root")
	pass := getenv("MYSQL_PASSWORD", "")

	args := []string{
		fmt.Sprintf("-h%s", host),
		fmt.Sprintf("-P%s", port),
		fmt.Sprintf("-u%s", user),
		"--no-tablespaces",
		"--single-transaction",
		"--routines",
		"--triggers",
		database,
	}
	if pass != "" {
		args = append([]string{fmt.Sprintf("-p%s", pass)}, args...)
	}
	return "mysqldump", args
}

// buildRestoreCommand returns the mysql command and args for restore.
func buildRestoreCommand(database string) (string, []string) {
	host := getenv("MYSQL_HOST", "127.0.0.1")
	port := getenv("MYSQL_PORT", "3306")
	user := getenv("MYSQL_USER", "root")
	pass := getenv("MYSQL_PASSWORD", "")

	args := []string{
		fmt.Sprintf("-h%s", host),
		fmt.Sprintf("-P%s", port),
		fmt.Sprintf("-u%s", user),
		database,
	}
	if pass != "" {
		args = append([]string{fmt.Sprintf("-p%s", pass)}, args...)
	}
	return "mysql", args
}

// extractDatabaseName reads the first bytes of the SQL dump to find
// the "USE `dbname`;" statement that mysqldump always includes.
func extractDatabaseName(r io.Reader, size int64) (string, error) {
	// Read up to 64KB — the USE statement appears near the top.
	limit := int64(65536)
	if size > 0 && size < limit {
		limit = size
	}
	buf := make([]byte, limit)
	n, _ := io.ReadFull(r, buf)
	content := string(buf[:n])

	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		upper := strings.ToUpper(line)
		if strings.HasPrefix(upper, "USE `") {
			// line looks like: USE `dbname`;
			inner := line[5:] // skip "USE `" (5 chars)
			inner = strings.TrimSuffix(inner, ";")
			inner = strings.TrimSuffix(inner, "`")
			inner = strings.Trim(inner, "`")
			if inner != "" {
				return inner, nil
			}
		}
	}
	return "", fmt.Errorf("could not find database name in dump (no USE statement found)")
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
