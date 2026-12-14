package safety

import (
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"io"
	"os"
)

// NewHash returns the hash used for content checks (SHA-256).
func NewHash() hash.Hash { return sha256.New() }

// Sum formats a hash for storing and comparing.
func Sum(h hash.Hash) string { return hex.EncodeToString(h.Sum(nil)) }

// HashFile returns the SHA-256 of the file's contents.
func HashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := NewHash()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return Sum(h), nil
}
