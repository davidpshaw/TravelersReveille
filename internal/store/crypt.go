package store

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"

	sqlite3 "github.com/WissCore/go-sqlcipher/v4"
)

// fileState describes the database file before it is opened.
type fileState int

const (
	fileMissing   fileState = iota // no file yet (or an empty one)
	filePlain                      // plain SQLite
	fileEncrypted                  // SQLCipher
)

// inspect works out whether the database file exists and is encrypted.
//
// Parameters:
//   - path: the database file.
//
// Returns:
//   - fileState: missing, plain or encrypted.
//   - error: non-nil if the file exists but can't be read.
func inspect(path string) (fileState, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return fileMissing, nil
	}
	if err != nil {
		return fileMissing, err
	}
	if info.Size() == 0 {
		return fileMissing, nil
	}
	enc, err := sqlite3.IsEncrypted(path)
	if err != nil && !errors.Is(err, io.EOF) {
		return fileMissing, err
	}
	if enc {
		return fileEncrypted, nil
	}
	return filePlain, nil
}

// prepareEncryption makes the file's encryption match the settings before
// the store opens it, and returns the key to open it with.
//
//   - Encrypted file, no key: refuse to start (the data can't be read).
//   - Plain file, key set: back up, then convert to an encrypted file.
//   - Encrypted file, key set, Decrypt: back up, then convert to plain.
//   - Anything else: nothing to do.
//
// Parameters:
//   - path: the database file.
//   - opts: the key and the Decrypt flag.
//   - log: where to report progress.
//
// Returns:
//   - string: the key to open the file with after any conversion ("" = none).
//   - error: non-nil if the file can't be opened as asked or conversion fails.
func prepareEncryption(path string, opts Options, log *slog.Logger) (string, error) {
	state, err := inspect(path)
	if err != nil {
		return "", err
	}
	switch {
	case state == fileEncrypted && opts.Key == "":
		return "", errors.New("the database is encrypted but no key was given; mount the key as the reveille_db_key secret, or set DB_KEY_FILE or DB_KEY")
	case state == filePlain && opts.Key != "" && !opts.Decrypt:
		log.Info("encrypting the existing database")
		if err := convert(path, opts.DataDir, "", opts.Key, "pre-encrypt"); err != nil {
			return "", fmt.Errorf("encrypting database: %w", err)
		}
		return opts.Key, nil
	case state == fileEncrypted && opts.Decrypt:
		log.Info("decrypting the database to plain SQLite")
		if err := convert(path, opts.DataDir, opts.Key, "", "pre-decrypt"); err != nil {
			return "", fmt.Errorf("decrypting database: %w", err)
		}
		return "", nil
	case state != fileEncrypted && opts.Decrypt:
		log.Warn("DB_DECRYPT is set but the database is not encrypted; nothing to do")
		return "", nil
	}
	return opts.Key, nil
}

// convert rewrites the database with a different key (or none), using
// SQLCipher's sqlcipher_export to copy every table into a new file.
//
// The steps are: checkpoint the WAL so the file is complete; back it up;
// export into "<path>.converting"; swap the new file into place. If anything
// fails before the swap, the original file is untouched.
//
// Parameters:
//   - path: the database file.
//   - dataDir: the data folder, for the backup.
//   - fromKey: the file's current key ("" if plain).
//   - toKey: the key for the new file ("" for plain).
//   - label: the backup label, e.g. "pre-encrypt".
//
// Returns:
//   - error: non-nil if any step fails.
func convert(path, dataDir, fromKey, toKey, label string) error {
	src, err := openDB(path, fromKey, false)
	if err != nil {
		return err
	}
	defer src.Close()
	src.SetMaxOpenConns(1)
	if err := checkKey(src, fromKey); err != nil {
		return err
	}
	if _, err := src.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		return fmt.Errorf("checkpoint: %w", err)
	}
	if _, err := backup(dataDir, path, label); err != nil {
		return fmt.Errorf("backup: %w", err)
	}

	tmp := path + ".converting"
	os.Remove(tmp)
	if _, err := src.Exec("ATTACH DATABASE " + quote(tmp) + " AS target KEY " + quote(toKey)); err != nil {
		return fmt.Errorf("attach: %w", err)
	}
	if _, err := src.Exec("SELECT sqlcipher_export('target')"); err != nil {
		src.Exec("DETACH DATABASE target")
		os.Remove(tmp)
		return fmt.Errorf("export: %w", err)
	}
	if _, err := src.Exec("DETACH DATABASE target"); err != nil {
		return fmt.Errorf("detach: %w", err)
	}
	if err := src.Close(); err != nil {
		return err
	}

	for _, suffix := range []string{"-wal", "-shm"} {
		os.Remove(path + suffix)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("swapping in converted file: %w", err)
	}
	return os.Chmod(path, 0o600)
}
