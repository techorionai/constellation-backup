package domain

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// SetID is the ID of a backup set, for example 20261201T020000Z.
type SetID string

const idLayout = "20060102T150405Z"

var idRule = regexp.MustCompile(`^(\d{8}T\d{6}Z)(?:-(\d+))?$`)

// NewSetID makes the ID for a set that starts at t. If exists reports true for
// the ID, it adds -2, -3, and so on (decision D8).
func NewSetID(t time.Time, exists func(SetID) bool) SetID {
	base := t.UTC().Format(idLayout)
	id := SetID(base)
	for n := 2; exists(id); n++ {
		id = SetID(fmt.Sprintf("%s-%d", base, n))
	}
	return id
}

// ValidSetID reports whether s has the form of a set ID.
func ValidSetID(s string) bool { return idRule.MatchString(s) }

// Key is the ID in lowercase. It is a part of the name of a replaced database.
func (id SetID) Key() string { return strings.ToLower(string(id)) }

// CompareIDs returns a negative number if a is older than b, 0 if they are
// equal, and a positive number if a is newer than b.
func CompareIDs(a, b SetID) int {
	ta, na := splitID(a)
	tb, nb := splitID(b)
	if c := strings.Compare(ta, tb); c != 0 {
		return c
	}
	return na - nb
}

func splitID(id SetID) (string, int) {
	m := idRule.FindStringSubmatch(string(id))
	if m == nil {
		return string(id), 0
	}
	n := 1
	if m[2] != "" {
		n, _ = strconv.Atoi(m[2])
	}
	return m[1], n
}
