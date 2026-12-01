package domain_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/techorionai/constellation-backup/internal/domain"
)

// U5: the name rule.
func TestU5_Name(t *testing.T) {
	cases := map[string]bool{
		"identity": true, "a1_b": true, "A": false, "1a": false, "a-b": false,
		"../x": false, strings.Repeat("a", 33): false, strings.Repeat("a", 32): true,
	}
	for name, want := range cases {
		if got := domain.ValidName(name); got != want {
			t.Errorf("ValidName(%q) = %v, want %v", name, got, want)
		}
	}
}

// U6: the set ID.
func TestU6_SetID(t *testing.T) {
	at := time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC)
	if got := domain.NewSetID(at, func(domain.SetID) bool { return false }); got != "20261201T020000Z" {
		t.Fatalf("id = %s", got)
	}
	have := map[domain.SetID]bool{"20261201T020000Z": true}
	if got := domain.NewSetID(at, func(i domain.SetID) bool { return have[i] }); got != "20261201T020000Z-2" {
		t.Fatalf("id = %s", got)
	}
	if domain.CompareIDs("20261201T020000Z-2", "20261201T020000Z") <= 0 {
		t.Fatal("-2 must be newer")
	}
}

func goodManifest() domain.Manifest {
	now := time.Now()
	return domain.Manifest{
		FormatVersion: 1, ID: "20261201T020000Z", StartedAt: now, FinishedAt: now,
		CLIVersion: "x", ServerVersion: "18.7", PgDumpVersion: "pg_dump (PostgreSQL) 18.7",
		Databases: []domain.DatabaseEntry{{Name: "a", File: "a.dump", SHA256: "x", Owner: "o", Status: domain.StatusOK}},
	}
}

// U7: the manifest checks.
func TestU7_Manifest(t *testing.T) {
	if err := goodManifest().Validate(); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(*domain.Manifest){
		"missing field":  func(m *domain.Manifest) { m.CLIVersion = "" },
		"format version": func(m *domain.Manifest) { m.FormatVersion = 3 },
		"bad name":       func(m *domain.Manifest) { m.Databases[0].Name = "a=b host=x" },
		"dotdot":         func(m *domain.Manifest) { m.Databases[0].File = "../a.dump" },
		"slash":          func(m *domain.Manifest) { m.Databases[0].File = "x/a.dump" },
	}
	for name, mutate := range cases {
		m := goodManifest()
		mutate(&m)
		if err := m.Validate(); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// U8: the version check.
func TestU8_Versions(t *testing.T) {
	cases := []struct {
		dump, server int
		ok           bool
	}{{18, 18, true}, {18, 17, true}, {17, 18, false}}
	for _, c := range cases {
		err := domain.CheckVersions(c.dump, c.server)
		if (err == nil) != c.ok {
			t.Errorf("%d %d: %v", c.dump, c.server, err)
		}
		if err != nil && err.Error() != "pg_dump 17 is older than server 18" {
			t.Errorf("message = %q", err)
		}
	}
	if m, err := domain.DumpMajor("pg_dump (PostgreSQL) 18.7"); err != nil || m != 18 {
		t.Fatalf("DumpMajor = %d, %v", m, err)
	}
	if domain.ServerMajor(180007) != 18 {
		t.Fatal("ServerMajor")
	}
}

func sets(spec ...string) []domain.Set {
	var out []domain.Set
	for _, s := range spec {
		id, state, _ := strings.Cut(s, ":")
		out = append(out, domain.Set{ID: domain.SetID(id), State: domain.SetState(state)})
	}
	return out
}

func day(n int, state string) string { return fmt.Sprintf("202612%02dT020000Z:%s", n, state) }

// U9: the retention rules.
func TestU9_Retention(t *testing.T) {
	cases := []struct {
		name string
		sets []domain.Set
		keep int
		want []domain.SetID
	}{
		{"a", func() []domain.Set {
			var s []string
			for i := 1; i <= 10; i++ {
				s = append(s, day(i, "complete"))
			}
			return sets(s...)
		}(), 7, []domain.SetID{"20261203T020000Z", "20261202T020000Z", "20261201T020000Z"}},
		{"b", sets(day(1, "complete"), day(2, "complete"), day(3, "complete")), 7, nil},
		{"c", sets(day(1, "incomplete"), day(2, "complete")), 7, []domain.SetID{"20261201T020000Z"}},
		{"d", sets(day(1, "complete"), day(2, "incomplete")), 7, nil},
		{"e", sets(day(1, "complete"), day(2, "complete"), day(3, "partial"), day(4, "complete")), 2,
			[]domain.SetID{"20261201T020000Z"}},
		{"f", sets(day(1, "complete"), day(2, "partial"), day(3, "partial"), day(4, "partial"), day(5, "partial")), 2,
			[]domain.SetID{"20261203T020000Z", "20261202T020000Z"}},
		{"g", sets(day(1, "partial"), day(2, "partial"), day(3, "partial"), day(4, "partial"), day(5, "partial")), 2,
			[]domain.SetID{"20261203T020000Z", "20261202T020000Z", "20261201T020000Z"}},
	}
	for _, c := range cases {
		got := domain.Prunable(c.sets, c.keep)
		if fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// U28: the set key and the name of a replaced database.
func TestU28_PreName(t *testing.T) {
	if k := domain.SetID("20261201T020000Z-2").Key(); k != "20261201t020000z-2" {
		t.Fatalf("key = %s", k)
	}
	name := domain.PreName(strings.Repeat("a", 32), "20261201T020000Z-22")
	if len(name) != 57 || !strings.HasPrefix(name, strings.Repeat("a", 32)+"__pre_") {
		t.Fatalf("name = %s (%d)", name, len(name))
	}
	if !domain.IsWorkName(name) || !domain.IsWorkName("x__restore") || domain.IsWorkName("identity") {
		t.Fatal("IsWorkName")
	}
}

func TestACLItems(t *testing.T) {
	g, p, o, ok := domain.ParseACLItem(`"my role"=Tc/owner`)
	if !ok || g != "my role" || p != "Tc" || o != "owner" {
		t.Fatalf("got %q %q %q %v", g, p, o, ok)
	}
	if g, _, _, ok := domain.ParseACLItem("=Tc/owner"); !ok || g != "" {
		t.Fatal("PUBLIC item")
	}
	roles := domain.Properties{ACL: []string{"=Tc/owner", "svc=c/owner"}}.Roles()
	if fmt.Sprint(roles) != "[owner svc]" {
		t.Fatalf("roles = %v", roles)
	}
}
