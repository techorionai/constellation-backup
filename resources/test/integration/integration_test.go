//go:build integration

// Package integration_test runs the CLI image against live PostgreSQL servers.
package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/techorionai/constellation-backup/resources/test/testenv"
)

type fixture struct {
	t   *testing.T
	env *testenv.Env
	srv *testenv.Server
	vol string
}

// setup starts a server with the 2 roles and the given services. Each service
// has sample data.
func setup(t *testing.T, services ...string) *fixture {
	t.Helper()
	env := testenv.New(t)
	srv := env.Postgres("postgres")
	srv.Roles()
	for _, s := range services {
		srv.Service(s)
		srv.Seed(s)
	}
	return &fixture{t: t, env: env, srv: srv, vol: env.Volume()}
}

const (
	backupPW  = "backup-pw"
	restorePW = "restore-pw"
)

// run runs the CLI as a role. host is the alias of the server.
func (f *fixture) run(host, user, password string, opts testenv.ConfigOptions, args ...string) testenv.Result {
	f.t.Helper()
	opts.Host, opts.User = host, user
	return f.env.CLI(testenv.Run{
		Args: args, Config: testenv.Config(opts), Volume: f.vol, Files: opts.Files,
		Env: map[string]string{"BACKUP_DB_PASSWORD": password},
	})
}

func (f *fixture) backup(args ...string) testenv.Result {
	return f.run("postgres", testenv.BackupRole, backupPW, testenv.ConfigOptions{Discover: true}, args...)
}

func (f *fixture) restore(args ...string) testenv.Result {
	return f.run("postgres", testenv.RestoreRole, restorePW, testenv.ConfigOptions{Discover: true}, append([]string{"restore"}, args...)...)
}

func (f *fixture) backupAll() string {
	f.t.Helper()
	if r := f.backup("create", "--all"); r.Code != 0 {
		f.t.Fatalf("create --all: exit code %d: %s", r.Code, r.Out)
	}
	return f.env.Latest(f.vol)
}

// mark changes the data of a service after the backup. A restore removes it.
func (f *fixture) mark(db string) {
	f.t.Helper()
	conn := f.srv.AsService(db)
	defer conn.Close(context.Background()) //nolint:errcheck
	if _, err := conn.Exec(context.Background(), `INSERT INTO items (name) VALUES ('marker')`); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) markers(db string) string {
	f.t.Helper()
	return f.srv.One(db, `SELECT count(*) FROM items WHERE name = 'marker'`)
}

func (f *fixture) exists(db string) bool {
	f.t.Helper()
	return f.srv.One("postgres", `SELECT count(*) FROM pg_database WHERE datname = $1`, db) == "1"
}

func (f *fixture) workDatabases() string {
	f.t.Helper()
	return f.srv.One("postgres", `SELECT count(*) FROM pg_database WHERE datname LIKE '%\_\_restore'`)
}

func aclSet(s string) []string {
	items := strings.Split(strings.Trim(s, "{}"), ",")
	slices.Sort(items)
	return items
}

func (f *fixture) manifest(id string) map[string]any {
	f.t.Helper()
	r := f.env.Sh(f.vol, "cat "+testenv.DataPath+"/"+id+"/manifest.json")
	start, end := strings.Index(r.Out, "{"), strings.LastIndex(r.Out, "}")
	if start < 0 || end < start {
		f.t.Fatalf("no manifest: %q", r.Out)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(r.Out[start:end+1]), &m); err != nil {
		f.t.Fatalf("manifest: %v: %s", err, r.Out)
	}
	return m
}

// I2: backup and restore of one database with the restore role.
func TestI2_BackupRestoreOne(t *testing.T) {
	f := setup(t, "svc_a")
	aclBefore := f.srv.One("postgres", `SELECT datacl::text FROM pg_database WHERE datname = 'svc_a'`)
	id := f.backupAll()

	conn := f.srv.AsService("svc_a")
	defer conn.Close(context.Background()) //nolint:errcheck
	for _, sql := range []string{`DELETE FROM tags`, `DELETE FROM items WHERE id <= 500`, `CREATE TABLE added (x int)`} {
		if _, err := conn.Exec(context.Background(), sql); err != nil {
			t.Fatal(err)
		}
	}
	_ = conn.Close(context.Background())
	if r := f.restore("--database", "svc_a"); r.Code != 0 {
		t.Fatalf("restore: exit code %d: %s", r.Code, r.Out)
	}

	if got := f.srv.One("svc_a", `SELECT count(*) FROM items`); got != "1000" {
		t.Errorf("rows = %s", got)
	}
	if got := f.srv.One("svc_a", `SELECT count(*) FROM tags`); got != "10" {
		t.Errorf("tags = %s", got)
	}
	if got := f.srv.One("svc_a", `SELECT to_regclass('added')`); got != "<nil>" {
		t.Errorf("the added table exists: %s", got)
	}
	if got := f.srv.One("postgres", `SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname = 'svc_a'`); got != "svc_a" {
		t.Errorf("database owner = %s", got)
	}
	owners := f.srv.Query("svc_a", "postgres", testenv.AdminPassword, `SELECT DISTINCT tableowner FROM pg_tables WHERE schemaname = 'public'`)
	if len(owners) != 1 || owners[0] != "svc_a" {
		t.Errorf("table owners = %v", owners)
	}
	aclAfter := f.srv.One("postgres", `SELECT datacl::text FROM pg_database WHERE datname = 'svc_a'`)
	if !slices.Equal(aclSet(aclBefore), aclSet(aclAfter)) {
		t.Errorf("ACL before %s, after %s", aclBefore, aclAfter)
	}
	pre := "svc_a__pre_" + strings.ToLower(id)
	if got := f.srv.One("postgres", `SELECT datallowconn FROM pg_database WHERE datname = $1`, pre); got != "false" {
		t.Errorf("%s datallowconn = %s", pre, got)
	}
}

// I3: create --all with discover and the backup role.
func TestI3_CreateAll(t *testing.T) {
	f := setup(t, "svc_a", "svc_b", "svc_c")
	id := f.backupAll()
	m := f.manifest(id)
	dbs, _ := m["databases"].([]any)
	if len(dbs) != 3 {
		t.Fatalf("databases = %v", dbs)
	}
	for _, d := range dbs {
		e, _ := d.(map[string]any)
		name, _ := e["name"].(string)
		if e["status"] != "ok" || !strings.HasPrefix(name, "svc_") {
			t.Errorf("entry %v", e)
		}
		r := f.env.Sh(f.vol, fmt.Sprintf("sha256sum %s/%s/%s.dump", testenv.DataPath, id, name))
		if sum, _ := e["sha256"].(string); !strings.Contains(r.Out, sum) {
			t.Errorf("%s: checksum %v not in %q", name, sum, r.Out)
		}
	}
}

// client keeps a session to a database open and connects again after the
// server closes it. It acts as a service with a restart policy.
func client(ctx context.Context, wg *sync.WaitGroup, srv *testenv.Server, db string) {
	defer wg.Done()
	for ctx.Err() == nil {
		conn, err := srv.TryConnect(db, db, db+"-pw")
		if err != nil {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		for ctx.Err() == nil {
			if _, err := conn.Exec(ctx, "SELECT 1"); err != nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		_ = conn.Close(context.Background())
	}
}

// I4: a restore with a client that connects again.
func TestI4_RestoreWithClient(t *testing.T) {
	f := setup(t, "svc_a")
	f.backupAll()
	f.mark("svc_a")

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go client(ctx, &wg, f.srv, "svc_a")
	t.Cleanup(func() { cancel(); wg.Wait() })
	time.Sleep(time.Second)

	r := f.restore("--all")
	if r.Code != 5 {
		t.Fatalf("without the option: exit code %d: %s", r.Code, r.Out)
	}
	if f.markers("svc_a") != "1" {
		t.Error("the data changed")
	}
	if got := f.srv.One("postgres", `SELECT datallowconn FROM pg_database WHERE datname = 'svc_a'`); got != "true" {
		t.Errorf("datallowconn = %s", got)
	}

	if r = f.restore("--all", "--terminate-connections"); r.Code != 0 {
		t.Fatalf("with the option: exit code %d: %s", r.Code, r.Out)
	}
	if f.markers("svc_a") != "0" {
		t.Error("the data did not change")
	}
	set := f.env.Latest(f.vol)
	pre := "svc_a__pre_" + strings.ToLower(set)
	if !f.exists(pre) {
		t.Fatalf("%s does not exist", pre)
	}
	f.srv.Exec("postgres", `DROP DATABASE `+pre)

	f.mark("svc_a")
	if r = f.restore("--all", "--terminate-connections", "--drop-previous"); r.Code != 0 {
		t.Fatalf("with --drop-previous: exit code %d: %s", r.Code, r.Out)
	}
	if f.exists(pre) {
		t.Errorf("%s exists", pre)
	}
}

// I5: a changed byte in a dump file.
func TestI5_ChangedByte(t *testing.T) {
	f := setup(t, "svc_a")
	id := f.backupAll()
	f.mark("svc_a")
	f.env.Sh(f.vol, fmt.Sprintf("printf 'X' | dd of=%s/%s/svc_a.dump bs=1 seek=200 conv=notrunc", testenv.DataPath, id))
	r := f.restore("--database", "svc_a")
	if r.Code != 1 {
		t.Fatalf("exit code %d: %s", r.Code, r.Out)
	}
	if f.markers("svc_a") != "1" || f.workDatabases() != "0" {
		t.Error("a database changed or a work database exists")
	}
}

// holdLock blocks the dump of a service database. It takes an exclusive lock
// on a table in an open transaction. The returned function releases the lock.
func (f *fixture) holdLock(db string) func() {
	f.t.Helper()
	conn := f.srv.Admin(db)
	ctx := context.Background()
	if _, err := conn.Exec(ctx, `BEGIN`); err != nil {
		f.t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `LOCK TABLE items IN ACCESS EXCLUSIVE MODE`); err != nil {
		f.t.Fatal(err)
	}
	return func() { _ = conn.Close(ctx) }
}

// I6: retention and a stopped run.
func TestI6_RetentionAndStoppedRun(t *testing.T) {
	f := setup(t, "svc_a")
	opts := testenv.ConfigOptions{Discover: true, Keep: 7}
	for i := 0; i < 9; i++ {
		if r := f.run("postgres", testenv.BackupRole, backupPW, opts, "create", "--all"); r.Code != 0 {
			t.Fatalf("run %d: exit code %d: %s", i, r.Code, r.Out)
		}
	}
	if n := len(f.env.Sets(f.vol)); n != 7 {
		t.Fatalf("sets = %d", n)
	}

	release := f.holdLock("svc_a")
	opts.Host, opts.User = "postgres", testenv.BackupRole
	c := f.env.Start(testenv.Run{
		Args: []string{"create", "--all"}, Config: testenv.Config(opts), Volume: f.vol,
		Env: map[string]string{"BACKUP_DB_PASSWORD": backupPW},
	})
	deadline := time.Now().Add(2 * time.Minute)
	for len(f.env.Sets(f.vol)) < 8 && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
	}
	// SIGKILL stops the CLI at once. SIGTERM would let it write a manifest.
	kill := exec.CommandContext(context.Background(), "docker", "kill", c.GetContainerID()) //nolint:gosec // A test.
	if out, err := kill.CombinedOutput(); err != nil {
		t.Fatalf("docker kill: %v: %s", err, out)
	}
	release()
	stopped := f.env.Latest(f.vol)
	list := f.run("postgres", testenv.BackupRole, backupPW, opts, "list")
	if list.Code != 0 || !strings.Contains(list.Out, stopped+"  incomplete") {
		t.Fatalf("list: %d: %s", list.Code, list.Out)
	}

	var r testenv.Result
	for i := 0; i < 30; i++ {
		if r = f.run("postgres", testenv.BackupRole, backupPW, opts, "create", "--all"); r.Code != 4 {
			break
		}
		time.Sleep(time.Second)
	}
	if r.Code != 0 {
		t.Fatalf("next run: exit code %d: %s", r.Code, r.Out)
	}
	sets := f.env.Sets(f.vol)
	if len(sets) != 7 || slices.Contains(sets, stopped) {
		t.Fatalf("sets = %v, stopped %s", sets, stopped)
	}
}

// I7: 2 runs at the same time.
func TestI7_ConcurrentRuns(t *testing.T) {
	f := setup(t, "svc_a")
	release := f.holdLock("svc_a")
	opts := testenv.ConfigOptions{Host: "postgres", User: testenv.BackupRole, Discover: true}
	run := testenv.Run{
		Args: []string{"create", "--all"}, Config: testenv.Config(opts), Volume: f.vol,
		Env: map[string]string{"BACKUP_DB_PASSWORD": backupPW},
	}
	a := f.env.Start(run)
	deadline := time.Now().Add(2 * time.Minute)
	for len(f.env.Sets(f.vol)) < 1 && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
	}
	second := f.env.CLI(run)
	release()
	first := f.env.Wait(a)
	if first.Code != 0 || second.Code != 4 {
		t.Fatalf("exit codes = %d (%s) and %d (%s)", first.Code, first.Out, second.Code, second.Out)
	}
}

// I8: a database with a name that the rule refuses.
func TestI8_BadName(t *testing.T) {
	f := setup(t, "svc_a", "svc_b")
	f.srv.Exec("postgres", `CREATE DATABASE "Bad-Name"`)
	r := f.backup("create", "--all")
	if r.Code != 3 || !strings.Contains(r.Out, "Bad-Name") {
		t.Fatalf("exit code %d: %s", r.Code, r.Out)
	}
	ls := f.env.Sh(f.vol, "ls "+testenv.DataPath+"/"+f.env.Latest(f.vol))
	if !strings.Contains(ls.Out, "svc_a.dump") || !strings.Contains(ls.Out, "svc_b.dump") {
		t.Fatalf("files: %s", ls.Out)
	}
}

// I9: the owner role of the manifest does not exist.
func TestI9_MissingRole(t *testing.T) {
	f := setup(t, "svc_a")
	f.backupAll()
	f.srv.Exec("postgres", `DROP DATABASE svc_a`)
	f.srv.Exec("postgres", `DROP ROLE svc_a`)
	r := f.restore("--all")
	if r.Code != 2 || !strings.Contains(r.Out, "svc_a") {
		t.Fatalf("exit code %d: %s", r.Code, r.Out)
	}
	if f.exists("svc_a") || f.workDatabases() != "0" {
		t.Error("a database changed")
	}
}

// I10: config check with a correct and a wrong password.
func TestI10_ConfigCheck(t *testing.T) {
	f := setup(t, "svc_a")
	opts := testenv.ConfigOptions{Discover: true}
	r := f.run("postgres", testenv.BackupRole, backupPW, opts, "config", "check")
	if r.Code != 0 || !strings.Contains(r.Out, "svc_a") {
		t.Fatalf("exit code %d: %s", r.Code, r.Out)
	}
	r = f.run("postgres", testenv.BackupRole, "wrong-password-xyz", opts, "config", "check")
	if r.Code != 1 || strings.Contains(r.Out, "wrong-password-xyz") {
		t.Fatalf("exit code %d: %s", r.Code, r.Out)
	}
}

// I11: a create run after a restore has no work database in the set.
func TestI11_CreateAfterRestore(t *testing.T) {
	f := setup(t, "svc_a")
	f.backupAll()
	if r := f.restore("--database", "svc_a"); r.Code != 0 {
		t.Fatalf("restore: exit code %d: %s", r.Code, r.Out)
	}
	id := f.backupAll()
	ls := f.env.Sh(f.vol, "ls "+testenv.DataPath+"/"+id)
	if strings.Contains(ls.Out, "__") {
		t.Fatalf("files: %s", ls.Out)
	}
}

// I12: a restore to a new, empty server.
func TestI12_NewServer(t *testing.T) {
	f := setup(t)
	f.srv.ServiceWith("svc_a", "TEMPLATE template0 LC_COLLATE 'C' LC_CTYPE 'C'")
	f.srv.Seed("svc_a")
	f.srv.Exec("postgres", `ALTER DATABASE svc_a SET work_mem = '8MB'`)
	f.backupAll()

	b := f.env.Postgres("postgresb")
	b.Roles()
	b.ServiceRole("svc_a")
	r := f.run("postgresb", testenv.RestoreRole, restorePW, testenv.ConfigOptions{Discover: true}, "restore", "--all")
	if r.Code != 0 {
		t.Fatalf("exit code %d: %s", r.Code, r.Out)
	}
	query := `SELECT pg_get_userbyid(datdba) || ' ' || pg_encoding_to_char(encoding) || ' ' || datcollate || ' ' || datctype
		|| ' ' || coalesce((SELECT setconfig::text FROM pg_db_role_setting WHERE setdatabase = d.oid AND setrole = 0), '')
		FROM pg_database d WHERE datname = 'svc_a'`
	if x, y := f.srv.One("postgres", query), b.One("postgres", query); x != y {
		t.Errorf("properties: A %q, B %q", x, y)
	}
	acl := `SELECT datacl::text FROM pg_database WHERE datname = 'svc_a'`
	if x, y := f.srv.One("postgres", acl), b.One("postgres", acl); !slices.Equal(aclSet(x), aclSet(y)) {
		t.Errorf("ACL: A %s, B %s", x, y)
	}
	if got := b.One("postgres", `SELECT count(*) FROM pg_database WHERE datname LIKE '%\_\_pre\_%'`); got != "0" {
		t.Errorf("pre databases = %s", got)
	}
	if got := b.One("svc_a", `SELECT count(*) FROM items`); got != "1000" {
		t.Errorf("rows = %s", got)
	}
}

// I13: a changed byte in the third dump file of a restore of all databases.
func TestI13_ChangedByteAll(t *testing.T) {
	f := setup(t, "svc_a", "svc_b", "svc_c")
	id := f.backupAll()
	for _, db := range []string{"svc_a", "svc_b", "svc_c"} {
		f.mark(db)
	}
	f.env.Sh(f.vol, fmt.Sprintf("printf 'X' | dd of=%s/%s/svc_c.dump bs=1 seek=200 conv=notrunc", testenv.DataPath, id))
	r := f.restore("--all")
	if r.Code != 1 {
		t.Fatalf("exit code %d: %s", r.Code, r.Out)
	}
	for _, db := range []string{"svc_a", "svc_b", "svc_c"} {
		if f.markers(db) != "1" {
			t.Errorf("%s changed", db)
		}
	}
	if f.workDatabases() != "0" {
		t.Error("a work database exists")
	}
}

// I14: a restore with the backup role.
func TestI14_RestoreWithBackupRole(t *testing.T) {
	f := setup(t, "svc_a")
	f.backupAll()
	f.mark("svc_a")
	r := f.run("postgres", testenv.BackupRole, backupPW, testenv.ConfigOptions{Discover: true}, "restore", "--database", "svc_a")
	if r.Code != 1 || !strings.Contains(r.Out, "permission denied") {
		t.Fatalf("exit code %d: %s", r.Code, r.Out)
	}
	if f.markers("svc_a") != "1" || f.workDatabases() != "0" {
		t.Error("a database changed or a work database exists")
	}
}

// I15: a backup role that cannot connect to one database.
func TestI15_NoConnect(t *testing.T) {
	f := setup(t, "svc_a", "svc_b", "svc_c")
	f.srv.Exec("postgres", `REVOKE CONNECT ON DATABASE svc_b FROM `+testenv.BackupRole)
	r := f.backup("create", "--all")
	if r.Code != 3 || !strings.Contains(r.Out, "svc_b") {
		t.Fatalf("exit code %d: %s", r.Code, r.Out)
	}
	id := f.env.Latest(f.vol)
	list := f.backup("list")
	if !strings.Contains(list.Out, id+"  partial") {
		t.Fatalf("list: %s", list.Out)
	}
	m := f.manifest(id)
	ok := 0
	for _, d := range m["databases"].([]any) {
		if e, _ := d.(map[string]any); e["status"] == "ok" {
			ok++
		}
	}
	if ok != 2 {
		t.Fatalf("ok entries = %d", ok)
	}
}
