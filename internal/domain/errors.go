// Package domain has the types and the rules of the backup tool. It imports
// the standard library only.
package domain

import "errors"

// These errors map to the exit codes of the CLI (decision D12).
var (
	// ErrUsage is a config or usage error. Exit code 2.
	ErrUsage = errors.New("usage error")
	// ErrFailedDatabases means that one or more databases failed in a backup.
	// Exit code 3.
	ErrFailedDatabases = errors.New("one or more databases failed")
	// ErrLocked means that another backup run is active. Exit code 4.
	ErrLocked = errors.New("another backup run is active")
	// ErrSessionsActive means that a session uses a database that a restore
	// must rename. Exit code 5.
	ErrSessionsActive = errors.New("sessions use a database")
	// ErrNotFound is returned when a database or a set does not exist.
	ErrNotFound = errors.New("not found")
)
