// Package queries has the use cases that only read data: list and config check.
package queries

import (
	"context"
	"fmt"
	"sort"

	"github.com/techorionai/constellation-backup/internal/domain"
	"github.com/techorionai/constellation-backup/internal/ports/catalog"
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

// CheckConfig checks the server, the dump tool, and the target.
type CheckConfig struct {
	Catalog     catalog.Catalog
	Dumper      dumper.Dumper
	Target      target.Target
	Discover    bool
	Exclude     []string
	Databases   []string
	Maintenance string
}

// CheckResult is the output of CheckConfig.
type CheckResult struct {
	ServerVersion string
	DumpVersion   string
	Databases     []string
	Excluded      []string
	Invalid       []string
	Sets          int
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
	ids, err := c.Target.List(ctx)
	if err != nil {
		return res, fmt.Errorf("check the target: %w", err)
	}
	res.Sets = len(ids)
	return res, nil
}
