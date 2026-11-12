// Package files stores uploaded file contents. Metadata lives in Postgres; this package only
// moves bytes, so the backend (local disk now, S3 later) can change without touching callers.
package files

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

var ErrNotFound = errors.New("file not found")

// Store is a blob store keyed by opaque strings like "clients/<id>/<random>".
type Store interface {
	Put(ctx context.Context, key string, r io.Reader) error
	Open(ctx context.Context, key string) (io.ReadCloser, error)
	Delete(ctx context.Context, key string) error
}

// NewKey returns a fresh, unguessable key under prefix.
func NewKey(prefix string) string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return strings.TrimSuffix(prefix, "/") + "/" + hex.EncodeToString(b)
}

// Disk stores files under a directory.
type Disk struct{ Dir string }

func (d Disk) path(key string) (string, error) {
	clean := filepath.Clean("/" + key)
	if clean == "/" || strings.Contains(key, "..") {
		return "", fmt.Errorf("invalid file key %q", key)
	}
	return filepath.Join(d.Dir, clean), nil
}

func (d Disk) Put(_ context.Context, key string, r io.Reader) error {
	p, err := d.path(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		return err
	}
	// Write to a temp file and rename, so a failed upload never leaves a partial file.
	tmp, err := os.CreateTemp(filepath.Dir(p), ".upload-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, r); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}

func (d Disk) Open(_ context.Context, key string) (io.ReadCloser, error) {
	p, err := d.path(key)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	return f, err
}

func (d Disk) Delete(_ context.Context, key string) error {
	p, err := d.path(key)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Sniff picks a content type from a file's first bytes rather than trusting the uploader.
func Sniff(name string, head []byte) string {
	if strings.EqualFold(filepath.Ext(name), ".svg") && bytes.Contains(head, []byte("<svg")) {
		return "image/svg+xml"
	}
	if bytes.HasPrefix(bytes.TrimSpace(head), []byte("<svg")) {
		return "image/svg+xml"
	}
	return http.DetectContentType(head)
}
