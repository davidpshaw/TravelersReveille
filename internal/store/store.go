// Package store keeps all of reveille's data in one SQLite (or SQLCipher)
// database file.
//
// SQLite allows only one writer at a time, and several goroutines writing at
// once leads to "database is locked" errors. So this package keeps exactly
// one read-write connection, owned by a single writer goroutine. Everything
// that changes data goes through Store.Write, which queues the change for
// that goroutine. Reads use a separate pool of read-only connections, which
// WAL mode lets run while the writer commits.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	sqlite3 "github.com/WissCore/go-sqlcipher/v4"
)

// DBFileName is the database's file name inside the data folder.
const DBFileName = "reveille.db"

// readPoolSize is how many read-only connections the store keeps open.
const readPoolSize = 4

// Options controls how Open finds and unlocks the database.
type Options struct {
	// DataDir is the folder that holds the database and its backups.
	DataDir string
	// Key is the SQLCipher passphrase; "" means no encryption.
	Key string
	// Decrypt converts an encrypted database to plain SQLite on open. Key
	// must be the current key.
	Decrypt bool
	// Logger receives progress messages; nil uses slog.Default().
	Logger *slog.Logger
}

// Store is the open database: one writer goroutine plus a read pool.
type Store struct {
	path      string
	dataDir   string
	encrypted bool
	log       *slog.Logger

	w *sql.DB // exactly one read-write connection, used only by the writer goroutine
	r *sql.DB // read-only pool

	queue   chan writeReq
	mu      sync.RWMutex // guards closed against concurrent Write and Close
	closed  bool
	stopped chan struct{}
}

// Open opens (or creates) the database in opts.DataDir, applying any pending
// schema migrations and any requested encryption change first.
//
// The steps, in order: check the data folder is writable; encrypt or decrypt
// the file if the key settings ask for it (backing it up first); open the
// writer connection and check the key; back up and migrate if the schema is
// out of date; open the read pool; start the writer goroutine.
//
// Parameters:
//   - opts: where the database lives and how to unlock it.
//
// Returns:
//   - *Store: the open store, ready for reads and writes.
//   - error: non-nil if the folder is unusable, the key is wrong, or a
//     migration fails. Nothing is left running in that case.
func Open(opts Options) (*Store, error) {
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	if err := checkWritable(opts.DataDir); err != nil {
		return nil, err
	}

	path := filepath.Join(opts.DataDir, DBFileName)
	key, err := prepareEncryption(path, opts, log)
	if err != nil {
		return nil, err
	}

	w, err := openDB(path, key, false)
	if err != nil {
		return nil, err
	}
	w.SetMaxOpenConns(1)
	w.SetMaxIdleConns(1)
	w.SetConnMaxLifetime(0)
	if err := checkKey(w, key); err != nil {
		w.Close()
		return nil, err
	}

	if err := migrate(w, opts.DataDir, path, log); err != nil {
		w.Close()
		return nil, err
	}

	r, err := openDB(path, key, true)
	if err != nil {
		w.Close()
		return nil, err
	}
	r.SetMaxOpenConns(readPoolSize)
	r.SetMaxIdleConns(readPoolSize)

	s := &Store{
		path:      path,
		dataDir:   opts.DataDir,
		encrypted: key != "",
		log:       log,
		w:         w,
		r:         r,
		queue:     make(chan writeReq, 256),
		stopped:   make(chan struct{}),
	}
	go s.writerLoop()
	return s, nil
}

// Close stops the writer goroutine after it finishes queued work, then closes
// every connection. Calls to Write after Close return ErrClosed.
//
// Parameters: none.
//
// Returns:
//   - error: the first error from closing the connections, if any.
func (s *Store) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	close(s.queue)
	s.mu.Unlock()

	<-s.stopped
	// Fold the WAL back into the main file so the next start (and any
	// backup taken then) sees one self-contained file.
	if _, err := s.w.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		s.log.Warn("checkpoint on close failed", "err", err)
	}
	return errors.Join(s.r.Close(), s.w.Close())
}

// Encrypted reports whether the database file is encrypted with SQLCipher.
//
// Parameters: none.
//
// Returns:
//   - bool: true if a key is in use.
func (s *Store) Encrypted() bool {
	return s.encrypted
}

// Ping checks that both the read pool and the writer are working. The
// /api/health endpoint uses it.
//
// Parameters:
//   - ctx: cancels the check if it takes too long.
//
// Returns:
//   - error: nil if a read and an (empty) write transaction both succeed.
func (s *Store) Ping(ctx context.Context) error {
	var n int
	if err := s.r.QueryRowContext(ctx, "SELECT 1").Scan(&n); err != nil {
		return fmt.Errorf("read: %w", err)
	}
	return s.Write(ctx, func(tx *sql.Tx) error { return nil })
}

// driverSeq makes each registered driver name unique. database/sql needs a
// separate driver name for each key/read-only combination.
var driverSeq atomic.Int64

// openDB opens a connection pool whose every new connection is unlocked with
// the key and then runs the same set-up statements.
//
// SQLCipher needs "PRAGMA key" to run before anything reads the file. The
// driver runs a few pragmas of its own before any ConnectHook, so the key
// goes in the connection string (_pragma_key), which the driver applies
// first. The driver wraps the key in double quotes, so any double quote in it
// is doubled, which is how SQL escapes a quote inside a quoted string.
//
// Parameters:
//   - path: the database file.
//   - key: the passphrase, or "" for a plain database.
//   - readOnly: true for the read pool, which refuses writes.
//
// Returns:
//   - *sql.DB: the pool (connections are opened lazily).
//   - error: non-nil if the pool can't be created.
func openDB(path, key string, readOnly bool) (*sql.DB, error) {
	name := fmt.Sprintf("reveille-sqlite-%d", driverSeq.Add(1))
	sql.Register(name, &sqlite3.SQLiteDriver{
		ConnectHook: func(c *sqlite3.SQLiteConn) error {
			return setupConn(c, readOnly)
		},
	})
	dsn := "file:" + path
	if key != "" {
		dsn += "?_pragma_key=" + url.QueryEscape(strings.ReplaceAll(key, `"`, `""`))
	}
	return sql.Open(name, dsn)
}

// setupConn runs the per-connection set-up statements, after the driver has
// already applied the key.
//
// Parameters:
//   - c: the new connection.
//   - readOnly: true to make this connection refuse writes.
//
// Returns:
//   - error: non-nil if any statement fails, e.g. because the key is wrong.
func setupConn(c *sqlite3.SQLiteConn, readOnly bool) error {
	stmts := []string{
		"PRAGMA cipher_log_level = NONE",
		"PRAGMA busy_timeout = 5000",
		"PRAGMA foreign_keys = ON",
		"PRAGMA synchronous = NORMAL",
	}
	if readOnly {
		stmts = append(stmts, "PRAGMA query_only = ON")
	} else {
		stmts = append(stmts, "PRAGMA journal_mode = WAL")
	}
	for _, q := range stmts {
		if _, err := c.Exec(q, nil); err != nil {
			if strings.Contains(q, "cipher_log_level") {
				continue // older SQLCipher builds lack this pragma; harmless
			}
			return fmt.Errorf("%s: %w", strings.SplitN(q, " =", 2)[0], keyError(err))
		}
	}
	return nil
}

// checkKey reads the schema to prove the key opens the file.
//
// Parameters:
//   - db: the writer pool.
//   - key: the key in use ("" for none), used only to word the error.
//
// Returns:
//   - error: a clear message if the key is wrong or missing.
func checkKey(db *sql.DB, key string) error {
	var n int
	err := db.QueryRow("SELECT count(*) FROM sqlite_master").Scan(&n)
	if err == nil {
		return nil
	}
	if key == "" {
		return fmt.Errorf("cannot read the database (is it encrypted? give it the key with the reveille_db_key secret, DB_KEY_FILE or DB_KEY): %w", err)
	}
	return keyError(err)
}

// keyError rewrites SQLCipher's "file is not a database" into a message a
// person can act on.
//
// Parameters:
//   - err: the error from SQLite.
//
// Returns:
//   - error: a friendlier error if it was a key problem, otherwise err unchanged.
func keyError(err error) error {
	if err != nil && strings.Contains(err.Error(), "file is not a database") {
		return errors.New("database key is wrong, or the file is not a reveille database")
	}
	return err
}

// quote turns s into a SQL string literal, doubling any single quotes so a
// key containing ' can't break out of the statement.
//
// Parameters:
//   - s: the text to quote.
//
// Returns:
//   - string: s wrapped in single quotes with inner quotes escaped.
func quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// checkWritable makes sure the data folder exists and the app can write to it.
//
// The app deliberately does not create the folder: if the bind mount is
// missing, creating it would put the database inside the container, where an
// upgrade would silently delete it.
//
// Parameters:
//   - dir: the data folder.
//
// Returns:
//   - error: non-nil if the folder is missing, not a folder, or read-only.
func checkWritable(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("data folder %s is missing (mount a host folder there): %w", dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("data folder %s is not a folder", dir)
	}
	f, err := os.CreateTemp(dir, ".write-test-*")
	if err != nil {
		return fmt.Errorf("data folder %s is not writable: %w", dir, err)
	}
	name := f.Name()
	f.Close()
	return os.Remove(name)
}
