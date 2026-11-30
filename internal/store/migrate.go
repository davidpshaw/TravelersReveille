package store

import (
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"log/slog"
	"sort"
	"strconv"
	"strings"
)

// migrationFiles holds the numbered schema files, built into the binary.
//
//go:embed migrations/*.sql
var migrationFiles embed.FS

// migration is one schema change: its number and its SQL.
type migration struct {
	version int
	name    string
	sql     string
}

// loadMigrations reads the embedded migration files and sorts them by number.
// File names must start with the number, e.g. "002_add_groups.sql".
//
// Parameters: none.
//
// Returns:
//   - []migration: every migration, lowest number first.
//   - error: non-nil if a file name doesn't start with a number.
func loadMigrations() ([]migration, error) {
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		return nil, err
	}
	var out []migration
	for _, e := range entries {
		num, _, _ := strings.Cut(e.Name(), "_")
		v, err := strconv.Atoi(num)
		if err != nil {
			return nil, fmt.Errorf("migration %s: name must start with a number", e.Name())
		}
		b, err := migrationFiles.ReadFile("migrations/" + e.Name())
		if err != nil {
			return nil, err
		}
		out = append(out, migration{version: v, name: e.Name(), sql: string(b)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	return out, nil
}

// LatestVersion is the schema version this build of the app expects.
//
// Parameters: none.
//
// Returns:
//   - int: the highest migration number, or 0 if there are none.
func LatestVersion() int {
	ms, err := loadMigrations()
	if err != nil || len(ms) == 0 {
		return 0
	}
	return ms[len(ms)-1].version
}

// migrate brings the schema up to date.
//
// It runs before the read pool and the writer goroutine exist, so nothing
// else is touching the database. If the database already has data and a
// migration is pending, it is backed up first. Each migration runs in its own
// transaction together with the version bump, so a failed migration leaves
// the schema exactly as it was.
//
// Parameters:
//   - db: the writer pool (one connection).
//   - dataDir: the data folder, for backups.
//   - path: the database file, for backups.
//   - log: where to report progress.
//
// Returns:
//   - error: non-nil if the database is newer than this app or a migration fails.
func migrate(db *sql.DB, dataDir, path string, log *slog.Logger) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS schema_version (version INTEGER NOT NULL)`); err != nil {
		return fmt.Errorf("schema_version table: %w", err)
	}
	current, err := currentVersion(db)
	if err != nil {
		return err
	}
	ms, err := loadMigrations()
	if err != nil {
		return err
	}
	latest := 0
	if len(ms) > 0 {
		latest = ms[len(ms)-1].version
	}
	if current > latest {
		return fmt.Errorf("database schema is version %d but this app only knows up to %d; run a newer image or restore a backup", current, latest)
	}
	if current == latest {
		return nil
	}

	if current > 0 {
		if _, err := db.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
			return fmt.Errorf("checkpoint before backup: %w", err)
		}
		dest, err := backup(dataDir, path, fmt.Sprintf("v%d", current))
		if err != nil {
			return fmt.Errorf("backup before migration: %w", err)
		}
		log.Info("database backed up before migration", "file", dest)
	}

	for _, m := range ms {
		if m.version <= current {
			continue
		}
		if err := applyMigration(db, m); err != nil {
			return err
		}
		log.Info("applied migration", "file", m.name)
	}
	return nil
}

// currentVersion reads the schema version stored in the database.
//
// Parameters:
//   - db: the writer pool.
//
// Returns:
//   - int: the stored version, or 0 for a brand-new database.
//   - error: non-nil if the table can't be read.
func currentVersion(db *sql.DB) (int, error) {
	var v sql.NullInt64
	if err := db.QueryRow(`SELECT max(version) FROM schema_version`).Scan(&v); err != nil {
		return 0, fmt.Errorf("reading schema version: %w", err)
	}
	return int(v.Int64), nil
}

// applyMigration runs one migration and records its version, all in a
// single transaction.
//
// Parameters:
//   - db: the writer pool.
//   - m: the migration to apply.
//
// Returns:
//   - error: non-nil if any statement fails; the transaction is rolled back.
func applyMigration(db *sql.DB, m migration) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(m.sql); err != nil {
		return fmt.Errorf("migration %s: %w", m.name, err)
	}
	if _, err := tx.Exec(`DELETE FROM schema_version`); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO schema_version (version) VALUES (?)`, m.version); err != nil {
		return err
	}
	return tx.Commit()
}
