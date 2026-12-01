// Package localdir is the target adapter for a folder on the local disk
// (decision D19).
package localdir

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"

	"github.com/techorionai/constellation-backup/internal/domain"
	"github.com/techorionai/constellation-backup/internal/ports/target"
)

const manifestFile = "manifest.json"

// Target stores sets in a local folder.
type Target struct {
	root string
}

var _ target.Target = (*Target)(nil)

// New makes a target for the folder root.
func New(root string) *Target { return &Target{root: root} }

func (t *Target) setDir(id domain.SetID) (string, error) {
	if !domain.ValidSetID(string(id)) {
		return "", fmt.Errorf("set ID %q is not valid", id)
	}
	return filepath.Join(t.root, string(id)), nil
}

func (t *Target) filePath(id domain.SetID, file string) (string, error) {
	dir, err := t.setDir(id)
	if err != nil {
		return "", err
	}
	if !domain.ValidFileName(file) {
		return "", fmt.Errorf("file name %q is not valid", file)
	}
	return filepath.Join(dir, file), nil
}

// List returns the IDs of the set folders.
func (t *Target) List(_ context.Context) ([]domain.SetID, error) {
	entries, err := os.ReadDir(t.root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []domain.SetID
	for _, e := range entries {
		if e.IsDir() && domain.ValidSetID(e.Name()) {
			ids = append(ids, domain.SetID(e.Name()))
		}
	}
	sort.Slice(ids, func(i, j int) bool { return domain.CompareIDs(ids[i], ids[j]) < 0 })
	return ids, nil
}

// Create opens a new file of a set.
func (t *Target) Create(_ context.Context, id domain.SetID, file string) (io.WriteCloser, error) {
	p, err := t.filePath(id, file)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // The path is checked.
	if err != nil {
		return nil, err
	}
	return &syncFile{f}, nil
}

// syncFile calls fsync before it closes.
type syncFile struct{ *os.File }

func (s *syncFile) Close() error {
	err := s.Sync()
	return errors.Join(err, s.File.Close())
}

// DeleteFile deletes a file of a set.
func (t *Target) DeleteFile(_ context.Context, id domain.SetID, file string) error {
	p, err := t.filePath(id, file)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Open opens a file of a set.
func (t *Target) Open(_ context.Context, id domain.SetID, file string) (io.ReadCloser, error) {
	p, err := t.filePath(id, file)
	if err != nil {
		return nil, err
	}
	return os.Open(p) //nolint:gosec // The path is checked.
}

// WriteManifest writes manifest.json with an atomic rename.
func (t *Target) WriteManifest(_ context.Context, m domain.Manifest) error {
	dir, err := t.setDir(m.ID)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(dir, manifestFile+".tmp")
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) //nolint:gosec // The path is checked.
	if err != nil {
		return err
	}
	_, werr := f.Write(append(b, '\n'))
	serr := f.Sync()
	if err := errors.Join(werr, serr, f.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, manifestFile)); err != nil {
		return err
	}
	return syncDir(dir)
}

// ReadManifest reads manifest.json.
func (t *Target) ReadManifest(_ context.Context, id domain.SetID) (domain.Manifest, error) {
	var m domain.Manifest
	dir, err := t.setDir(id)
	if err != nil {
		return m, err
	}
	b, err := os.ReadFile(filepath.Join(dir, manifestFile)) //nolint:gosec // The path is checked.
	if errors.Is(err, fs.ErrNotExist) {
		return m, target.ErrNoManifest
	}
	if err != nil {
		return m, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return domain.Manifest{}, fmt.Errorf("%w: %w", target.ErrNoManifest, err)
	}
	if err := m.Validate(); err != nil {
		return domain.Manifest{}, fmt.Errorf("%w: %w", target.ErrNoManifest, err)
	}
	if m.ID != id {
		return domain.Manifest{}, fmt.Errorf("%w: the id does not match the folder", target.ErrNoManifest)
	}
	return m, nil
}

// DeleteSet deletes a set folder.
func (t *Target) DeleteSet(_ context.Context, id domain.SetID) error {
	dir, err := t.setDir(id)
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// syncDir calls fsync on a folder. Windows cannot do this, so it is skipped.
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir) //nolint:gosec // The path is checked.
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
