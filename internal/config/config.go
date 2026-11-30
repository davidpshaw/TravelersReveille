// Package config reads reveille's settings from environment variables.
//
// Every setting has a sensible default so the container can start with no
// configuration at all. Settings that change at runtime (scan interval,
// enabled protocols) live in the database instead; see the store package.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// Config holds every start-up setting for the application.
type Config struct {
	// DataDir is the folder that holds the database and its backups. In Docker
	// it is a bind mount from the host so data survives image upgrades.
	DataDir string
	// HTTPAddr is the address the web server listens on, e.g. ":8085".
	HTTPAddr string
	// Interfaces lists network interface names to scan. Empty means "all
	// suitable interfaces" (see the netinfo package).
	Interfaces []string
	// DBKey is the SQLCipher passphrase. Empty means the database is not encrypted.
	DBKey string
	// DBDecrypt asks the app to convert an encrypted database back to plain
	// SQLite on start. It needs DBKey to be set.
	DBDecrypt bool
	// UIPassword, when set, protects the web UI and API.
	UIPassword string
	// PUID and PGID are the user and group IDs the app switches to after
	// start-up when it was started as root. -1 means "do not switch".
	PUID int
	PGID int
	// OUIFile is the path to the IEEE MAC-vendor list (oui.csv). Optional.
	OUIFile string
	// LogLevel is "debug", "info", "warn" or "error".
	LogLevel string
}

// Load builds a Config from the process environment.
//
// Secrets can be given directly (DB_KEY, UI_PASSWORD) or as a file path
// (DB_KEY_FILE, UI_PASSWORD_FILE), which works with Docker secrets. When both
// are given, the file wins.
//
// Parameters: none.
//
// Returns:
//   - Config: the settings, with defaults filled in.
//   - error: non-nil if a value is malformed or a secret file can't be read.
func Load() (Config, error) {
	return LoadFrom(os.Getenv)
}

// LoadFrom builds a Config using a caller-supplied lookup function instead of
// the real environment. Tests use it to pass in fake settings.
//
// Parameters:
//   - getenv: returns the value of the named variable, or "" if it is unset.
//
// Returns:
//   - Config: the settings, with defaults filled in.
//   - error: non-nil if a value is malformed or a secret file can't be read.
func LoadFrom(getenv func(string) string) (Config, error) {
	c := Config{
		DataDir:  valueOr(getenv("DATA_DIR"), "/data"),
		HTTPAddr: valueOr(getenv("HTTP_ADDR"), "") + ":" + valueOr(getenv("HTTP_PORT"), "8085"),
		OUIFile:  valueOr(getenv("OUI_FILE"), "/app/oui.csv"),
		LogLevel: strings.ToLower(valueOr(getenv("LOG_LEVEL"), "info")),
		PUID:     -1,
		PGID:     -1,
	}

	for _, name := range strings.Split(getenv("INTERFACES"), ",") {
		if name = strings.TrimSpace(name); name != "" {
			c.Interfaces = append(c.Interfaces, name)
		}
	}

	var err error
	if c.DBKey, err = secret(getenv, "DB_KEY"); err != nil {
		return c, err
	}
	if c.UIPassword, err = secret(getenv, "UI_PASSWORD"); err != nil {
		return c, err
	}

	if c.DBDecrypt, err = parseBool(getenv("DB_DECRYPT")); err != nil {
		return c, fmt.Errorf("DB_DECRYPT: %w", err)
	}
	if c.DBDecrypt && c.DBKey == "" {
		return c, errors.New("DB_DECRYPT=true needs the current key in DB_KEY or DB_KEY_FILE")
	}

	if c.PUID, err = parseID(getenv("PUID")); err != nil {
		return c, fmt.Errorf("PUID: %w", err)
	}
	if c.PGID, err = parseID(getenv("PGID")); err != nil {
		return c, fmt.Errorf("PGID: %w", err)
	}
	return c, nil
}

// valueOr returns v, or def when v is empty.
//
// Parameters:
//   - v: the value read from the environment.
//   - def: the default to use when v is "".
//
// Returns:
//   - string: v if it is non-empty, otherwise def.
func valueOr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// secret reads a secret from NAME_FILE (preferred) or NAME.
//
// Trailing newlines are trimmed from file contents, because editors and
// `echo` usually add one.
//
// Parameters:
//   - getenv: the environment lookup function.
//   - name: the base variable name, e.g. "DB_KEY".
//
// Returns:
//   - string: the secret, or "" if neither variable is set.
//   - error: non-nil if NAME_FILE is set but the file can't be read.
func secret(getenv func(string) string, name string) (string, error) {
	if path := getenv(name + "_FILE"); path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("%s_FILE: %w", name, err)
		}
		return strings.TrimRight(string(b), "\r\n"), nil
	}
	return getenv(name), nil
}

// parseBool turns "true"/"1"/"yes" and "false"/"0"/"no"/"" into a bool.
//
// Parameters:
//   - v: the text to parse; matching ignores case.
//
// Returns:
//   - bool: the parsed value; "" counts as false.
//   - error: non-nil if v is not one of the accepted words.
func parseBool(v string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "0", "false", "no", "off":
		return false, nil
	case "1", "true", "yes", "on":
		return true, nil
	}
	return false, fmt.Errorf("%q is not true or false", v)
}

// parseID parses a numeric user or group ID.
//
// Parameters:
//   - v: the text to parse; "" means "not set".
//
// Returns:
//   - int: the ID, or -1 when v is "".
//   - error: non-nil if v is not a non-negative whole number.
func parseID(v string) (int, error) {
	if v == "" {
		return -1, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return -1, fmt.Errorf("%q is not a valid ID", v)
	}
	return n, nil
}
