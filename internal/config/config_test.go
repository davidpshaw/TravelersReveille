package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeSecrets points secretsDir at a new temporary folder for one test and
// puts it back afterwards.
//
// Parameters:
//   - t: the running test.
//
// Returns:
//   - string: the temporary folder standing in for /run/secrets.
func fakeSecrets(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := secretsDir
	secretsDir = dir
	t.Cleanup(func() { secretsDir = old })
	return dir
}

// writeFile creates a file with the given contents, failing the test if it can't.
//
// Parameters:
//   - t: the running test.
//   - path: the file to create.
//   - contents: what to write.
//
// Returns: nothing.
func writeFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

// env turns a map into a getenv-style lookup function.
//
// Parameters:
//   - vars: the fake environment.
//
// Returns:
//   - func(string) string: returns the named value, or "" if absent.
func env(vars map[string]string) func(string) string {
	return func(k string) string { return vars[k] }
}

// TestSecretSources checks each way of giving the UI password and database
// key, and that the start-up log is told where each came from.
//
// Parameters:
//   - t: the running test.
//
// Returns: nothing.
func TestSecretSources(t *testing.T) {
	dir := fakeSecrets(t)
	other := filepath.Join(t.TempDir(), "elsewhere")
	writeFile(t, other, "from-custom-file\n")

	// Nothing set: no password, no key.
	c, err := LoadFrom(env(nil))
	if err != nil || c.UIPassword != "" || c.DBKey != "" || c.UIPasswordSource != "" {
		t.Fatalf("nothing set: %+v, %v", c, err)
	}

	// Directly in the environment.
	c, err = LoadFrom(env(map[string]string{"UI_PASSWORD": "direct"}))
	if err != nil || c.UIPassword != "direct" || c.UIPasswordSource != "UI_PASSWORD" {
		t.Fatalf("direct: %+v, %v", c, err)
	}

	// A file named by UI_PASSWORD_FILE.
	c, err = LoadFrom(env(map[string]string{"UI_PASSWORD_FILE": other}))
	if err != nil || c.UIPassword != "from-custom-file" || c.UIPasswordSource != other {
		t.Fatalf("_FILE: %+v, %v", c, err)
	}

	// The default Compose secrets, found with no variables at all. The
	// trailing newline (and a Windows-style one) is trimmed.
	writeFile(t, filepath.Join(dir, "reveille_ui_password"), "from-secret\n")
	writeFile(t, filepath.Join(dir, "reveille_db_key"), "key-from-secret\r\n")
	c, err = LoadFrom(env(nil))
	if err != nil || c.UIPassword != "from-secret" || c.DBKey != "key-from-secret" {
		t.Fatalf("default secrets: %+v, %v", c, err)
	}
	if c.UIPasswordSource != filepath.Join(dir, "reveille_ui_password") {
		t.Fatalf("default secret source: %q", c.UIPasswordSource)
	}

	// Older setups that name the default path explicitly keep working.
	c, err = LoadFrom(env(map[string]string{"UI_PASSWORD_FILE": filepath.Join(dir, "reveille_ui_password")}))
	if err != nil || c.UIPassword != "from-secret" {
		t.Fatalf("_FILE at the default path: %+v, %v", c, err)
	}

	// An explicit _FILE replaces the default secret rather than clashing with it.
	c, err = LoadFrom(env(map[string]string{"UI_PASSWORD_FILE": other}))
	if err != nil || c.UIPassword != "from-custom-file" {
		t.Fatalf("_FILE overriding the default: %+v, %v", c, err)
	}
}

// TestSecretMistakes checks the common set-up mistakes stop the app with an
// error that says what's wrong, instead of silently picking one value or
// turning the password off.
//
// Parameters:
//   - t: the running test.
//
// Returns: nothing.
func TestSecretMistakes(t *testing.T) {
	dir := fakeSecrets(t)
	file := filepath.Join(t.TempDir(), "pw")
	writeFile(t, file, "x\n")

	cases := []struct {
		name  string
		setup func()
		vars  map[string]string
		want  string // text the error must contain
	}{
		{
			name: "value and _FILE both set",
			vars: map[string]string{"UI_PASSWORD": "a", "UI_PASSWORD_FILE": file},
			want: "set twice, in UI_PASSWORD and UI_PASSWORD_FILE",
		},
		{
			name:  "value and default secret both set",
			setup: func() { writeFile(t, filepath.Join(dir, "reveille_ui_password"), "b\n") },
			vars:  map[string]string{"UI_PASSWORD": "a"},
			want:  "set twice, in UI_PASSWORD and in the secret file",
		},
		{
			name: "host path given instead of a container path",
			vars: map[string]string{"UI_PASSWORD_FILE": "/mnt/pool1/nope/ui_password"},
			want: "inside the container, not on the host",
		},
		{
			name:  "empty secret file",
			setup: func() { writeFile(t, filepath.Join(dir, "reveille_db_key"), "\n") },
			want:  "database key file",
		},
		{
			name: "missing host file mounted as a folder",
			setup: func() {
				if err := os.Mkdir(filepath.Join(dir, "reveille_db_key"), 0o700); err != nil {
					t.Fatal(err)
				}
			},
			want: "it is a folder, not a file",
		},
	}
	for _, tc := range cases {
		// Start each case with an empty secrets folder.
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			os.RemoveAll(filepath.Join(dir, e.Name()))
		}
		if tc.setup != nil {
			tc.setup()
		}
		_, err := LoadFrom(env(tc.vars))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: want error containing %q, got %v", tc.name, tc.want, err)
		}
	}
}
