// Package crypto is the port of the encryption of dump files (decision D1 of
// plan 002).
package crypto

import "io"

// Encrypter encrypts a stream for a fixed list of recipients. It needs only
// public keys.
type Encrypter interface {
	// Recipients returns the public keys of the recipients as text.
	Recipients() []string
	// Encrypt returns a writer that encrypts what it gets and writes the
	// result to w. The caller must close the writer to finish the stream.
	// Close does not close w.
	Encrypt(w io.Writer) (io.WriteCloser, error)
}

// Decrypter decrypts a stream with an identity.
type Decrypter interface {
	// Decrypt reads the header of the stream r and returns a reader of the
	// plain data. It returns an error before the first byte if the identity
	// does not decrypt the header.
	Decrypt(r io.Reader) (io.Reader, error)
}
