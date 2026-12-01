package services

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/techorionai/constellation-backup/internal/adapters/agecrypt"
	"github.com/techorionai/constellation-backup/internal/config"
	"github.com/techorionai/constellation-backup/internal/domain"
	"github.com/techorionai/constellation-backup/internal/handlers/cli"
)

// P2U12: a recipient that does not parse is a usage error. It stops config
// check and create with exit code 2.
func TestP2U12_BadRecipient(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "recipients.txt")
	if err := os.WriteFile(file, []byte("nope\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, e := range []config.Encryption{
		{Recipients: []string{"nope"}},
		{RecipientsFile: file},
		{RecipientsFile: filepath.Join(dir, "missing")},
	} {
		_, err := encrypterFor(e)
		if err == nil {
			t.Fatalf("%+v: no error", e)
		}
		if !errors.Is(usage(err), domain.ErrUsage) || cli.ExitCode(usage(err)) != cli.ExitUsage {
			t.Fatalf("%+v: not a usage error with exit code 2", e)
		}
	}
	_, rec, err := agecrypt.Generate()
	if err != nil {
		t.Fatal(err)
	}
	enc, err := encrypterFor(config.Encryption{Recipients: []string{rec}})
	if err != nil || enc == nil {
		t.Fatalf("enc %v, err %v", enc, err)
	}
	none, err := encrypterFor(config.Encryption{})
	if err != nil || none != nil {
		t.Fatalf("no recipient: %v, %v", none, err)
	}
}
