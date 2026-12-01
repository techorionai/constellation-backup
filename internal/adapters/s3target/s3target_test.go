package s3target

import (
	"strings"
	"testing"

	"github.com/techorionai/constellation-backup/internal/domain"
)

// P2U16: the object keys, and the refused set IDs and file names.
func TestP2U16_ObjectKeys(t *testing.T) {
	id := domain.SetID("20261201T020000Z")
	empty := newWithClient(nil, Config{Bucket: "b"})
	k, err := empty.objectKey(id, "aa.dump.age")
	if err != nil || k != "20261201T020000Z/aa.dump.age" {
		t.Fatalf("empty prefix: %q, %v", k, err)
	}
	prod := newWithClient(nil, Config{Bucket: "b", Prefix: "prod"})
	k, err = prod.objectKey(id, "manifest.json")
	if err != nil || k != "prod/20261201T020000Z/manifest.json" {
		t.Fatalf("prefix prod: %q, %v", k, err)
	}
	if _, err := prod.objectKey("../x", "a.dump"); err == nil {
		t.Fatal("a set ID with .. must fail")
	}
	for _, f := range []string{"a/b.dump", "a" + string(rune(92)) + "b", "..", "x..y", ""} {
		if _, err := prod.objectKey(id, f); err == nil || !strings.Contains(err.Error(), "not valid") {
			t.Fatalf("file %q: err %v", f, err)
		}
	}
	if p := prod.base(); p != "prod/" {
		t.Fatalf("base %q", p)
	}
	if p := empty.base(); p != "" {
		t.Fatalf("base %q", p)
	}
}
