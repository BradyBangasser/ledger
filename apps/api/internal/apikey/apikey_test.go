package apikey

import (
	"slices"
	"strings"
	"testing"
)

func TestGenerate(t *testing.T) {
	k1, d1 := Generate()
	k2, _ := Generate()
	if !strings.HasPrefix(k1, KeyPrefix) || len(k1) != len(KeyPrefix)+43 {
		t.Fatalf("unexpected key shape %q", k1)
	}
	if k1 == k2 {
		t.Fatal("keys should be unique")
	}
	if !strings.HasPrefix(k1, d1) || len(d1) != 12 {
		t.Fatalf("display prefix %q not a 12-char prefix of key", d1)
	}
	if Hash(k1) != Hash(k1) || Hash(k1) == Hash(k2) {
		t.Fatal("hash must be deterministic and distinct")
	}
}

func TestNormalize(t *testing.T) {
	got, err := Normalize([]string{"invoices:write", "clients:read", "invoices:write"})
	if err != nil || !slices.Equal(got, []string{"clients:read", "invoices:write"}) {
		t.Fatalf("got %v, %v", got, err)
	}
	if _, err := Normalize(nil); err == nil {
		t.Fatal("empty scopes should be rejected")
	}
	if _, err := Normalize([]string{"admin"}); err == nil {
		t.Fatal("unknown scope should be rejected")
	}
}
