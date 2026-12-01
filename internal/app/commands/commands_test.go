package commands_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/techorionai/constellation-backup/internal/app/commands"
	"github.com/techorionai/constellation-backup/internal/app/obs"
	"github.com/techorionai/constellation-backup/internal/domain"
	"github.com/techorionai/constellation-backup/resources/test/fakes"
)

type env struct {
	cat    *fakes.Catalog
	dump   *fakes.Dumper
	tgt    *fakes.Target
	deps   commands.Deps
	logs   *bytes.Buffer
	reader *sdkmetric.ManualReader
	spans  *tracetest.InMemoryExporter
	clock  time.Time
}

func newEnv(t *testing.T, dbs ...string) *env {
	t.Helper()
	e := &env{
		cat: fakes.NewCatalog(dbs...), dump: fakes.NewDumper(), tgt: fakes.NewTarget(),
		logs: &bytes.Buffer{}, reader: sdkmetric.NewManualReader(), spans: tracetest.NewInMemoryExporter(),
		clock: time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC),
	}
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(e.reader))
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(e.spans))
	o, err := obs.New(mp.Meter("test"), tp.Tracer("test"))
	if err != nil {
		t.Fatal(err)
	}
	e.deps = commands.Deps{
		Catalog: e.cat, Dumper: e.dump, Target: e.tgt, Obs: o, CLIVersion: "test",
		Logger: slog.New(slog.NewTextHandler(e.logs, nil)),
		Now: func() time.Time {
			e.clock = e.clock.Add(time.Minute)
			return e.clock
		},
	}
	return e
}

func (e *env) create(keep int, discover bool, listed ...string) *commands.CreateBackup {
	return &commands.CreateBackup{Deps: e.deps, Config: commands.CreateConfig{
		Discover: discover, Databases: listed, Maintenance: "postgres", Keep: keep,
	}}
}

func (e *env) restore() *commands.RestoreBackup { return &commands.RestoreBackup{Deps: e.deps} }

// seed writes a set with the given ok and failed databases.
func (e *env) seed(id string, ok []string, failed []string) {
	sid := domain.SetID(id)
	m := domain.Manifest{
		FormatVersion: 1, ID: sid, StartedAt: e.clock, FinishedAt: e.clock,
		CLIVersion: "test", ServerVersion: "18.7", PgDumpVersion: "pg_dump (PostgreSQL) 18.7",
	}
	e.tgt.Files[sid] = map[string][]byte{}
	for _, n := range ok {
		b := []byte("dump of " + n)
		sum := sha256.Sum256(b)
		e.tgt.Files[sid][n+".dump"] = b
		m.Databases = append(m.Databases, domain.DatabaseEntry{
			Name: n, File: n + ".dump", Size: int64(len(b)), SHA256: hex.EncodeToString(sum[:]),
			Owner: "owner", Status: domain.StatusOK,
			Properties: domain.Properties{Encoding: "UTF8", Collation: "C", Ctype: "C", LocaleProvider: "libc"},
		})
	}
	for _, n := range failed {
		m.Databases = append(m.Databases, domain.DatabaseEntry{Name: n, Status: domain.StatusFailed})
	}
	e.tgt.Manifests[sid] = m
}

func (e *env) opIndex(op string) int {
	for i, o := range e.cat.Ops {
		if o == op {
			return i
		}
	}
	return -1
}

func (e *env) hasRename() bool { return e.cat.HasPrefix("rename ") }

// U10: one failed dump gives a partial set, exit 3, and a prune run.
func TestU10_CreatePartial(t *testing.T) {
	e := newEnv(t, "aa", "bb", "cc")
	e.seed("20261101T020000Z", []string{"aa"}, nil)
	e.seed("20261102T020000Z", []string{"aa"}, nil)
	e.dump.FailDump["bb"] = errors.New("boom")

	res, err := e.create(1, true).Execute(context.Background(), commands.CreateRequest{All: true})
	if !errors.Is(err, domain.ErrFailedDatabases) {
		t.Fatalf("err = %v", err)
	}
	ok, failed := 0, 0
	for _, d := range res.Manifest.Databases {
		if d.Status == domain.StatusOK {
			ok++
		} else {
			failed++
		}
	}
	if ok != 2 || failed != 1 || res.Manifest.State() != domain.StatePartial {
		t.Fatalf("ok=%d failed=%d state=%s", ok, failed, res.Manifest.State())
	}
	if len(e.tgt.Deleted) != 1 || e.tgt.Deleted[0] != "20261101T020000Z" {
		t.Fatalf("prune did not run: %v", e.tgt.Deleted)
	}
}

// U11: another run holds the lock.
func TestU11_CreateLocked(t *testing.T) {
	e := newEnv(t, "aa")
	e.cat.Locked = true
	_, err := e.create(7, true).Execute(context.Background(), commands.CreateRequest{All: true})
	if !errors.Is(err, domain.ErrLocked) {
		t.Fatalf("err = %v", err)
	}
	if len(e.tgt.Files) != 0 || len(e.tgt.Manifests) != 0 {
		t.Fatal("a file was written")
	}
}

func backup(t *testing.T, e *env, names ...string) domain.Manifest {
	t.Helper()
	req := commands.CreateRequest{Databases: names}
	res, err := e.create(7, false).Execute(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		e.cat.DBs[n].Properties.Locale = "orig"
	}
	return res.Manifest
}

// U12: a wrong checksum drops the work database and renames nothing.
func TestU12_RestoreChecksum(t *testing.T) {
	e := newEnv(t, "aa")
	m := backup(t, e, "aa")
	e.tgt.Files[m.ID]["aa.dump"] = []byte("changed")
	_, err := e.restore().Execute(context.Background(), commands.RestoreRequest{All: true})
	if err == nil || errors.Is(err, domain.ErrUsage) {
		t.Fatalf("err = %v", err)
	}
	if !e.cat.Has("drop aa__restore") || e.hasRename() {
		t.Fatalf("ops: %v", e.cat.Ops)
	}
	if _, ok := e.cat.DBs["aa__restore"]; ok {
		t.Fatal("work database exists")
	}
}

// U16: sessions with and without --terminate-connections.
func TestU16_RestoreSessions(t *testing.T) {
	for _, terminate := range []bool{false, true} {
		t.Run(fmt.Sprint("terminate=", terminate), func(t *testing.T) {
			e := newEnv(t, "aa")
			m := backup(t, e, "aa")
			e.cat.Sess["aa"] = 1
			e.cat.Ops = nil
			_, err := e.restore().Execute(context.Background(), commands.RestoreRequest{All: true, TerminateConnections: terminate})
			if a, s := e.opIndex("allow aa false"), e.opIndex("sessions aa"); a < 0 || s < 0 || a > s {
				t.Fatalf("ALLOW_CONNECTIONS false must come first: %v", e.cat.Ops)
			}
			if !terminate {
				if !errors.Is(err, domain.ErrSessionsActive) || e.hasRename() {
					t.Fatalf("err = %v, ops %v", err, e.cat.Ops)
				}
				if !e.cat.DBs["aa"].AllowConn || !e.cat.Has("drop aa__restore") {
					t.Fatal("state not restored")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			pre := e.cat.DBs[domain.PreName("aa", m.ID)]
			if !e.cat.Has("terminate aa") || pre == nil || pre.AllowConn || !e.cat.DBs["aa"].AllowConn {
				t.Fatalf("swap state wrong: ops %v", e.cat.Ops)
			}
			if e.cat.DBs["aa"].Properties.Locale == "orig" {
				t.Fatal("the old database was not replaced")
			}
		})
	}
}

// U20: a failure in phase 1 changes no current database.
func TestU20_Phase1Failure(t *testing.T) {
	e := newEnv(t, "aa", "bb", "cc")
	backup(t, e, "aa", "bb", "cc")
	e.dump.FailRestore["bb__restore"] = errors.New("boom")
	e.cat.Ops = nil
	_, err := e.restore().Execute(context.Background(), commands.RestoreRequest{All: true})
	if err == nil || ExitIsSpecial(err) {
		t.Fatalf("err = %v", err)
	}
	for _, n := range []string{"aa", "bb", "cc"} {
		if !e.cat.Has("drop " + n + "__restore") {
			t.Fatalf("%s__restore not dropped: %v", n, e.cat.Ops)
		}
	}
	if e.cat.HasPrefix("allow ") || e.hasRename() {
		t.Fatalf("a current database changed: %v", e.cat.Ops)
	}
}

// ExitIsSpecial reports whether err maps to an exit code other than 1.
func ExitIsSpecial(err error) bool {
	for _, t := range []error{domain.ErrUsage, domain.ErrFailedDatabases, domain.ErrLocked, domain.ErrSessionsActive} {
		if errors.Is(err, t) {
			return true
		}
	}
	return false
}

// U21: a failed rename renames back and changes no database.
func TestU21_SwapFailure(t *testing.T) {
	e := newEnv(t, "aa", "bb", "cc")
	m := backup(t, e, "aa", "bb", "cc")
	e.cat.FailOn["rename bb__restore bb"] = errors.New("boom")
	_, err := e.restore().Execute(context.Background(), commands.RestoreRequest{All: true})
	if err == nil || !strings.Contains(err.Error(), "swap failed for bb, no database changed") {
		t.Fatalf("err = %v", err)
	}
	for _, n := range []string{"aa", "bb", "cc"} {
		d := e.cat.DBs[n]
		if d == nil || d.Properties.Locale != "orig" || !d.AllowConn {
			t.Fatalf("database %s changed: %+v", n, d)
		}
		if e.cat.DBs[n+"__restore"] != nil || e.cat.DBs[domain.PreName(n, m.ID)] != nil {
			t.Fatalf("a work database of %s exists", n)
		}
	}
}

// U22: the selection of the set and of the entries.
func TestU22_SetSelection(t *testing.T) {
	ctx := context.Background()
	setup := func() *env {
		e := newEnv(t, "aa", "bb")
		e.seed("20261101T020000Z", []string{"aa", "bb"}, nil)
		e.seed("20261102T020000Z", []string{"aa"}, []string{"bb"})
		return e
	}
	t.Run("a", func(t *testing.T) {
		e := setup()
		res, err := e.restore().Execute(ctx, commands.RestoreRequest{All: true})
		if err != nil || res.Set != "20261101T020000Z" {
			t.Fatalf("res %+v err %v", res, err)
		}
	})
	t.Run("b", func(t *testing.T) {
		_, err := setup().restore().Execute(ctx, commands.RestoreRequest{Set: "20261102T020000Z", All: true})
		if !errors.Is(err, domain.ErrUsage) || !strings.Contains(err.Error(), "bb") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("c", func(t *testing.T) {
		_, err := setup().restore().Execute(ctx, commands.RestoreRequest{Set: "20261102T020000Z", Databases: []string{"bb"}})
		if !errors.Is(err, domain.ErrUsage) || !strings.Contains(err.Error(), "bb") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("d", func(t *testing.T) {
		res, err := setup().restore().Execute(ctx, commands.RestoreRequest{Set: "20261102T020000Z", Databases: []string{"aa"}})
		if err != nil || len(res.Restored) != 1 {
			t.Fatalf("res %+v err %v", res, err)
		}
	})
	t.Run("e", func(t *testing.T) {
		e := newEnv(t, "aa")
		e.seed("20261102T020000Z", []string{"aa"}, []string{"bb"})
		_, err := e.restore().Execute(ctx, commands.RestoreRequest{All: true})
		if !errors.Is(err, domain.ErrUsage) {
			t.Fatalf("err = %v", err)
		}
	})
}

// U23: work databases that exist before a restore.
func TestU23_ExistingWorkDatabases(t *testing.T) {
	ctx := context.Background()
	t.Run("a", func(t *testing.T) {
		e := newEnv(t, "aa", "aa__restore")
		e.seed("20261101T020000Z", []string{"aa"}, nil)
		if _, err := e.restore().Execute(ctx, commands.RestoreRequest{All: true}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(e.logs.String(), "aa__restore") || e.opIndex("drop aa__restore") < 0 {
			t.Fatalf("the work database was not dropped and logged")
		}
	})
	t.Run("b", func(t *testing.T) {
		e := newEnv(t, "aa", "aa__pre_20261101t020000z")
		e.seed("20261101T020000Z", []string{"aa"}, nil)
		e.cat.Ops = nil
		_, err := e.restore().Execute(ctx, commands.RestoreRequest{All: true})
		if !errors.Is(err, domain.ErrUsage) || !strings.Contains(err.Error(), "aa__pre_20261101t020000z") {
			t.Fatalf("err = %v", err)
		}
		if e.cat.HasPrefix("create ") || e.cat.HasPrefix("drop ") || e.hasRename() {
			t.Fatalf("a database changed: %v", e.cat.Ops)
		}
	})
}

// U24: a restore to a server that does not have the database.
func TestU24_NewDatabase(t *testing.T) {
	e := newEnv(t)
	e.seed("20261101T020000Z", []string{"aa"}, nil)
	if _, err := e.restore().Execute(context.Background(), commands.RestoreRequest{All: true}); err != nil {
		t.Fatal(err)
	}
	if !e.cat.Has("create aa__restore") || !e.cat.Has("apply aa__restore") || !e.cat.Has("rename aa__restore aa") {
		t.Fatalf("ops: %v", e.cat.Ops)
	}
	if e.cat.DBs["aa"] == nil || e.cat.HasPrefix("rename aa aa__pre") {
		t.Fatalf("state wrong: %v", e.cat.Ops)
	}
}

// U25: the discover selection.
func TestU25_Discover(t *testing.T) {
	ctx := context.Background()
	names := []string{"identity", "identity__restore", "identity__pre_20261201t020000z", "postgres"}
	t.Run("a", func(t *testing.T) {
		e := newEnv(t, names...)
		res, err := e.create(7, true).Execute(ctx, commands.CreateRequest{All: true})
		if err != nil || len(res.Manifest.Databases) != 1 || res.Manifest.Databases[0].Name != "identity" {
			t.Fatalf("res %+v err %v", res.Manifest.Databases, err)
		}
		for _, n := range names[1:3] {
			if !strings.Contains(e.logs.String(), n) {
				t.Fatalf("the log has no %s: %s", n, e.logs.String())
			}
		}
	})
	t.Run("b", func(t *testing.T) {
		e := newEnv(t, names...)
		res, err := e.create(7, true, "extra").Execute(ctx, commands.CreateRequest{All: true})
		if !errors.Is(err, domain.ErrFailedDatabases) {
			t.Fatalf("err = %v", err)
		}
		got := map[string]domain.Status{}
		for _, d := range res.Manifest.Databases {
			got[d.Name] = d.Status
		}
		if got["identity"] != domain.StatusOK || got["extra"] != domain.StatusFailed {
			t.Fatalf("got %v", got)
		}
	})
}

// U27: the names of --database.
func TestU27_DatabaseNames(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, "aa")
	_, err := e.create(7, false).Execute(ctx, commands.CreateRequest{Databases: []string{"Bad-Name"}})
	if !errors.Is(err, domain.ErrUsage) {
		t.Fatalf("err = %v", err)
	}
	res, err := e.create(7, false).Execute(ctx, commands.CreateRequest{Databases: []string{"missing"}})
	if !errors.Is(err, domain.ErrFailedDatabases) || len(res.Manifest.Databases) != 1 ||
		res.Manifest.Databases[0].Error != "database missing does not exist" {
		t.Fatalf("res %+v err %v", res.Manifest.Databases, err)
	}
}

// U19: metrics and traces of a create run.
func TestU19_Telemetry(t *testing.T) {
	e := newEnv(t, "aa", "bb")
	if _, err := e.create(7, true).Execute(context.Background(), commands.CreateRequest{All: true}); err != nil {
		t.Fatal(err)
	}
	var rm metricdata.ResourceMetrics
	if err := e.reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	found := map[string]metricdata.Metrics{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			found[m.Name] = m
		}
	}
	runs, ok := found["constellation.backup.runs"].Data.(metricdata.Sum[int64])
	if !ok || len(runs.DataPoints) != 1 || runs.DataPoints[0].Value != 1 {
		t.Fatalf("runs: %+v", found["constellation.backup.runs"])
	}
	if v, _ := runs.DataPoints[0].Attributes.Value("outcome"); v.AsString() != "ok" {
		t.Fatalf("outcome = %v", v)
	}
	dur, ok := found["constellation.backup.database.duration"]
	if !ok || dur.Unit != "s" || len(dur.Data.(metricdata.Histogram[float64]).DataPoints) != 2 {
		t.Fatalf("duration: %+v", dur)
	}
	size, ok := found["constellation.backup.database.size"]
	if !ok || size.Unit != "By" || len(size.Data.(metricdata.Histogram[int64]).DataPoints) != 2 {
		t.Fatalf("size: %+v", size)
	}
	if _, ok := found["constellation.backup.last_success"]; !ok {
		t.Fatal("no last_success")
	}

	var parent string
	children := 0
	for _, s := range e.spans.GetSpans() {
		if s.Name == "backup.create" {
			parent = s.SpanContext.SpanID().String()
		}
	}
	for _, s := range e.spans.GetSpans() {
		if s.Name == "backup.database" && s.Parent.SpanID().String() == parent {
			for _, a := range s.Attributes {
				if string(a.Key) == "database" {
					children++
				}
			}
		}
	}
	if parent == "" || children != 2 {
		t.Fatalf("spans: parent %q children %d", parent, children)
	}
}

// U29: a manifest name that libpq could read as a connection string is
// rejected and no database or process is touched.
func TestU29_ManifestNameInjection(t *testing.T) {
	for _, bad := range []string{"host=attacker.test dbname=x", "a b", "a=b"} {
		e := newEnv(t, "aa")
		e.seed("20261201T020000Z", []string{bad}, nil)
		_, err := e.restore().Execute(context.Background(), commands.RestoreRequest{All: true})
		if err == nil {
			t.Fatalf("%q: no error", bad)
		}
		if e.cat.HasPrefix("create ") || e.hasRename() {
			t.Fatalf("%q: ops: %v", bad, e.cat.Ops)
		}
	}
}

// U30: a failed drop of a replaced database after the swap is a warning.
func TestU30_DropPreviousFailure(t *testing.T) {
	e := newEnv(t, "aa")
	m := backup(t, e, "aa")
	pre := domain.PreName("aa", m.ID)
	e.cat.FailOn["drop "+pre] = errors.New("boom")
	res, err := e.restore().Execute(context.Background(), commands.RestoreRequest{All: true, DropPrevious: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Restored) != 1 || len(res.Previous) != 1 || res.Previous[0] != pre {
		t.Fatalf("res = %+v", res)
	}
	if !strings.Contains(e.logs.String(), pre) {
		t.Fatal("no warning in the log")
	}
}
