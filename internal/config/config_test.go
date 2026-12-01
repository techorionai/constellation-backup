package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/techorionai/constellation-backup/internal/config"
)

func lookup(vars map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := vars[k]; return v, ok }
}

const base = `server:
  host: postgres
  user: backup
discover: true
target:
  path: /var/lib/constellation-backup
`

func parse(t *testing.T, text string, vars map[string]string) (*config.Config, error) {
	t.Helper()
	return config.Parse(text, lookup(vars))
}

// U2: valid files, the limits, and the defaults.
func TestU2_Valid(t *testing.T) {
	cert := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(cert, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := parse(t, base, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Retention.Keep != 7 || cfg.LockWaitTimeout.Std() != 5*time.Minute ||
		cfg.Server.ConnectTimeout.Std() != 10*time.Second || cfg.Server.MaintenanceDatabase != "postgres" {
		t.Fatalf("defaults: %+v", cfg)
	}
	valid := []string{
		"retention:\n  keep: 1\n", "retention:\n  keep: 1000\n",
		"lockWaitTimeout: 1s\n", "lockWaitTimeout: 24h\n",
		"databases: [identity, events]\n",
	}
	for _, extra := range valid {
		if _, err := parse(t, base+extra, nil); err != nil {
			t.Errorf("%q: %v", extra, err)
		}
	}
	list := strings.Replace(base, "discover: true", "discover: false\ndatabases: [identity]", 1)
	if _, err := parse(t, list, nil); err != nil {
		t.Fatal(err)
	}
	for _, ct := range []string{"2s", "300s"} {
		text := strings.Replace(base, "user: backup", "user: backup\n  connectTimeout: "+ct, 1)
		if _, err := parse(t, text, nil); err != nil {
			t.Errorf("connectTimeout %s: %v", ct, err)
		}
	}
	tls := strings.Replace(base, "user: backup", "user: backup\n  sslMode: verify-full\n  sslRootCert: "+filepath.ToSlash(cert), 1)
	if _, err := parse(t, tls, nil); err != nil {
		t.Fatal(err)
	}
}

// U2a: the replacement of environment variables.
func TestU2a_Expand(t *testing.T) {
	withKeep := base + "retention:\n  keep: ${BACKUP_KEEP:-7}\n"
	cfg, err := parse(t, withKeep, map[string]string{"BACKUP_KEEP": "3"})
	if err != nil || cfg.Retention.Keep != 3 {
		t.Fatalf("keep = %v, %v", cfg, err)
	}
	if cfg, err = parse(t, withKeep, nil); err != nil || cfg.Retention.Keep != 7 {
		t.Fatalf("default: %v, %v", cfg, err)
	}
	if _, err = parse(t, base+"retention:\n  keep: ${MISSING}\n", nil); err == nil || !strings.Contains(err.Error(), "MISSING") {
		t.Fatalf("err = %v", err)
	}
	pw := strings.Replace(base, "user: backup", "user: backup\n  passwordEnv: ${X}", 1)
	if _, err = parse(t, pw, map[string]string{"X": "y"}); err == nil || !strings.Contains(err.Error(), "password") {
		t.Fatalf("err = %v", err)
	}
}

// U3: each wrong config gives an error with the field name.
func TestU3_Invalid(t *testing.T) {
	missing := filepath.ToSlash(filepath.Join(t.TempDir(), "none.pem"))
	cases := []struct{ name, text, field string }{
		{"unknown field", base + "unknown: 1\n", "unknown"},
		{"both passwords", strings.Replace(base, "user: backup", "user: backup\n  passwordFile: /a\n  passwordEnv: B", 1), "passwordFile"},
		{"keep 0", base + "retention:\n  keep: 0\n", "retention.keep"},
		{"keep 1001", base + "retention:\n  keep: 1001\n", "retention.keep"},
		{"relative path", strings.Replace(base, "/var/lib/constellation-backup", "data", 1), "target.path"},
		{"no databases", strings.Replace(base, "discover: true", "discover: false", 1), "databases"},
		{"bad name", base + "databases: [Bad-Name]\n", "databases"},
		{"connectTimeout 1s", strings.Replace(base, "user: backup", "user: backup\n  connectTimeout: 1s", 1), "connectTimeout"},
		{"connectTimeout 1500ms", strings.Replace(base, "user: backup", "user: backup\n  connectTimeout: 1500ms", 1), "connectTimeout"},
		{"connectTimeout 301s", strings.Replace(base, "user: backup", "user: backup\n  connectTimeout: 301s", 1), "connectTimeout"},
		{"lockWait 0s", base + "lockWaitTimeout: 0s\n", "lockWaitTimeout"},
		{"lockWait 25h", base + "lockWaitTimeout: 25h\n", "lockWaitTimeout"},
		{"verify-full no cert", strings.Replace(base, "user: backup", "user: backup\n  sslMode: verify-full", 1), "sslRootCert"},
		{"verify-full missing file", strings.Replace(base, "user: backup", "user: backup\n  sslMode: verify-full\n  sslRootCert: "+missing, 1), "sslRootCert"},
		{"bad maintenance", strings.Replace(base, "user: backup", "user: backup\n  maintenanceDatabase: Bad-Name", 1), "maintenanceDatabase"},
	}
	for _, c := range cases {
		_, err := parse(t, c.text, nil)
		if err == nil || !strings.Contains(err.Error(), c.field) {
			t.Errorf("%s: err = %v, want field %s", c.name, err, c.field)
		}
	}
}

// U4: the password sources.
func TestU4_Password(t *testing.T) {
	file := filepath.Join(t.TempDir(), "pw")
	if err := os.WriteFile(file, []byte("secret-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pw, err := config.ReadPassword(file, "", lookup(nil))
	if err != nil || pw != "secret-value" {
		t.Fatalf("pw = %q, %v", pw, err)
	}
	_, err = config.ReadPassword("", "DB_PASSWORD", lookup(nil))
	if err == nil || !strings.Contains(err.Error(), "DB_PASSWORD") {
		t.Fatalf("err = %v", err)
	}
	pw, err = config.ReadPassword("", "DB_PASSWORD", lookup(map[string]string{"DB_PASSWORD": "v"}))
	if err != nil || pw != "v" {
		t.Fatalf("pw = %q, %v", pw, err)
	}
}
