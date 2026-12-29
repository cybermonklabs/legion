package store

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestTheBlockTextViewsHaveTheirCallersRights(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	for _, c := range []struct{ view, right, statement string }{
		{"document_block_history", "select", "select text from document_block_history"},
		{"document_block_text_store", "select", "select kept_text from document_block_text_store"},
		{"document_block_text_store", "update", "update document_block_text_store set kept_text = ''"},
		{"document_block_text_store", "delete", "delete from document_block_text_store"},
		{"document_block_text_store", "insert", "insert into document_block_text_store (artifact_id, block_id, version, kept_text) select gen_random_uuid(), 'block', 1, 'Text' where false"},
	} {
		t.Run(c.right+" on "+c.view, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			tx, err := store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			caller := pgx.Identifier{"block_text_caller_" + uuid.NewString()}.Sanitize()
			for _, statement := range []string{
				"create role " + caller,
				"grant usage on schema public to " + caller,
				"grant " + c.right + " on " + c.view + " to " + caller,
				"grant " + caller + " to current_user",
			} {
				if _, err := tx.Exec(ctx, statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			ask := func() error {
				attempt, err := tx.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the statement: %v", err)
				}
				defer func() { _ = attempt.Rollback(ctx) }()
				if _, err := attempt.Exec(ctx, "set local role "+caller); err != nil {
					t.Fatalf("take the caller's role: %v", err)
				}
				_, err = attempt.Exec(ctx, c.statement)
				return err
			}
			var refused *pgconn.PgError
			if err := ask(); !errors.As(err, &refused) || refused.Code != pgerrcode.InsufficientPrivilege {
				t.Errorf("a role with no right to document_block_texts ran %q: %v, want insufficient_privilege", c.statement, err)
			}
			if _, err := tx.Exec(ctx, "grant "+c.right+" on document_block_texts to "+caller); err != nil {
				t.Fatalf("grant the table: %v", err)
			}
			if err := ask(); err != nil {
				t.Errorf("a role with the right to both was refused %q: %v", c.statement, err)
			}
		})
	}
}
