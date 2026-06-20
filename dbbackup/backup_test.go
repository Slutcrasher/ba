package dbbackup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ---- helpers ----

func newTestManager(t *testing.T) (*Manager, string) {
	t.Helper()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	defaultDir := filepath.Join(dir, "default")
	m, err := NewManager(configPath, defaultDir, "", log.New(os.Stdout, "[test] ", 0))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	return m, dir
}

// ---- tests ----

func TestNewManager_CreatesDefaultStorage(t *testing.T) {
	m, _ := newTestManager(t)
	storages := m.ListStorages()
	if len(storages) != 1 {
		t.Fatalf("want 1 storage, got %d", len(storages))
	}
	if storages[0].Name != "default" {
		t.Errorf("want storage name 'default', got %q", storages[0].Name)
	}
}

func TestAddStorage(t *testing.T) {
	m, dir := newTestManager(t)
	path := filepath.Join(dir, "scheduled")
	if err := m.AddStorage("scheduled", path); err != nil {
		t.Fatalf("AddStorage: %v", err)
	}
	storages := m.ListStorages()
	if len(storages) != 2 {
		t.Fatalf("want 2 storages, got %d", len(storages))
	}
}

func TestAddStorage_Duplicate(t *testing.T) {
	m, dir := newTestManager(t)
	path := filepath.Join(dir, "dup")
	m.AddStorage("dup", path)
	if err := m.AddStorage("dup", path); err == nil {
		t.Error("want error for duplicate storage name")
	}
}

func TestRemoveStorage(t *testing.T) {
	m, dir := newTestManager(t)
	p := filepath.Join(dir, "manual")
	m.AddStorage("manual", p)

	if err := m.RemoveStorage("manual"); err != nil {
		t.Fatalf("RemoveStorage: %v", err)
	}
	storages := m.ListStorages()
	for _, s := range storages {
		if s.Name == "manual" {
			t.Error("storage should have been removed")
		}
	}
}

func TestRemoveStorage_NotFound(t *testing.T) {
	m, _ := newTestManager(t)
	if err := m.RemoveStorage("nonexistent"); err == nil {
		t.Error("want error for unknown storage")
	}
}

func TestRemoveStorage_DefaultFallback(t *testing.T) {
	m, dir := newTestManager(t)
	p := filepath.Join(dir, "second")
	m.AddStorage("second", p)
	// Remove default — should fall back to second
	m.RemoveStorage("default")
	storages := m.ListStorages()
	if len(storages) != 1 || storages[0].Name != "second" {
		t.Errorf("unexpected storages after removing default: %v", storages)
	}
}

func TestBuildArchiveName(t *testing.T) {
	name1 := buildArchiveName("mydb")
	name2 := buildArchiveName("mydb")
	if !strings.HasPrefix(name1, "mydb_") {
		t.Errorf("want prefix 'mydb_', got %q", name1)
	}
	if name1 == name2 {
		t.Error("want different names for consecutive calls (randomness)")
	}
}

func TestExtractDatabaseName(t *testing.T) {
	dump := []byte("-- MySQL dump\nUSE `testdb`;\n-- more stuff\n")
	name, err := extractDatabaseName(bytes.NewReader(dump), int64(len(dump)))
	if err != nil {
		t.Fatalf("extractDatabaseName: %v", err)
	}
	if name != "testdb" {
		t.Errorf("want 'testdb', got %q", name)
	}
}

func TestExtractDatabaseName_NotFound(t *testing.T) {
	dump := []byte("-- no USE statement here\nSELECT 1;\n")
	_, err := extractDatabaseName(bytes.NewReader(dump), int64(len(dump)))
	if err == nil {
		t.Error("want error when USE statement is absent")
	}
}

func TestListBackups_EmptyStorage(t *testing.T) {
	m, _ := newTestManager(t)
	files, err := m.ListBackups("default")
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}
	if len(files) != 0 {
		t.Errorf("want 0 backups, got %d", len(files))
	}
}

func TestListBackups_UnknownStorage(t *testing.T) {
	m, _ := newTestManager(t)
	_, err := m.ListBackups("ghost")
	if err == nil {
		t.Error("want error for unknown storage")
	}
}

func TestDeleteBackup(t *testing.T) {
	m, _ := newTestManager(t)
	storage, _ := m.resolveStorage("default")

	// Create a fake backup file
	fakeFile := filepath.Join(storage.Path, "mydb_20240101_120000_000001.tar.gz")
	os.WriteFile(fakeFile, []byte("dummy"), 0644)

	if err := m.DeleteBackup("default", "mydb_20240101_120000_000001.tar.gz"); err != nil {
		t.Fatalf("DeleteBackup: %v", err)
	}
	if _, err := os.Stat(fakeFile); !os.IsNotExist(err) {
		t.Error("file should have been deleted")
	}
}

func TestDeleteBackup_PathTraversal(t *testing.T) {
	m, _ := newTestManager(t)
	if err := m.DeleteBackup("default", "../secret.txt"); err == nil {
		t.Error("want error for path traversal attempt")
	}
}

func TestDeleteBackup_NotFound(t *testing.T) {
	m, _ := newTestManager(t)
	if err := m.DeleteBackup("default", "nonexistent.tar.gz"); err == nil {
		t.Error("want error for missing file")
	}
}

func TestConfigPersistence(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	defaultDir := filepath.Join(dir, "default")

	m, _ := NewManager(configPath, defaultDir, "", nil)
	m.AddStorage("extra", filepath.Join(dir, "extra"))

	// Reload manager from same config file
	m2, err := NewManager(configPath, defaultDir, "", nil)
	if err != nil {
		t.Fatalf("reload manager: %v", err)
	}
	storages := m2.ListStorages()
	found := false
	for _, s := range storages {
		if s.Name == "extra" {
			found = true
		}
	}
	if !found {
		t.Error("storage 'extra' should persist after reload")
	}
}

// TestBackupRestore_WithFakeDump uses a hand-crafted tar.gz to test the restore path
// without a real MySQL connection. It verifies that extractDatabaseName works
// end-to-end through the gzip+tar layers.
func TestBackupRestore_ArchiveFormat(t *testing.T) {
	dir := t.TempDir()

	dumpContent := []byte("-- Dump\nUSE `shapes_db`;\nINSERT INTO colors VALUES(1,'red');\n")

	// Build a tar.gz in the expected format
	archiveName := "shapes_db_20240101_120000_000001"
	archivePath := filepath.Join(dir, archiveName+".tar.gz")

	f, _ := os.Create(archivePath)
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)

	tw.WriteHeader(&tar.Header{
		Name: archiveName + ".sql",
		Size: int64(len(dumpContent)),
		Mode: 0644,
	})
	tw.Write(dumpContent)
	tw.Close()
	gw.Close()
	f.Close()

	// Verify we can read back the DB name
	f2, _ := os.Open(archivePath)
	defer f2.Close()
	gr, _ := gzip.NewReader(f2)
	defer gr.Close()
	tr := tar.NewReader(gr)
	hdr, _ := tr.Next()

	dbName, err := extractDatabaseName(tr, hdr.Size)
	if err != nil {
		t.Fatalf("extractDatabaseName from archive: %v", err)
	}
	if dbName != "shapes_db" {
		t.Errorf("want 'shapes_db', got %q", dbName)
	}
}

func TestGetenv_Fallback(t *testing.T) {
	os.Unsetenv("__NONEXISTENT_VAR__")
	if v := getenv("__NONEXISTENT_VAR__", "fallback"); v != "fallback" {
		t.Errorf("want 'fallback', got %q", v)
	}
}

func TestGetenv_EnvOverride(t *testing.T) {
	os.Setenv("__TEST_VAR__", "overridden")
	defer os.Unsetenv("__TEST_VAR__")
	if v := getenv("__TEST_VAR__", "fallback"); v != "overridden" {
		t.Errorf("want 'overridden', got %q", v)
	}
}
