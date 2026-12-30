package refs

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A constraint may be named from the issue it stands on, and from any issue while it stands on none. A placement that
// the caller may not see refuses as a visible one does, and the constraint's node names no issue that they may not see.
//
// If this test fails because it is brittle, delete it.
func TestAConstraintOnAHiddenIssueAppliesToNoOther(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const alice = `'{"kind":"user","id":"alice"}'`
	seedInOneTransaction(t, t.Context(), database.Pool, "constraint placements", []struct{ what, statement string }{
		{"create the projects", `insert into projects (key, name, default_assignee, owner, visibility) values
			('CORE', 'CORE', 'alice', null, 'public'), ('PRIV', 'PRIV', 'bob', 'bob', 'private'), ('APRIV', 'APRIV', 'bob', 'bob', 'private')`},
		{"create the issues", `insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-1', 'CORE', 1, 'Asked from', ` + alice + `, 'a'), ('CORE-2', 'CORE', 2, 'Another', ` + alice + `, 'b'),
			('PRIV-1', 'PRIV', 1, 'Hidden', ` + alice + `, 'a'), ('APRIV-1', 'APRIV', 1, 'Hidden, and first by its key', ` + alice + `, 'a')`},
	})
	type placement struct {
		issue    string
		asserted bool
	}
	on := func(issues ...string) (placed []placement) {
		for _, issue := range issues {
			placed = append(placed, placement{issue: issue, asserted: true})
		}
		return placed
	}
	requests := storetest.Request(t, database).Pool
	sees := func(projects ...string) store.Viewer { return store.Viewer{Person: "alice", Sees: projects} }
	const everyone, outsider = "a reader of every project", "a reader of CORE alone"
	for _, test := range []struct {
		name    string
		placed  []placement
		applies bool
		names   map[string]string
	}{
		{"on this issue", on("CORE-1"), true, map[string]string{everyone: "CORE-1", outsider: "CORE-1"}},
		{"on another issue", on("CORE-2"), false, map[string]string{everyone: "CORE-2", outsider: "CORE-2"}},
		{"on a hidden issue", on("PRIV-1"), false, map[string]string{everyone: "PRIV-1", outsider: ""}},
		{"on no issue", nil, true, map[string]string{everyone: "", outsider: ""}},
		{"withdrawn from a hidden issue", []placement{{"PRIV-1", true}, {"PRIV-1", false}}, true, map[string]string{everyone: "", outsider: ""}},
		{"on a hidden issue, and on this one after it", on("APRIV-1", "CORE-1"), false, map[string]string{everyone: "APRIV-1", outsider: ""}},
	} {
		id := uuid.NewString()
		if _, err := database.Pool.Exec(t.Context(), `
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, project_key, made_at, made_by, source_event)
			values ('constraint', $1, 'constraint', 'project', 'live', '{"standard":"A rule","reference":"The source"}', 'CORE', now(), `+alice+`, 0)`, id); err != nil {
			t.Fatalf("make a constraint %s: %v", test.name, err)
		}
		for _, placed := range test.placed {
			if _, err := database.Pool.Exec(t.Context(), `
				insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
				values ('constraint', $1, 'part_of', 'issue', $2, now(), `+alice+`, 0, $3)`, id, placed.issue, placed.asserted); err != nil {
				t.Fatalf("place a constraint %s: %v", test.name, err)
			}
		}
		for reader, viewer := range map[string]store.Viewer{everyone: sees("APRIV", "CORE", "PRIV"), outsider: sees("CORE")} {
			t.Run(test.name+", for "+reader, func(t *testing.T) {
				ctx := store.WithViewer(t.Context(), viewer)
				declared := store.WithOwnerRules(ctx, "POST /pointers", []store.OwnerRule{store.OwnerChecksConstraintPlacement})
				applies, err := ConstraintAppliesTo(declared, requests, id, "CORE-1")
				if err != nil || applies != test.applies {
					t.Errorf("a constraint %s applies to CORE-1: %v (%v), want %v", test.name, applies, err, test.applies)
				}
				if _, err := ConstraintAppliesTo(ctx, requests, id, "CORE-1"); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
					t.Errorf("a route that declares no owner rule reads the placement: %v", err)
				}
				node, found, err := Node(ctx, requests, model.Actor{Kind: "user", ID: "alice"}, "constraint", id, false)
				if err != nil || !found {
					t.Fatalf("read the constraint: found %v, %v", found, err)
				}
				named := ""
				if node.IssueKey != nil {
					named = *node.IssueKey
				}
				if want := test.names[reader]; named != want || (node.Parent != nil) != (want != "") {
					t.Errorf("the constraint's node names the issue %q with the parent %+v, want %q", named, node.Parent, want)
				}
			})
		}
	}
}
