package store

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// keepBackups is how many backup files are kept; older ones are deleted.
const keepBackups = 5

// backupDirName is the backups folder inside the data folder.
const backupDirName = "backups"

// backup copies the database file into the backups folder and deletes all
// but the newest keepBackups copies.
//
// The caller must make sure nothing is writing and the WAL has been
// checkpointed, so the main file alone is a complete copy. An encrypted
// database gives an encrypted backup, which needs the same key to open.
//
// Parameters:
//   - dataDir: the data folder.
//   - path: the database file to copy.
//   - label: a short tag for the file name, e.g. "v1" or "pre-encrypt".
//
// Returns:
//   - string: the path of the new backup file.
//   - error: non-nil if the copy fails.
func backup(dataDir, path, label string) (string, error) {
	dir := filepath.Join(dataDir, backupDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	name := fmt.Sprintf("reveille-%s-%s.db", label, time.Now().UTC().Format("20060102-150405"))
	dest := filepath.Join(dir, name)
	if err := copyFile(path, dest); err != nil {
		return "", err
	}
	if err := pruneBackups(dir); err != nil {
		return dest, fmt.Errorf("pruning old backups: %w", err)
	}
	return dest, nil
}

// copyFile copies src to dst, syncing dst to disk before returning.
//
// Parameters:
//   - src: the file to copy.
//   - dst: the new file to create (must not exist).
//
// Returns:
//   - error: non-nil if reading, writing or syncing fails.
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// pruneBackups deletes the oldest backups so at most keepBackups remain.
// Backup names contain a sortable timestamp, so the oldest come first when
// sorted by the timestamp part.
//
// Parameters:
//   - dir: the backups folder.
//
// Returns:
//   - error: non-nil if the folder can't be read or a file can't be removed.
func pruneBackups(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var names []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "reveille-") && strings.HasSuffix(e.Name(), ".db") {
			names = append(names, e.Name())
		}
	}
	sort.Slice(names, func(i, j int) bool { return backupStamp(names[i]) < backupStamp(names[j]) })
	for len(names) > keepBackups {
		if err := os.Remove(filepath.Join(dir, names[0])); err != nil {
			return err
		}
		names = names[1:]
	}
	return nil
}

// backupStamp pulls the "20060102-150405" timestamp out of a backup name.
//
// Parameters:
//   - name: a file name like "reveille-v1-20261130-140501.db".
//
// Returns:
//   - string: the timestamp part, or the whole name if it doesn't match.
func backupStamp(name string) string {
	base := strings.TrimSuffix(name, ".db")
	if len(base) < 15 {
		return base
	}
	return base[len(base)-15:]
}
