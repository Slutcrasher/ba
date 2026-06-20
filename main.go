package main

import (
	"database/sql"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"admin-panel/dbbackup"

	_ "github.com/go-sql-driver/mysql"
	"github.com/gorilla/mux"
	"github.com/gorilla/sessions"
	"github.com/joho/godotenv"
	"golang.org/x/crypto/bcrypt"
)

var (
	db           *sql.DB
	store        *sessions.CookieStore
	backupMgr    *dbbackup.Manager
	templates    *template.Template
)

func main() {
	_ = godotenv.Load()

	sessionKey := getenv("SESSION_KEY", "super-secret-session-key-change-me")
	store = sessions.NewCookieStore([]byte(sessionKey))
	store.Options = &sessions.Options{
		Path:     "/",
		MaxAge:   86400,
		HttpOnly: true,
	}

	var err error
	db, err = connectDB()
	if err != nil {
		log.Fatalf("db connect: %v", err)
	}
	defer db.Close()

	if err := migrateDB(); err != nil {
		log.Fatalf("migrate: %v", err)
	}

	backupDir := getenv("BACKUP_DIR", "./dbBackup")
	configPath := getenv("BACKUP_CONFIG", "./backup_storages.json")
	dsn := buildDSN()

	backupMgr, err = dbbackup.NewManager(configPath, backupDir, dsn, nil)
	if err != nil {
		log.Fatalf("backup manager: %v", err)
	}

	funcMap := template.FuncMap{
		"slice": func(s string, start, end int) string {
			if start >= len(s) {
				return ""
			}
			if end > len(s) {
				end = len(s)
			}
			return s[start:end]
		},
	}

	templates = template.Must(template.New("").Funcs(funcMap).ParseGlob("./templates/*.html"))

	r := mux.NewRouter()

	r.HandleFunc("/login", loginGetHandler).Methods("GET")
	r.HandleFunc("/login", loginPostHandler).Methods("POST")
	r.HandleFunc("/logout", logoutHandler).Methods("POST")

	admin := r.PathPrefix("/admin").Subrouter()
	admin.Use(authMiddleware)

	admin.HandleFunc("/dashboard", dashboardHandler).Methods("GET")

	admin.HandleFunc("/colors", colorsListHandler).Methods("GET")
	admin.HandleFunc("/colors/new", colorsNewHandler).Methods("GET")
	admin.HandleFunc("/colors", colorsCreateHandler).Methods("POST")
	admin.HandleFunc("/colors/{id}/edit", colorsEditHandler).Methods("GET")
	admin.HandleFunc("/colors/{id}", colorsUpdateHandler).Methods("POST")
	admin.HandleFunc("/colors/{id}/delete", colorsDeleteHandler).Methods("POST")

	admin.HandleFunc("/shapes", shapesListHandler).Methods("GET")
	admin.HandleFunc("/shapes/new", shapesNewHandler).Methods("GET")
	admin.HandleFunc("/shapes", shapesCreateHandler).Methods("POST")
	admin.HandleFunc("/shapes/{id}/edit", shapesEditHandler).Methods("GET")
	admin.HandleFunc("/shapes/{id}", shapesUpdateHandler).Methods("POST")
	admin.HandleFunc("/shapes/{id}/delete", shapesDeleteHandler).Methods("POST")

	admin.HandleFunc("/backup", backupIndexHandler).Methods("GET")
	admin.HandleFunc("/backup/create", backupCreateHandler).Methods("POST")
	admin.HandleFunc("/backup/restore", backupRestoreHandler).Methods("POST")
	admin.HandleFunc("/backup/delete", backupDeleteHandler).Methods("POST")
	admin.HandleFunc("/backup/storages/add", storageAddHandler).Methods("POST")
	admin.HandleFunc("/backup/storages/remove", storageRemoveHandler).Methods("POST")

	r.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/admin/dashboard", http.StatusFound)
	})

	port := getenv("PORT", "8080")
	log.Printf("Server starting on :%s", port)
	log.Fatal(http.ListenAndServe(":"+port, r))
}

// ---- DB ----

func connectDB() (*sql.DB, error) {
	dsn := buildDSN()
	d, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, err
	}
	for i := 0; i < 30; i++ {
		if err = d.Ping(); err == nil {
			break
		}
		log.Printf("waiting for db... (%d/30)", i+1)
		time.Sleep(2 * time.Second)
	}
	return d, err
}

func buildDSN() string {
	host := getenv("MYSQL_HOST", "127.0.0.1")
	port := getenv("MYSQL_PORT", "3306")
	user := getenv("MYSQL_USER", "root")
	pass := getenv("MYSQL_PASSWORD", "")
	name := getenv("MYSQL_DATABASE", "shapes_db")
	return fmt.Sprintf("%s:%s@tcp(%s:%s)/%s?parseTime=true&charset=utf8mb4",
		user, pass, host, port, name)
}

func migrateDB() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS admins (
			id INT AUTO_INCREMENT PRIMARY KEY,
			email VARCHAR(255) UNIQUE NOT NULL,
			password_hash VARCHAR(255) NOT NULL,
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`,

		`CREATE TABLE IF NOT EXISTS colors (
			id INT AUTO_INCREMENT PRIMARY KEY,
			name VARCHAR(100) NOT NULL,
			hex_code VARCHAR(7) NOT NULL,
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`,

		`CREATE TABLE IF NOT EXISTS shapes (
			id INT AUTO_INCREMENT PRIMARY KEY,
			name VARCHAR(100) NOT NULL,
			sides INT NOT NULL DEFAULT 0,
			color_id INT NOT NULL,
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
			FOREIGN KEY (color_id) REFERENCES colors(id) ON DELETE RESTRICT
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`,
	}

	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			return err
		}
	}

	return seedAdmin()
}

func seedAdmin() error {
	var count int
	db.QueryRow("SELECT COUNT(*) FROM admins WHERE email = ?", "admin@admin.ru").Scan(&count)
	if count > 0 {
		return nil
	}
	hash, _ := bcrypt.GenerateFromPassword([]byte("111111"), bcrypt.DefaultCost)
	_, err := db.Exec("INSERT INTO admins (email, password_hash) VALUES (?, ?)", "admin@admin.ru", string(hash))
	return err
}

// ---- Middleware ----

func authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess, _ := store.Get(r, "admin-session")
		if auth, ok := sess.Values["authenticated"].(bool); !ok || !auth {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ---- Auth handlers ----

func loginGetHandler(w http.ResponseWriter, r *http.Request) {
	sess, _ := store.Get(r, "admin-session")
	if auth, ok := sess.Values["authenticated"].(bool); ok && auth {
		http.Redirect(w, r, "/admin/dashboard", http.StatusFound)
		return
	}
	renderTemplate(w, "login.html", map[string]interface{}{})
}

func loginPostHandler(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	email := r.FormValue("email")
	password := r.FormValue("password")

	var hash string
	err := db.QueryRow("SELECT password_hash FROM admins WHERE email = ?", email).Scan(&hash)
	if err != nil || bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		renderTemplate(w, "login.html", map[string]interface{}{
			"Error": "Invalid email or password",
		})
		return
	}

	sess, _ := store.Get(r, "admin-session")
	sess.Values["authenticated"] = true
	sess.Values["email"] = email
	sess.Save(r, w)
	http.Redirect(w, r, "/admin/dashboard", http.StatusFound)
}

func logoutHandler(w http.ResponseWriter, r *http.Request) {
	sess, _ := store.Get(r, "admin-session")
	sess.Values["authenticated"] = false
	sess.Options.MaxAge = -1
	sess.Save(r, w)
	http.Redirect(w, r, "/login", http.StatusFound)
}

// ---- Dashboard ----

func dashboardHandler(w http.ResponseWriter, r *http.Request) {
	var colorCount, shapeCount int
	db.QueryRow("SELECT COUNT(*) FROM colors").Scan(&colorCount)
	db.QueryRow("SELECT COUNT(*) FROM shapes").Scan(&shapeCount)
	renderTemplate(w, "dashboard.html", map[string]interface{}{
		"ColorCount": colorCount,
		"ShapeCount": shapeCount,
		"Email":      sessionEmail(r),
		"ActivePage": "dashboard",
	})
}

// ---- Colors ----

type Color struct {
	ID        int
	Name      string
	HexCode   string
	CreatedAt time.Time
}

func colorsListHandler(w http.ResponseWriter, r *http.Request) {
	rows, err := db.Query("SELECT id, name, hex_code, created_at FROM colors ORDER BY id DESC")
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	defer rows.Close()
	var colors []Color
	for rows.Next() {
		var c Color
		rows.Scan(&c.ID, &c.Name, &c.HexCode, &c.CreatedAt)
		colors = append(colors, c)
	}
	renderTemplate(w, "colors_list.html", map[string]interface{}{
		"Colors":     colors,
		"Email":      sessionEmail(r),
		"Flash":      flashGet(w, r),
		"ActivePage": "colors",
	})
}

func colorsNewHandler(w http.ResponseWriter, r *http.Request) {
	renderTemplate(w, "colors_form.html", map[string]interface{}{
		"Title":      "New Color",
		"Email":      sessionEmail(r),
		"ActivePage": "colors",
	})
}

func colorsCreateHandler(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	name := strings.TrimSpace(r.FormValue("name"))
	hex := strings.TrimSpace(r.FormValue("hex_code"))
	if name == "" || hex == "" {
		renderTemplate(w, "colors_form.html", map[string]interface{}{
			"Title":      "New Color",
			"Error":      "Name and hex code are required",
			"Email":      sessionEmail(r),
			"ActivePage": "colors",
		})
		return
	}
	_, err := db.Exec("INSERT INTO colors (name, hex_code) VALUES (?, ?)", name, hex)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	flashSet(w, r, "Color created successfully")
	http.Redirect(w, r, "/admin/colors", http.StatusFound)
}

func colorsEditHandler(w http.ResponseWriter, r *http.Request) {
	c := mustGetColor(w, r)
	if c == nil {
		return
	}
	renderTemplate(w, "colors_form.html", map[string]interface{}{
		"Title":      "Edit Color",
		"Color":      c,
		"Email":      sessionEmail(r),
		"ActivePage": "colors",
	})
}

func colorsUpdateHandler(w http.ResponseWriter, r *http.Request) {
	c := mustGetColor(w, r)
	if c == nil {
		return
	}
	r.ParseForm()
	name := strings.TrimSpace(r.FormValue("name"))
	hex := strings.TrimSpace(r.FormValue("hex_code"))
	if name == "" || hex == "" {
		renderTemplate(w, "colors_form.html", map[string]interface{}{
			"Title":      "Edit Color",
			"Color":      c,
			"Error":      "Name and hex code are required",
			"Email":      sessionEmail(r),
			"ActivePage": "colors",
		})
		return
	}
	db.Exec("UPDATE colors SET name=?, hex_code=? WHERE id=?", name, hex, c.ID)
	flashSet(w, r, "Color updated successfully")
	http.Redirect(w, r, "/admin/colors", http.StatusFound)
}

func colorsDeleteHandler(w http.ResponseWriter, r *http.Request) {
	id := mux.Vars(r)["id"]
	if _, err := db.Exec("DELETE FROM colors WHERE id=?", id); err != nil {
		flashSet(w, r, "Cannot delete color: it may be used by shapes")
	} else {
		flashSet(w, r, "Color deleted")
	}
	http.Redirect(w, r, "/admin/colors", http.StatusFound)
}

func mustGetColor(w http.ResponseWriter, r *http.Request) *Color {
	id := mux.Vars(r)["id"]
	var c Color
	err := db.QueryRow("SELECT id, name, hex_code FROM colors WHERE id=?", id).Scan(&c.ID, &c.Name, &c.HexCode)
	if err != nil {
		http.NotFound(w, r)
		return nil
	}
	return &c
}

// ---- Shapes ----

type Shape struct {
	ID        int
	Name      string
	Sides     int
	ColorID   int
	ColorName string
	ColorHex  string
	CreatedAt time.Time
}

func shapesListHandler(w http.ResponseWriter, r *http.Request) {
	rows, err := db.Query(`
		SELECT s.id, s.name, s.sides, s.color_id, c.name, c.hex_code, s.created_at
		FROM shapes s
		JOIN colors c ON s.color_id = c.id
		ORDER BY s.id DESC`)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	defer rows.Close()
	var shapes []Shape
	for rows.Next() {
		var s Shape
		rows.Scan(&s.ID, &s.Name, &s.Sides, &s.ColorID, &s.ColorName, &s.ColorHex, &s.CreatedAt)
		shapes = append(shapes, s)
	}
	renderTemplate(w, "shapes_list.html", map[string]interface{}{
		"Shapes":     shapes,
		"Email":      sessionEmail(r),
		"Flash":      flashGet(w, r),
		"ActivePage": "shapes",
	})
}

func shapesNewHandler(w http.ResponseWriter, r *http.Request) {
	colors := allColors()
	renderTemplate(w, "shapes_form.html", map[string]interface{}{
		"Title":      "New Shape",
		"Colors":     colors,
		"Email":      sessionEmail(r),
		"ActivePage": "shapes",
	})
}

func shapesCreateHandler(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	name := strings.TrimSpace(r.FormValue("name"))
	sidesStr := r.FormValue("sides")
	colorIDStr := r.FormValue("color_id")

	sides, _ := strconv.Atoi(sidesStr)
	colorID, _ := strconv.Atoi(colorIDStr)

	if name == "" || colorID == 0 {
		renderTemplate(w, "shapes_form.html", map[string]interface{}{
			"Title":      "New Shape",
			"Error":      "Name and color are required",
			"Colors":     allColors(),
			"Email":      sessionEmail(r),
			"ActivePage": "shapes",
		})
		return
	}

	_, err := db.Exec("INSERT INTO shapes (name, sides, color_id) VALUES (?, ?, ?)", name, sides, colorID)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	flashSet(w, r, "Shape created successfully")
	http.Redirect(w, r, "/admin/shapes", http.StatusFound)
}

func shapesEditHandler(w http.ResponseWriter, r *http.Request) {
	s := mustGetShape(w, r)
	if s == nil {
		return
	}
	renderTemplate(w, "shapes_form.html", map[string]interface{}{
		"Title":      "Edit Shape",
		"Shape":      s,
		"Colors":     allColors(),
		"Email":      sessionEmail(r),
		"ActivePage": "shapes",
	})
}

func shapesUpdateHandler(w http.ResponseWriter, r *http.Request) {
	s := mustGetShape(w, r)
	if s == nil {
		return
	}
	r.ParseForm()
	name := strings.TrimSpace(r.FormValue("name"))
	sides, _ := strconv.Atoi(r.FormValue("sides"))
	colorID, _ := strconv.Atoi(r.FormValue("color_id"))
	if name == "" || colorID == 0 {
		renderTemplate(w, "shapes_form.html", map[string]interface{}{
			"Title":      "Edit Shape",
			"Shape":      s,
			"Error":      "Name and color are required",
			"Colors":     allColors(),
			"Email":      sessionEmail(r),
			"ActivePage": "shapes",
		})
		return
	}
	db.Exec("UPDATE shapes SET name=?, sides=?, color_id=? WHERE id=?", name, sides, colorID, s.ID)
	flashSet(w, r, "Shape updated successfully")
	http.Redirect(w, r, "/admin/shapes", http.StatusFound)
}

func shapesDeleteHandler(w http.ResponseWriter, r *http.Request) {
	id := mux.Vars(r)["id"]
	db.Exec("DELETE FROM shapes WHERE id=?", id)
	flashSet(w, r, "Shape deleted")
	http.Redirect(w, r, "/admin/shapes", http.StatusFound)
}

func mustGetShape(w http.ResponseWriter, r *http.Request) *Shape {
	id := mux.Vars(r)["id"]
	var s Shape
	err := db.QueryRow("SELECT id, name, sides, color_id FROM shapes WHERE id=?", id).Scan(&s.ID, &s.Name, &s.Sides, &s.ColorID)
	if err != nil {
		http.NotFound(w, r)
		return nil
	}
	return &s
}

func allColors() []Color {
	rows, err := db.Query("SELECT id, name, hex_code FROM colors ORDER BY name")
	if err != nil {
		return nil
	}
	defer rows.Close()
	var colors []Color
	for rows.Next() {
		var c Color
		rows.Scan(&c.ID, &c.Name, &c.HexCode)
		colors = append(colors, c)
	}
	return colors
}

// ---- Backup handlers ----

func backupIndexHandler(w http.ResponseWriter, r *http.Request) {
	storages := backupMgr.ListStorages()
	dbName := getenv("MYSQL_DATABASE", "shapes_db")

	type StorageWithBackups struct {
		dbbackup.Storage
		Backups []string
	}

	var storagesWithBackups []StorageWithBackups
	for _, s := range storages {
		files, _ := backupMgr.ListBackups(s.Name)
		storagesWithBackups = append(storagesWithBackups, StorageWithBackups{s, files})
	}

	renderTemplate(w, "backup.html", map[string]interface{}{
		"Storages":    storagesWithBackups,
		"StorageList": storages,
		"DBName":      dbName,
		"Email":       sessionEmail(r),
		"Flash":       flashGet(w, r),
		"Error":       flashGetError(w, r),
		"ActivePage":  "backup",
	})
}

func backupCreateHandler(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	dbName := r.FormValue("database")
	storageName := r.FormValue("storage")

	_, err := backupMgr.Backup(dbName, storageName)
	if err != nil {
		flashSetError(w, r, "Backup failed: "+err.Error())
	} else {
		flashSet(w, r, "Backup created successfully")
	}
	http.Redirect(w, r, "/admin/backup", http.StatusFound)
}

func backupRestoreHandler(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	storageName := r.FormValue("storage")
	filename := r.FormValue("filename")

	storage := findStorage(storageName)
	if storage == nil {
		flashSetError(w, r, "Storage not found")
		http.Redirect(w, r, "/admin/backup", http.StatusFound)
		return
	}

	archivePath := filepath.Join(storage.Path, filename)
	if !strings.HasPrefix(filepath.Clean(archivePath), filepath.Clean(storage.Path)) {
		flashSetError(w, r, "Invalid filename")
		http.Redirect(w, r, "/admin/backup", http.StatusFound)
		return
	}

	if err := backupMgr.Restore(archivePath); err != nil {
		flashSetError(w, r, "Restore failed: "+err.Error())
	} else {
		flashSet(w, r, "Database restored successfully")
	}
	http.Redirect(w, r, "/admin/backup", http.StatusFound)
}

func backupDeleteHandler(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	storageName := r.FormValue("storage")
	filename := r.FormValue("filename")

	if err := backupMgr.DeleteBackup(storageName, filename); err != nil {
		flashSetError(w, r, "Delete failed: "+err.Error())
	} else {
		flashSet(w, r, "Backup deleted")
	}
	http.Redirect(w, r, "/admin/backup", http.StatusFound)
}

func storageAddHandler(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	name := strings.TrimSpace(r.FormValue("name"))
	path := strings.TrimSpace(r.FormValue("path"))
	if name == "" || path == "" {
		flashSetError(w, r, "Storage name and path are required")
		http.Redirect(w, r, "/admin/backup", http.StatusFound)
		return
	}
	if err := backupMgr.AddStorage(name, path); err != nil {
		flashSetError(w, r, "Add storage failed: "+err.Error())
	} else {
		flashSet(w, r, "Storage '"+name+"' added")
	}
	http.Redirect(w, r, "/admin/backup", http.StatusFound)
}

func storageRemoveHandler(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	name := r.FormValue("name")
	if err := backupMgr.RemoveStorage(name); err != nil {
		flashSetError(w, r, "Remove storage failed: "+err.Error())
	} else {
		flashSet(w, r, "Storage '"+name+"' removed")
	}
	http.Redirect(w, r, "/admin/backup", http.StatusFound)
}

func findStorage(name string) *dbbackup.Storage {
	for _, s := range backupMgr.ListStorages() {
		if s.Name == name {
			sc := s
			return &sc
		}
	}
	return nil
}

// ---- Template helpers ----

func renderTemplate(w http.ResponseWriter, name string, data map[string]interface{}) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := templates.ExecuteTemplate(w, name, data); err != nil {
		http.Error(w, err.Error(), 500)
	}
}

func sessionEmail(r *http.Request) string {
	sess, _ := store.Get(r, "admin-session")
	if e, ok := sess.Values["email"].(string); ok {
		return e
	}
	return ""
}

func flashSet(w http.ResponseWriter, r *http.Request, msg string) {
	sess, _ := store.Get(r, "admin-session")
	sess.Values["flash"] = msg
	sess.Save(r, w)
}

func flashGet(w http.ResponseWriter, r *http.Request) string {
	sess, _ := store.Get(r, "admin-session")
	if msg, ok := sess.Values["flash"].(string); ok {
		delete(sess.Values, "flash")
		sess.Save(r, w)
		return msg
	}
	return ""
}

func flashSetError(w http.ResponseWriter, r *http.Request, msg string) {
	sess, _ := store.Get(r, "admin-session")
	sess.Values["flash_error"] = msg
	sess.Save(r, w)
}

func flashGetError(w http.ResponseWriter, r *http.Request) string {
	sess, _ := store.Get(r, "admin-session")
	if msg, ok := sess.Values["flash_error"].(string); ok {
		delete(sess.Values, "flash_error")
		sess.Save(r, w)
		return msg
	}
	return ""
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
