//go:build testhooks

package api

import (
	"net/http"
	"net/url"
	"testing"
)

func init() { addTourSteps("workflow-changes", workflowChangesTourSteps) }

// workflowChangesTourSteps reads the workflow changes of a day holding one write of the toured
// issue's plan, so the tour's contract holds a change's members to the committed document.
func workflowChangesTourSteps() []tourStep {
	return []tourStep{{
		Method: http.MethodGet, Pattern: "/workflow-changes", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *routeTour) tourRequest {
			issue := tour.issue(t)
			seedExec(t, tour.database, "a plan of the toured issue",
				`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
				values ('plan', 'tour-plan', 'plan', 'project', 'live', jsonb_build_object('issue', $1::text), '2026-12-07T10:00:00Z', '{}', 0)`, issue.Key)
			seedExec(t, tour.database, "a write of that plan",
				`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
				values ('plan', 'tour-plan', 'issue', 'value', $1, '2026-12-07T10:00:00Z', '{}', 0)`, issue.Key)
			return tourRequest{Query: url.Values{"day": {"2026-12-07"}}, As: tourPerson("alice")}
		},
	}}
}
