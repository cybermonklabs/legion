package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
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
			if err := ask(); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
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

func TestABlockTextWrittenThroughTheViewMeetsItsCallersRowPolicy(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openTestStore(t)
	hidden := blockRangeDocument(t, store, "a document that the caller may not see")
	shown := seedVersionCountArtifact(t, ctx, store, "RANGE", "RANGE-1", "shown", "doc", false)
	for _, artifact := range []string{hidden, shown} {
		execFixture(t, ctx, store, "the first text", `insert into document_block_text_store (artifact_id, block_id, version, kept_text)
			values ($1, 'block', 1, 'first')`, artifact)
	}
	const texts = `select coalesce(string_agg(version || '=' || coalesce(kept_text, 'removed'), ' ' order by version), 'none')
		from document_block_texts where artifact_id = $1`
	const save = `insert into document_block_text_store (artifact_id, block_id, version, kept_text) values ($1, 'block', 1, 'second')
		on conflict (artifact_id, block_id, version) do update set kept_text = excluded.kept_text`
	for _, invoker := range []bool{true, false} {
		for _, c := range []struct{ name, statement, unguarded string }{
			{"update", `update document_block_text_store set kept_text = 'second' where artifact_id = $1`, "1=second"},
			{"delete", `delete from document_block_text_store where artifact_id = $1`, "none"},
			{"insert", `insert into document_block_text_store (artifact_id, block_id, version, kept_text) values ($1, 'block', 2, 'second')`, "1=first 2=second"},
			{"save", save, "1=second"},
		} {
			t.Run(fmt.Sprintf("%s with security_invoker %t", c.name, invoker), func(t *testing.T) {
				tx := readerTx(t, store)
				caller := pgx.Identifier{"block_text_caller_" + uuid.NewString()}.Sanitize()
				for _, statement := range []string{
					"create role " + caller,
					"grant usage on schema public to " + caller,
					"grant select, insert, update, delete on document_block_texts, document_block_text_store to " + caller,
					"grant " + caller + " to current_user",
					"alter table document_block_texts enable row level security",
					"create policy caller_sees on document_block_texts to " + caller + " using (true)",
					"create policy one_hidden on document_block_texts as restrictive to " + caller + " using (artifact_id <> '" + hidden + "')",
					fmt.Sprintf("alter view document_block_text_store set (security_invoker = %t)", invoker),
				} {
					readerSQL(t, tx, statement)
				}
				write := func(statement, artifact string) (string, error) {
					attempt, err := tx.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					readerSQL(t, attempt, "set local role "+caller)
					if _, err = attempt.Exec(ctx, statement, artifact); err != nil {
						_ = attempt.Rollback(ctx)
					} else {
						readerSQL(t, attempt, "reset role")
						if err := attempt.Commit(ctx); err != nil {
							t.Fatal(err)
						}
					}
					var got string
					if err := tx.QueryRow(ctx, texts, artifact).Scan(&got); err != nil {
						t.Fatal(err)
					}
					return got, err
				}
				want := "1=first"
				if !invoker {
					want = c.unguarded
				}
				if got, err := write(c.statement, hidden); got != want || err != nil && !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
					t.Errorf("the hidden document's texts are %q after the caller's %s, %v, want %q", got, c.name, err, want)
				}
				if got, err := write(save, shown); got != "1=second" || err != nil {
					t.Errorf("the shown document's texts are %q after the caller's save, %v, want %q", got, err, "1=second")
				}
			})
		}
	}
}
