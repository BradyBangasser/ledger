package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Relation is a connection from one client's point of view.
type Relation struct {
	ID        string
	Other     RelatedClient
	Label     string // what Other is to this client, e.g. "Employer"
	CreatedAt time.Time
}

type RelatedClient struct {
	ID   string
	Name string
	Kind string
}

// ListRelations returns everyone connected to a client, labeled from that client's side.
func (s *Store) ListRelations(ctx context.Context, clientID string) ([]Relation, error) {
	if !validID(clientID) {
		return nil, ErrNotFound
	}
	rows, err := s.pool.Query(ctx, `
		SELECT r.id, o.id, o.name, o.kind,
		       CASE WHEN r.client_id = $1 THEN r.label ELSE r.reverse_label END,
		       r.created_at
		FROM client_relations r
		JOIN clients o ON o.id = CASE WHEN r.client_id = $1 THEN r.related_id ELSE r.client_id END
		WHERE r.client_id = $1 OR r.related_id = $1
		ORDER BY o.name`, clientID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Relation, error) {
		var rel Relation
		err := r.Scan(&rel.ID, &rel.Other.ID, &rel.Other.Name, &rel.Other.Kind, &rel.Label, &rel.CreatedAt)
		return rel, err
	})
}

// AddRelation connects two clients. label is what related is to client ("Spouse", "Employer");
// reverse is what client is to related, defaulting to label.
func (s *Store) AddRelation(ctx context.Context, clientID, relatedID, label, reverse string) error {
	label, reverse = strings.TrimSpace(label), strings.TrimSpace(reverse)
	switch {
	case !validID(clientID):
		return ErrNotFound
	case !validID(relatedID):
		return invalid("related", "pick who they're related to")
	case clientID == relatedID:
		return invalid("related", "a client can't be related to themselves")
	case label == "":
		return invalid("label", "describe the relationship, e.g. Spouse or Employer")
	case len(label) > 60 || len(reverse) > 60:
		return invalid("label", "relationship labels must be 60 characters or fewer")
	}
	if reverse == "" {
		reverse = label
	}
	var otherName string
	err := s.pool.QueryRow(ctx, `
		WITH ins AS (
			INSERT INTO client_relations (client_id, related_id, label, reverse_label)
			SELECT $1, $2, $3, $4 WHERE EXISTS (SELECT 1 FROM clients WHERE id = $2)
			RETURNING related_id)
		SELECT c.name FROM ins JOIN clients c ON c.id = ins.related_id`,
		clientID, relatedID, label, reverse).Scan(&otherName)
	if err = mapErr(err); err == ErrConflict {
		return invalid("related", "they're already connected; remove the existing relationship first")
	} else if err == ErrNotFound {
		return invalid("related", "pick who they're related to")
	} else if err != nil {
		return err
	}
	return logEvent(ctx, s.pool, logEntry{Action: "relation.added", Summary: fmt.Sprintf("Linked %s (%s)", otherName, label), ClientID: clientID})
}

// DeleteRelation removes a relation, as long as it involves clientID.
func (s *Store) DeleteRelation(ctx context.Context, clientID, relationID string) error {
	if !validID(clientID) {
		return ErrNotFound
	}
	if err := s.execOne(ctx, relationID, `DELETE FROM client_relations WHERE id = $1 AND (client_id = $2 OR related_id = $2)`, clientID); err != nil {
		return err
	}
	return logEvent(ctx, s.pool, logEntry{Action: "relation.removed", Summary: "Removed a relationship", ClientID: clientID})
}

// ---- files ----

type File struct {
	ID          string
	ClientID    string
	Filename    string
	ContentType string
	SizeBytes   int64
	StorageKey  string
	CreatedAt   time.Time
}

const fileColumns = `id, client_id, filename, content_type, size_bytes, storage_key, created_at`

func scanFile(row interface{ Scan(...any) error }) (File, error) {
	var f File
	err := row.Scan(&f.ID, &f.ClientID, &f.Filename, &f.ContentType, &f.SizeBytes, &f.StorageKey, &f.CreatedAt)
	return f, mapErr(err)
}

func (s *Store) AddFile(ctx context.Context, f File) (File, error) {
	if !validID(f.ClientID) {
		return File{}, ErrNotFound
	}
	out, err := scanFile(s.pool.QueryRow(ctx, `
		INSERT INTO client_files (client_id, filename, content_type, size_bytes, storage_key)
		VALUES ($1, $2, $3, $4, $5) RETURNING `+fileColumns,
		f.ClientID, f.Filename, f.ContentType, f.SizeBytes, f.StorageKey))
	if err != nil {
		return out, err
	}
	return out, logEvent(ctx, s.pool, logEntry{Action: "file.uploaded", Summary: "Uploaded " + out.Filename, ClientID: out.ClientID})
}

func (s *Store) ListFiles(ctx context.Context, clientID string) ([]File, error) {
	if !validID(clientID) {
		return nil, ErrNotFound
	}
	rows, err := s.pool.Query(ctx, `SELECT `+fileColumns+` FROM client_files WHERE client_id = $1 ORDER BY created_at DESC`, clientID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (File, error) { return scanFile(r) })
}

func (s *Store) GetFile(ctx context.Context, clientID, fileID string) (File, error) {
	if !validID(clientID) || !validID(fileID) {
		return File{}, ErrNotFound
	}
	return scanFile(s.pool.QueryRow(ctx, `SELECT `+fileColumns+` FROM client_files WHERE id = $1 AND client_id = $2`, fileID, clientID))
}

// DeleteFile removes the record and returns it, so the caller can delete the stored bytes.
func (s *Store) DeleteFile(ctx context.Context, clientID, fileID string) (File, error) {
	if !validID(clientID) || !validID(fileID) {
		return File{}, ErrNotFound
	}
	f, err := scanFile(s.pool.QueryRow(ctx, `DELETE FROM client_files WHERE id = $1 AND client_id = $2 RETURNING `+fileColumns, fileID, clientID))
	if err != nil {
		return f, err
	}
	return f, logEvent(ctx, s.pool, logEntry{Action: "file.deleted", Summary: "Deleted " + f.Filename, ClientID: clientID})
}
