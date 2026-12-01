// Package commands has the use cases that change data: create, restore, and
// prune.
package commands

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"time"

	"github.com/techorionai/constellation-backup/internal/app/obs"
	"github.com/techorionai/constellation-backup/internal/domain"
	"github.com/techorionai/constellation-backup/internal/ports/catalog"
	"github.com/techorionai/constellation-backup/internal/ports/dumper"
	"github.com/techorionai/constellation-backup/internal/ports/target"
)

// Deps are the ports and the helpers that the commands use.
type Deps struct {
	Catalog    catalog.Catalog
	Dumper     dumper.Dumper
	Target     target.Target
	Obs        *obs.Obs
	Logger     *slog.Logger
	Now        func() time.Time
	CLIVersion string
}

func (d Deps) log() *slog.Logger {
	if d.Logger != nil {
		return d.Logger
	}
	return slog.Default()
}

func (d Deps) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// lock takes the advisory lock (decision D13).
func (d Deps) lock(ctx context.Context) (func(), error) {
	unlock, ok, err := d.Catalog.TryLock(ctx)
	if err != nil {
		return nil, fmt.Errorf("take the advisory lock: %w", err)
	}
	if !ok {
		return nil, domain.ErrLocked
	}
	return unlock, nil
}

// checkVersions applies decision D4.
func (d Deps) checkVersions(ctx context.Context) (server, dump string, err error) {
	num, err := d.Catalog.ServerVersionNum(ctx)
	if err != nil {
		return "", "", fmt.Errorf("read the server version: %w", err)
	}
	server, err = d.Catalog.ServerVersion(ctx)
	if err != nil {
		return "", "", fmt.Errorf("read the server version: %w", err)
	}
	dump, err = d.Dumper.Version(ctx)
	if err != nil {
		return "", "", fmt.Errorf("read the pg_dump version: %w", err)
	}
	major, err := domain.DumpMajor(dump)
	if err != nil {
		return "", "", err
	}
	return server, dump, domain.CheckVersions(major, domain.ServerMajor(num))
}

// meter counts the bytes and the SHA-256 of a stream.
type meter struct {
	h hash.Hash
	n int64
}

func newMeter() *meter { return &meter{h: sha256.New()} }

func (m *meter) Write(p []byte) (int, error) {
	m.n += int64(len(p))
	return m.h.Write(p)
}

func (m *meter) sum() string { return hex.EncodeToString(m.h.Sum(nil)) }

func writerFor(w io.Writer, m *meter) io.Writer { return io.MultiWriter(w, m) }
