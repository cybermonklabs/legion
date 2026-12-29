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

// TestTheBlockHistoryViewReadsWithItsCallersRights: the catalog records security_invoker on
// document_block_history, and a role that may read the view is refused its rows until it may read
// document_block_texts too, so the view gives no caller a text the table would refuse it.
func TestTheBlockHistoryViewReadsWithItsCallersRights(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	var invoker bool
	if err := store.Pool.QueryRow(ctx, `
		select coalesce((select option_value::boolean from pg_options_to_table(reloptions) where option_name = 'security_invoker'), false)
		from pg_class where oid = 'public.document_block_history'::regclass`).Scan(&invoker); err != nil {
		t.Fatalf("read the options of document_block_history: %v", err)
	}
	if !invoker {
		t.Error("document_block_history has no security_invoker, so it reads with its owner's rights")
	}

	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	reader := pgx.Identifier{"block_history_reader_" + uuid.NewString()}.Sanitize()
	for _, statement := range []string{
		"create role " + reader,
		"grant usage on schema public to " + reader,
		"grant select on document_block_history to " + reader,
		"grant " + reader + " to current_user",
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	read := func() error {
		attempt, err := tx.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the read: %v", err)
		}
		defer func() { _ = attempt.Rollback(ctx) }()
		if _, err := attempt.Exec(ctx, "set local role "+reader); err != nil {
			t.Fatalf("take the reader's role: %v", err)
		}
		_, err = attempt.Exec(ctx, "select text from document_block_history")
		return err
	}
	var refused *pgconn.PgError
	if err := read(); !errors.As(err, &refused) || refused.Code != pgerrcode.InsufficientPrivilege {
		t.Errorf("a role with no right to document_block_texts read the view: %v, want insufficient_privilege", err)
	}
	if _, err := tx.Exec(ctx, "grant select on document_block_texts to "+reader); err != nil {
		t.Fatalf("grant the table: %v", err)
	}
	if err := read(); err != nil {
		t.Errorf("a role that may read both was refused: %v", err)
	}
}
