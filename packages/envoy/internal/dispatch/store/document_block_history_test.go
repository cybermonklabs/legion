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

// TestTheBlockTextViewsHaveTheirCallersRights: the catalog records security_invoker on each view of
// document_block_texts, and a role with every right to the view is refused the view's text until it
// has the right to the table too, so no view gives or takes a text that the table would refuse.
func TestTheBlockTextViewsHaveTheirCallersRights(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	for _, c := range []struct{ view, right, statement string }{
		{"document_block_history", "select", "select text from document_block_history"},
		{"document_block_text_store", "select", "select kept_text from document_block_text_store"},
		{"document_block_text_store", "update", "update document_block_text_store set kept_text = ''"},
		{"document_block_text_store", "delete", "delete from document_block_text_store"},
	} {
		t.Run(c.right+" on "+c.view, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			tx, err := store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			var invoker bool
			if err := tx.QueryRow(ctx, `
				select coalesce((select option_value::boolean from pg_options_to_table(reloptions) where option_name = 'security_invoker'), false)
				from pg_class where oid = $1::regclass`, "public."+c.view).Scan(&invoker); err != nil {
				t.Fatalf("read the options of %s: %v", c.view, err)
			}
			if !invoker {
				t.Errorf("%s has no security_invoker, so it has its owner's rights", c.view)
			}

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
