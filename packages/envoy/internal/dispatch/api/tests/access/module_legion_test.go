//go:build testhooks

package access_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/projects/{key}/outside-task-grants": "the path project's own proven daemon's alone: every person, the control viewer among them, " +
		"is refused 403 RUN_REPORT_FORBIDDEN before anything is read (gateRunReport); TestOutsideTaskRosterReturnsOnlyTheExecutingProjectGrants " +
		"uses that daemon as the control and holds a grant withheld from it once the grant's source project is private",
})
