// Package catalog stores providers and models added at runtime (from the
// console or the admin API) in Postgres. Provider keys are encrypted with
// AES-256-GCM under server.secret_key, which never enters the database.
package catalog

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"errors"
)

const sealVersion = 1

// Sealer encrypts and decrypts provider keys.
type Sealer struct{ aead cipher.AEAD }

// NewSealer derives the encryption key from server.secret_key.
func NewSealer(secret string) (*Sealer, error) {
	if len(secret) < 32 {
		return nil, errors.New("catalog: secret key must be at least 32 characters")
	}
	k := sha256.Sum256([]byte("roundhouse provider keys v1\x00" + secret))
	block, err := aes.NewCipher(k[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Sealer{aead: aead}, nil
}

// Seal encrypts plain, bound to ad (the provider and key label), so a
// ciphertext copied to another row does not decrypt.
func (s *Sealer) Seal(plain []byte, ad string) ([]byte, error) {
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	out := append([]byte{sealVersion}, nonce...)
	return s.aead.Seal(out, nonce, plain, []byte(ad)), nil
}

// Open decrypts what Seal produced.
func (s *Sealer) Open(b []byte, ad string) ([]byte, error) {
	n := s.aead.NonceSize()
	if len(b) < 1+n || b[0] != sealVersion {
		return nil, errors.New("catalog: unknown key format")
	}
	plain, err := s.aead.Open(nil, b[1:1+n], b[1+n:], []byte(ad))
	if err != nil {
		return nil, errors.New("catalog: a provider key could not be decrypted (was server.secret_key changed?)")
	}
	return plain, nil
}

// Hint is the part of a key shown in the console: the first three and the
// last four characters.
func Hint(key string) string {
	if len(key) < 12 {
		return "..." + key[max(0, len(key)-2):]
	}
	return key[:3] + "..." + key[len(key)-4:]
}
