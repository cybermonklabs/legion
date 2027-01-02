//go:build testhooks

package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestRequestViewerObserverReadsActualDatabaseState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	turnRowSecurityOnForTest(t, system)
	request, err := openRequestPoolAtItsShare(ctx, system.Pool)
	if err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, system, "make a project after the viewer's grants", `insert into projects (key, name, default_assignee) values ('NEWER', 'Newer', 'alice@example.com')`)
	var observed []RequestViewerStateForTest
	ctx = WithRequestViewerObserverForTest(WithViewer(ctx, Viewer{
		Sees: []string{"PUB"}, Person: "observer@example.com", Session: "observer-session", HeldTo: "PUB", Open: true,
	}), func(_ context.Context, state RequestViewerStateForTest) { observed = append(observed, state) })
	var answer int
	if err := request.QueryRow(ctx, `select 7`).Scan(&answer); err != nil || answer != 7 {
		t.Fatalf("query answer=%d: %v", answer, err)
	}
	if _, err := request.Exec(ctx, `select 8`); err != nil {
		t.Fatal(err)
	}
	tx, err := request.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if len(observed) != 3 {
		t.Fatalf("observations=%d, want 3", len(observed))
	}
	for i, state := range observed {
		if state.Role != RequestRole || !slices.Equal(state.Viewer.Sees, []string{"PUB"}) ||
			state.Viewer.Person != "observer@example.com" || state.Viewer.Session != "observer-session" ||
			state.Viewer.HeldTo != "PUB" || !state.Viewer.Open {
			t.Fatalf("observation %d=%+v", i, state)
		}
	}
	if observed[0].SQL != "select 7" || observed[1].SQL != "select 8" || observed[2].SQL != "begin isolation level repeatable read read only" {
		t.Fatalf("observed caller statements=%q, %q, %q", observed[0].SQL, observed[1].SQL, observed[2].SQL)
	}
}
