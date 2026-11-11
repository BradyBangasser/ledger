package files

import (
	"errors"
	"io"
	"strings"
	"testing"
)

func TestDisk(t *testing.T) {
	d := Disk{Dir: t.TempDir()}
	ctx := t.Context()
	key := NewKey("clients/abc")
	if !strings.HasPrefix(key, "clients/abc/") || len(key) != len("clients/abc/")+32 {
		t.Fatalf("key %q", key)
	}
	if err := d.Put(ctx, key, strings.NewReader("hello")); err != nil {
		t.Fatal(err)
	}
	r, err := d.Open(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r)
	r.Close()
	if string(b) != "hello" {
		t.Fatalf("read %q", b)
	}
	if err := d.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Open(ctx, key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
	if err := d.Delete(ctx, key); err != nil {
		t.Fatal("deleting a missing file should be fine")
	}
	for _, bad := range []string{"../etc/passwd", "a/../../b", ""} {
		if err := d.Put(ctx, bad, strings.NewReader("x")); err == nil {
			t.Errorf("key %q should be rejected", bad)
		}
	}
}
