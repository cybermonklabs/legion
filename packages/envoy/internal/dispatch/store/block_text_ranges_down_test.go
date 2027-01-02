package store

import (
	"context"
	"testing"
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
				return runScript(ctx, s, "begin;\n"+migration.Down+"\ncommit;")
			}
		}
		t.Fatalf("migration %d is missing", version)
		return nil
	}
	if err := run(20270102131500); err != nil {
		t.Fatalf("reverse the function of the walk: %v", err)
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
	refusal := ReadSQLState(run(20261229071434)).PgError()
	if refusal == nil || refusal.Hint == "" {
		t.Fatalf("range rollback with a shortened row: %v, want a refusal that says how to restore it", refusal)
	}
	if _, err := s.Pool.Exec(ctx, refusal.Hint); err != nil {
		t.Fatalf("restore the text with the refusal's own statement: %v", err)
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
