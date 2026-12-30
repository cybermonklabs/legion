package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestBlockTextRangeMigrationsCanBeReversedWithoutLosingText(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTestStore(t)
	artifact := blockRangeDocument(t, s, "original")
	markBlockRange(t, s, artifact, "block", "original", "")
	run := func(version int) error {
		t.Helper()
		for _, migration := range shippedMigrations(t) {
			if migration.Version == version {
				return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
					_, err := tx.Exec(ctx, migration.Down)
					return err
				})
			}
		}
		t.Fatalf("migration %d is missing", version)
		return nil
	}
	if err := run(20261229071436); err != nil {
		t.Fatalf("reverse validation: %v", err)
	}
	for _, constraint := range []string{"document_block_texts_shortened_version_fkey", "document_block_texts_shortening_complete"} {
		var valid bool
		if err := s.Pool.QueryRow(ctx, `select convalidated from pg_constraint
			where conrelid = 'document_block_texts'::regclass and conname = $1`, constraint).Scan(&valid); err != nil || valid {
			t.Fatalf("reverse validation of %s: valid=%v, err=%v", constraint, valid, err)
		}
	}
	if err := run(20261229071435); err != nil {
		t.Fatalf("reverse key creation: %v", err)
	}
	if err := run(20261229071434); err == nil {
		t.Fatal("range rollback accepted a shortened row")
	}
	if _, err := s.Pool.Exec(ctx, `update document_block_texts b set kept_text = h.text
		from document_block_history h where b.artifact_id = h.artifact_id and b.block_id = h.block_id
		and b.version = h.version and b.artifact_id = $1`, artifact); err != nil {
		t.Fatal(err)
	}
	if err := run(20261229071434); err != nil {
		t.Fatalf("reverse ranges after restoration: %v", err)
	}
	if err := run(20261229071433); err != nil {
		t.Fatalf("reverse the rename: %v", err)
	}
	var value string
	if err := s.Pool.QueryRow(ctx, `select text from document_block_texts where artifact_id = $1`, artifact).Scan(&value); err != nil || value != "original" {
		t.Errorf("restored text = %q, %v", value, err)
	}
	if _, err := s.Pool.Exec(context.Background(), `insert into document_block_text_store
		(artifact_id, block_id, version, kept_text) values ($1, 'after', 2, 'after rollback')`, artifact); err != nil {
		t.Errorf("previous writer after rollback: %v", err)
	}
}
