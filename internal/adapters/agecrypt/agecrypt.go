// Package agecrypt is the encryption adapter. It uses age with X25519
// recipients (decision D1 of plan 002).
package agecrypt

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"filippo.io/age"

	"github.com/techorionai/constellation-backup/internal/ports/crypto"
)

// errNotRecipient is the error for a value that is not an age public key. It
// has a fixed text. The error of age has the full input, and the input can be a
// secret key.
var errNotRecipient = errors.New("not an age public key")

// ParseRecipient checks one public key. The error never has the input.
func ParseRecipient(s string) error {
	if _, err := age.ParseX25519Recipient(strings.TrimSpace(s)); err != nil {
		return errNotRecipient
	}
	return nil
}

// ReadRecipients reads public keys from a file. A line that is empty or starts
// with # is ignored.
func ReadRecipients(path string) ([]string, error) {
	f, err := os.Open(path) //nolint:gosec // The operator sets the path.
	if err != nil {
		return nil, fmt.Errorf("read the recipients file: %w", err)
	}
	defer f.Close() //nolint:errcheck // A read-only file.
	var out []string
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if err := ParseRecipient(line); err != nil {
			return nil, fmt.Errorf("recipients file line %d: %w", n, err)
		}
		out = append(out, line)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read the recipients file: %w", err)
	}
	if len(out) == 0 {
		return nil, errors.New("the recipients file has no recipient")
	}
	return out, nil
}

// Encrypter encrypts for a list of recipients.
type Encrypter struct {
	keys       []string
	recipients []age.Recipient
}

var _ crypto.Encrypter = (*Encrypter)(nil)

// NewEncrypter makes an encrypter from public keys.
func NewEncrypter(keys []string) (*Encrypter, error) {
	if len(keys) == 0 {
		return nil, errors.New("no recipient")
	}
	e := &Encrypter{}
	for _, k := range keys {
		k = strings.TrimSpace(k)
		r, err := age.ParseX25519Recipient(k)
		if err != nil {
			return nil, fmt.Errorf("recipient %d: %w", len(e.keys)+1, errNotRecipient)
		}
		e.keys = append(e.keys, k)
		e.recipients = append(e.recipients, r)
	}
	return e, nil
}

// Recipients returns the public keys.
func (e *Encrypter) Recipients() []string { return append([]string(nil), e.keys...) }

// Encrypt returns a writer that encrypts to w.
func (e *Encrypter) Encrypt(w io.Writer) (io.WriteCloser, error) {
	return age.Encrypt(w, e.recipients...)
}

// Decrypter decrypts with the identities of a file. It reads the file when the
// first stream needs it.
type Decrypter struct {
	path string

	once sync.Once
	ids  []age.Identity
	err  error
}

var _ crypto.Decrypter = (*Decrypter)(nil)

// NewDecrypter makes a decrypter for the identity file at path.
func NewDecrypter(path string) *Decrypter { return &Decrypter{path: path} }

func (d *Decrypter) load() ([]age.Identity, error) {
	d.once.Do(func() {
		f, err := os.Open(d.path) //nolint:gosec // The operator sets the path.
		if err != nil {
			d.err = fmt.Errorf("read the identity file: %w", err)
			return
		}
		defer f.Close() //nolint:errcheck // A read-only file.
		ids, err := age.ParseIdentities(f)
		if err != nil {
			d.err = fmt.Errorf("read the identity file: %w", err)
			return
		}
		d.ids = ids
	})
	return d.ids, d.err
}

// Decrypt reads the header of r and returns the reader of the plain data.
func (d *Decrypter) Decrypt(r io.Reader) (io.Reader, error) {
	ids, err := d.load()
	if err != nil {
		return nil, err
	}
	return age.Decrypt(r, ids...)
}

// Generate makes a new X25519 identity. It returns the identity text and the
// recipient text.
func Generate() (identity, recipient string, err error) {
	id, err := age.GenerateX25519Identity()
	if err != nil {
		return "", "", err
	}
	return id.String(), id.Recipient().String(), nil
}
