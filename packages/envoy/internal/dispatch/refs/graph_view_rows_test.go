package refs

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEveryArmOfTheGraphViewHidesALinkWithAHiddenEnd reads each arm's row from the view itself, so what hides it is the
// view and the policies beneath it, and no predicate of a statement.
func TestEveryArmOfTheGraphViewHidesALinkWithAHiddenEnd(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	arms := refstest.SeedGraphArms(t, database)
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee, visibility)
		values ('ARMHIDDEN', 'Hidden arm endpoints', 'alice', 'private')`); err != nil {
		t.Fatal(err)
	}
	// Triggers would give the node its item's project back.
	const hide = `update graph_nodes set subject_project = 'ARMHIDDEN', owner = null, subject_parties = null
		where kind = $1 and id = coalesce((select ref_key from artifacts where $1 = 'artifact' and artifacts.id::text = $2), $2)`
	type end struct{ kind, id string }
	listed := func(t *testing.T, arm refstest.GraphArmFixture, viewer store.Viewer, hidden ...end) (row bool) {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			t.Fatal(err)
		}
		for _, node := range hidden {
			if changed, err := tx.Exec(ctx, hide, StoredKindOf(node.kind), node.id); err != nil || changed.RowsAffected() != 1 {
				t.Fatalf("hide %s/%s: %d nodes, %v", node.kind, node.id, changed.RowsAffected(), err)
			}
		}
		if _, err := tx.Exec(ctx, `set local session_replication_role = origin`); err != nil {
			t.Fatal(err)
		}
		if err := store.SetViewer(ctx, tx, viewer); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `set local role `+store.RequestRole); err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRow(ctx, `select exists (select from graph_edges
			where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $4 and to_id = $5)`,
			arm.FromKind, arm.FromID, arm.Kind, arm.ToKind, arm.ToID).Scan(&row); err != nil {
			t.Fatal(err)
		}
		return row
	}

	for index, arm := range arms {
		source, target := end{arm.FromKind, arm.FromID}, end{arm.ToKind, arm.ToID}
		hidden := map[string][]end{"source": {source}, "target": {target}}
		if arm.OnItsOwnItem() {
			hidden = map[string][]end{"both": {source, target}}
		}
		t.Run(fmt.Sprintf("arm-%02d/%s/%s", index+1, arm.Table, arm.Kind), func(t *testing.T) {
			for _, open := range []bool{true, false} {
				outside := store.Viewer{Person: "alice", Open: open, Sees: []string{"CORE"}}
				inside := store.Viewer{Person: "alice", Open: open, Sees: []string{"ARMHIDDEN", "CORE"}}
				if !listed(t, arm, outside) {
					t.Errorf("open=%t: the row is missing while both ends are readable, so its absence below would prove nothing", open)
				}
				for name, ends := range hidden {
					if listed(t, arm, outside, ends...) {
						t.Errorf("open=%t: the view lists the row to a reader from whom its %s is hidden", open, name)
					}
					if !listed(t, arm, inside, ends...) {
						t.Errorf("open=%t: the view leaves the row out for a reader of the %s's project", open, name)
					}
				}
			}
		})
	}
}
