package agecrypt_test

import (
	"bytes"
	"crypto/rand"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/techorionai/constellation-backup/internal/adapters/agecrypt"
)

type pair struct{ recipient, file string }

func newPair(t *testing.T) pair {
	t.Helper()
	id, rec, err := agecrypt.Generate()
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "id.txt")
	if err := os.WriteFile(file, []byte("# created\n"+id+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return pair{rec, file}
}

func encrypt(t *testing.T, plain []byte, keys ...string) []byte {
	t.Helper()
	enc, err := agecrypt.NewEncrypter(keys)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	w, err := enc.Encrypt(&out)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// P2U3: 10 MiB for 2 recipients. Each identity decrypts the data.
func TestP2U3_RoundTrip(t *testing.T) {
	plain := make([]byte, 10<<20)
	if _, err := rand.Read(plain); err != nil {
		t.Fatal(err)
	}
	a, b := newPair(t), newPair(t)
	enc := encrypt(t, plain, a.recipient, b.recipient)
	if bytes.Contains(enc, plain[:64]) {
		t.Fatal("the output has plain data")
	}
	for _, p := range []pair{a, b} {
		r, err := agecrypt.NewDecrypter(p.file).Decrypt(bytes.NewReader(enc))
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, plain) {
			t.Fatal("the output is not equal to the input")
		}
	}
}

// P2U4: a wrong identity gives an error before the first byte. A changed byte
// gives an error and no output of the changed chunk.
func TestP2U4_WrongKeyAndChangedByte(t *testing.T) {
	plain := bytes.Repeat([]byte("0123456789abcdef"), 16<<10) // 256 KiB, 4 chunks
	good := newPair(t)
	enc := encrypt(t, plain, good.recipient)

	if r, err := agecrypt.NewDecrypter(newPair(t).file).Decrypt(bytes.NewReader(enc)); err == nil || r != nil {
		t.Fatalf("a wrong identity must fail at the header: %v", err)
	}

	changed := append([]byte(nil), enc...)
	changed[len(changed)-5] ^= 0x01 // in the last chunk
	r, err := agecrypt.NewDecrypter(good.file).Decrypt(bytes.NewReader(changed))
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	if err == nil {
		t.Fatal("a changed byte must give an error")
	}
	// The last chunk is 64 KiB. The reader gives no byte of it.
	if len(got) > len(plain)-(64<<10) || !bytes.HasPrefix(plain, got) {
		t.Fatalf("output of %d bytes with the changed chunk", len(got))
	}
}

// P2U12: a recipient that does not parse, and the recipients file.
func TestP2U12_Recipients(t *testing.T) {
	if _, err := agecrypt.NewEncrypter([]string{"nope"}); err == nil {
		t.Fatal("a bad recipient must fail")
	}
	good := newPair(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "recipients.txt")
	write := func(s string) {
		if err := os.WriteFile(file, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("# a comment\n\n" + good.recipient + "\n")
	keys, err := agecrypt.ReadRecipients(file)
	if err != nil || len(keys) != 1 || keys[0] != good.recipient {
		t.Fatalf("keys %v, err %v", keys, err)
	}
	write(good.recipient + "\nnope\n")
	if _, err := agecrypt.ReadRecipients(file); err == nil {
		t.Fatal("a bad line must fail")
	}
	write("# no key\n")
	if _, err := agecrypt.ReadRecipients(file); err == nil {
		t.Fatal("no recipient must fail")
	}
	if _, err := agecrypt.ReadRecipients(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("a missing file must fail")
	}
}

func TestMissingIdentityFile(t *testing.T) {
	d := agecrypt.NewDecrypter(filepath.Join(t.TempDir(), "missing"))
	if _, err := d.Decrypt(bytes.NewReader([]byte("x"))); err == nil {
		t.Fatal("a missing identity file must fail")
	}
}

// R1: a secret key in a recipient list never goes into an error.
func TestR1_SecretKeyNotInError(t *testing.T) {
	id, rec, err := agecrypt.Generate()
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "recipients.txt")
	if err := os.WriteFile(file, []byte(rec+"\n# public key: x\n"+id+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := agecrypt.ReadRecipients(file); err == nil || strings.Contains(err.Error(), id) || !strings.Contains(err.Error(), "line 3") {
		t.Fatalf("error %v", err)
	}
	if _, err := agecrypt.NewEncrypter([]string{rec, id}); err == nil || strings.Contains(err.Error(), id) {
		t.Fatalf("error %v", err)
	}
	if err := agecrypt.ParseRecipient(id); err == nil || strings.Contains(err.Error(), id) {
		t.Fatalf("error %v", err)
	}
}
