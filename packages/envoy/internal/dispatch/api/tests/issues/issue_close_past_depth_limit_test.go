//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// TestACloseOfAnIssueNestedPastTheDepthLimitIsRefusedForTheLimit holds the close of an issue that
// sits more links below its root than the limit allows to the limit's refusal: PARENT_TOO_DEEP,
// which v1 answers as 409 PARENT_INPUT, where the close answered 500. Create and reparent refuse such
// a chain, so the test writes it with SQL, as a row written outside the API would be. The issue's
// repository cannot be resolved, so no close check that needs it can run: the close is refused and
// the issue stays open. A leaf at the limit itself still closes.
func TestACloseOfAnIssueNestedPastTheDepthLimitIsRefusedForTheLimit(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "DEEP")
	testserver.SetDefaultRepository(t, handler, "DEEP", "acme/widgets")
	limit := core.ParentDepthCapForTest
	// DEEP-n sits n-1 links below DEEP-1, so DEEP-(limit+2) is one link past the limit. DEEP-1000 is a
	// second child of DEEP-limit and sits at the limit itself.
	past, atLimit := fmt.Sprintf("DEEP-%d", limit+2), "DEEP-1000"
	seedIssuesWithBatchedProjections(t, database, "DEEP", `
		insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		select 'DEEP-' || n, 'DEEP', n, 'Deep ' || n,
		       case when n = 1 then null when n = 1000 then 'DEEP-' || $2::int else 'DEEP-' || (n - 1) end,
		       '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
		from (select generate_series(1, $1::int) as n union all select 1000) seeded
		order by n
	`, limit+2, limit)
	for key, want := range map[string]bool{past: true, atLimit: false} {
		var tooDeep bool
		if err := database.Pool.QueryRow(t.Context(), `select repo_too_deep from issue_resolved where issue_key = $1`, key).Scan(&tooDeep); err != nil || tooDeep != want {
			t.Fatalf("setup: %s's repository is past the limit: %t (%v), want %t", key, tooDeep, err, want)
		}
	}

	closed := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+past, map[string]string{"status": "done"}, "alice")
	t.Logf("the close of %s, %d links below its root, answered %d %s", past, limit+1, closed.Code, closed.Body)
	if closed.Code != http.StatusConflict {
		t.Errorf("the close of %s answered %d, want 409", past, closed.Code)
	}
	apitest.WantCode(t, closed, "PARENT_INPUT")
	for _, words := range []string{past, fmt.Sprintf("deeper than %d links", limit), fmt.Sprintf("at most %d links below its root", limit)} {
		if !strings.Contains(closed.Body.String(), words) {
			t.Errorf("the refusal of %s's close does not say %q: %s", past, words, closed.Body)
		}
	}
	var status string
	if err := database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, past).Scan(&status); err != nil {
		t.Fatalf("read %s's status: %v", past, err)
	}
	if status == "done" {
		t.Errorf("after the refused close %s is done; want it open", past)
	}

	apitest.WantStatus(t, "the close of "+atLimit+", at the limit", apitest.DispatchRequest(t, handler, http.MethodPatch,
		"/api/v1/issues/"+atLimit, map[string]string{"status": "done"}, "alice"), http.StatusOK)
}
