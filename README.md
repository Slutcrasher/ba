# Admin Panel — Shapes & Colors with DB Backup

Administrative panel for managing **Colors** and **Shapes** (Many-to-One), with an integrated Go library for MySQL/MariaDB database backup orchestration. Fully Dockerized.

## Quick Start

```bash
# 1. Clone / unpack the project
# 2. (optional) copy .env.example to .env and edit values
cp .env.example .env

# 3. Build and start
docker compose up --build

# The admin panel is available at http://localhost:8080
```

Default credentials: **admin@admin.ru** / **111111**

---

## Project Structure

```
.
├── main.go                  # Web server + CRUD handlers
├── dbbackup/
│   ├── backup.go            # Go backup library
│   └── backup_test.go       # Unit tests (>40% coverage)
├── templates/               # HTML templates
│   ├── base.html
│   ├── login.html
│   ├── sidebar.html
│   ├── dashboard.html
│   ├── colors_list.html
│   ├── colors_form.html
│   ├── shapes_list.html
│   ├── shapes_form.html
│   └── backup.html
├── Dockerfile
├── docker-compose.yml
├── go.mod
└── .env.example
```

---

## Features

### Admin Panel
- Login / session management (single `admin` role)
- **Colors** CRUD — name + hex color picker
- **Shapes** CRUD — name, sides, color (Many-to-One FK)
- **Backup** management page

### Go Backup Library (`dbbackup`)

| Feature | Details |
|---|---|
| **Create backup** | Streams `mysqldump` into a `.tar.gz` archive |
| **Restore** | Extracts dump from archive, verifies DB exists, pipes into `mysql` |
| **Archive name** | `<db>_<YYYYMMDD_HHMMSS>_<RAND6>.tar.gz` — timestamp + random factor |
| **DB name extraction** | Reads `USE \`dbname\`;` from the dump header |
| **Multiple storages** | Named directories, add/remove at runtime |
| **Default storage** | `./dbBackup` inside the container |
| **Config persistence** | JSON file (`backup_storages.json`) |
| **Delete backup** | Removes archive file, never touches the storage directory |
| **List storages** | `ListStorages()` — used by the backup UI dropdown |
| **Logging** | Logs start/end of backup, restore, errors, storage add/remove |
| **Env config** | Reads `MYSQL_HOST`, `MYSQL_PORT`, `MYSQL_USER`, `MYSQL_PASSWORD` from `.env` |
| **Streaming** | Uses a temp file + tar streaming to handle GB-scale databases |

---

## Running Tests

```bash
# Inside the project root (requires Go installed)
go test ./dbbackup/... -v -cover

# With coverage report
go test ./dbbackup/... -coverprofile=coverage.out
go tool cover -func=coverage.out
```

Tests cover:
- Storage creation, add, remove, duplicate detection
- Config persistence across manager restarts
- Archive name uniqueness and format
- `extractDatabaseName` from raw dump and full tar.gz
- Backup file listing and deletion (including path-traversal protection)
- Environment variable fallback/override

---

## Environment Variables

| Variable | Default | Description |
|---|---|---|
| `MYSQL_HOST` | `127.0.0.1` | MariaDB host |
| `MYSQL_PORT` | `3306` | MariaDB port |
| `MYSQL_USER` | `root` | DB user |
| `MYSQL_PASSWORD` | *(empty)* | DB password |
| `MYSQL_DATABASE` | `shapes_db` | Database name |
| `SESSION_KEY` | *(insecure default)* | Cookie session signing key |
| `BACKUP_DIR` | `./dbBackup` | Default backup storage directory |
| `BACKUP_CONFIG` | `./backup_storages.json` | Path to storage config JSON |
| `PORT` | `8080` | HTTP listen port |

---

## Backup Archive Format

- Filename: `<database>_<YYYYMMDD_HHMMSS>_<RAND6>.tar.gz`
- Archive contains one file: `<same-name>.sql` (the `mysqldump` output)
- Names always match (archive and SQL dump inside)

Example: `shapes_db_20240619_143022_847391.tar.gz`

---

## Storage Config (JSON)

```json
{
  "storages": [
    { "name": "default", "path": "/app/dbBackup" },
    { "name": "scheduled", "path": "/backups/scheduled" }
  ],
  "default_storage": "default"
}
```

Managed automatically by the library; edit via the admin UI or `AddStorage`/`RemoveStorage` API calls.
