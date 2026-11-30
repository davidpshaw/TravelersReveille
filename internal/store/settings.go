package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"strconv"
)

// Settings are the options a user can change from the Settings screen.
type Settings struct {
	// ScanIntervalMinutes is the time between automatic scans (1-1440).
	ScanIntervalMinutes int `json:"scan_interval_minutes"`
	// MDNS, SSDP and RDNS turn those discovery protocols on or off. ARP is
	// always on, because it is the only one that finds MAC addresses.
	MDNS bool `json:"mdns"`
	SSDP bool `json:"ssdp"`
	RDNS bool `json:"rdns"`
	// Timezone is the default time zone for new schedules.
	Timezone string `json:"timezone"`
}

// DefaultSettings are used for any setting not yet saved.
//
// Parameters: none.
//
// Returns:
//   - Settings: the defaults (15-minute scans, every protocol on).
func DefaultSettings() Settings {
	return Settings{ScanIntervalMinutes: 15, MDNS: true, SSDP: true, RDNS: true, Timezone: "America/New_York"}
}

// GetSettings loads the user settings, filling gaps with defaults.
//
// Parameters:
//   - ctx: cancels the query.
//
// Returns:
//   - Settings: the current settings.
//   - error: non-nil if the query fails.
func (s *Store) GetSettings(ctx context.Context) (Settings, error) {
	out := DefaultSettings()
	kv, err := s.settingsMap(ctx)
	if err != nil {
		return out, err
	}
	if v, err := strconv.Atoi(kv["scan_interval_minutes"]); err == nil {
		out.ScanIntervalMinutes = v
	}
	readBool := func(key string, dst *bool) {
		if v, ok := kv[key]; ok {
			*dst = v == "1"
		}
	}
	readBool("mdns", &out.MDNS)
	readBool("ssdp", &out.SSDP)
	readBool("rdns", &out.RDNS)
	if v := kv["timezone"]; v != "" {
		out.Timezone = v
	}
	return out, nil
}

// SaveSettings stores the user settings. The caller validates them first.
//
// Parameters:
//   - ctx: cancels the write.
//   - st: the settings to save.
//
// Returns:
//   - error: non-nil if the write fails.
func (s *Store) SaveSettings(ctx context.Context, st Settings) error {
	b := func(v bool) string {
		if v {
			return "1"
		}
		return "0"
	}
	return s.Write(ctx, func(tx *sql.Tx) error {
		for k, v := range map[string]string{
			"scan_interval_minutes": strconv.Itoa(st.ScanIntervalMinutes),
			"mdns":                  b(st.MDNS),
			"ssdp":                  b(st.SSDP),
			"rdns":                  b(st.RDNS),
			"timezone":              st.Timezone,
		} {
			if err := setKV(tx, k, v); err != nil {
				return err
			}
		}
		return nil
	})
}

// SessionSecret returns the random key used to sign login cookies, creating
// it on first use. Keeping it in the database means logins survive restarts.
//
// Parameters:
//   - ctx: cancels the query or write.
//
// Returns:
//   - []byte: a 32-byte secret.
//   - error: non-nil if it can't be read or created.
func (s *Store) SessionSecret(ctx context.Context) ([]byte, error) {
	kv, err := s.settingsMap(ctx)
	if err != nil {
		return nil, err
	}
	if v, err := hex.DecodeString(kv["session_secret"]); err == nil && len(v) == 32 {
		return v, nil
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	err = s.Write(ctx, func(tx *sql.Tx) error {
		// INSERT OR IGNORE keeps the first secret if two callers race.
		_, err := tx.Exec(`INSERT OR IGNORE INTO settings (key, value) VALUES ('session_secret', ?)`, hex.EncodeToString(secret))
		return err
	})
	if err != nil {
		return nil, err
	}
	kv, err = s.settingsMap(ctx)
	if err != nil {
		return nil, err
	}
	v, err := hex.DecodeString(kv["session_secret"])
	if err != nil || len(v) != 32 {
		return nil, errors.New("stored session secret is invalid")
	}
	return v, nil
}

// settingsMap loads every settings row as a key/value map.
//
// Parameters:
//   - ctx: cancels the query.
//
// Returns:
//   - map[string]string: all stored settings.
//   - error: non-nil if the query fails.
func (s *Store) settingsMap(ctx context.Context) (map[string]string, error) {
	rows, err := s.r.QueryContext(ctx, `SELECT key, value FROM settings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

// setKV saves one setting inside a transaction.
//
// Parameters:
//   - tx: the transaction.
//   - key: the setting name.
//   - value: the value to store.
//
// Returns:
//   - error: non-nil if the statement fails.
func setKV(tx *sql.Tx, key, value string) error {
	_, err := tx.Exec(`INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}
