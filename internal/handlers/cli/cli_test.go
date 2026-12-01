package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/techorionai/constellation-backup/internal/app/commands"
	"github.com/techorionai/constellation-backup/internal/domain"
	"github.com/techorionai/constellation-backup/internal/handlers/cli"
)

type fakeCreate struct{ req commands.CreateRequest }

func (f *fakeCreate) Execute(_ context.Context, r commands.CreateRequest) (commands.CreateResult, error) {
	f.req = r
	return commands.CreateResult{}, nil
}

type fakeList struct{ sets []domain.Set }

func (f *fakeList) Execute(context.Context) ([]domain.Set, error) { return f.sets, nil }

func run(t *testing.T, app *cli.App, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := cli.Run(context.Background(), args, cli.Env{
		Stdout: &out, Stderr: &errOut, Version: "test",
		Build: func(context.Context, cli.Options) (*cli.App, error) { return app, nil },
	})
	return code, out.String(), errOut.String()
}

// U17: usage errors give exit code 2 and a usage message.
func TestU17_Usage(t *testing.T) {
	for _, args := range [][]string{
		{"create"}, {"create", "--all", "--database", "x"}, {"frobnicate"}, {}, {"restore"}, {"config"},
		{"create", "--all", "extra"},
	} {
		code, _, stderr := run(t, &cli.App{Create: &fakeCreate{}}, args...)
		if code != 2 || !strings.Contains(stderr, "usage:") {
			t.Errorf("%v: code %d, stderr %q", args, code, stderr)
		}
	}
}

// U27: the name of --database.
func TestU27_BadName(t *testing.T) {
	f := &fakeCreate{}
	code, _, _ := run(t, &cli.App{Create: f}, "create", "--database", "Bad-Name")
	if code != 2 {
		t.Fatalf("code = %d", code)
	}
	code, _, _ = run(t, &cli.App{Create: f}, "create", "--database", "a", "--database", "b")
	if code != 0 || len(f.req.Databases) != 2 {
		t.Fatalf("code %d req %+v", code, f.req)
	}
}

func TestExitCodes(t *testing.T) {
	cases := map[error]int{
		nil: 0, domain.ErrUsage: 2, domain.ErrFailedDatabases: 3, domain.ErrLocked: 4, domain.ErrSessionsActive: 5,
	}
	for err, want := range cases {
		if got := cli.ExitCode(err); got != want {
			t.Errorf("%v: %d, want %d", err, got, want)
		}
	}
	if cli.ExitCode(context.Canceled) != 1 {
		t.Error("other errors must give 1")
	}
}

// U18: the output of list.
func TestU18_List(t *testing.T) {
	now := time.Now().UTC()
	m := domain.Manifest{
		FormatVersion: 1, ID: "20261202T020000Z", StartedAt: now, FinishedAt: now,
		Databases: []domain.DatabaseEntry{
			{Name: "aa", Size: 10, Status: domain.StatusOK}, {Name: "bb", Status: domain.StatusFailed},
		},
	}
	ok := domain.Manifest{FormatVersion: 1, ID: "20261201T020000Z", Databases: []domain.DatabaseEntry{{Name: "aa", Size: 5, Status: domain.StatusOK}}}
	app := &cli.App{List: &fakeList{sets: []domain.Set{
		{ID: "20261201T020000Z", State: domain.StateComplete, Manifest: &ok},
		{ID: "20261202T020000Z", State: domain.StatePartial, Manifest: &m},
		{ID: "20261203T020000Z", State: domain.StateIncomplete},
	}}}
	code, out, _ := run(t, app, "list")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || len(lines) != 3 {
		t.Fatalf("code %d out %q", code, out)
	}
	for i, want := range []string{"complete", "partial", "incomplete"} {
		if !strings.Contains(lines[i], want) {
			t.Errorf("line %d = %q", i, lines[i])
		}
	}
	if !strings.Contains(lines[1], "failed: bb") {
		t.Errorf("line 1 = %q", lines[1])
	}
	code, out, _ = run(t, app, "list", "--json")
	var parsed []map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &parsed) != nil || len(parsed) != 3 {
		t.Fatalf("code %d out %q", code, out)
	}
}
