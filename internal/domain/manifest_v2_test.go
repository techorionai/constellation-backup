package domain_test

import (
	"testing"

	"github.com/techorionai/constellation-backup/internal/domain"
)

// P2U13: the manifest format versions. A set with an encrypted entry needs
// version 2. Versions 1 and 2 load. Version 3 does not load.
func TestP2U13_FormatVersions(t *testing.T) {
	m := goodManifest()
	if m.RequiredVersion() != 1 {
		t.Fatalf("version without encryption = %d", m.RequiredVersion())
	}
	m.Databases[0].Encrypted = true
	m.Databases[0].Recipients = []string{"age1x"}
	if m.RequiredVersion() != 2 {
		t.Fatalf("version with encryption = %d", m.RequiredVersion())
	}
	m.FormatVersion = 1
	if err := m.Validate(); err == nil {
		t.Fatal("an encrypted entry in version 1 must fail")
	}
	m.FormatVersion = 2
	if err := m.Validate(); err != nil {
		t.Fatalf("version 2: %v", err)
	}
	plain := goodManifest()
	plain.FormatVersion = domain.FormatVersionEncrypted
	if err := plain.Validate(); err != nil {
		t.Fatalf("version 2 with no encrypted entry: %v", err)
	}
	m.FormatVersion = 3
	if err := m.Validate(); err == nil {
		t.Fatal("version 3 must fail")
	}
}
