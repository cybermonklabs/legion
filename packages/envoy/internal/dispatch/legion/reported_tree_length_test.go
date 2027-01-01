package legion

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestTheIntakeRecordsAReportedTreeOfAnyLength(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	seedProject(t, database, "TREES")
	var tree string
	if err := database.Pool.QueryRow(ctx, `select string_agg(md5(n::text), '') from generate_series(1, 313) as n`).Scan(&tree); err != nil {
		t.Fatalf("make a tree of 10,016 characters: %v", err)
	}
	observed := []Observation{{IssueKey: "TREES-9", Field: FieldTree, Value: treeValue(&tree)}}
	at := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)

	func() {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the control's transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `drop index if exists legion_current_tree_above`); err != nil {
			t.Fatalf("drop legion_current_tree_above for the control: %v", err)
		}
		if _, err := tx.Exec(ctx, `create index legion_current_tree_above on legion_current (project, (value #>> '{}')) where field = 'tree'`); err != nil {
			t.Fatalf("build the B-tree for the control: %v", err)
		}
		if _, err := recordObservations(ctx, tx, "TREES", at, observed); err == nil {
			t.Fatal("the control recorded a tree of 10,016 characters under a B-tree of its text, so the test cannot tell the hash index from it")
		} else {
			t.Logf("the control's write under a B-tree of the tree's text fails: %v", err)
		}
	}()

	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		_, err := recordObservations(ctx, tx, "TREES", at, observed)
		return err
	}); err != nil {
		t.Fatalf("record a tree of 10,016 characters: %v", err)
	}
	current, err := ReadCurrent(ctx, database.Pool, "TREES")
	if err != nil {
		t.Fatalf("read the current state: %v", err)
	}
	if got := current.Reported["TREES-9"]; len(got) != 10016 || got != tree {
		t.Fatalf("the current state names TREES-9's tree in %d characters, want the 10,016 recorded", len(got))
	}
}
