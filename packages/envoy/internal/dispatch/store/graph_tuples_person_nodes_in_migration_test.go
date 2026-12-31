package store

import (
	"fmt"
	"testing"
)

const personNodesInIndexVersion = 20261231110458

func TestThePersonNodesInIndexBuildHoldsOffNoWriteOfGraphTuples(t *testing.T) {
	t.Parallel()
	tie := func(comment, kind, toKind, to string) string {
		return fmt.Sprintf(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('comment', '%s', '%s', '%s', '%s', now(), '{"kind":"user","id":"alice"}', 0)`, comment, kind, toKind, to)
	}
	requireTheConcurrentBuildHoldsOffNoWrite(t, concurrentBuild{
		version: personNodesInIndexVersion, index: "graph_tuples_person_nodes_in", table: "graph_tuples",
		seed: []string{
			tie("comment-1", "delivered_to", "session", "session-1"),
			tie("comment-1", "authored_by", "person", "alice"),
			tie("comment-1", "alias_of", "person", "alice"),
		},
		older:  []string{tie("comment-2", "delivered_to", "session", "session-1")},
		beside: tie("comment-3", "authored_by", "person", "alice"),
	})
}
