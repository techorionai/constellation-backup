//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"io"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/techorionai/constellation-backup/internal/adapters/agecrypt"
	"github.com/techorionai/constellation-backup/internal/adapters/s3target"
	"github.com/techorionai/constellation-backup/internal/domain"
	"github.com/techorionai/constellation-backup/internal/ports/target"
	"github.com/techorionai/constellation-backup/resources/test/testenv"
)

// The tests of plan 002 have the prefix P2. The names P2I1 to P2I9 are the test
// IDs I1 to I9 of that plan.

const (
	identityPath = testenv.ConfigDir + "/identity.txt"
	wrongPath    = testenv.ConfigDir + "/wrong.txt"
)

type keyPair struct{ identity, recipient string }

func newKeys(t *testing.T) keyPair {
	t.Helper()
	id, rec, err := agecrypt.Generate()
	if err != nil {
		t.Fatal(err)
	}
	return keyPair{identity: id, recipient: rec}
}

func (k keyPair) encryption() string {
	return "encryption:\n  recipients: [" + k.recipient + "]\n"
}

// encOpts are the options of a local target with encryption and the 2 identity
// files.
func encOpts(good, wrong keyPair) testenv.ConfigOptions {
	return testenv.ConfigOptions{
		Discover: true, Extra: good.encryption(),
		Files: map[string]string{identityPath: good.identity + "\n", wrongPath: wrong.identity + "\n"},
	}
}

// s3fixture is a fixture with a MinIO container.
type s3fixture struct {
	*fixture
	s3   *testenv.S3
	keys keyPair
}

func setupS3(t *testing.T, services ...string) *s3fixture {
	t.Helper()
	f := setup(t, services...)
	return &s3fixture{fixture: f, s3: f.env.MinIO("minio"), keys: newKeys(t)}
}

func (g *s3fixture) opts(encrypt bool, secretKey string) testenv.ConfigOptions {
	files := testenv.S3Files(secretKey)
	files[identityPath] = g.keys.identity + "\n"
	o := testenv.ConfigOptions{Discover: true, TargetYAML: testenv.S3Target(g.s3, ""), Files: files}
	if encrypt {
		o.Extra = g.keys.encryption()
	}
	return o
}

func (g *s3fixture) backupS3(encrypt bool, args ...string) testenv.Result {
	g.t.Helper()
	return g.run("postgres", testenv.BackupRole, backupPW, g.opts(encrypt, testenv.S3SecretKey), args...)
}

func (g *s3fixture) restoreS3(args ...string) testenv.Result {
	g.t.Helper()
	return g.run("postgres", testenv.RestoreRole, restorePW, g.opts(false, testenv.S3SecretKey), append([]string{"restore"}, args...)...)
}

func (g *s3fixture) object(key string) []byte {
	g.t.Helper()
	out, err := g.s3.Client.GetObject(context.Background(), &s3.GetObjectInput{Bucket: aws.String(testenv.S3Bucket), Key: aws.String(key)})
	if err != nil {
		g.t.Fatalf("get %s: %v", key, err)
	}
	defer out.Body.Close() //nolint:errcheck // A test.
	b, err := io.ReadAll(out.Body)
	if err != nil {
		g.t.Fatal(err)
	}
	return b
}

// P2I1: the S3 target with each operation. A 40 MiB object has 3 parts.
func TestP2I1_S3Target(t *testing.T) {
	ctx := context.Background()
	env := testenv.New(t)
	store := env.MinIO("minio")
	tgt, err := s3target.New(ctx, s3target.Config{
		Bucket: testenv.S3Bucket, Prefix: testenv.S3Prefix, Region: testenv.S3Region, Endpoint: store.HostEndpoint(),
		UsePathStyle: true, PartSize: 16 << 20, AccessKeyID: testenv.S3AccessKey, SecretAccessKey: testenv.S3SecretKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tgt.Check(ctx); err != nil {
		t.Fatalf("check: %v", err)
	}
	if keys := store.Keys(""); len(keys) != 0 {
		t.Fatalf("the check left objects: %v", keys)
	}

	id := domain.SetID("20261201T020000Z")
	data := make([]byte, 40<<20)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	w, err := tgt.Create(ctx, id, "a.dump")
	if err != nil {
		t.Fatal(err)
	}
	for off := 0; off < len(data); off += 1 << 20 {
		if _, err := w.Write(data[off : off+1<<20]); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if n, err := store.OpenUploads(); err != nil || n != 0 {
		t.Fatalf("open uploads %d, err %v", n, err)
	}

	r, err := tgt.Open(ctx, id, "a.dump")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil || sha256.Sum256(got) != sha256.Sum256(data) {
		t.Fatalf("read back: %d bytes, err %v", len(got), err)
	}

	sets, err := target.LoadSets(ctx, tgt)
	if err != nil || len(sets) != 1 || sets[0].State != domain.StateIncomplete {
		t.Fatalf("before the manifest: %v, %v", sets, err)
	}
	now := time.Now().UTC()
	m := domain.Manifest{
		FormatVersion: 1, ID: id, StartedAt: now, FinishedAt: now, CLIVersion: "t", ServerVersion: "18.7",
		PgDumpVersion: "pg_dump (PostgreSQL) 18.7",
		Databases:     []domain.DatabaseEntry{{Name: "a", File: "a.dump", SHA256: "x", Owner: "o", Status: domain.StatusOK}},
	}
	if err := tgt.WriteManifest(ctx, m); err != nil {
		t.Fatal(err)
	}
	sets, err = target.LoadSets(ctx, tgt)
	if err != nil || len(sets) != 1 || sets[0].State != domain.StateComplete || sets[0].ID != id {
		t.Fatalf("after the manifest: %v, %v", sets, err)
	}

	if err := tgt.DeleteFile(ctx, id, "a.dump"); err != nil {
		t.Fatal(err)
	}
	if err := tgt.DeleteSet(ctx, id); err != nil {
		t.Fatal(err)
	}
	if ids, err := tgt.List(ctx); err != nil || len(ids) != 0 {
		t.Fatalf("after the delete: %v, %v", ids, err)
	}
	if keys := store.Keys(""); len(keys) != 0 {
		t.Fatalf("objects left: %v", keys)
	}
}

// P2I2: create --all with encryption to S3, then restore --all with the identity
// file.
func TestP2I2_EncryptedS3(t *testing.T) {
	g := setupS3(t, "svc_a", "svc_b")
	if r := g.backupS3(true, "create", "--all"); r.Code != 0 {
		t.Fatalf("create: exit code %d: %s", r.Code, r.Out)
	}
	ids := g.s3.SetIDs()
	if len(ids) != 1 {
		t.Fatalf("sets: %v", ids)
	}
	keys := g.s3.Keys(testenv.S3Prefix + "/" + ids[0] + "/")
	for _, f := range []string{"svc_a.dump.age", "svc_b.dump.age", "manifest.json"} {
		if !contains(keys, testenv.S3Prefix+"/"+ids[0]+"/"+f) {
			t.Errorf("object %s is missing: %v", f, keys)
		}
	}
	for _, k := range keys {
		if strings.HasSuffix(k, ".dump") {
			t.Errorf("a dump with no encryption: %s", k)
		}
	}
	head := g.object(testenv.S3Prefix + "/" + ids[0] + "/svc_a.dump.age")
	if !bytes.HasPrefix(head, []byte("age-encryption.org/v1")) {
		t.Fatalf("the object is not an age file: %q", head[:20])
	}
	if !bytes.Contains(g.object(testenv.S3Prefix+"/"+ids[0]+"/manifest.json"), []byte(`"formatVersion": 2`)) {
		t.Fatal("the manifest has no formatVersion 2")
	}

	for _, db := range []string{"svc_a", "svc_b"} {
		g.mark(db)
	}
	if r := g.restoreS3("--all"); r.Code != 2 || !strings.Contains(r.Out, "is encrypted, give --identity-file") {
		t.Fatalf("restore with no identity: exit code %d: %s", r.Code, r.Out)
	}
	if r := g.restoreS3("--all", "--identity-file", identityPath); r.Code != 0 {
		t.Fatalf("restore: exit code %d: %s", r.Code, r.Out)
	}
	for _, db := range []string{"svc_a", "svc_b"} {
		if got := g.markers(db); got != "0" {
			t.Errorf("markers of %s = %s", db, got)
		}
		if got := g.srv.One(db, `SELECT count(*) FROM items`); got != "1000" {
			t.Errorf("rows of %s = %s", db, got)
		}
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// P2I3: a store that stops during a multipart upload. The set has no manifest.
// The next run works.
func TestP2I3_FailedUpload(t *testing.T) {
	g := setupS3(t, "svc_a")
	conn := g.srv.AsService("svc_a")
	if _, err := conn.Exec(context.Background(),
		`INSERT INTO items (name) SELECT md5(random()::text) || md5(random()::text) FROM generate_series(1, 1500000)`); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close(context.Background())

	opts := g.opts(true, testenv.S3SecretKey)
	opts.Host, opts.User = "postgres", testenv.BackupRole
	c := g.env.Start(testenv.Run{
		Args: []string{"create", "--all"}, Config: testenv.Config(opts), Volume: g.vol, Files: opts.Files,
		Env: map[string]string{"BACKUP_DB_PASSWORD": backupPW},
	})
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		if n, err := g.s3.OpenUploads(); err == nil && n > 0 {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	g.s3.Stop()
	r := g.env.Wait(c)
	// The store is down, so the write of the manifest also fails. The exit code
	// is 1. Exit code 3 is for a run that writes the manifest with a failed
	// database.
	if r.Code != 1 && r.Code != 3 {
		t.Fatalf("exit code %d, want 1 or 3: %s", r.Code, r.Out)
	}
	g.s3.Restart()
	for _, k := range g.s3.Keys("") {
		if strings.HasSuffix(k, "manifest.json") {
			t.Fatalf("a manifest exists: %s", k)
		}
	}
	// A stop of the store leaves the open upload on the store, because the
	// abort cannot reach it. The bucket lifecycle rule in docs/s3.md removes
	// it. The check is a log only. The multipart parts are not objects, so the
	// set can have no visible key. If the set has a key, list must show it as
	// incomplete.
	n, err := g.s3.OpenUploads()
	t.Logf("open uploads after the restart: %d, err %v", n, err)
	if len(g.s3.SetIDs()) > 0 {
		if l := g.backupS3(true, "list"); l.Code != 0 || !strings.Contains(l.Out, "incomplete") {
			t.Fatalf("list must show the set as incomplete: %d: %s", l.Code, l.Out)
		}
	}

	if r := g.backupS3(true, "create", "--all"); r.Code != 0 {
		t.Fatalf("next create: exit code %d: %s", r.Code, r.Out)
	}
	list := g.backupS3(true, "list")
	if list.Code != 0 || strings.Count(list.Out, "complete") != 1 || strings.Contains(list.Out, "incomplete") {
		t.Fatalf("list: %d: %s", list.Code, list.Out)
	}
}

// P2I4: config check with S3, with a missing bucket and with a correct bucket.
func TestP2I4_ConfigCheckS3(t *testing.T) {
	g := setupS3(t, "svc_a")
	opts := g.opts(true, testenv.S3SecretKey)
	opts.TargetYAML = strings.ReplaceAll(opts.TargetYAML, testenv.S3Bucket, "missing-bucket")
	r := g.run("postgres", testenv.BackupRole, backupPW, opts, "config", "check")
	if r.Code != 1 || !strings.Contains(r.Out, "missing-bucket") {
		t.Fatalf("missing bucket: exit code %d: %s", r.Code, r.Out)
	}
	r = g.backupS3(true, "config", "check")
	if r.Code != 0 || !strings.Contains(r.Out, "encryption: 1 recipients") {
		t.Fatalf("correct bucket: exit code %d: %s", r.Code, r.Out)
	}
	if keys := g.s3.Keys(""); len(keys) != 0 {
		t.Fatalf("the check left objects: %v", keys)
	}
}

// P2I5: schedule with a cron expression for each minute, and keep 2. After 3
// runs, 2 complete sets stay. healthcheck gives 0, and SIGTERM gives exit code 0.
func TestP2I5_Schedule(t *testing.T) {
	f := setup(t, "svc_a")
	opts := testenv.ConfigOptions{
		Host: "postgres", User: testenv.BackupRole, Discover: true, Keep: 2,
		Extra: "schedule:\n  cron: \"* * * * *\"\n  stopTimeout: 2m\n",
	}
	c := f.env.Start(testenv.Run{
		Args: []string{"schedule"}, Config: testenv.Config(opts), Volume: f.vol,
		Env: map[string]string{"BACKUP_DB_PASSWORD": backupPW},
	})
	// Each run prints a line "set <id> complete".
	finished := regexp.MustCompile(`set \d{8}T\d{6}Z(-\d+)? complete`)
	deadline := time.Now().Add(8 * time.Minute)
	for time.Now().Before(deadline) {
		if len(finished.FindAllString(testenv.Logs(t, c), -1)) >= 3 {
			break
		}
		time.Sleep(5 * time.Second)
	}
	logs := testenv.Logs(t, c)
	if n := len(finished.FindAllString(logs, -1)); n < 3 {
		t.Fatalf("runs = %d, log: %s", n, logs)
	}
	if r := testenv.Exec(t, c, "/constellation-backup", "healthcheck"); r.Code != 0 {
		t.Fatalf("healthcheck: exit code %d: %s", r.Code, r.Out)
	}
	if n := len(f.env.Sets(f.vol)); n != 2 {
		t.Fatalf("sets = %d, log: %s", n, logs)
	}
	if code := testenv.Stop(t, c, 3*time.Minute); code != 0 {
		t.Fatalf("exit code %d, log: %s", code, testenv.Logs(t, c))
	}
}

// P2I6: encrypted sets on the local target. A wrong identity changes nothing.
func TestP2I6_WrongIdentity(t *testing.T) {
	f := setup(t, "svc_a", "svc_b", "svc_c")
	opts := encOpts(newKeys(t), newKeys(t))
	if r := f.run("postgres", testenv.BackupRole, backupPW, opts, "create", "--all"); r.Code != 0 {
		t.Fatalf("create: exit code %d: %s", r.Code, r.Out)
	}
	for _, db := range []string{"svc_a", "svc_b", "svc_c"} {
		f.mark(db)
	}
	for _, args := range [][]string{
		{"restore", "--database", "svc_a", "--identity-file", wrongPath},
		{"restore", "--all", "--identity-file", wrongPath},
	} {
		r := f.run("postgres", testenv.RestoreRole, restorePW, opts, args...)
		if r.Code != 1 {
			t.Fatalf("%v: exit code %d: %s", args, r.Code, r.Out)
		}
		for _, db := range []string{"svc_a", "svc_b", "svc_c"} {
			if got := f.markers(db); got != "1" {
				t.Errorf("%v: markers of %s = %s", args, db, got)
			}
		}
		if got := f.workDatabases(); got != "0" {
			t.Errorf("%v: work databases = %s", args, got)
		}
	}
	if r := f.run("postgres", testenv.RestoreRole, restorePW, opts, "restore", "--all", "--identity-file", identityPath); r.Code != 0 {
		t.Fatalf("restore with the identity: exit code %d: %s", r.Code, r.Out)
	}
	if got := f.markers("svc_b"); got != "0" {
		t.Fatalf("markers = %s", got)
	}
}

// P2I7: a wrong S3 secret key stops config check and create. The log has the
// bucket name and no secret value.
func TestP2I7_WrongSecretKey(t *testing.T) {
	g := setupS3(t, "svc_a")
	const wrong = "wrong-secret-key-xyz"
	opts := g.opts(true, wrong)
	for _, args := range [][]string{{"config", "check"}, {"create", "--all"}} {
		r := g.run("postgres", testenv.BackupRole, backupPW, opts, args...)
		if r.Code != 1 || !strings.Contains(r.Out, testenv.S3Bucket) || strings.Contains(r.Out, wrong) ||
			strings.Contains(r.Out, testenv.S3SecretKey) {
			t.Fatalf("%v: exit code %d: %s", args, r.Code, r.Out)
		}
	}
}

// P2I8: a partial set with encryption on S3. The ok entries restore.
func TestP2I8_PartialS3(t *testing.T) {
	g := setupS3(t, "svc_a", "svc_b", "svc_c")
	g.srv.Exec("postgres", `REVOKE CONNECT ON DATABASE svc_c FROM `+testenv.BackupRole)
	r := g.backupS3(true, "create", "--all")
	if r.Code != 3 || !strings.Contains(r.Out, "svc_c") {
		t.Fatalf("create: exit code %d: %s", r.Code, r.Out)
	}
	ids := g.s3.SetIDs()
	if len(ids) != 1 {
		t.Fatalf("sets: %v", ids)
	}
	list := g.backupS3(true, "list")
	if list.Code != 0 || !strings.Contains(list.Out, ids[0]+"  partial") {
		t.Fatalf("list: %d: %s", list.Code, list.Out)
	}
	manifest := string(g.object(testenv.S3Prefix + "/" + ids[0] + "/manifest.json"))
	if n := strings.Count(manifest, `"status": "ok"`); n != 2 {
		t.Fatalf("ok entries = %d: %s", n, manifest)
	}
	g.mark("svc_a")
	if r := g.restoreS3("--set", ids[0], "--database", "svc_a", "--identity-file", identityPath); r.Code != 0 {
		t.Fatalf("restore: exit code %d: %s", r.Code, r.Out)
	}
	if got := g.markers("svc_a"); got != "0" {
		t.Fatalf("markers = %s", got)
	}
}

// P2I9: the image of v0.1.0 writes a set, and the new image restores it. The new
// image writes an encrypted set, and the image of v0.1.0 refuses it.
func TestP2I9_Compatibility(t *testing.T) {
	old := testenv.ImageAt(t, "v0.1.0")
	f := setup(t, "svc_a")
	plain := testenv.ConfigOptions{Host: "postgres", User: testenv.BackupRole, Discover: true}
	r := f.env.CLI(testenv.Run{
		Image: old, Args: []string{"create", "--all"}, Config: testenv.Config(plain), Volume: f.vol,
		Env: map[string]string{"BACKUP_DB_PASSWORD": backupPW},
	})
	if r.Code != 0 {
		t.Fatalf("v0.1.0 create: exit code %d: %s", r.Code, r.Out)
	}
	first := f.env.Latest(f.vol)
	if v := f.manifest(first)["formatVersion"]; v != float64(1) {
		t.Fatalf("formatVersion = %v", v)
	}
	f.mark("svc_a")
	if r := f.restore("--all"); r.Code != 0 {
		t.Fatalf("restore of the v0.1.0 set: exit code %d: %s", r.Code, r.Out)
	}
	if got := f.markers("svc_a"); got != "0" {
		t.Fatalf("markers = %s", got)
	}

	keys := newKeys(t)
	opts := encOpts(keys, newKeys(t))
	if r := f.run("postgres", testenv.BackupRole, backupPW, opts, "create", "--all"); r.Code != 0 {
		t.Fatalf("create: exit code %d: %s", r.Code, r.Out)
	}
	second := f.env.Latest(f.vol)
	if v := f.manifest(second)["formatVersion"]; v != float64(2) {
		t.Fatalf("formatVersion = %v", v)
	}
	f.mark("svc_a")
	restorer := testenv.ConfigOptions{Host: "postgres", User: testenv.RestoreRole, Discover: true}
	r = f.env.CLI(testenv.Run{
		Image: old, Args: []string{"restore", "--set", second, "--all"}, Config: testenv.Config(restorer), Volume: f.vol,
		Env: map[string]string{"BACKUP_DB_PASSWORD": restorePW},
	})
	if r.Code != 2 {
		t.Fatalf("v0.1.0 restore of the version 2 set: exit code %d: %s", r.Code, r.Out)
	}
	if got := f.markers("svc_a"); got != "1" {
		t.Fatalf("a database changed: markers = %s", got)
	}
}
