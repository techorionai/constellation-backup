package localdir_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/techorionai/constellation-backup/internal/adapters/localdir"
	"github.com/techorionai/constellation-backup/internal/domain"
	"github.com/techorionai/constellation-backup/internal/ports/target"
)

// U14: file names with a path are refused.
func TestU14_Names(t *testing.T) {
	tg := localdir.New(t.TempDir())
	ctx := context.Background()
	for _, name := range []string{"../x", "a/b", `a\b`, ""} {
		if _, err := tg.Create(ctx, "20261201T020000Z", name); err == nil {
			t.Errorf("Create(%q) must fail", name)
		}
		if _, err := tg.Open(ctx, "20261201T020000Z", name); err == nil {
			t.Errorf("Open(%q) must fail", name)
		}
	}
	if _, err := tg.Create(ctx, "../etc", "a.dump"); err == nil {
		t.Error("a set ID with a path must fail")
	}
}

func manifest(id domain.SetID) domain.Manifest {
	now := time.Now().UTC()
	return domain.Manifest{
		FormatVersion: 1, ID: id, StartedAt: now, FinishedAt: now, CLIVersion: "t", ServerVersion: "18.7",
		PgDumpVersion: "pg_dump (PostgreSQL) 18.7",
		Databases:     []domain.DatabaseEntry{{Name: "a", File: "a.dump", SHA256: "x", Owner: "o", Status: domain.StatusOK}},
	}
}

// U15: the modes of files and folders.
func TestU15_Modes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no POSIX modes")
	}
	root := filepath.Join(t.TempDir(), "backups")
	tg := localdir.New(root)
	ctx := context.Background()
	w, err := tg.Create(ctx, "20261201T020000Z", "a.dump")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("data"))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tg.WriteManifest(ctx, manifest("20261201T020000Z")); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{
		root: 0o700, filepath.Join(root, "20261201T020000Z"): 0o700,
		filepath.Join(root, "20261201T020000Z", "a.dump"):        0o600,
		filepath.Join(root, "20261201T020000Z", "manifest.json"): 0o600,
	} {
		st, err := os.Stat(path)
		if err != nil || st.Mode().Perm() != want {
			t.Errorf("%s: mode %v, err %v, want %v", path, st.Mode().Perm(), err, want)
		}
	}
}

// U26: a set with a dump file and manifest.json.tmp only is incomplete.
func TestU26_Incomplete(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "20261201T020000Z")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"a.dump", "manifest.json.tmp"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tg := localdir.New(root)
	sets, err := target.LoadSets(context.Background(), tg)
	if err != nil || len(sets) != 1 || sets[0].State != domain.StateIncomplete {
		t.Fatalf("sets %+v err %v", sets, err)
	}
}

func TestManifestRoundTripAndRead(t *testing.T) {
	tg := localdir.New(t.TempDir())
	ctx := context.Background()
	w, err := tg.Create(ctx, "20261201T020000Z", "a.dump")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("data"))
	_ = w.Close()
	if err := tg.WriteManifest(ctx, manifest("20261201T020000Z")); err != nil {
		t.Fatal(err)
	}
	m, err := tg.ReadManifest(ctx, "20261201T020000Z")
	if err != nil || m.Databases[0].Name != "a" {
		t.Fatalf("m %+v err %v", m, err)
	}
	r, err := tg.Open(ctx, "20261201T020000Z", "a.dump")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r)
	_ = r.Close()
	if string(b) != "data" {
		t.Fatalf("data = %q", b)
	}
	if err := tg.DeleteSet(ctx, "20261201T020000Z"); err != nil {
		t.Fatal(err)
	}
	if ids, _ := tg.List(ctx); len(ids) != 0 {
		t.Fatalf("ids = %v", ids)
	}
}
