// Package catalog is the port of the database server.
package catalog

import (
	"context"

	"github.com/techorionai/constellation-backup/internal/domain"
)

// DBInfo describes a database on the server.
type DBInfo struct {
	Name       string
	Owner      string
	AllowConn  bool
	Properties domain.Properties
}

// Catalog reads and changes the databases of the server.
type Catalog interface {
	// ServerVersionNum returns server_version_num, for example 180007.
	ServerVersionNum(ctx context.Context) (int, error)
	// ServerVersion returns the version text of the server, for example 18.7.
	ServerVersion(ctx context.Context) (string, error)
	// ListDatabases returns the names of the databases that accept
	// connections.
	ListDatabases(ctx context.Context) ([]string, error)
	// Info returns a database. It returns domain.ErrNotFound if it does not
	// exist.
	Info(ctx context.Context, name string) (DBInfo, error)
	// RoleExists reports whether the role exists.
	RoleExists(ctx context.Context, role string) (bool, error)
	// TryLock takes the advisory lock of the tool. If another run holds the
	// lock, it returns ok false. Unlock releases the lock.
	TryLock(ctx context.Context) (unlock func(), ok bool, err error)
	// CreateDatabase makes an empty database from template0 with the owner
	// and the properties. It does not apply the ACL and the SET values.
	CreateDatabase(ctx context.Context, name, owner string, p domain.Properties) error
	// ApplyProperties applies the ACL and the SET values of p.
	ApplyProperties(ctx context.Context, name, owner string, p domain.Properties) error
	// AllowConnections sets ALLOW_CONNECTIONS of a database.
	AllowConnections(ctx context.Context, name string, allow bool) error
	// Sessions returns the number of other sessions that use a database.
	Sessions(ctx context.Context, name string) (int, error)
	// TerminateSessions ends the sessions that use a database.
	TerminateSessions(ctx context.Context, name string) error
	// Rename renames a database.
	Rename(ctx context.Context, from, to string) error
	// Drop deletes a database if it exists.
	Drop(ctx context.Context, name string) error
	// Close closes the connections.
	Close()
}
