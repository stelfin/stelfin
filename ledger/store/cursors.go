package store

import (
	"context"
	"fmt"
	"time"
)

// IngestionCursor is how far one ingestion stream has been read.
type IngestionCursor struct {
	Stream    string
	Cursor    string
	UpdatedAt time.Time
}

// IngestionCursors lists every stream's cursor, by stream name.
func (s *Store) IngestionCursors(ctx context.Context) ([]IngestionCursor, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT stream, cursor, updated_at FROM ingestion_cursors ORDER BY stream`)
	if err != nil {
		return nil, fmt.Errorf("store: list ingestion cursors: %w", err)
	}
	defer rows.Close()

	var out []IngestionCursor
	for rows.Next() {
		var c IngestionCursor
		if err := rows.Scan(&c.Stream, &c.Cursor, &c.UpdatedAt); err != nil {
			return nil, fmt.Errorf("store: scan ingestion cursor: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
