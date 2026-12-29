package store

import (
	"fmt"
	"testing"
)

const requirementCheckInIndexVersion = 20261228224100

func TestTheRequirementCheckInIndexBuildHoldsOffNoWriteOfGraphTuples(t *testing.T) {
	t.Parallel()
	tuple := func(check, kind, toKind, to string) string {
		return fmt.Sprintf(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('check', '%s', '%s', '%s', '%s', now(), '{"kind":"user","id":"alice"}', 0)`, check, kind, toKind, to)
	}
	requireTheConcurrentBuildHoldsOffNoWrite(t, concurrentBuild{
		version: requirementCheckInIndexVersion, index: "graph_tuples_requirement_check_in", table: "graph_tuples",
		seed: []string{
			tuple("check-1", "serves", "requirement", "requirement-1"),
			tuple("check-1", "of_issue", "issue", "RCI-1"),
		},
		older:  []string{tuple("check-2", "serves", "requirement", "requirement-1")},
		beside: tuple("check-3", "part_of", "requirement", "requirement-1"),
	})
}
