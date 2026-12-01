// Package queries has the use cases that only read data: list and config check.
package queries

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/techorionai/constellation-backup/internal/app/obs"
	"github.com/techorionai/constellation-backup/internal/domain"
	"github.com/techorionai/constellation-backup/internal/ports/catalog"
	"github.com/techorionai/constellation-backup/internal/ports/crypto"
	"github.com/techorionai/constellation-backup/internal/ports/dumper"
	"github.com/techorionai/constellation-backup/internal/ports/target"
)

// ListSets lists the backup sets of the target (decision D20).
type ListSets struct {
	Target target.Target
}

// Execute returns the sets, oldest first.
func (l *ListSets) Execute(ctx context.Context) ([]domain.Set, error) {
	sets, err := target.LoadSets(ctx, l.Target)
	if err != nil {
		return nil, fmt.Errorf("list the sets: %w", err)
	}
	sort.Slice(sets, func(i, j int) bool { return domain.CompareIDs(sets[i].ID, sets[j].ID) < 0 })
	return sets, nil
}

// LastSuccess reads the newest complete set of the target and sets the metric
// last_success to its finish time (decision D11 of plan 002). The command
// schedule calls it at the start, so that a restart does not lose the value.
type LastSuccess struct {
	Target target.Target
	Obs    *obs.Obs
}

// Execute returns the finish time of the newest complete set. ok is false if
// the target has no complete set. In that case the metric has no value.
func (l *LastSuccess) Execute(ctx context.Context) (t time.Time, ok bool, err error) {
	sets, err := target.LoadSets(ctx, l.Target)
	if err != nil {
		return t, false, fmt.Errorf("list the sets: %w", err)
	}
	var newest *domain.Set
	for i := range sets {
		s := &sets[i]
		if s.State == domain.StateComplete && (newest == nil || domain.CompareIDs(s.ID, newest.ID) > 0) {
			newest = s
		}
	}
	if newest == nil || newest.Manifest == nil {
		return t, false, nil
	}
	t = newest.Manifest.FinishedAt
	l.Obs.LastSuccess(ctx, t)
	return t, true, nil
}

// CheckConfig checks the server, the dump tool, and the target.
type CheckConfig struct {
	Catalog     catalog.Catalog
	Dumper      dumper.Dumper
	Target      target.Target
	Discover    bool
	Exclude     []string
	Databases   []string
	Maintenance string
	// Encrypter is nil if the sets have no encryption.
	Encrypter crypto.Encrypter
}

// CheckResult is the output of CheckConfig.
type CheckResult struct {
	ServerVersion string
	DumpVersion   string
	Databases     []string
	Excluded      []string
	Invalid       []string
	Sets          int
	// Recipients is the number of recipients of the encryption. It is 0 if
	// the sets have no encryption.
	Recipients int
}

// Execute does the checks of `config check`.
func (c *CheckConfig) Execute(ctx context.Context) (CheckResult, error) {
	var res CheckResult
	num, err := c.Catalog.ServerVersionNum(ctx)
	if err != nil {
		return res, fmt.Errorf("connect to the server: %w", err)
	}
	if res.ServerVersion, err = c.Catalog.ServerVersion(ctx); err != nil {
		return res, err
	}
	if res.DumpVersion, err = c.Dumper.Version(ctx); err != nil {
		return res, fmt.Errorf("read the pg_dump version: %w", err)
	}
	major, err := domain.DumpMajor(res.DumpVersion)
	if err != nil {
		return res, err
	}
	if err := domain.CheckVersions(major, domain.ServerMajor(num)); err != nil {
		return res, err
	}
	var server []string
	if c.Discover {
		if server, err = c.Catalog.ListDatabases(ctx); err != nil {
			return res, fmt.Errorf("list the databases: %w", err)
		}
	}
	sel := domain.SelectDatabases(server, c.Discover, c.Exclude, c.Databases, c.Maintenance)
	res.Databases, res.Excluded = sel.Names, sel.Excluded
	for _, n := range sel.Names {
		if !domain.ValidName(n) {
			res.Invalid = append(res.Invalid, n)
		}
	}
	if ck, ok := c.Target.(target.Checker); ok {
		if err := ck.Check(ctx); err != nil {
			return res, fmt.Errorf("check the target: %w", err)
		}
	}
	if c.Encrypter != nil {
		res.Recipients = len(c.Encrypter.Recipients())
	}
	ids, err := c.Target.List(ctx)
	if err != nil {
		return res, fmt.Errorf("check the target: %w", err)
	}
	res.Sets = len(ids)
	return res, nil
}
