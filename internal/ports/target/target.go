// Package target is the port of the place where backup sets are stored.
package target

import (
	"context"
	"errors"
	"io"

	"github.com/techorionai/constellation-backup/internal/domain"
)

// ErrNoManifest is returned by ReadManifest when a set has no valid manifest.
var ErrNoManifest = errors.New("set has no valid manifest")

// Target stores backup sets.
type Target interface {
	// List returns the IDs of all sets, including incomplete sets.
	List(ctx context.Context) ([]domain.SetID, error)
	// Create opens a new file of a set for writing. Close makes the file
	// durable.
	Create(ctx context.Context, id domain.SetID, file string) (io.WriteCloser, error)
	// DeleteFile deletes one file of a set. A missing file is not an error.
	DeleteFile(ctx context.Context, id domain.SetID, file string) error
	// Open opens a file of a set for reading.
	Open(ctx context.Context, id domain.SetID, file string) (io.ReadCloser, error)
	// WriteManifest writes the manifest of a set. After it returns, the set
	// is complete or partial.
	WriteManifest(ctx context.Context, m domain.Manifest) error
	// ReadManifest reads the manifest of a set. It returns ErrNoManifest if
	// the manifest is missing or not valid.
	ReadManifest(ctx context.Context, id domain.SetID) (domain.Manifest, error)
	// DeleteSet deletes a set with all files.
	DeleteSet(ctx context.Context, id domain.SetID) error
}

// LoadSets lists the sets of a target with their state.
func LoadSets(ctx context.Context, t Target) ([]domain.Set, error) {
	ids, err := t.List(ctx)
	if err != nil {
		return nil, err
	}
	sets := make([]domain.Set, 0, len(ids))
	for _, id := range ids {
		m, err := t.ReadManifest(ctx, id)
		if err != nil {
			if errors.Is(err, ErrNoManifest) {
				sets = append(sets, domain.Set{ID: id, State: domain.StateIncomplete})
				continue
			}
			return nil, err
		}
		sets = append(sets, domain.Set{ID: id, State: m.State(), Manifest: &m})
	}
	return sets, nil
}
