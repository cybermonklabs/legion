package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestAWritersRightsDecideNoSessionsOpenAskCount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	seedIssuePolicy(t, system)
	execFixture(t, ctx, system, "close the hidden issue", `update issues set status = 'done', closed_at = now() where key = 'PRIV-1'`)
	execFixture(t, ctx, system, "ask on the closed hidden issue", `insert into asks (issue_key, author, question, state) values ('PRIV-1', '{"kind":"session","id":"planner"}', 'Hidden?', 'open')`)
	request, err := OpenRequestPool(ctx, system.Pool)
	if err != nil {
		t.Fatal(err)
	}
	viewer := WithOwnerRules(WithViewer(ctx, Viewer{Sees: []string{"PUB"}}), "POST /probe", []OwnerRule{probeRule})
	openAsks := func(stage string, want int) {
		t.Helper()
		var got int
		if err := system.Pool.QueryRow(ctx, `select coalesce((select open_asks from agent_activity where session_id = 'planner'), 0)`).Scan(&got); err != nil || got != want {
			t.Errorf("%s: the session holds %d open asks, want %d: %v", stage, got, want, err)
		}
	}
	const ask = `insert into asks (issue_key, author, question, state) values ('PUB-1', '{"kind":"session","id":"planner"}', 'Visible?', 'open')`
	openAsks("before a request writes", 0)
	if _, err := request.Exec(viewer, ask); err != nil {
		t.Fatalf("ask as a writer who misses the closed issue: %v", err)
	}
	openAsks("after a request's ask", 1)

	tx, err := request.Begin(viewer)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(viewer, ask); err != nil {
		t.Fatalf("ask as the request role: %v", err)
	}
	if err := AsOwner(viewer, tx, probeRule, func(owner pgx.Tx) error {
		_, err := owner.Exec(viewer, ask)
		return err
	}); err != nil {
		t.Fatalf("ask as the owner in the same transaction: %v", err)
	}
	if err := tx.Commit(viewer); err != nil {
		t.Fatalf("settle the counts of both roles' asks: %v", err)
	}
	openAsks("after both roles' asks in one transaction", 3)
}
