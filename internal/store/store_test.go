package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// openTest opens a store in a fresh temporary folder and closes it when the
// test ends.
//
// Parameters:
//   - t: the running test.
//   - dir: the data folder; "" makes a new temporary one.
//   - key: the SQLCipher key, or "".
//
// Returns:
//   - *Store: the open store.
//   - string: the data folder used.
func openTest(t *testing.T, dir, key string) (*Store, string) {
	t.Helper()
	if dir == "" {
		dir = t.TempDir()
	}
	s, err := Open(Options{DataDir: dir, Key: key})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s, dir
}

// TestConcurrentWrites checks that many goroutines writing at once all
// succeed, which is the point of the single-writer design.
//
// Parameters:
//   - t: the running test.
//
// Returns: nothing.
func TestConcurrentWrites(t *testing.T) {
	s, _ := openTest(t, "", "")
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 200)
	for i := range 200 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.ApplySightings(ctx, []Sighting{{
				MAC: fmt.Sprintf("02:00:00:00:%02x:%02x", i/256, i%256), IP: fmt.Sprintf("192.168.4.%d", i%250+1),
				Subnet: "192.168.4.0/24", Names: []Name{{Source: "mdns", Name: fmt.Sprintf("dev-%d", i)}},
			}})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("write failed: %v", err)
		}
	}
	devs, err := s.ListDevices(ctx, DeviceFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(devs) != 200 {
		t.Fatalf("want 200 devices, got %d", len(devs))
	}
}

// TestFailedWriteIsolated checks that one failing write in a batch doesn't
// roll back the others.
//
// Parameters:
//   - t: the running test.
//
// Returns: nothing.
func TestFailedWriteIsolated(t *testing.T) {
	s, _ := openTest(t, "", "")
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = s.Write(ctx, func(tx *sql.Tx) error {
				if _, err := tx.Exec(`INSERT INTO settings (key, value) VALUES (?, 'x')`, fmt.Sprintf("k%d", i)); err != nil {
					return err
				}
				if i%2 == 0 {
					return fmt.Errorf("deliberate failure")
				}
				return nil
			})
		}()
	}
	wg.Wait()
	var n int
	if err := s.r.QueryRow(`SELECT count(*) FROM settings WHERE key LIKE 'k%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 10 {
		t.Fatalf("want 10 surviving rows, got %d", n)
	}
}

// TestEncryptLifecycle walks a database from plain to encrypted, checks a
// wrong or missing key is refused, then decrypts it again. Data must survive
// every step, and each conversion must leave a backup.
//
// Parameters:
//   - t: the running test.
//
// Returns: nothing.
func TestEncryptLifecycle(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	s, err := Open(Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApplySightings(ctx, []Sighting{{MAC: "aa:bb:cc:dd:ee:ff", IP: "192.168.7.20", Subnet: "192.168.7.0/24"}}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	key := `it's a "secret"` // contains both quote kinds on purpose
	s, err = Open(Options{DataDir: dir, Key: key})
	if err != nil {
		t.Fatalf("encrypting: %v", err)
	}
	if !s.Encrypted() {
		t.Fatal("store should report encrypted")
	}
	if _, err := s.DeviceByMAC(ctx, "aa:bb:cc:dd:ee:ff"); err != nil {
		t.Fatalf("data lost after encrypting: %v", err)
	}
	s.Close()

	raw, _ := os.ReadFile(filepath.Join(dir, DBFileName))
	if strings.HasPrefix(string(raw), "SQLite format 3") {
		t.Fatal("file still has a plain SQLite header")
	}

	if _, err := Open(Options{DataDir: dir}); err == nil || !strings.Contains(err.Error(), "encrypted") {
		t.Fatalf("want 'encrypted' error with no key, got %v", err)
	}
	if _, err := Open(Options{DataDir: dir, Key: "wrong"}); err == nil || !strings.Contains(err.Error(), "key is wrong") {
		t.Fatalf("want wrong-key error, got %v", err)
	}

	s, err = Open(Options{DataDir: dir, Key: key, Decrypt: true})
	if err != nil {
		t.Fatalf("decrypting: %v", err)
	}
	if s.Encrypted() {
		t.Fatal("store should report plain after decrypting")
	}
	if _, err := s.DeviceByMAC(ctx, "aa:bb:cc:dd:ee:ff"); err != nil {
		t.Fatalf("data lost after decrypting: %v", err)
	}
	s.Close()

	backups, _ := os.ReadDir(filepath.Join(dir, backupDirName))
	if len(backups) != 2 {
		t.Fatalf("want 2 backups (pre-encrypt, pre-decrypt), got %d", len(backups))
	}
}

// TestMissingDataDir checks the app refuses to create its own data folder.
//
// Parameters:
//   - t: the running test.
//
// Returns: nothing.
func TestMissingDataDir(t *testing.T) {
	_, err := Open(Options{DataDir: filepath.Join(t.TempDir(), "nope")})
	if err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("want missing-folder error, got %v", err)
	}
}

// TestSightingsAndOffline checks devices come online, keep their nickname
// across sightings, and go offline when a later scan misses them.
//
// Parameters:
//   - t: the running test.
//
// Returns: nothing.
func TestSightingsAndOffline(t *testing.T) {
	s, _ := openTest(t, "", "")
	ctx := context.Background()
	sub := "192.168.4.0/24"
	changed, err := s.ApplySightings(ctx, []Sighting{
		{MAC: "aa:aa:aa:aa:aa:01", IP: "192.168.4.10", Subnet: sub, Names: []Name{{Source: "rdns", Name: "nas.lan"}, {Source: "mdns", Name: "Living Room TV"}}},
		{MAC: "aa:aa:aa:aa:aa:02", IP: "192.168.4.11", Subnet: sub},
	})
	if err != nil || len(changed) != 2 {
		t.Fatalf("first sightings: changed=%v err=%v", changed, err)
	}
	d, _ := s.DeviceByMAC(ctx, "aa:aa:aa:aa:aa:01")
	full, err := s.GetDevice(ctx, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if full.DisplayName != "Living Room TV" {
		t.Fatalf("display name: want mdns name, got %q", full.DisplayName)
	}
	nick := "TV"
	if err := s.UpdateDevice(ctx, d.ID, DeviceUpdate{Nickname: &nick}); err != nil {
		t.Fatal(err)
	}

	time.Sleep(1100 * time.Millisecond) // timestamps are whole seconds
	scanStart := time.Now()
	if _, err := s.ApplySightings(ctx, []Sighting{{MAC: "aa:aa:aa:aa:aa:01", IP: "192.168.4.10", Subnet: sub, At: scanStart}}); err != nil {
		t.Fatal(err)
	}
	off, err := s.MarkOffline(ctx, []string{sub}, scanStart)
	if err != nil {
		t.Fatal(err)
	}
	if len(off) != 1 {
		t.Fatalf("want 1 device offline, got %v", off)
	}
	devs, _ := s.ListDevices(ctx, DeviceFilter{})
	if devs[0].DisplayName != "TV" || !devs[0].Online || devs[1].Online {
		t.Fatalf("unexpected list: %+v", devs)
	}
}

// TestBackupPruning checks only the newest five backups are kept.
//
// Parameters:
//   - t: the running test.
//
// Returns: nothing.
func TestBackupPruning(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "x.db")
	os.WriteFile(src, []byte("data"), 0o600)
	bdir := filepath.Join(dir, backupDirName)
	os.MkdirAll(bdir, 0o700)
	for i := range 7 {
		os.WriteFile(filepath.Join(bdir, fmt.Sprintf("reveille-v1-2026010%d-000000.db", i+1)), nil, 0o600)
	}
	if _, err := backup(dir, src, "v2"); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(bdir)
	if len(entries) != keepBackups {
		t.Fatalf("want %d backups, got %d", keepBackups, len(entries))
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), "20260101") || strings.Contains(e.Name(), "20260102") {
			t.Fatalf("old backup %s should have been pruned", e.Name())
		}
	}
}
