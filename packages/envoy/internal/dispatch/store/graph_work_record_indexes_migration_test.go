package store

import (
	"fmt"
	"testing"
)

const (
	planAttributesIndexVersion = 20270101054200
	priorityInIndexVersion     = 20270101054300
	advancesIndexVersion       = 20270101054400
	movedLinksIndexVersion     = 20270101054500
	movedLinksInIndexVersion   = 20270102051855
)

func TestTheWorkRecordIndexBuildsHoldOffNoWriteOfTheGraph(t *testing.T) {
	t.Parallel()
	node := func(kind, id, attributes string) string {
		return fmt.Sprintf(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ('%[1]s', '%[2]s', '%[1]s', 'project', 'live', '%[3]s', now(), '{"kind":"user","id":"alice"}', 0)`, kind, id, attributes)
	}
	link := func(fromKind, from, kind, toKind, to string) string {
		return fmt.Sprintf(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('%s', '%s', '%s', '%s', '%s', now(), '{"kind":"user","id":"alice"}', 0)`, fromKind, from, kind, toKind, to)
	}
	for _, build := range []concurrentBuild{{
		version: planAttributesIndexVersion, index: "graph_nodes_plan_attributes", table: "graph_nodes",
		seed:   []string{node("plan", "plan-1", `{"issue":"CORE-1"}`), node("comment", "comment-1", `{}`)},
		older:  []string{node("plan", "plan-2", `{"issue":"CORE-2"}`)},
		beside: node("plan", "plan-3", `{"issue":"CORE-3"}`),
	}, {
		version: priorityInIndexVersion, index: "graph_tuples_priority_in", table: "graph_tuples",
		seed:   []string{link("issue", "CORE-1", "advances", "priority", "priority-1"), link("comment", "comment-1", "authored_by", "person", "alice")},
		older:  []string{link("issue", "CORE-2", "advances", "priority", "priority-1")},
		beside: link("issue", "CORE-3", "advances", "priority", "priority-1"),
	}, {
		version: advancesIndexVersion, index: "graph_tuples_advances", table: "graph_tuples",
		seed:   []string{link("issue", "CORE-1", "advances", "priority", "priority-1"), link("comment", "comment-1", "authored_by", "person", "alice")},
		older:  []string{link("issue", "CORE-2", "advances", "priority", "priority-1")},
		beside: link("issue", "CORE-3", "advances", "priority", "priority-1"),
	}, {
		version: movedLinksIndexVersion, index: "graph_tuples_moved_links", table: "graph_tuples",
		seed:   []string{link("step", "step-1", "part_of", "issue", "CORE-1"), link("comment", "comment-1", "authored_by", "person", "alice")},
		older:  []string{link("step", "step-2", "part_of", "issue", "CORE-2")},
		beside: link("step", "step-3", "part_of", "issue", "CORE-3"),
	}, {
		version: movedLinksInIndexVersion, index: "graph_tuples_moved_links_in", table: "graph_tuples",
		seed:   []string{link("step", "step-1", "part_of", "issue", "CORE-1"), link("comment", "comment-1", "authored_by", "person", "alice")},
		older:  []string{link("step", "step-2", "part_of", "issue", "CORE-2")},
		beside: link("step", "step-3", "part_of", "issue", "CORE-3"),
	}} {
		t.Run(build.index, func(t *testing.T) {
			t.Parallel()
			requireTheConcurrentBuildHoldsOffNoWrite(t, build)
		})
	}
}
