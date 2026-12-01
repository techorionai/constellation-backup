package domain

import (
	"regexp"
	"strings"
)

// MaxNameLength is the longest database name (decision D7).
const MaxNameLength = 32

var nameRule = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// ValidName reports whether name agrees with the name rule of the databases.
func ValidName(name string) bool {
	return len(name) <= MaxNameLength && nameRule.MatchString(name)
}

// RestoreName is the name of the work copy of a restore.
func RestoreName(db string) string { return db + "__restore" }

// PreName is the name that a database gets when a restore replaces it.
func PreName(db string, id SetID) string { return db + "__pre_" + id.Key() }

// IsWorkName reports whether name is the name of a work copy or of a replaced
// database (decision D6).
func IsWorkName(name string) bool {
	return strings.HasSuffix(name, "__restore") || strings.Contains(name, "__pre_")
}

// Selection is the result of the database selection of a backup.
type Selection struct {
	// Names are the databases to back up. A name can be invalid.
	Names []string
	// Excluded are the names that discover leaves out because they are work
	// copies.
	Excluded []string
}

// SelectDatabases returns the databases of a backup with --all (decision D6).
// server is the list of databases that accept connections.
func SelectDatabases(server []string, discover bool, exclude, listed []string, maintenance string) Selection {
	skip := map[string]bool{"postgres": true, "template0": true, "template1": true, maintenance: true}
	for _, e := range exclude {
		skip[e] = true
	}
	var sel Selection
	seen := map[string]bool{}
	add := func(n string) {
		if !seen[n] {
			seen[n] = true
			sel.Names = append(sel.Names, n)
		}
	}
	if discover {
		for _, n := range server {
			switch {
			case IsWorkName(n):
				sel.Excluded = append(sel.Excluded, n)
			case skip[n]:
			default:
				add(n)
			}
		}
	}
	for _, n := range listed {
		add(n)
	}
	return sel
}
