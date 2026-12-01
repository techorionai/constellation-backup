// Package fakes has in-memory fakes of the ports for the unit tests of the
// application layer.
package fakes

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/techorionai/constellation-backup/internal/domain"
	"github.com/techorionai/constellation-backup/internal/ports/catalog"
	"github.com/techorionai/constellation-backup/internal/ports/target"
)

// Catalog is a fake of the database server.
type Catalog struct {
	DBs         map[string]*catalog.DBInfo
	VersionNum  int
	VersionText string
	Locked      bool
	Roles       map[string]bool
	Sess        map[string]int
	Ops         []string
	// FailOn makes an operation fail. The key is the text in Ops.
	FailOn map[string]error
}

// NewCatalog makes a fake server of version 18.7 with the given databases.
func NewCatalog(names ...string) *Catalog {
	c := &Catalog{
		DBs: map[string]*catalog.DBInfo{}, VersionNum: 180007, VersionText: "18.7",
		Roles: map[string]bool{"owner": true}, Sess: map[string]int{}, FailOn: map[string]error{},
	}
	for _, n := range names {
		c.AddDB(n, "owner")
	}
	return c
}

// AddDB adds a database that accepts connections.
func (c *Catalog) AddDB(name, owner string) {
	c.DBs[name] = &catalog.DBInfo{
		Name: name, Owner: owner, AllowConn: true,
		Properties: domain.Properties{Encoding: "UTF8", Collation: "C", Ctype: "C", LocaleProvider: "libc"},
	}
	c.Roles[owner] = true
}

func (c *Catalog) op(format string, a ...any) error {
	s := fmt.Sprintf(format, a...)
	c.Ops = append(c.Ops, s)
	return c.FailOn[s]
}

// Has reports whether an operation ran.
func (c *Catalog) Has(op string) bool {
	for _, o := range c.Ops {
		if o == op {
			return true
		}
	}
	return false
}

// HasPrefix reports whether an operation with the prefix ran.
func (c *Catalog) HasPrefix(p string) bool {
	for _, o := range c.Ops {
		if strings.HasPrefix(o, p) {
			return true
		}
	}
	return false
}

// ServerVersionNum implements catalog.Catalog.
func (c *Catalog) ServerVersionNum(context.Context) (int, error) { return c.VersionNum, nil }

// ServerVersion implements catalog.Catalog.
func (c *Catalog) ServerVersion(context.Context) (string, error) { return c.VersionText, nil }

// ListDatabases implements catalog.Catalog.
func (c *Catalog) ListDatabases(context.Context) ([]string, error) {
	var out []string
	for n, d := range c.DBs {
		if d.AllowConn {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out, nil
}

// Info implements catalog.Catalog.
func (c *Catalog) Info(_ context.Context, name string) (catalog.DBInfo, error) {
	d, ok := c.DBs[name]
	if !ok {
		return catalog.DBInfo{}, domain.ErrNotFound
	}
	return *d, nil
}

// RoleExists implements catalog.Catalog.
func (c *Catalog) RoleExists(_ context.Context, role string) (bool, error) {
	return c.Roles[role], nil
}

// TryLock implements catalog.Catalog.
func (c *Catalog) TryLock(context.Context) (func(), bool, error) {
	if c.Locked {
		return nil, false, nil
	}
	return func() {}, true, nil
}

// CreateDatabase implements catalog.Catalog.
func (c *Catalog) CreateDatabase(_ context.Context, name, owner string, p domain.Properties) error {
	if err := c.op("create %s", name); err != nil {
		return err
	}
	c.DBs[name] = &catalog.DBInfo{Name: name, Owner: owner, AllowConn: true, Properties: p}
	return nil
}

// ApplyProperties implements catalog.Catalog.
func (c *Catalog) ApplyProperties(_ context.Context, name, _ string, _ domain.Properties) error {
	return c.op("apply %s", name)
}

// AllowConnections implements catalog.Catalog.
func (c *Catalog) AllowConnections(_ context.Context, name string, allow bool) error {
	if err := c.op("allow %s %t", name, allow); err != nil {
		return err
	}
	if d, ok := c.DBs[name]; ok {
		d.AllowConn = allow
	}
	return nil
}

// Sessions implements catalog.Catalog.
func (c *Catalog) Sessions(_ context.Context, name string) (int, error) {
	_ = c.op("sessions %s", name)
	return c.Sess[name], nil
}

// TerminateSessions implements catalog.Catalog.
func (c *Catalog) TerminateSessions(_ context.Context, name string) error {
	c.Sess[name] = 0
	return c.op("terminate %s", name)
}

// Rename implements catalog.Catalog.
func (c *Catalog) Rename(_ context.Context, from, to string) error {
	if err := c.op("rename %s %s", from, to); err != nil {
		return err
	}
	d, ok := c.DBs[from]
	if !ok {
		return fmt.Errorf("database %s does not exist", from)
	}
	if _, ok := c.DBs[to]; ok {
		return fmt.Errorf("database %s exists", to)
	}
	delete(c.DBs, from)
	d.Name = to
	c.DBs[to] = d
	return nil
}

// Drop implements catalog.Catalog.
func (c *Catalog) Drop(_ context.Context, name string) error {
	if err := c.op("drop %s", name); err != nil {
		return err
	}
	delete(c.DBs, name)
	return nil
}

// Close implements catalog.Catalog.
func (c *Catalog) Close() {}

// Dumper is a fake of the dump tool.
type Dumper struct {
	Ver         string
	Content     map[string][]byte
	FailDump    map[string]error
	FailRestore map[string]error
	Restored    map[string][]byte
}

// NewDumper makes a fake pg_dump 18.7.
func NewDumper() *Dumper {
	return &Dumper{
		Ver: "pg_dump (PostgreSQL) 18.7", Content: map[string][]byte{},
		FailDump: map[string]error{}, FailRestore: map[string]error{}, Restored: map[string][]byte{},
	}
}

// Version implements dumper.Dumper.
func (d *Dumper) Version(context.Context) (string, error) { return d.Ver, nil }

// Dump implements dumper.Dumper.
func (d *Dumper) Dump(_ context.Context, db string, w io.Writer) error {
	if err := d.FailDump[db]; err != nil {
		return err
	}
	b, ok := d.Content[db]
	if !ok {
		b = []byte("dump of " + db)
	}
	_, err := w.Write(b)
	return err
}

// Restore implements dumper.Dumper.
func (d *Dumper) Restore(_ context.Context, db string, r io.Reader) error {
	if err := d.FailRestore[db]; err != nil {
		return err
	}
	b, err := io.ReadAll(r)
	d.Restored[db] = b
	return err
}

// Target is a fake of the storage of the sets.
type Target struct {
	Files     map[domain.SetID]map[string][]byte
	Manifests map[domain.SetID]domain.Manifest
	Deleted   []domain.SetID
}

// NewTarget makes an empty target.
func NewTarget() *Target {
	return &Target{Files: map[domain.SetID]map[string][]byte{}, Manifests: map[domain.SetID]domain.Manifest{}}
}

// List implements target.Target.
func (t *Target) List(context.Context) ([]domain.SetID, error) {
	var ids []domain.SetID
	for id := range t.Files {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return domain.CompareIDs(ids[i], ids[j]) < 0 })
	return ids, nil
}

type bufCloser struct {
	bytes.Buffer
	done func([]byte)
}

func (b *bufCloser) Close() error { b.done(b.Bytes()); return nil }

// Create implements target.Target.
func (t *Target) Create(_ context.Context, id domain.SetID, file string) (io.WriteCloser, error) {
	if t.Files[id] == nil {
		t.Files[id] = map[string][]byte{}
	}
	return &bufCloser{done: func(b []byte) { t.Files[id][file] = append([]byte(nil), b...) }}, nil
}

// DeleteFile implements target.Target.
func (t *Target) DeleteFile(_ context.Context, id domain.SetID, file string) error {
	delete(t.Files[id], file)
	return nil
}

// Open implements target.Target.
func (t *Target) Open(_ context.Context, id domain.SetID, file string) (io.ReadCloser, error) {
	b, ok := t.Files[id][file]
	if !ok {
		return nil, domain.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

// WriteManifest implements target.Target.
func (t *Target) WriteManifest(_ context.Context, m domain.Manifest) error {
	if t.Files[m.ID] == nil {
		t.Files[m.ID] = map[string][]byte{}
	}
	t.Manifests[m.ID] = m
	return nil
}

// ReadManifest implements target.Target.
func (t *Target) ReadManifest(_ context.Context, id domain.SetID) (domain.Manifest, error) {
	m, ok := t.Manifests[id]
	if !ok {
		return domain.Manifest{}, target.ErrNoManifest
	}
	return m, nil
}

// DeleteSet implements target.Target.
func (t *Target) DeleteSet(_ context.Context, id domain.SetID) error {
	delete(t.Files, id)
	delete(t.Manifests, id)
	t.Deleted = append(t.Deleted, id)
	return nil
}
