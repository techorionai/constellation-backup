package commands_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/techorionai/constellation-backup/internal/adapters/agecrypt"
	"github.com/techorionai/constellation-backup/internal/app/commands"
	"github.com/techorionai/constellation-backup/internal/domain"
)

// key is an age key pair for a test.
type key struct{ recipient, file string }

func newKey(t *testing.T) key {
	t.Helper()
	id, rec, err := agecrypt.Generate()
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "id.txt")
	if err := os.WriteFile(file, []byte(id+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return key{recipient: rec, file: file}
}

func (e *env) createEncrypted(t *testing.T, k key, names ...string) domain.Manifest {
	t.Helper()
	enc, err := agecrypt.NewEncrypter([]string{k.recipient})
	if err != nil {
		t.Fatal(err)
	}
	c := e.create(7, false)
	c.Encrypter = enc
	res, err := c.Execute(context.Background(), commands.CreateRequest{Databases: names})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		e.cat.DBs[n].Properties.Locale = "orig"
	}
	e.cat.Ops = nil
	return res.Manifest
}

// P2U6: a set without encryption on a target that needs encryption is an error
// with exit code 2. With allowUnencrypted, the set has no encryption.
func TestP2U6_RequireEncryption(t *testing.T) {
	e := newEnv(t, "aa")
	c := e.create(7, false)
	c.Config.RequireEncryption = true
	_, err := c.Execute(context.Background(), commands.CreateRequest{Databases: []string{"aa"}})
	if !errors.Is(err, domain.ErrUsage) || !strings.Contains(err.Error(), "encryption") {
		t.Fatalf("err = %v", err)
	}
	if len(e.tgt.Files) != 0 {
		t.Fatal("a file was written")
	}

	// RequireEncryption is false when allowUnencrypted is true.
	c = e.create(7, false)
	res, err := c.Execute(context.Background(), commands.CreateRequest{Databases: []string{"aa"}})
	if err != nil {
		t.Fatal(err)
	}
	d := res.Manifest.Databases[0]
	if d.Encrypted || d.File != "aa.dump" || res.Manifest.FormatVersion != domain.FormatVersion {
		t.Fatalf("entry %+v, version %d", d, res.Manifest.FormatVersion)
	}
}

// P2U6: a backup with recipients writes an encrypted file. The size and the hash
// are the values of the stored bytes, and the manifest has format version 2.
func TestP2U6_EncryptedBackup(t *testing.T) {
	e := newEnv(t, "aa")
	k := newKey(t)
	m := e.createEncrypted(t, k, "aa")
	d := m.Databases[0]
	if !d.Encrypted || d.File != "aa.dump.age" || len(d.Recipients) != 1 || d.Recipients[0] != k.recipient {
		t.Fatalf("entry %+v", d)
	}
	if m.FormatVersion != domain.FormatVersionEncrypted {
		t.Fatalf("format version %d", m.FormatVersion)
	}
	stored := e.tgt.Files[m.ID]["aa.dump.age"]
	if int64(len(stored)) != d.Size || strings.Contains(string(stored), "dump of aa") {
		t.Fatalf("stored %d bytes, size %d", len(stored), d.Size)
	}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
}

// P2U7: the restore of encrypted sets.
func TestP2U7_RestoreEncrypted(t *testing.T) {
	ctx := context.Background()
	req := commands.RestoreRequest{All: true}
	noWork := func(t *testing.T, e *env) {
		t.Helper()
		if e.cat.HasPrefix("create ") || e.hasRename() {
			t.Fatalf("a restore started: %v", e.cat.Ops)
		}
	}

	t.Run("a no identity", func(t *testing.T) {
		e := newEnv(t, "aa")
		m := e.createEncrypted(t, newKey(t), "aa")
		_, err := e.restore().Execute(ctx, req)
		want := "set " + string(m.ID) + " is encrypted, give --identity-file"
		if !errors.Is(err, domain.ErrUsage) || !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %v", err)
		}
		noWork(t, e)
	})

	t.Run("b wrong identity", func(t *testing.T) {
		e := newEnv(t, "aa")
		e.createEncrypted(t, newKey(t), "aa")
		r := e.restore()
		r.Decrypter = agecrypt.NewDecrypter(newKey(t).file)
		_, err := r.Execute(ctx, req)
		if err == nil || ExitIsSpecial(err) {
			t.Fatalf("err = %v", err)
		}
		noWork(t, e)
	})

	t.Run("c header of the second entry", func(t *testing.T) {
		e := newEnv(t, "aa", "bb", "cc")
		k := newKey(t)
		m := e.createEncrypted(t, k, "aa", "bb", "cc")
		// The second file is encrypted for another key.
		other, err := agecrypt.NewEncrypter([]string{newKey(t).recipient})
		if err != nil {
			t.Fatal(err)
		}
		var buf strings.Builder
		w, _ := other.Encrypt(&buf)
		_, _ = w.Write([]byte("dump of bb"))
		_ = w.Close()
		e.tgt.Files[m.ID]["bb.dump.age"] = []byte(buf.String())
		r := e.restore()
		r.Decrypter = agecrypt.NewDecrypter(k.file)
		_, err = r.Execute(ctx, req)
		if err == nil || ExitIsSpecial(err) {
			t.Fatalf("err = %v", err)
		}
		noWork(t, e)
		for _, n := range []string{"aa", "bb", "cc"} {
			if e.cat.DBs[n+"__restore"] != nil {
				t.Fatalf("%s__restore exists", n)
			}
		}
	})

	t.Run("d changed byte of the third entry", func(t *testing.T) {
		e := newEnv(t, "aa", "bb", "cc")
		k := newKey(t)
		m := e.createEncrypted(t, k, "aa", "bb", "cc")
		f := e.tgt.Files[m.ID]["cc.dump.age"]
		f[len(f)-1] ^= 0xff
		r := e.restore()
		r.Decrypter = agecrypt.NewDecrypter(k.file)
		_, err := r.Execute(ctx, req)
		if err == nil || ExitIsSpecial(err) {
			t.Fatalf("err = %v", err)
		}
		if e.hasRename() || e.cat.HasPrefix("allow ") {
			t.Fatalf("a current database changed: %v", e.cat.Ops)
		}
		for _, n := range []string{"aa", "bb", "cc"} {
			if e.cat.DBs[n+"__restore"] != nil {
				t.Fatalf("%s__restore exists: %v", n, e.cat.Ops)
			}
			if !e.cat.Has("drop " + n + "__restore") {
				t.Fatalf("%s__restore was not dropped: %v", n, e.cat.Ops)
			}
			if e.cat.DBs[n].Properties.Locale != "orig" {
				t.Fatalf("database %s changed", n)
			}
		}
	})

	t.Run("e good identity", func(t *testing.T) {
		e := newEnv(t, "aa", "bb")
		k := newKey(t)
		e.createEncrypted(t, k, "aa", "bb")
		r := e.restore()
		r.Decrypter = agecrypt.NewDecrypter(k.file)
		if _, err := r.Execute(ctx, req); err != nil {
			t.Fatal(err)
		}
		if got := string(e.dump.Restored["aa__restore"]); got != "dump of aa" {
			t.Fatalf("restored %q", got)
		}
	})
}
