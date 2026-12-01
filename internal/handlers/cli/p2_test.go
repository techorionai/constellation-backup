package cli_test

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/techorionai/constellation-backup/internal/handlers/cli"
)

func runEnv(t *testing.T, env cli.Env, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	env.Stdout, env.Stderr, env.Version = &out, &errOut, "test"
	code := cli.Run(context.Background(), args, env)
	return code, out.String(), errOut.String()
}

func fakeKeygen() (string, string, error) { return "AGE-SECRET-KEY-FAKE", "age1fake", nil }

// P2U5: keygen refuses an existing file and changes nothing. A new file has the
// mode 0600, and standard output has only the recipient.
func TestP2U5_Keygen(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "old.txt")
	if err := os.WriteFile(existing, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, _ := runEnv(t, cli.Env{Keygen: fakeKeygen}, "keygen", "--out", existing)
	if code != 2 || stdout != "" {
		t.Fatalf("code %d, stdout %q", code, stdout)
	}
	if b, _ := os.ReadFile(existing); string(b) != "keep" { //nolint:gosec // A test path.
		t.Fatalf("the file changed: %q", b)
	}

	fresh := filepath.Join(dir, "new.txt")
	code, stdout, stderr := runEnv(t, cli.Env{Keygen: fakeKeygen}, "keygen", "--out", fresh)
	if code != 0 || stdout != "age1fake\n" || strings.Contains(stderr, "AGE-SECRET") {
		t.Fatalf("code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	b, err := os.ReadFile(fresh) //nolint:gosec // A test path.
	if err != nil || !strings.Contains(string(b), "AGE-SECRET-KEY-FAKE") || !strings.Contains(string(b), "# public key: age1fake") {
		t.Fatalf("file %q, err %v", b, err)
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(fresh)
		if err != nil || st.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v, err %v", st.Mode(), err)
		}
	}
	if code, _, _ := runEnv(t, cli.Env{Keygen: fakeKeygen}, "keygen"); code != 2 {
		t.Fatalf("no --out: code %d", code)
	}
}

// P2U8: restore --identity-file with a missing file is a usage error.
func TestP2U8_MissingIdentityFile(t *testing.T) {
	code, _, stderr := run(t, &cli.App{}, "restore", "--all", "--identity-file", filepath.Join(t.TempDir(), "missing"))
	if code != 2 || !strings.Contains(stderr, "--identity-file") {
		t.Fatalf("code %d, stderr %q", code, stderr)
	}
}

// P2U9: healthcheck gives exit code 0 for the status 200 and 1 for the status
// 503.
func TestP2U9_Healthcheck(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/readyz" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	if code, _, stderr := runEnv(t, cli.Env{}, "healthcheck", "--addr", addr); code != 0 {
		t.Fatalf("200: code %d, stderr %q", code, stderr)
	}
	status = http.StatusServiceUnavailable
	if code, _, _ := runEnv(t, cli.Env{}, "healthcheck", "--addr", addr); code != 1 {
		t.Fatalf("503: code %d", code)
	}
	// The address comes from the environment of the process.
	status = http.StatusOK
	if code, _, _ := runEnv(t, cli.Env{AdminAddr: func() string { return addr }}, "healthcheck"); code != 0 {
		t.Fatalf("env address: code %d", code)
	}
	// Nothing listens on the address.
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := l.Addr().String()
	_ = l.Close()
	if code, _, _ := runEnv(t, cli.Env{}, "healthcheck", "--addr", closed); code != 1 {
		t.Fatalf("closed port: code %d", code)
	}
	if code, _, _ := runEnv(t, cli.Env{}, "healthcheck", "--addr", "not-an-address"); code != 2 {
		t.Fatalf("bad address: code %d", code)
	}
}
