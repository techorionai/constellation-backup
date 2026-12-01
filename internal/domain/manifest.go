package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// The versions of the manifest format. A set with one or more encrypted
// entries has the version 2. Other sets keep the version 1 (decision D2 of
// plan 002).
const (
	FormatVersion          = 1
	FormatVersionEncrypted = 2
)

// Status is the result of the backup of one database.
type Status string

// The values of Status.
const (
	StatusOK     Status = "ok"
	StatusFailed Status = "failed"
)

// SetState is the state of a backup set (decision D8).
type SetState string

// The values of SetState.
const (
	StateComplete   SetState = "complete"
	StatePartial    SetState = "partial"
	StateIncomplete SetState = "incomplete"
)

// Properties are the properties of a database that a restore must make again
// (decision D9).
type Properties struct {
	Encoding       string   `json:"encoding"`
	Collation      string   `json:"collation"`
	Ctype          string   `json:"ctype"`
	LocaleProvider string   `json:"localeProvider"`
	Locale         string   `json:"locale,omitempty"`
	ACL            []string `json:"acl,omitempty"`
	Settings       []string `json:"settings,omitempty"`
}

// DatabaseEntry is the entry of one database in a manifest.
type DatabaseEntry struct {
	Name       string     `json:"name"`
	File       string     `json:"file,omitempty"`
	Size       int64      `json:"size,omitempty"`
	SHA256     string     `json:"sha256,omitempty"`
	Owner      string     `json:"owner,omitempty"`
	Encrypted  bool       `json:"encrypted,omitempty"`
	Recipients []string   `json:"recipients,omitempty"`
	Status     Status     `json:"status"`
	Error      string     `json:"error,omitempty"`
	Properties Properties `json:"properties"`
}

// Manifest describes a backup set.
type Manifest struct {
	FormatVersion int             `json:"formatVersion"`
	ID            SetID           `json:"id"`
	StartedAt     time.Time       `json:"startedAt"`
	FinishedAt    time.Time       `json:"finishedAt"`
	CLIVersion    string          `json:"cliVersion"`
	ServerVersion string          `json:"serverVersion"`
	PgDumpVersion string          `json:"pgDumpVersion"`
	Databases     []DatabaseEntry `json:"databases"`
}

// ValidFileName reports whether name is safe as a file name in a set.
func ValidFileName(name string) bool {
	return name != "" && !strings.ContainsAny(name, `/\`) && !strings.Contains(name, "..")
}

// Validate checks the manifest. A set with an invalid manifest is incomplete.
func (m Manifest) Validate() error {
	if m.FormatVersion != FormatVersion && m.FormatVersion != FormatVersionEncrypted {
		return fmt.Errorf("unknown formatVersion %d", m.FormatVersion)
	}
	if !ValidSetID(string(m.ID)) {
		return errors.New("manifest has no valid id")
	}
	if m.StartedAt.IsZero() || m.FinishedAt.IsZero() {
		return errors.New("manifest has no startedAt or finishedAt")
	}
	if m.CLIVersion == "" || m.ServerVersion == "" || m.PgDumpVersion == "" {
		return errors.New("manifest has no version field")
	}
	for _, d := range m.Databases {
		if d.Name == "" {
			return errors.New("manifest has a database with no name")
		}
		if !ValidName(d.Name) {
			return fmt.Errorf("manifest has a database with an invalid name %q", d.Name)
		}
		if d.Encrypted && m.FormatVersion < FormatVersionEncrypted {
			return fmt.Errorf("database %s is encrypted, and formatVersion %d does not allow it", d.Name, m.FormatVersion)
		}
		switch d.Status {
		case StatusOK:
			if !ValidFileName(d.File) {
				return fmt.Errorf("database %s has an invalid file name", d.Name)
			}
			if d.SHA256 == "" || d.Owner == "" {
				return fmt.Errorf("database %s has no sha256 or owner", d.Name)
			}
		case StatusFailed:
		default:
			return fmt.Errorf("database %s has an unknown status", d.Name)
		}
	}
	return nil
}

// RequiredVersion returns the format version that the entries need. It is 2 if
// one or more entries are encrypted, and 1 in all other cases.
func (m Manifest) RequiredVersion() int {
	for _, d := range m.Databases {
		if d.Encrypted {
			return FormatVersionEncrypted
		}
	}
	return FormatVersion
}

// State returns complete if all entries are ok, and partial if one or more
// entries failed.
func (m Manifest) State() SetState {
	for _, d := range m.Databases {
		if d.Status != StatusOK {
			return StatePartial
		}
	}
	return StateComplete
}

// Entry returns the entry of a database.
func (m Manifest) Entry(name string) (DatabaseEntry, bool) {
	for _, d := range m.Databases {
		if d.Name == name {
			return d, true
		}
	}
	return DatabaseEntry{}, false
}

// Set is a backup set in a target. Manifest is nil for an incomplete set.
type Set struct {
	ID       SetID
	State    SetState
	Manifest *Manifest
}
