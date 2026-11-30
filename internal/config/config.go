// Package config reads reveille's settings from environment variables.
//
// Every setting has a sensible default so the container can start with no
// configuration at all. Settings that change at runtime (scan interval,
// enabled protocols) live in the database instead; see the store package.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// secretsDir is where Docker and Compose mount secrets inside a container.
// It's a variable, not a constant, only so tests can point it at a
// temporary folder.
var secretsDir = "/run/secrets"

// Default secret names. A Compose secret with this name is picked up
// automatically from secretsDir, with no environment variable needed.
const (
	dbKeySecret      = "reveille_db_key"
	uiPasswordSecret = "reveille_ui_password"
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
	// DBKeySource says where DBKey came from (for the start-up log; never
	// the key itself): a file path, "DB_KEY", or "" when there is no key.
	DBKeySource string
	// DBDecrypt asks the app to convert an encrypted database back to plain
	// SQLite on start. It needs DBKey to be set.
	DBDecrypt bool
	// UIPassword, when set, protects the web UI and API.
	UIPassword string
	// UIPasswordSource says where UIPassword came from, like DBKeySource.
	UIPasswordSource string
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
// The database key and UI password can each come from one place: a Compose
// secret mounted at /run/secrets/reveille_db_key (or reveille_ui_password),
// a file named by DB_KEY_FILE (or UI_PASSWORD_FILE), or the value itself in
// DB_KEY (or UI_PASSWORD). See secret for the rules.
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
	if c.DBKey, c.DBKeySource, err = secret(getenv, "database key", "DB_KEY", dbKeySecret); err != nil {
		return c, err
	}
	if c.UIPassword, c.UIPasswordSource, err = secret(getenv, "UI password", "UI_PASSWORD", uiPasswordSecret); err != nil {
		return c, err
	}

	if c.DBDecrypt, err = parseBool(getenv("DB_DECRYPT")); err != nil {
		return c, fmt.Errorf("DB_DECRYPT: %w", err)
	}
	if c.DBDecrypt && c.DBKey == "" {
		return c, errors.New("DB_DECRYPT=true needs the current database key " +
			"(the reveille_db_key secret, DB_KEY_FILE or DB_KEY)")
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

// secret finds a secret (the database key or UI password) in exactly one
// of three places:
//
//  1. the default secret file, /run/secrets/<secretName>, which is where a
//     Compose secret with that name is mounted (no variable needed);
//  2. a file named by NAME_FILE, for other setups (Kubernetes, custom
//     mounts). Setting it replaces the default file, so it is fine for it to
//     point at the default path;
//  3. the value itself in NAME.
//
// Setting NAME as well as a file is an error rather than a silent choice,
// so a forgotten setting can't quietly win. An empty file is also an error:
// it would otherwise turn the password or encryption off without a word.
//
// Trailing newlines are trimmed from file contents, because editors and
// `echo` usually add one.
//
// Parameters:
//   - getenv: the environment lookup function.
//   - what: a readable name for error messages, e.g. "UI password".
//   - name: the base variable name, e.g. "UI_PASSWORD".
//   - secretName: the default secret's file name, e.g. "reveille_ui_password".
//
// Returns:
//   - string: the secret, or "" if none is set.
//   - string: where it came from (a file path or the variable name), or "".
//   - error: non-nil if it is set in two places or its file can't be used.
func secret(getenv func(string) string, what, name, secretName string) (string, string, error) {
	direct := getenv(name)
	path := getenv(name + "_FILE")
	fromVar := path != ""
	if path == "" {
		// os.Stat checks whether a file exists without reading it.
		def := filepath.Join(secretsDir, secretName)
		if _, err := os.Stat(def); !errors.Is(err, fs.ErrNotExist) {
			path = def
		}
	}

	switch {
	case path == "":
		if direct == "" {
			return "", "", nil
		}
		return direct, name, nil
	case direct != "" && fromVar:
		return "", "", fmt.Errorf("the %s is set twice, in %s and %s_FILE; use only one", what, name, name)
	case direct != "":
		return "", "", fmt.Errorf("the %s is set twice, in %s and in the secret file %s; "+
			"remove %s or the secret", what, name, path, name)
	}

	b, err := os.ReadFile(path)
	if err != nil {
		hint := ""
		if fromVar && errors.Is(err, fs.ErrNotExist) {
			hint = " (this is a path inside the container, not on the host; " +
				"mount the file there, or use a Compose secret named " + secretName + ")"
		}
		if info, statErr := os.Stat(path); statErr == nil && info.IsDir() {
			hint = " (it is a folder, not a file: Docker creates an empty folder when " +
				"the file it should mount doesn't exist on the host, so check that path)"
		}
		where := path
		if fromVar {
			where = name + "_FILE " + path
		}
		return "", "", fmt.Errorf("reading the %s from %s: %w%s", what, where, err, hint)
	}
	value := strings.TrimRight(string(b), "\r\n")
	if value == "" {
		return "", "", fmt.Errorf("the %s file %s is empty", what, path)
	}
	return value, path, nil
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
