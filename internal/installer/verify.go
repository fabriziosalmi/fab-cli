package installer

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

type VerifyResult struct {
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
	// PublicKeyHex is the key as it was typed. A key read from a file is not
	// repeated, because the file may hold something else: PublicKeySHA256 tells
	// which one it is.
	PublicKeyHex    string `json:"public_key_hex,omitempty"`
	PublicKeySHA256 string `json:"public_key_sha256"`
	Valid           bool   `json:"valid"`
	Status          string `json:"status"` // VALID, FAILED
}

const (
	maxKeyBytes      = 64 << 10
	maxArtifactBytes = 1 << 30 // Ed25519 needs all of it in memory
)

// readFileConfined reads a regular file of at most limit bytes. A pipe or a device
// would keep the caller waiting, so the open does not block either.
func readFileConfined(path string, limit int64) ([]byte, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(filepath.Dir(abs))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.OpenFile(filepath.Base(abs), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err == nil && int64(len(b)) > limit {
		return nil, fmt.Errorf("%s is over the limit of %d bytes", path, limit)
	}
	return b, err
}

// ParseEd25519PublicKey accepts a 64-char hex string, a base64 string, or a
// path to a file containing raw 32 bytes / hex / base64.
func ParseEd25519PublicKey(input string) (ed25519.PublicKey, error) {
	s := strings.TrimSpace(input)
	if s == "" {
		return nil, errors.New("public key is empty")
	}
	if b, ok := decodeKeyOrSig(s, ed25519.PublicKeySize); ok {
		return ed25519.PublicKey(b), nil
	}
	fileBytes, err := readFileConfined(s, maxKeyBytes)
	if err != nil {
		return nil, fmt.Errorf("invalid Ed25519 public key (not hex/base64 and unreadable as file): %w", err)
	}
	if len(fileBytes) == ed25519.PublicKeySize {
		return ed25519.PublicKey(fileBytes), nil
	}
	if b, ok := decodeKeyOrSig(strings.TrimSpace(string(fileBytes)), ed25519.PublicKeySize); ok {
		return ed25519.PublicKey(b), nil
	}
	return nil, fmt.Errorf("public key file %q does not contain a valid %d-byte Ed25519 key", s, ed25519.PublicKeySize)
}

// ParseEd25519Signature accepts a 128-char hex string, a base64 string, or raw
// signature bytes.
func ParseEd25519SignatureBytes(raw []byte) ([]byte, error) {
	if len(raw) == ed25519.SignatureSize {
		return raw, nil
	}
	if b, ok := decodeKeyOrSig(strings.TrimSpace(string(raw)), ed25519.SignatureSize); ok {
		return b, nil
	}
	return nil, fmt.Errorf("invalid Ed25519 signature (expected %d raw bytes, 128 hex chars, or base64)", ed25519.SignatureSize)
}

// ParseEd25519Signature accepts a hex/base64 signature string or a path to a signature file.
func ParseEd25519Signature(input string) ([]byte, error) {
	s := strings.TrimSpace(input)
	if s == "" {
		return nil, errors.New("signature is empty")
	}
	if b, ok := decodeKeyOrSig(s, ed25519.SignatureSize); ok {
		return b, nil
	}
	fileBytes, err := readFileConfined(s, maxKeyBytes)
	if err != nil {
		return nil, fmt.Errorf("read signature %q: %w", s, err)
	}
	return ParseEd25519SignatureBytes(fileBytes)
}

func decodeKeyOrSig(s string, wantLen int) ([]byte, bool) {
	if len(s) == wantLen*2 {
		if b, err := hex.DecodeString(s); err == nil && len(b) == wantLen {
			return b, true
		}
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil && len(b) == wantLen {
		return b, true
	}
	if b, err := base64.RawStdEncoding.DecodeString(s); err == nil && len(b) == wantLen {
		return b, true
	}
	return nil, false
}

// VerifyBytesEd25519 verifies payload against an Ed25519 signature and public key.
func VerifyBytesEd25519(payload, sig []byte, pub ed25519.PublicKey) bool {
	if len(pub) != ed25519.PublicKeySize || len(sig) != ed25519.SignatureSize {
		return false
	}
	return ed25519.Verify(pub, payload, sig)
}

// VerifyFileEd25519 performs offline Ed25519 signature + SHA256 verification of a local file.
func VerifyFileEd25519(filePath, sigInput, pubKeyInput string) (*VerifyResult, error) {
	pub, err := ParseEd25519PublicKey(pubKeyInput)
	if err != nil {
		return nil, err
	}
	sig, err := ParseEd25519Signature(sigInput)
	if err != nil {
		return nil, err
	}
	payload, err := readFileConfined(filePath, maxArtifactBytes)
	if err != nil {
		return nil, fmt.Errorf("read artifact %q: %w", filePath, err)
	}
	sum := sha256.Sum256(payload)
	valid := VerifyBytesEd25519(payload, sig, pub)
	status := "FAILED"
	if valid {
		status = "VALID"
	}
	keySum := sha256.Sum256(pub)
	res := &VerifyResult{
		File:            filePath,
		SHA256:          hex.EncodeToString(sum[:]),
		PublicKeySHA256: hex.EncodeToString(keySum[:]),
		Valid:           valid,
		Status:          status,
	}
	if _, typed := decodeKeyOrSig(strings.TrimSpace(pubKeyInput), ed25519.PublicKeySize); typed {
		res.PublicKeyHex = hex.EncodeToString(pub)
	}
	return res, nil
}
