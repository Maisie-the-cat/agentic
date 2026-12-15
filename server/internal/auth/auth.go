// Package auth handles API token generation and verification.
// Only the SHA-256 hash of a token is ever stored.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
)

// Generate returns a new random token (48 hex chars, 192 bits).
func Generate() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// Hash returns the hex SHA-256 of a token.
func Hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Verify compares a presented token against a stored hex hash in
// constant time (over the hash bytes).
func Verify(presented, storedHashHex string) bool {
	if presented == "" || storedHashHex == "" {
		return false
	}
	stored, err := hex.DecodeString(storedHashHex)
	if err != nil || len(stored) != sha256.Size {
		return false
	}
	sum := sha256.Sum256([]byte(presented))
	return subtle.ConstantTimeCompare(sum[:], stored) == 1
}

// RandomName returns a random hex string of n bytes, for photo filenames.
func RandomName(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("random: %w", err)
	}
	return hex.EncodeToString(b), nil
}
