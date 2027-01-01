//go:build testhooks

package issues_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestACreatedIssueCountsItsSpecsTasks(t *testing.T) {
	t.Parallel()
	handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	const spec = ":::ask{#plan urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\"}\n" +
		"Which of the two ships first?\n" +
		"\n" +
		"- [x] The release note, which ships\n" +
		":::\n" +
		"\n" +
		"- [ ] The migration, which waits\n"
	issue := apitest.CreateInteractionIssue(t, handler, "TASKS", "Counted at creation", spec)
	apitest.WantCount(t, "tasks", apitest.ProgressOf(t, handler, issue.Key).Tasks, 1, 2)
}
