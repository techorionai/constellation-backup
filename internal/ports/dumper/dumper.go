// Package dumper is the port of the dump tool.
package dumper

import (
	"context"
	"io"
)

// Dumper dumps and restores one database in a stream format.
type Dumper interface {
	// Version returns the version line of the dump tool, for example
	// "pg_dump (PostgreSQL) 18.7".
	Version(ctx context.Context) (string, error)
	// Dump writes the dump of the database db to w.
	Dump(ctx context.Context, db string, w io.Writer) error
	// Restore reads a dump from r into the existing, empty database db. It
	// stops at the first error and runs in one transaction.
	Restore(ctx context.Context, db string, r io.Reader) error
}
