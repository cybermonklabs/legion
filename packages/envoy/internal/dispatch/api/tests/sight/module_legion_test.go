//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/internal/agents/{session_id}/task":                 "the session itself alone reads it: every person and every other session is refused 403 RUN_REPORT_FORBIDDEN before anything is read; TestAWorkerReadsNoTaskOfAProjectThatItMayNotSee holds what the session itself may not see",
	"GET /api/internal/agents/{session_id}/unsubscribe-requests": "the session itself and the agents of its person alone read it: every person and every other session is refused 403 ACTOR_SESSION_MISMATCH before anything is read",
	"GET /api/v2/agents/{session_id}/unsubscribe-requests":       "the session itself alone reads it: every person and every other session is refused 403 SESSION_SCOPE before anything is read",
	"GET /api/v2/issues/{key}/runs/{run}/launches/{number}":      "whether a launch may go on, without a text; the walk reads it as HIDDEN's proven worker and as a proven outsider (WitnessRunReportRead)",
	"GET /api/v2/projects/{key}/outside-task-grants":             "the path project's own proven daemon's alone: every person, the control viewer among them, is refused 403 RUN_REPORT_FORBIDDEN before anything is read (gateRunReport); TestOutsideTaskRosterReturnsOnlyTheExecutingProjectGrants uses that daemon as the control and holds a grant withheld from it once the grant's source project is private",
})

var _ = apitest.AppendRows(&sendsARow, "sendsARow", apitest.Itself, []string{
	"GET /api/v2/handoffs/{id}",
})

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"GET /api/internal/agents/{session_id}/unsubscribe-requests",
	"GET /api/v2/agents/{session_id}/unsubscribe-requests",
	"GET /api/v2/design-gate-changes",
	"GET /api/v2/legion/admission-blocks",
	"GET /api/v2/workflow-changes",
	"PUT /api/v2/agents/{session_id}/unsubscribe-requests/{event_id}/report",
})
