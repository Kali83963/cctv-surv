// Package secrets encrypts camera credentials at rest (SPEC-008 REQ-008-5, ADR-011).
// AES-256-GCM with a key from CV_SECRET_KEY; the camera ID is bound as additional
// authenticated data, so a ciphertext copied to another camera row does not decrypt.
package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

// ErrNoKey means no key is configured: credentials must be refused, never stored in plaintext.
var ErrNoKey = errors.New("no CV_SECRET_KEY configured: camera credentials cannot be stored")

// EnvKey is the environment variable holding the base64 32-byte key.
const EnvKey = "CV_SECRET_KEY"

// Box seals and opens camera credentials. A nil *Box has no key.
type Box struct{ aead cipher.AEAD }

// New creates a box from a 32-byte key.
func New(key []byte) (*Box, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("secret key must be 32 bytes, got %d", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

// FromEnv reads CV_SECRET_KEY. It returns (nil, nil) when the variable is unset.
func FromEnv() (*Box, error) {
	v := os.Getenv(EnvKey)
	if v == "" {
		return nil, nil
	}
	key, err := base64.StdEncoding.DecodeString(v)
	if err != nil {
		return nil, fmt.Errorf("%s is not valid base64", EnvKey)
	}
	return New(key)
}

// Credentials are a camera's username and password.
type Credentials struct {
	Username string `json:"u"`
	Password string `json:"p"`
}

// Seal encrypts credentials for a camera.
func (b *Box) Seal(cameraID string, c Credentials) (ciphertext, nonce []byte, err error) {
	if b == nil {
		return nil, nil, ErrNoKey
	}
	plain, err := json.Marshal(c)
	if err != nil {
		return nil, nil, err
	}
	nonce = make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, nil, err
	}
	return b.aead.Seal(nil, nonce, plain, []byte(cameraID)), nonce, nil
}

// Open decrypts credentials sealed for cameraID.
func (b *Box) Open(cameraID string, ciphertext, nonce []byte) (Credentials, error) {
	var c Credentials
	if b == nil {
		return c, ErrNoKey
	}
	if len(nonce) != b.aead.NonceSize() {
		return c, errors.New("bad nonce")
	}
	plain, err := b.aead.Open(nil, nonce, ciphertext, []byte(cameraID))
	if err != nil {
		return c, errors.New("credentials do not decrypt (wrong key or camera)")
	}
	err = json.Unmarshal(plain, &c)
	return c, err
}

// SealBytes encrypts arbitrary data bound to aad (SPEC-013: session tokens, bound to the cookie).
func (b *Box) SealBytes(aad, plain []byte) (ciphertext, nonce []byte, err error) {
	if b == nil {
		return nil, nil, ErrNoKey
	}
	nonce = make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, nil, err
	}
	return b.aead.Seal(nil, nonce, plain, aad), nonce, nil
}

// OpenBytes decrypts data sealed with SealBytes for the same aad.
func (b *Box) OpenBytes(aad, ciphertext, nonce []byte) ([]byte, error) {
	if b == nil {
		return nil, ErrNoKey
	}
	if len(nonce) != b.aead.NonceSize() {
		return nil, errors.New("bad nonce")
	}
	plain, err := b.aead.Open(nil, nonce, ciphertext, aad)
	if err != nil {
		return nil, errors.New("data does not decrypt (wrong key or binding)")
	}
	return plain, nil
}
