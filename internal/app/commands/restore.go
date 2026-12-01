package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/techorionai/constellation-backup/internal/domain"
	"github.com/techorionai/constellation-backup/internal/ports/crypto"
	"github.com/techorionai/constellation-backup/internal/ports/target"
)

// RestoreRequest is the input of RestoreBackup.
type RestoreRequest struct {
	Set                  string
	All                  bool
	Databases            []string
	TerminateConnections bool
	DropPrevious         bool
}

// RestoreResult is the output of RestoreBackup.
type RestoreResult struct {
	Set      domain.SetID
	Restored []string
	Previous []string
}

// RestoreBackup restores databases from a set (decisions D14 to D17).
type RestoreBackup struct {
	Deps
	// Decrypter decrypts the encrypted entries. It is nil if no identity is
	// set.
	Decrypter crypto.Decrypter
}

// swap is the state of one database in phase 2.
type swap struct {
	entry      domain.DatabaseEntry
	restore    string
	pre        string
	existed    bool
	oldAllow   bool
	allowOff   bool
	renamedPre bool
	renamedNew bool
	dropFailed bool
}

// Execute restores the selected databases. It changes all selected databases
// or none.
func (r *RestoreBackup) Execute(ctx context.Context, req RestoreRequest) (res RestoreResult, err error) {
	ctx, span := r.Obs.Start(ctx, "backup.restore")
	defer span.End()
	defer func() { r.Obs.Run(ctx, "restore", outcome(err)) }()

	if req.All == (len(req.Databases) > 0) {
		return res, fmt.Errorf("%w: use --all or --database", domain.ErrUsage)
	}
	if req.Set != "" && !domain.ValidSetID(req.Set) {
		return res, fmt.Errorf("%w: set ID %q is not valid", domain.ErrUsage, req.Set)
	}
	unlock, err := r.lock(ctx)
	if err != nil {
		return res, err
	}
	defer unlock()

	set, entries, err := r.choose(ctx, req)
	if err != nil {
		return res, err
	}
	res.Set = set.ID
	if err := r.checkRoles(ctx, entries); err != nil {
		return res, err
	}
	if err := r.checkEncryption(ctx, set.ID, entries); err != nil {
		return res, err
	}
	if err := r.prepare(ctx, set.ID, entries); err != nil {
		return res, err
	}

	swaps := make([]*swap, 0, len(entries))
	for _, e := range entries {
		swaps = append(swaps, &swap{entry: e, restore: domain.RestoreName(e.Name), pre: domain.PreName(e.Name, set.ID)})
	}
	if err := r.phase1(ctx, set.ID, swaps); err != nil {
		r.dropWork(ctx, swaps)
		return res, err
	}
	if err := r.phase2(ctx, swaps, req); err != nil {
		return res, err
	}
	for _, s := range swaps {
		res.Restored = append(res.Restored, s.entry.Name)
		if s.existed && (!req.DropPrevious || s.dropFailed) {
			res.Previous = append(res.Previous, s.pre)
		}
	}
	return res, nil
}

// choose selects the set and the entries (decision D14).
func (r *RestoreBackup) choose(ctx context.Context, req RestoreRequest) (domain.Set, []domain.DatabaseEntry, error) {
	sets, err := target.LoadSets(ctx, r.Target)
	if err != nil {
		return domain.Set{}, nil, fmt.Errorf("list the sets: %w", err)
	}
	var set *domain.Set
	for i := range sets {
		s := &sets[i]
		switch {
		case req.Set != "":
			if string(s.ID) == req.Set {
				set = s
			}
		case s.State == domain.StateComplete && (set == nil || domain.CompareIDs(s.ID, set.ID) > 0):
			set = s
		}
	}
	switch {
	case set == nil && req.Set != "":
		return domain.Set{}, nil, fmt.Errorf("%w: set %s does not exist", domain.ErrUsage, req.Set)
	case set == nil:
		return domain.Set{}, nil, fmt.Errorf("%w: there is no complete set", domain.ErrUsage)
	case set.Manifest == nil:
		return domain.Set{}, nil, fmt.Errorf("%w: set %s is incomplete", domain.ErrUsage, set.ID)
	}

	for _, d := range set.Manifest.Databases {
		if !domain.ValidName(d.Name) {
			return domain.Set{}, nil, fmt.Errorf("%w: set %s has an invalid database name %q", domain.ErrUsage, set.ID, d.Name)
		}
	}

	var entries []domain.DatabaseEntry
	if req.All {
		var failed []string
		for _, d := range set.Manifest.Databases {
			if d.Status == domain.StatusOK {
				entries = append(entries, d)
			} else {
				failed = append(failed, d.Name)
			}
		}
		if len(failed) > 0 {
			return domain.Set{}, nil, fmt.Errorf("%w: set %s has no backup for %s", domain.ErrUsage, set.ID, strings.Join(failed, ", "))
		}
		return *set, entries, nil
	}
	var bad []string
	seen := map[string]bool{}
	for _, name := range req.Databases {
		d, ok := set.Manifest.Entry(name)
		switch {
		case !ok || d.Status != domain.StatusOK:
			bad = append(bad, name)
		case !seen[name]:
			seen[name] = true
			entries = append(entries, d)
		}
	}
	if len(bad) > 0 {
		return domain.Set{}, nil, fmt.Errorf("%w: set %s has no backup for %s", domain.ErrUsage, set.ID, strings.Join(bad, ", "))
	}
	return *set, entries, nil
}

// checkRoles applies decision D17.
func (r *RestoreBackup) checkRoles(ctx context.Context, entries []domain.DatabaseEntry) error {
	seen := map[string]bool{}
	for _, e := range entries {
		roles := append([]string{e.Owner}, e.Properties.Roles()...)
		for _, role := range roles {
			if seen[role] {
				continue
			}
			seen[role] = true
			ok, err := r.Catalog.RoleExists(ctx, role)
			if err != nil {
				return fmt.Errorf("check role %s: %w", role, err)
			}
			if !ok {
				return fmt.Errorf("%w: role %s does not exist", domain.ErrUsage, role)
			}
		}
	}
	return nil
}

// checkEncryption applies decision D3 of plan 002. It reads the header of each
// encrypted entry with the identity before phase 1, so that a wrong identity
// changes nothing.
func (r *RestoreBackup) checkEncryption(ctx context.Context, id domain.SetID, entries []domain.DatabaseEntry) error {
	var encrypted []domain.DatabaseEntry
	for _, e := range entries {
		if e.Encrypted {
			encrypted = append(encrypted, e)
		}
	}
	if len(encrypted) == 0 {
		return nil
	}
	if r.Decrypter == nil {
		return fmt.Errorf("%w: set %s is encrypted, give --identity-file", domain.ErrUsage, id)
	}
	for _, e := range encrypted {
		f, err := r.Target.Open(ctx, id, e.File)
		if err != nil {
			return fmt.Errorf("open %s: %w", e.File, err)
		}
		_, err = r.Decrypter.Decrypt(f)
		_ = f.Close()
		if err != nil {
			return fmt.Errorf("the identity does not decrypt %s: %w", e.File, err)
		}
	}
	return nil
}

// prepare does the checks before phase 1 (decision D14).
func (r *RestoreBackup) prepare(ctx context.Context, id domain.SetID, entries []domain.DatabaseEntry) error {
	for _, e := range entries {
		if _, err := r.Catalog.Info(ctx, domain.PreName(e.Name, id)); err == nil {
			return fmt.Errorf("%w: database %s exists", domain.ErrUsage, domain.PreName(e.Name, id))
		} else if !errors.Is(err, domain.ErrNotFound) {
			return err
		}
	}
	for _, e := range entries {
		name := domain.RestoreName(e.Name)
		if _, err := r.Catalog.Info(ctx, name); err == nil {
			r.log().Warn("drop the work database of a stopped restore", "database", name)
			if err := r.Catalog.Drop(ctx, name); err != nil {
				return fmt.Errorf("drop %s: %w", name, err)
			}
		} else if !errors.Is(err, domain.ErrNotFound) {
			return err
		}
	}
	return nil
}

// phase1 restores each database into its work database.
func (r *RestoreBackup) phase1(ctx context.Context, id domain.SetID, swaps []*swap) error {
	for _, s := range swaps {
		begin := time.Now()
		err := r.restoreOne(ctx, id, s)
		out := "ok"
		if err != nil {
			out = "error"
		}
		r.Obs.Database(ctx, "restore", s.entry.Name, out, time.Since(begin))
		if err != nil {
			return fmt.Errorf("restore of %s failed: %w", s.entry.Name, err)
		}
	}
	return nil
}

func (r *RestoreBackup) restoreOne(ctx context.Context, id domain.SetID, s *swap) error {
	ctx, span := r.Obs.Start(ctx, "backup.database", attribute.String("database", s.entry.Name))
	defer span.End()

	e := s.entry
	if err := r.Catalog.CreateDatabase(ctx, s.restore, e.Owner, e.Properties); err != nil {
		return fmt.Errorf("make database %s: %w", s.restore, err)
	}
	f, err := r.Target.Open(ctx, id, e.File)
	if err != nil {
		return err
	}
	defer f.Close() //nolint:errcheck // A read-only file.
	// The size and the SHA-256 are the values of the stored bytes. The check
	// examines them before the decryption (decision D3 of plan 002).
	m := newMeter()
	stored := io.TeeReader(f, m)
	in := io.Reader(stored)
	if e.Encrypted {
		if r.Decrypter == nil {
			return fmt.Errorf("%w: set %s is encrypted, give --identity-file", domain.ErrUsage, id)
		}
		plain, err := r.Decrypter.Decrypt(stored)
		if err != nil {
			return fmt.Errorf("decrypt %s: %w", e.File, err)
		}
		in = plain
	}
	if err := r.Dumper.Restore(ctx, s.restore, in); err != nil {
		return err
	}
	if _, err := io.Copy(io.Discard, stored); err != nil {
		return err
	}
	if m.n != e.Size || m.sum() != e.SHA256 {
		return fmt.Errorf("the size or the SHA-256 of %s does not match the manifest", e.File)
	}
	if err := r.Catalog.ApplyProperties(ctx, s.restore, e.Owner, e.Properties); err != nil {
		return fmt.Errorf("apply the properties: %w", err)
	}
	return nil
}

// dropWork drops the work databases of the run.
func (r *RestoreBackup) dropWork(ctx context.Context, swaps []*swap) {
	ctx = context.WithoutCancel(ctx)
	for _, s := range swaps {
		if err := r.Catalog.Drop(ctx, s.restore); err != nil {
			r.log().Error("cannot drop a work database", "database", s.restore, "error", err.Error())
		}
	}
}

// phase2 swaps the databases (decision D15).
func (r *RestoreBackup) phase2(ctx context.Context, swaps []*swap, req RestoreRequest) error {
	ctx = context.WithoutCancel(ctx)
	fail := func(err error) error {
		r.revertAllow(ctx, swaps)
		r.dropWork(ctx, swaps)
		return err
	}
	for _, s := range swaps {
		info, err := r.Catalog.Info(ctx, s.entry.Name)
		if errors.Is(err, domain.ErrNotFound) {
			continue
		}
		if err != nil {
			return fail(err)
		}
		s.existed, s.oldAllow = true, info.AllowConn
		if err := r.Catalog.AllowConnections(ctx, s.entry.Name, false); err != nil {
			return fail(fmt.Errorf("stop connections to %s: %w", s.entry.Name, err))
		}
		s.allowOff = true
	}
	for _, s := range swaps {
		if !s.existed {
			continue
		}
		n, err := r.Catalog.Sessions(ctx, s.entry.Name)
		if err != nil {
			return fail(err)
		}
		if n == 0 {
			continue
		}
		if !req.TerminateConnections {
			return fail(fmt.Errorf("%w: stop the services that use %s", domain.ErrSessionsActive, s.entry.Name))
		}
		if err := r.Catalog.TerminateSessions(ctx, s.entry.Name); err != nil {
			return fail(fmt.Errorf("end the sessions of %s: %w", s.entry.Name, err))
		}
	}
	for _, s := range swaps {
		if err := r.swapOne(ctx, s); err != nil {
			r.rollback(ctx, swaps)
			r.dropWork(ctx, swaps)
			return fmt.Errorf("swap failed for %s, no database changed: %w", s.entry.Name, err)
		}
	}
	if req.DropPrevious {
		// The swap is complete. A failed drop is a warning, and the
		// database stays in the Previous list.
		for _, s := range swaps {
			if s.existed {
				if err := r.Catalog.Drop(ctx, s.pre); err != nil {
					s.dropFailed = true
					r.log().Warn("drop of the replaced database failed", "database", s.pre, "error", err)
				}
			}
		}
	}
	return nil
}

func (r *RestoreBackup) swapOne(ctx context.Context, s *swap) error {
	name := s.entry.Name
	if s.existed {
		if err := r.Catalog.Rename(ctx, name, s.pre); err != nil {
			return err
		}
		s.renamedPre = true
	}
	if err := r.Catalog.Rename(ctx, s.restore, name); err != nil {
		return err
	}
	s.renamedNew = true
	return r.Catalog.AllowConnections(ctx, name, true)
}

// rollback renames the databases back, in reverse order.
func (r *RestoreBackup) rollback(ctx context.Context, swaps []*swap) {
	for i := len(swaps) - 1; i >= 0; i-- {
		s := swaps[i]
		name := s.entry.Name
		if s.renamedNew {
			if err := r.Catalog.Rename(ctx, name, s.restore); err != nil {
				r.log().Error("rename back failed", "database", name, "state", "the restored database has the name "+name, "error", err.Error())
				continue
			}
		}
		if s.renamedPre {
			if err := r.Catalog.Rename(ctx, s.pre, name); err != nil {
				r.log().Error("rename back failed", "database", s.pre, "state", "the old database has the name "+s.pre, "error", err.Error())
				continue
			}
		}
	}
	r.revertAllow(ctx, swaps)
}

// revertAllow sets ALLOW_CONNECTIONS back to the old values.
func (r *RestoreBackup) revertAllow(ctx context.Context, swaps []*swap) {
	for _, s := range swaps {
		if !s.allowOff {
			continue
		}
		if err := r.Catalog.AllowConnections(ctx, s.entry.Name, s.oldAllow); err != nil {
			r.log().Error("cannot restore ALLOW_CONNECTIONS", "database", s.entry.Name, "error", err.Error())
		}
	}
}
