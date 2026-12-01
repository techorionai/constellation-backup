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

// P2: keygen in the image makes an identity file with the mode 600 and prints
// the recipient only. A second run with the same path stops with exit code 2.
func TestP2_Keygen(t *testing.T) {
	env := testenv.New(t)
	vol := env.Volume()
	path := testenv.DataPath + "/identity.txt"

	r := env.CLI(testenv.Run{Args: []string{"keygen", "--out", path}, Volume: vol})
	if r.Code != 0 || !strings.Contains(r.Out, "age1") || strings.Contains(r.Out, "AGE-SECRET-KEY") {
		t.Fatalf("keygen: exit code %d: %s", r.Code, r.Out)
	}
	f := env.Sh(vol, "stat -c %a "+path+"; grep -c AGE-SECRET-KEY "+path)
	if !strings.Contains(f.Out, "600") || !strings.Contains(f.Out, "1") {
		t.Fatalf("identity file: %q", f.Out)
	}
	if r := env.CLI(testenv.Run{Args: []string{"keygen", "--out", path}, Volume: vol}); r.Code != 2 {
		t.Fatalf("second keygen: exit code %d: %s", r.Code, r.Out)
	}
}
