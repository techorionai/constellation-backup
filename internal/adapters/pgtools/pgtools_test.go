package pgtools_test

import (
	"strings"
	"testing"
	"time"

	"github.com/techorionai/constellation-backup/internal/adapters/pgtools"
)

// U13: the environment of the child process.
func TestU13_Env(t *testing.T) {
	t.Setenv("AWS_SECRET_ACCESS_KEY", "leak")
	t.Setenv("BACKUP_DB_PASSWORD", "leak")
	t.Setenv("PATH", "/usr/bin")
	env := pgtools.Env(pgtools.Conn{
		Host: "h", Port: 5432, User: "u", Password: "pw", SSLMode: "verify-full",
		SSLRootCert: "/ca.pem", ConnectTimeout: 10 * time.Second,
	}, "identity")
	got := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		got[k] = v
	}
	for k := range got {
		if !strings.HasPrefix(k, "PG") && k != "PATH" {
			t.Errorf("unexpected variable %s", k)
		}
	}
	if got["PGSSLROOTCERT"] != "/ca.pem" || got["PGPASSWORD"] != "pw" || got["PGDATABASE"] != "identity" ||
		got["PGCONNECT_TIMEOUT"] != "10" || got["PATH"] != "/usr/bin" {
		t.Fatalf("env = %v", got)
	}
}

// U31: the database argument of pg_restore is never a connection string.
func TestU31_DBArg(t *testing.T) {
	cases := map[string]string{
		"identity":                 "postgresql:///identity",
		"host=evil.test dbname=x":  "postgresql:///host%3Devil.test%20dbname%3Dx",
		"a?host=evil.test&port=1":  "postgresql:///a%3Fhost%3Devil.test%26port%3D1",
		"postgresql://evil.test/x": "postgresql:///postgresql%3A%2F%2Fevil.test%2Fx",
	}
	for in, want := range cases {
		if got := pgtools.DBArg(in); got != want {
			t.Errorf("DBArg(%q) = %q, want %q", in, got, want)
		}
	}
}
