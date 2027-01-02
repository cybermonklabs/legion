//go:build testhooks

package going_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestZZRosterCalls(t *testing.T) {
	for _, count := range []int{150, 1001, 3000} {
		for _, tc := range []struct {
			name  string
			picks map[string]string
		}{
			{"one part names", map[string]string{"value:target": "ses-120"}},
			{"two parts name", twoPartsName()},
		} {
			plan := planOnRoster(t, count, "fast", tc.picks, "", 0)
			t.Logf("ZZ %d sessions, fast, %s: %s %s, target %q, %d calls, %d last questions, parts after %d calls\n%s", count, tc.name, plan.run.State,
				testserver.StopReason(plan.run), messageTarget(plan.run), plan.calls, plan.last, plan.atParts, strings.Join(plan.asked, "\n"))
		}
	}
}
