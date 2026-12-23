//go:build testhooks

package api

import (
	"testing"
)

func init() {
	readRowDrives["GET /api/v2/workflow-changes"] = rowDrive{
		target:    "/api/v2/workflow-changes?day=2026-12-07",
		statement: statementOf(`\bfrom\s+workflow_tuples\b`),
	}
	sightWalkSeeds = append(sightWalkSeeds, seedHiddenWorkflowChange)
}

// seedHiddenWorkflowChange records a write of a plan of HIDDEN's issue on 2026-12-07, the day the
// mounted walk reads workflow changes of (readRowDrives), so GET /api/v2/workflow-changes answers
// a viewer that sees HIDDEN that write, which names HIDDEN's issue, and a viewer that does not
// none of it.
func seedHiddenWorkflowChange(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	seedExec(t, tour.database, "a plan of HIDDEN's issue",
		`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('plan', 'sight-hidden-plan', 'plan', 'project', 'live', jsonb_build_object('issue', $1::text), '2026-12-07T12:00:00Z', '{}', 0)`, f.hidden.issue)
	seedExec(t, tour.database, "a write of that plan",
		`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('plan', 'sight-hidden-plan', 'issue', 'value', $1, '2026-12-07T12:00:00Z', '{}', 0)`, f.hidden.issue)
}
