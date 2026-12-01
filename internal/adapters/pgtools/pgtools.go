// Package pgtools is the dumper adapter. It runs pg_dump and pg_restore as child
// processes (decisions D2, D10, and D11).
package pgtools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/techorionai/constellation-backup/internal/ports/dumper"
)

// Conn is the connection data of the server.
type Conn struct {
	Host           string
	Port           int
	User           string
	Password       string
	SSLMode        string
	SSLRootCert    string
	ConnectTimeout time.Duration
	LockWait       time.Duration
}

// Tools runs the PostgreSQL client tools.
type Tools struct {
	conn Conn
	// DumpPath and RestorePath are the programs. The defaults use the PATH.
	DumpPath    string
	RestorePath string
}

var _ dumper.Dumper = (*Tools)(nil)

// New makes a dumper for a server.
func New(c Conn) *Tools {
	return &Tools{conn: c, DumpPath: "pg_dump", RestorePath: "pg_restore"}
}

// Env returns the environment of a child process. It has the PG variables of
// decision D11 and PATH, and no other variable.
func Env(c Conn, db string) []string {
	env := []string{
		"PGHOST=" + c.Host,
		"PGPORT=" + strconv.Itoa(c.Port),
		"PGUSER=" + c.User,
		"PGPASSWORD=" + c.Password,
		"PGSSLMODE=" + c.SSLMode,
		"PGDATABASE=" + db,
		"PGCONNECT_TIMEOUT=" + strconv.Itoa(int(c.ConnectTimeout/time.Second)),
	}
	if c.SSLRootCert != "" {
		env = append(env, "PGSSLROOTCERT="+c.SSLRootCert)
	}
	if p, ok := os.LookupEnv("PATH"); ok {
		env = append(env, "PATH="+p)
	}
	return env
}

// DBArg gives a database name to pg_restore in the URI form. libpq reads a
// --dbname value that has "=" as a connection string. The URI form has no
// host, so the host, the port, and the SSL mode come only from the child
// environment. The name is percent-encoded, so no character of it can start a
// URI part.
func DBArg(db string) string {
	return "postgresql:///" + strings.ReplaceAll(url.QueryEscape(db), "+", "%20")
}

// tail keeps the last bytes of the stderr output of a child process.
type tail struct {
	buf []byte
}

const tailSize = 4096

func (t *tail) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > tailSize {
		n := copy(t.buf, t.buf[len(t.buf)-tailSize:])
		t.buf = t.buf[:n]
	}
	return len(p), nil
}

func (t *tail) String() string { return strings.TrimSpace(string(t.buf)) }

// Version returns the output of pg_dump --version.
func (t *Tools) Version(ctx context.Context) (string, error) {
	cmd := exec.CommandContext(ctx, t.DumpPath, "--version") //nolint:gosec // The path is fixed by the composition root.
	cmd.Env = Env(t.conn, "")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("run %s --version: %w", t.DumpPath, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// Dump streams the custom-format dump of db to w.
func (t *Tools) Dump(ctx context.Context, db string, w io.Writer) error {
	args := []string{
		"--format=custom", "--no-password",
		"--lock-wait-timeout=" + strconv.FormatInt(t.conn.LockWait.Milliseconds(), 10),
	}
	cmd := exec.CommandContext(ctx, t.DumpPath, args...) //nolint:gosec // The path is fixed by the composition root.
	cmd.Env = Env(t.conn, db)
	cmd.Stdout = w
	var stderr tail
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("pg_dump of %s failed: %w: %s", db, err, stderr.String())
	}
	return nil
}

// Restore reads a custom-format dump from r into db.
func (t *Tools) Restore(ctx context.Context, db string, r io.Reader) error {
	args := []string{"--exit-on-error", "--single-transaction", "--no-password", "--dbname=" + DBArg(db)}
	cmd := exec.CommandContext(ctx, t.RestorePath, args...) //nolint:gosec // The path is fixed by the composition root.
	cmd.Env = Env(t.conn, db)
	cmd.Stdin = r
	var stderr tail
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return fmt.Errorf("pg_restore into %s failed: %w: %s", db, err, stderr.String())
		}
		return fmt.Errorf("run pg_restore: %w", err)
	}
	return nil
}
