//go:build integration

// Package image tests the container image of the CLI.
package image_test

import (
	"strings"
	"testing"

	"github.com/techorionai/constellation-backup/resources/test/testenv"
)

// I1: the image runs the version command with pg_dump 18 as the user 65532.
func TestI1_Image(t *testing.T) {
	env := testenv.New(t)
	vol := env.Volume()

	r := env.CLI(testenv.Run{Args: []string{"version"}, Volume: vol})
	if r.Code != 0 {
		t.Fatalf("exit code %d: %s", r.Code, r.Out)
	}
	if !strings.Contains(r.Out, "constellation-backup test") || !strings.Contains(r.Out, "pg_dump (PostgreSQL) 18") {
		t.Fatalf("output: %s", r.Out)
	}

	u := env.Sh(vol, "id -u; stat -c %a "+testenv.DataPath)
	if !strings.Contains(u.Out, "65532") || !strings.Contains(u.Out, "700") {
		t.Fatalf("user and mode: %q", u.Out)
	}
}
