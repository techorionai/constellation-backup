package commands

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/techorionai/constellation-backup/internal/domain"
	"github.com/techorionai/constellation-backup/internal/ports/crypto"
)

// CreateConfig is the part of the config that a backup uses.
type CreateConfig struct {
	Discover    bool
	Exclude     []string
	Databases   []string
	Maintenance string
	Keep        int
	// RequireEncryption makes a backup without an Encrypter an error (decision
	// D4 of plan 002).
	RequireEncryption bool
}

// CreateRequest is the input of CreateBackup.
type CreateRequest struct {
	All       bool
	Databases []string
}

// CreateResult is the output of CreateBackup.
type CreateResult struct {
	Manifest domain.Manifest
	Pruned   []domain.SetID
}

// CreateBackup backs up databases to a new set.
type CreateBackup struct {
	Deps
	Config CreateConfig
	// Encrypter encrypts each dump. It is nil if the sets have no encryption.
	Encrypter crypto.Encrypter
}

// Execute makes a backup set. It returns domain.ErrFailedDatabases with the
// result if one or more databases failed.
func (c *CreateBackup) Execute(ctx context.Context, req CreateRequest) (res CreateResult, err error) {
	ctx, span := c.Obs.Start(ctx, "backup.create")
	defer span.End()
	defer func() { c.Obs.Run(ctx, "create", outcome(err)) }()

	if req.All == (len(req.Databases) > 0) {
		return res, fmt.Errorf("%w: use --all or --database", domain.ErrUsage)
	}
	for _, n := range req.Databases {
		if !domain.ValidName(n) {
			return res, fmt.Errorf("%w: database name %q is not valid", domain.ErrUsage, n)
		}
	}
	if c.Config.RequireEncryption && c.Encrypter == nil {
		return res, fmt.Errorf("%w: this target needs encryption, set encryption.recipients or encryption.allowUnencrypted", domain.ErrUsage)
	}

	unlock, err := c.lock(ctx)
	if err != nil {
		return res, err
	}
	defer unlock()

	started := c.now()
	server, dump, err := c.checkVersions(ctx)
	if err != nil {
		return res, err
	}
	names, err := c.names(ctx, req)
	if err != nil {
		return res, err
	}
	if len(names) == 0 {
		return res, errors.New("no database to back up")
	}
	ids, err := c.Target.List(ctx)
	if err != nil {
		return res, fmt.Errorf("list the sets: %w", err)
	}
	have := map[domain.SetID]bool{}
	for _, id := range ids {
		have[id] = true
	}
	id := domain.NewSetID(started, func(i domain.SetID) bool { return have[i] })

	m := domain.Manifest{
		FormatVersion: domain.FormatVersion, ID: id, StartedAt: started.UTC(),
		CLIVersion: c.CLIVersion, ServerVersion: server, PgDumpVersion: dump,
	}
	failed := 0
	for _, name := range names {
		entry := c.backupOne(ctx, id, name)
		if entry.Status != domain.StatusOK {
			failed++
		}
		m.Databases = append(m.Databases, entry)
	}
	m.FinishedAt = c.now().UTC()
	m.FormatVersion = m.RequiredVersion()
	if err := c.Target.WriteManifest(ctx, m); err != nil {
		return res, fmt.Errorf("write the manifest: %w", err)
	}
	res.Manifest = m
	c.log().Info("backup set written", "set", string(id), "state", string(m.State()))
	if failed == 0 {
		c.Obs.LastSuccess(ctx, m.FinishedAt)
	}

	prune := &Prune{Deps: c.Deps, Keep: c.Config.Keep}
	pruned, perr := prune.run(ctx)
	res.Pruned = pruned
	if perr != nil {
		return res, perr
	}
	if failed > 0 {
		return res, fmt.Errorf("%w: %d of %d", domain.ErrFailedDatabases, failed, len(names))
	}
	return res, nil
}

// names selects the databases of a run (decisions D6 and D7).
func (c *CreateBackup) names(ctx context.Context, req CreateRequest) ([]string, error) {
	if !req.All {
		return req.Databases, nil
	}
	var server []string
	if c.Config.Discover {
		var err error
		server, err = c.Catalog.ListDatabases(ctx)
		if err != nil {
			return nil, fmt.Errorf("list the databases: %w", err)
		}
	}
	sel := domain.SelectDatabases(server, c.Config.Discover, c.Config.Exclude, c.Config.Databases, c.Config.Maintenance)
	for _, n := range sel.Excluded {
		c.log().Info("discover leaves out a work database", "database", n)
	}
	return sel.Names, nil
}

// backupOne dumps one database. It never returns an error. A failure is an
// entry with the status failed.
func (c *CreateBackup) backupOne(ctx context.Context, id domain.SetID, name string) domain.DatabaseEntry {
	ctx, span := c.Obs.Start(ctx, "backup.database", attribute.String("database", name))
	defer span.End()
	begin := time.Now()

	entry, err := c.dump(ctx, id, name)
	if err != nil {
		entry = domain.DatabaseEntry{Name: name, Status: domain.StatusFailed, Error: err.Error()}
		c.log().Error("backup of a database failed", "database", name, "error", err.Error())
		c.Obs.Database(ctx, "create", name, "error", time.Since(begin))
		return entry
	}
	c.Obs.Database(ctx, "create", name, "ok", time.Since(begin))
	c.Obs.Size(ctx, name, entry.Size)
	return entry
}

func (c *CreateBackup) dump(ctx context.Context, id domain.SetID, name string) (domain.DatabaseEntry, error) {
	if !domain.ValidName(name) {
		return domain.DatabaseEntry{}, fmt.Errorf("database name %q is not valid", name)
	}
	info, err := c.Catalog.Info(ctx, name)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return domain.DatabaseEntry{}, fmt.Errorf("database %s does not exist", name)
		}
		return domain.DatabaseEntry{}, err
	}
	file := name + ".dump"
	encrypted := c.Encrypter != nil
	if encrypted {
		file += ".age"
	}
	w, err := c.Target.Create(ctx, id, file)
	if err != nil {
		return domain.DatabaseEntry{}, err
	}
	// The size and the SHA-256 are the values of the stored bytes (decision D2
	// of plan 002).
	m := newMeter()
	sink := writerFor(w, m)
	var dumpErr error
	if encrypted {
		ew, encErr := c.Encrypter.Encrypt(sink)
		if encErr != nil {
			_ = w.Close()
			_ = c.Target.DeleteFile(context.WithoutCancel(ctx), id, file)
			return domain.DatabaseEntry{}, fmt.Errorf("start the encryption: %w", encErr)
		}
		dumpErr = errors.Join(c.Dumper.Dump(ctx, name, ew), ew.Close())
	} else {
		dumpErr = c.Dumper.Dump(ctx, name, sink)
	}
	if dumpErr != nil {
		// A writer that can abort ends with an error, so a store does not keep
		// a truncated object as a complete one.
		if a, ok := w.(interface{ CloseWithError(error) error }); ok {
			_ = a.CloseWithError(dumpErr)
		}
	}
	closeErr := w.Close()
	if err := errors.Join(dumpErr, closeErr); err != nil {
		_ = c.Target.DeleteFile(context.WithoutCancel(ctx), id, file)
		return domain.DatabaseEntry{}, err
	}
	entry := domain.DatabaseEntry{
		Name: name, File: file, Size: m.n, SHA256: m.sum(), Owner: info.Owner,
		Status: domain.StatusOK, Properties: info.Properties,
	}
	if encrypted {
		entry.Encrypted, entry.Recipients = true, c.Encrypter.Recipients()
	}
	return entry, nil
}
