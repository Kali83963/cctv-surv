package secrets

import (
	"bytes"
	"encoding/base64"
	"errors"
	"testing"
)

func testBox(t *testing.T) *Box {
	t.Helper()
	b, err := New(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// REQ-008-5: round trip; ciphertext hides the password; bound to the camera ID; fresh nonce each time.
func TestSealOpen(t *testing.T) {
	b := testBox(t)
	in := Credentials{Username: "admin", Password: "s3cret-pass"}
	ct, nonce, err := b.Seal("cam-1", in)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ct, []byte("s3cret-pass")) || bytes.Contains(ct, []byte("admin")) {
		t.Fatal("ciphertext contains plaintext")
	}
	out, err := b.Open("cam-1", ct, nonce)
	if err != nil || out != in {
		t.Fatalf("open: %+v %v", out, err)
	}
	if _, err := b.Open("cam-2", ct, nonce); err == nil {
		t.Fatal("ciphertext opened for a different camera")
	}
	ct2, nonce2, _ := b.Seal("cam-1", in)
	if bytes.Equal(nonce, nonce2) || bytes.Equal(ct, ct2) {
		t.Fatal("nonce reused")
	}
	other, _ := New(bytes.Repeat([]byte{8}, 32))
	if _, err := other.Open("cam-1", ct, nonce); err == nil {
		t.Fatal("opened with the wrong key")
	}
}

// REQ-008-5: without a key, sealing is refused rather than falling back to plaintext.
func TestNoKeyRejects(t *testing.T) {
	var b *Box
	if _, _, err := b.Seal("cam-1", Credentials{Username: "u", Password: "p"}); !errors.Is(err, ErrNoKey) {
		t.Fatalf("want ErrNoKey, got %v", err)
	}
	t.Setenv(EnvKey, "")
	if b, err := FromEnv(); b != nil || err != nil {
		t.Fatalf("unset key: %v %v", b, err)
	}
	t.Setenv(EnvKey, base64.StdEncoding.EncodeToString([]byte("short")))
	if _, err := FromEnv(); err == nil {
		t.Fatal("short key accepted")
	}
	t.Setenv(EnvKey, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32)))
	if b, err := FromEnv(); b == nil || err != nil {
		t.Fatalf("valid key: %v", err)
	}
}
