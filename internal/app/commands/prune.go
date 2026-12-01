package commands

import (
	"context"
	"errors"
	"fmt"

	"github.com/techorionai/constellation-backup/internal/domain"
	"github.com/techorionai/constellation-backup/internal/ports/target"
)

// Prune deletes old backup sets (decision D18).
type Prune struct {
	Deps
	Keep int
}

// Execute takes the lock and deletes the sets that retention selects.
func (p *Prune) Execute(ctx context.Context) (deleted []domain.SetID, err error) {
	ctx, span := p.Obs.Start(ctx, "backup.prune")
	defer span.End()
	defer func() { p.Obs.Run(ctx, "prune", outcome(err)) }()

	unlock, err := p.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	return p.run(ctx)
}

// run deletes the sets. The caller holds the lock.
func (p *Prune) run(ctx context.Context) ([]domain.SetID, error) {
	sets, err := target.LoadSets(ctx, p.Target)
	if err != nil {
		return nil, fmt.Errorf("list the sets: %w", err)
	}
	ids := domain.Prunable(sets, p.Keep)
	var done []domain.SetID
	for _, id := range ids {
		if err := p.Target.DeleteSet(ctx, id); err != nil {
			return done, fmt.Errorf("delete set %s: %w", id, err)
		}
		p.log().Info("deleted a backup set", "set", string(id))
		done = append(done, id)
	}
	return done, nil
}

// outcome maps an error to the label of the runs metric.
func outcome(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, domain.ErrFailedDatabases):
		return "partial"
	case errors.Is(err, domain.ErrLocked):
		return "locked"
	default:
		return "error"
	}
}
