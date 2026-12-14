package installer

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestVerifyFileEd25519ValidAndBreakTests(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub2, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	artifact := filepath.Join(dir, "release.tar.gz")
	sigFile := filepath.Join(dir, "release.tar.gz.sig")
	payload := []byte("deterministic signed artifact payload")
	sig := ed25519.Sign(priv, payload)

	if err := os.WriteFile(artifact, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sigFile, []byte(hex.EncodeToString(sig)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Valid signature.
	res, err := VerifyFileEd25519(artifact, sigFile, hex.EncodeToString(pub))
	if err != nil {
		t.Fatalf("VerifyFileEd25519 failed: %v", err)
	}
	if !res.Valid || res.Status != "VALID" {
		t.Fatalf("expected VALID, got %+v", res)
	}

	// 2. Break-test: wrong public key must fail closed.
	resWrongKey, err := VerifyFileEd25519(artifact, sigFile, hex.EncodeToString(pub2))
	if err != nil {
		t.Fatalf("unexpected error on wrong key: %v", err)
	}
	if resWrongKey.Valid || resWrongKey.Status != "FAILED" {
		t.Fatalf("expected FAILED with wrong public key, got %+v", resWrongKey)
	}

	// 3. Break-test: 1-byte tampered artifact must fail closed.
	tampered := append([]byte(nil), payload...)
	tampered[0] ^= 0xff
	if err := os.WriteFile(artifact, tampered, 0o600); err != nil {
		t.Fatal(err)
	}
	resTampered, err := VerifyFileEd25519(artifact, sigFile, hex.EncodeToString(pub))
	if err != nil {
		t.Fatalf("unexpected error on tampered file: %v", err)
	}
	if resTampered.Valid || resTampered.Status != "FAILED" {
		t.Fatalf("expected FAILED on 1-byte tamper, got %+v", resTampered)
	}
}
