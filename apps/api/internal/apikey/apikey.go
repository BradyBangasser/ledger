// Package apikey generates and hashes API keys and defines the scopes a key can hold.
package apikey

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
)

// KeyPrefix starts every API key so it is recognizable in logs and secret scanners.
const KeyPrefix = "ldg_"

// displayLen is how much of a key is stored in the clear and shown in the UI.
const displayLen = len(KeyPrefix) + 8

type Scope struct {
	Name        string
	Description string
}

// Scopes lists every scope a key can be granted, in display order.
var Scopes = []Scope{
	{"clients:read", "Read clients"},
	{"clients:write", "Create and update clients"},
	{"invoices:read", "Read invoices and their payments"},
	{"invoices:write", "Create and void invoices"},
	{"payments:write", "Record manual payments (cash, Venmo, other)"},
}

func Valid(name string) bool {
	return slices.ContainsFunc(Scopes, func(s Scope) bool { return s.Name == name })
}

// Normalize validates, dedupes and sorts scopes. At least one is required.
func Normalize(in []string) ([]string, error) {
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if !Valid(s) {
			return nil, fmt.Errorf("unknown scope %q", s)
		}
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("pick at least one scope")
	}
	slices.Sort(out)
	return out, nil
}

// Generate returns a new plaintext key and the short prefix that is safe to store and display.
func Generate() (key, display string) {
	key = KeyPrefix + randomString(32)
	return key, key[:displayLen]
}

// Hash is what gets stored and looked up. Keys are 256-bit random, so a plain SHA-256 is sufficient.
func Hash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// GenerateWebhookSecret returns the secret ledger signs outbound webhooks with.
func GenerateWebhookSecret() string {
	return "whsec_" + randomString(32)
}

func randomString(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // crypto/rand.Read never returns an error
	return base64.RawURLEncoding.EncodeToString(b)
}
