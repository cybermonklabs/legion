//go:build testhooks

package store

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAStampStillWaitsForARequiredIssueThatIsBeingDeleted(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	installPropagation(t, database, contentFinalRegistry(), "handoffs")
	seedRacedChildren(t, database)
	plant(t, database, "issues", map[string]any{"key": "ALPHA-3", "project_key": "ALPHA", "number": 3})
	changeRow(t, database, `do $$
declare held record;
begin
  for held in select conname from pg_constraint where conrelid = 'public.handoffs'::regclass and contype = 'f' loop
    execute format('alter table public.handoffs drop constraint %I', held.conname);
  end loop;
end $$`)
	deleter, deleterPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if _, err := deleter.Exec(ctx, `delete from issues where key = 'ALPHA-3'`); err != nil {
		t.Fatal(err)
	}
	writer, writerPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	written := startRowSecurityStatement(t, ctx, writer, `insert into handoffs (id, issue_key, phase, version, body, author)
		values ('96000000-0000-4000-8000-000000000003', 'ALPHA-3', 'plan', 1, 'late', '{"kind":"user","id":"carol"}')`)
	if err, early := awaitBlockedBy(t, database, deleterPID, writerPID, written); early {
		t.Fatalf("the handoff did not wait for the deletion of the issue it names: %v", err)
	}
	if err := deleter.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the handoff after its issue is deleted", written); err != nil {
		t.Fatalf("store a handoff of a deleted issue without the foreign key: %v", err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	contentWant(t, database, `select project_key from handoffs where id = '96000000-0000-4000-8000-000000000003'`, NobodyTarget)
}
