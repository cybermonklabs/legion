package refs

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestKeyedVisibilityKeepsTheAuthorAndMissingNodeRules holds the two lookup shapes to the same
// answers, including a bound credential that proves no author. The CTE supplies the node row
// directly, so the test checks the author rule independently of graph_nodes' project policy.
func TestKeyedVisibilityKeepsTheAuthorAndMissingNodeRules(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	owner := "alice"
	for _, test := range []struct {
		name, visibility, madeBy, address string
		who                               model.Actor
		want                              bool
	}{
		{"missing node", "author", `{"kind":"user","id":"bob"}`, "missing", model.Actor{}, true},
		{"project node", "project", `{}`, "held", model.Actor{}, true},
		{"its author", "author", `{"kind":"user","id":"alice"}`, "held", model.Actor{Kind: "user", ID: "alice"}, true},
		{"another author", "author", `{"kind":"user","id":"bob"}`, "held", model.Actor{Kind: "user", ID: "alice"}, false},
		{"canonical login", "author", `{"kind":"user","id":"ALICE"}`, "held", model.Actor{Kind: "user", ID: "alice"}, true},
		{"owned credential", "author", `{"kind":"session","id":"writer","owner":"alice"}`, "held", model.Actor{Kind: "session", ID: "reader", Owner: &owner}, true},
		{"proven session", "author", `{"kind":"session","id":"writer","proven":true}`, "held", model.Actor{Kind: "session", ID: "writer", Proven: true}, true},
		{"unproven session", "author", `{"kind":"session","id":"writer"}`, "held", model.Actor{Kind: "session", ID: "writer", Proven: true}, false},
		{"no acting author", "author", `{"kind":"user","id":"alice"}`, "held", model.Actor{}, false},
		{"no recorded author", "author", `{}`, "held", model.Actor{Kind: "user", ID: "alice"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			statement := `with graph_nodes as (
				select 'comment'::text as kind, 'held'::text as id, $1::text as visibility, $2::jsonb as made_by
			) select ` + VisibleKind("comment", "$3::text", "$4") + `, ` + VisibleKindKeyed("comment", "$3::text", "$4") +
				`, ` + unhiddenKind("comment", "$3::text", "$4")
			var plain, keyed, unhidden bool
			if err := database.Pool.QueryRow(t.Context(), statement,
				test.visibility, test.madeBy, test.address, VisibilityArg(test.who)).Scan(&plain, &keyed, &unhidden); err != nil {
				t.Fatalf("read the visibility predicates: %v", err)
			}
			if plain != test.want || keyed != test.want || unhidden != test.want {
				t.Errorf("VisibleKind = %t, VisibleKindKeyed = %t, unhiddenKind = %t; want %t", plain, keyed, unhidden, test.want)
			}
		})
	}
	if got := VisibleKindKeyed("unknown-kind", "$1", "$2"); got != "false" {
		t.Errorf("unknown kind's keyed predicate = %q; want false", got)
	}
	if got := unhiddenKind("unknown-kind", "$1", "$2"); got != "false" {
		t.Errorf("unknown kind's hidden-index predicate = %q; want false", got)
	}
}
