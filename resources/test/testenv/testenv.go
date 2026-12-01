//go:build integration

// Package testenv is the test environment of the integration tests (decision
// D24). It builds the CLI image, starts PostgreSQL containers, runs the CLI in
// a container, and reads and changes the files of a set in a helper container.
package testenv

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
)

// PostgresImage is the image of the server. It is the image of Compose.
const PostgresImage = "postgres:18.7-alpine"

const (
	// AdminPassword is the password of the superuser postgres.
	AdminPassword = "admin-password"
	// BackupRole and RestoreRole are the roles of docs/permissions.md.
	BackupRole  = "backup"
	RestoreRole = "restorer"
	// DataPath is the path of the local target in the image.
	DataPath = "/var/lib/constellation-backup"
)

var (
	imageOnce sync.Once
	imageTag  string
	imageErr  error
)

// repoRoot returns the root folder of the repository.
func repoRoot(t testing.TB) string {
	t.Helper()
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// Image builds the Dockerfile once for each test process and returns the tag.
// It uses the docker CLI, because the Dockerfile uses --platform=$BUILDPLATFORM.
func Image(t testing.TB) string {
	t.Helper()
	imageOnce.Do(func() {
		root, err := filepath.Abs("../../..")
		if err != nil {
			imageErr = err
			return
		}
		imageTag = "constellation-backup-test:" + strings.ToLower(rand.Text())
		out, err := exec.CommandContext(context.Background(), "docker", "build", "-t", imageTag, "--build-arg", "VERSION=test", root).CombinedOutput() //nolint:gosec // A test.
		if err != nil {
			imageErr = fmt.Errorf("docker build: %w: %s", err, out)
		}
	})
	if imageErr != nil {
		t.Fatal(imageErr)
	}
	return imageTag
}

// Env is a Docker network with the CLI image.
type Env struct {
	t     testing.TB
	Net   *testcontainers.DockerNetwork
	Image string
}

// New makes a network and builds the image.
func New(t testing.TB) *Env {
	t.Helper()
	image := Image(t)
	ctx := context.Background()
	nw, err := network.New(ctx)
	if err != nil {
		t.Fatalf("make a network: %v", err)
	}
	t.Cleanup(func() { _ = nw.Remove(context.Background()) })
	return &Env{t: t, Net: nw, Image: image}
}

// Server is a PostgreSQL container on the network of an Env.
type Server struct {
	t     testing.TB
	ctr   *tcpostgres.PostgresContainer
	Alias string
	port  string
	host  string
}

// Postgres starts a PostgreSQL server with the network alias alias.
func (e *Env) Postgres(alias string) *Server {
	e.t.Helper()
	ctx := context.Background()
	ctr, err := tcpostgres.Run(ctx, PostgresImage,
		tcpostgres.WithDatabase("postgres"),
		tcpostgres.WithUsername("postgres"),
		tcpostgres.WithPassword(AdminPassword),
		tcpostgres.BasicWaitStrategies(),
		network.WithNetwork([]string{alias}, e.Net),
	)
	if ctr != nil {
		e.t.Cleanup(func() { _ = testcontainers.TerminateContainer(ctr) })
	}
	if err != nil {
		e.t.Fatalf("start postgres: %v", err)
	}
	host, err := ctr.Host(ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	port, err := ctr.MappedPort(ctx, "5432/tcp")
	if err != nil {
		e.t.Fatal(err)
	}
	s := &Server{t: e.t, ctr: ctr, Alias: alias, host: host, port: port.Port()}
	return s
}

// Connect opens a connection from the test process to a database.
func (s *Server) Connect(db, user, password string) *pgx.Conn {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	url := fmt.Sprintf("postgres://%s:%s@%s:%s/%s?sslmode=disable", user, password, s.host, s.port, db)
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		s.t.Fatalf("connect to %s as %s: %v", db, user, err)
	}
	s.t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// TryConnect opens a connection and returns the error. The caller closes it.
func (s *Server) TryConnect(db, user, password string) (*pgx.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return pgx.Connect(ctx, fmt.Sprintf("postgres://%s:%s@%s:%s/%s?sslmode=disable", user, password, s.host, s.port, db))
}

// Admin opens a superuser connection to a database.
func (s *Server) Admin(db string) *pgx.Conn { return s.Connect(db, "postgres", AdminPassword) }

// Exec runs SQL as the superuser in the database db.
func (s *Server) Exec(db, sql string, args ...any) {
	s.t.Helper()
	conn := s.Admin(db)
	if _, err := conn.Exec(context.Background(), sql, args...); err != nil {
		s.t.Fatalf("exec %q: %v", sql, err)
	}
	_ = conn.Close(context.Background())
}

// Query returns the first column of each row as text.
func (s *Server) Query(db, user, password, sql string, args ...any) []string {
	s.t.Helper()
	conn := s.Connect(db, user, password)
	defer conn.Close(context.Background()) //nolint:errcheck
	rows, err := conn.Query(context.Background(), sql, args...)
	if err != nil {
		s.t.Fatalf("query %q: %v", sql, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v any
		if err := rows.Scan(&v); err != nil {
			s.t.Fatal(err)
		}
		out = append(out, fmt.Sprint(v))
	}
	if err := rows.Err(); err != nil {
		s.t.Fatal(err)
	}
	return out
}

// One returns the first value of a query as the superuser.
func (s *Server) One(db, sql string, args ...any) string {
	s.t.Helper()
	rows := s.Query(db, "postgres", AdminPassword, sql, args...)
	if len(rows) == 0 {
		return ""
	}
	return rows[0]
}

// Roles makes the backup role and the restore role of docs/permissions.md.
func (s *Server) Roles() {
	s.t.Helper()
	s.Exec("postgres", `CREATE ROLE `+BackupRole+` LOGIN PASSWORD 'backup-pw'`)
	s.Exec("postgres", `GRANT pg_read_all_data TO `+BackupRole)
	s.Exec("postgres", `GRANT CONNECT ON DATABASE postgres TO `+BackupRole)
	s.Exec("postgres", `CREATE ROLE `+RestoreRole+` LOGIN PASSWORD 'restore-pw' CREATEDB`)
	s.Exec("postgres", `GRANT pg_signal_backend TO `+RestoreRole)
	s.Exec("postgres", `GRANT CONNECT ON DATABASE postgres TO `+RestoreRole)
}

// Service makes a role and a database with the same name, as
// provision/postgres.sh does. The backup role can connect. The restore role
// is a member of the service role.
func (s *Server) Service(name string) { s.ServiceWith(name, "") }

// ServiceWith is Service with more options for CREATE DATABASE.
func (s *Server) ServiceWith(name, options string) {
	s.t.Helper()
	s.Exec("postgres", fmt.Sprintf(`CREATE ROLE %[1]s LOGIN PASSWORD '%[1]s-pw'`, name))
	s.Exec("postgres", fmt.Sprintf(`CREATE DATABASE %[1]s OWNER %[1]s %[2]s`, name, options))
	s.Exec("postgres", fmt.Sprintf(`REVOKE CONNECT ON DATABASE %[1]s FROM PUBLIC`, name))
	s.Exec("postgres", fmt.Sprintf(`GRANT CONNECT ON DATABASE %[1]s TO %[1]s`, name))
	s.Exec("postgres", fmt.Sprintf(`GRANT CONNECT ON DATABASE %[1]s TO %[2]s`, name, BackupRole))
	s.Exec("postgres", fmt.Sprintf(`GRANT %[1]s TO %[2]s WITH INHERIT TRUE, SET TRUE`, name, RestoreRole))
}

// AsService opens a connection to the database of a service as its role.
func (s *Server) AsService(name string) *pgx.Conn { return s.Connect(name, name, name+"-pw") }

// Seed makes the sample data of a service: 2 tables, a sequence, an index, a
// view, and 1000 rows. The service role owns all objects.
func (s *Server) Seed(name string) {
	s.t.Helper()
	conn := s.AsService(name)
	defer conn.Close(context.Background()) //nolint:errcheck
	for _, sql := range []string{
		`CREATE SEQUENCE ticket_seq`,
		`CREATE TABLE items (id serial PRIMARY KEY, name text NOT NULL, ticket bigint NOT NULL DEFAULT nextval('ticket_seq'))`,
		`CREATE TABLE tags (item_id int REFERENCES items(id), tag text NOT NULL)`,
		`CREATE INDEX items_name ON items (name)`,
		`INSERT INTO items (name) SELECT 'item-' || g FROM generate_series(1, 1000) g`,
		`INSERT INTO tags SELECT id, 'tag' FROM items WHERE id <= 10`,
		`CREATE VIEW item_names AS SELECT name FROM items`,
	} {
		if _, err := conn.Exec(context.Background(), sql); err != nil {
			s.t.Fatalf("seed %s: %q: %v", name, sql, err)
		}
	}
}

// Result is the result of a container that ran to its end.
type Result struct {
	Code int
	Out  string
}

// Run runs the image with a command and a volume for the local target.
type Run struct {
	Args   []string
	Config string
	Env    map[string]string
	Volume string
	// Files are more files in the container. The key is the path, and the
	// value is the content. The mode is 0644.
	Files map[string]string
	// Image replaces the image of the Env, for example the image of an earlier
	// version.
	Image string
}

func (r Run) files() []testcontainers.ContainerFile {
	var files []testcontainers.ContainerFile
	if r.Config != "" {
		files = append(files, testcontainers.ContainerFile{
			Reader: strings.NewReader(r.Config), ContainerFilePath: "/etc/constellation-backup/config.yaml", FileMode: 0o644,
		})
	}
	for path, content := range r.Files {
		files = append(files, testcontainers.ContainerFile{
			Reader: strings.NewReader(content), ContainerFilePath: path, FileMode: 0o644,
		})
	}
	return files
}

func (e *Env) imageFor(r Run) string {
	if r.Image != "" {
		return r.Image
	}
	return e.Image
}

// Volume makes the name of a new volume and removes it at the end of the test.
func (e *Env) Volume() string {
	name := "backup-test-" + strings.ToLower(rand.Text())
	e.t.Cleanup(func() {
		_ = exec.CommandContext(context.Background(), "docker", "volume", "rm", "-f", name).Run() //nolint:gosec // A test.
	})
	return name
}

func (e *Env) run(req testcontainers.ContainerRequest) Result {
	e.t.Helper()
	ctx := context.Background()
	req.Networks = []string{e.Net.Name}
	req.WaitingFor = wait.ForExit().WithExitTimeout(10 * time.Minute)
	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{ContainerRequest: req, Started: true})
	if c != nil {
		e.t.Cleanup(func() { _ = testcontainers.TerminateContainer(c) })
	}
	if err != nil {
		e.t.Fatalf("run the container: %v", err)
	}
	state, err := c.State(ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	r, err := c.Logs(ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	out, _ := io.ReadAll(r)
	return Result{Code: state.ExitCode, Out: string(out)}
}

// CLI runs the CLI image once.
func (e *Env) CLI(r Run) Result {
	e.t.Helper()
	req := testcontainers.ContainerRequest{
		Image: e.imageFor(r), Cmd: r.Args, Env: r.Env, Files: r.files(),
		Mounts: testcontainers.ContainerMounts{testcontainers.VolumeMount(r.Volume, DataPath)},
	}
	return e.run(req)
}

// Start starts the CLI image and returns the container, so that a test can
// stop it during a run. It does not wait for the end.
func (e *Env) Start(r Run) testcontainers.Container {
	e.t.Helper()
	req := testcontainers.ContainerRequest{
		Image: e.imageFor(r), Cmd: r.Args, Env: r.Env, Networks: []string{e.Net.Name}, Files: r.files(),
		Mounts: testcontainers.ContainerMounts{testcontainers.VolumeMount(r.Volume, DataPath)},
	}
	c, err := testcontainers.GenericContainer(context.Background(), testcontainers.GenericContainerRequest{ContainerRequest: req, Started: true})
	if c != nil {
		e.t.Cleanup(func() { _ = testcontainers.TerminateContainer(c) })
	}
	if err != nil {
		e.t.Fatalf("start the container: %v", err)
	}
	return c
}

// Sh runs a shell script in a helper container. It uses the same image, the
// same user, and the same volume as the CLI.
func (e *Env) Sh(volume, script string) Result {
	e.t.Helper()
	return e.run(testcontainers.ContainerRequest{
		Image: e.Image, Entrypoint: []string{"sh", "-c"}, Cmd: []string{script},
		Mounts: testcontainers.ContainerMounts{testcontainers.VolumeMount(volume, DataPath)},
	})
}

// ConfigOptions are the values of a test config.
type ConfigOptions struct {
	Host      string
	User      string
	Keep      int
	Discover  bool
	Databases []string
	Exclude   []string
	// TargetYAML replaces the target block of the local target.
	TargetYAML string
	// Extra is more YAML at the end of the config file, for example the
	// blocks encryption and schedule.
	Extra string
	// Files are more files in the container, for example the secrets.
	Files map[string]string
}

// Config returns a config file. The password comes from the variable
// BACKUP_DB_PASSWORD.
func Config(o ConfigOptions) string {
	if o.Keep == 0 {
		o.Keep = 7
	}
	var b strings.Builder
	fmt.Fprintf(&b, "server:\n  host: %s\n  user: %s\n  passwordEnv: BACKUP_DB_PASSWORD\n", o.Host, o.User)
	fmt.Fprintf(&b, "discover: %t\n", o.Discover)
	if len(o.Databases) > 0 {
		fmt.Fprintf(&b, "databases: [%s]\n", strings.Join(o.Databases, ", "))
	}
	if len(o.Exclude) > 0 {
		fmt.Fprintf(&b, "exclude: [%s]\n", strings.Join(o.Exclude, ", "))
	}
	if o.TargetYAML != "" {
		b.WriteString(o.TargetYAML)
	} else {
		fmt.Fprintf(&b, "target:\n  type: local\n  path: %s\n", DataPath)
	}
	fmt.Fprintf(&b, "retention:\n  keep: %d\n", o.Keep)
	b.WriteString(o.Extra)
	return b.String()
}

var setID = regexp.MustCompile(`\d{8}T\d{6}Z(-\d+)?`)

// Latest returns the ID of the newest set folder in the volume.
func (e *Env) Latest(volume string) string {
	e.t.Helper()
	r := e.Sh(volume, "ls "+DataPath+" | sort | tail -n 1")
	m := setID.FindAllString(r.Out, -1)
	if len(m) == 0 {
		e.t.Fatalf("no set in the volume: %q", r.Out)
	}
	return m[len(m)-1]
}

// Sets returns the IDs of all set folders in the volume.
func (e *Env) Sets(volume string) []string {
	e.t.Helper()
	return setID.FindAllString(e.Sh(volume, "ls "+DataPath+" | sort").Out, -1)
}

// Wait waits until a started container stops and returns its result.
func (e *Env) Wait(c testcontainers.Container) Result {
	e.t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(10 * time.Minute)
	for time.Now().Before(deadline) {
		state, err := c.State(ctx)
		if err != nil {
			e.t.Fatal(err)
		}
		if !state.Running {
			r, err := c.Logs(ctx)
			if err != nil {
				e.t.Fatal(err)
			}
			out, _ := io.ReadAll(r)
			return Result{Code: state.ExitCode, Out: string(out)}
		}
		time.Sleep(500 * time.Millisecond)
	}
	e.t.Fatal("the container did not stop")
	return Result{}
}

// ServiceRole makes the role of a service that has no database on this server.
func (s *Server) ServiceRole(name string) {
	s.t.Helper()
	s.Exec("postgres", fmt.Sprintf(`CREATE ROLE %[1]s LOGIN PASSWORD '%[1]s-pw'`, name))
	s.Exec("postgres", fmt.Sprintf(`GRANT %[1]s TO %[2]s WITH INHERIT TRUE, SET TRUE`, name, RestoreRole))
}
