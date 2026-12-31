//go:build testhooks

package issues_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// A /api/v2 issue-list text key that the builder wrote no text for, such as the examined count of
// a set without changed_after, answers an error and no text, so the server fails rather than send
// Postgres an empty statement.
func TestAV2IssueListTextNobodyBuiltAnswersAnError(t *testing.T) {
	t.Parallel()
	unbuilt := *core.NewV2IssueListTextKeyForTest(core.V2IssueListTextKeyFieldsForTest{Filters: core.V2IssueFilterSetForTest{Ancestor: true}, Examined: true})
	if _, built := core.V2IssueListBuiltByKeyForTest[unbuilt]; built {
		t.Fatalf("the builder wrote a text for %+v, which this test needs unbuilt", unbuilt)
	}
	if text, err := core.V2IssueListTextForTest(unbuilt); err == nil || text != "" {
		t.Fatalf("v2IssueListText(%+v) = %q, %v; want no text and an error", unbuilt, text, err)
	}
}
