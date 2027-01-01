//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestACloseOfAnIssueNestedPastTheDepthLimitIsRefusedForTheLimit holds the close of an issue that
// sits more links below its root than the limit allows to the limit's refusal: PARENT_TOO_DEEP,
// which v1 answers as 409 PARENT_INPUT, where the close answered 500. Create and reparent refuse such
// a chain, so the test writes it with SQL, as a row written outside the API would be. The issue's
// repository cannot be resolved, so no close check that needs it can run: the close is refused and
// the issue stays open. Such a chain is stored corruption, so each refusal also writes one server log
// line that names the issue and the cause. Both write paths that read the issue before they write it
// are held: the PATCH and the status change. A leaf at the limit itself still closes.
func TestACloseOfAnIssueNestedPastTheDepthLimitIsRefusedForTheLimit(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Logger: logger})
	limit := core.ParentDepthCapForTest
	past, atLimit := seedChainPastLimit(t, handler, database)

	for _, write := range []struct{ name, method, path string }{
		{"PATCH", http.MethodPatch, "/api/v1/issues/" + past},
		{"status change", http.MethodPost, "/api/v1/issues/" + past + "/status-change"},
	} {
		before := chainPastLimitLines(logged, past)
		closed := apitest.DispatchRequest(t, handler, write.method, write.path, map[string]string{"status": "done"}, "alice")
		t.Logf("the %s close of %s, %d links below its root, answered %d %s", write.name, past, limit+1, closed.Code, closed.Body)
		if closed.Code != http.StatusConflict {
			t.Errorf("the %s close of %s answered %d, want 409", write.name, past, closed.Code)
		}
		apitest.WantCode(t, closed, "PARENT_INPUT")
		for _, words := range []string{past, fmt.Sprintf("deeper than %d links", limit), fmt.Sprintf("at most %d links below its root", limit)} {
			if !strings.Contains(closed.Body.String(), words) {
				t.Errorf("the refusal of %s's %s close does not say %q: %s", past, write.name, words, closed.Body)
			}
		}
		requireIssueOpen(t, database, past)
		if got := chainPastLimitLines(logged, past) - before; got != 1 {
			t.Errorf("the refused %s close of %s wrote %d server log lines naming it and the cause, want 1; log:\n%s", write.name, past, got, logged)
		}
	}

	apitest.WantStatus(t, "the close of "+atLimit+", at the limit", apitest.DispatchRequest(t, handler, http.MethodPatch,
		"/api/v1/issues/"+atLimit, map[string]string{"status": "done"}, "alice"), http.StatusOK)
}

// TestAV2WriteToAnIssueNestedPastTheDepthLimitIsRefusedForTheLimit holds each v2 write that loads the
// issue before it writes it, and the v2 close, which reads the issue's close checks before that, to the
// same refusal, which v2 answers as 409 PARENT_TOO_DEEP. The test server fails a v2 write that answers a
// code its route does not declare, so each of these routes must declare the code. Each refusal writes
// one server log line that names the issue and the cause, and the issue stays open.
func TestAV2WriteToAnIssueNestedPastTheDepthLimitIsRefusedForTheLimit(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Logger: logger})
	past, _ := seedChainPastLimit(t, handler, database)
	for _, write := range []struct {
		name, method, path string
		body               func() any
	}{
		{"PATCH", http.MethodPatch, "/api/v2/issues/" + past, func() any { return map[string]any{"status": "done"} }},
		{"state", http.MethodPut, "/api/v2/issues/" + past + "/state", func() any { return map[string]any{"state": "done", "reason": "close"} }},
		{"status write", http.MethodPost, "/api/v2/issues/" + past + "/status-writes", func() any {
			return map[string]any{"status": "done", "expected_sequence": apitest.ReadMarkedIssueState(t, database, past).LastSeq, "write_id": uuid.NewString()}
		}},
		{"claim", http.MethodPut, "/api/v2/issues/" + past + "/claim", func() any { return map[string]any{} }},
		{"close", http.MethodPost, "/api/v2/issues/" + past + "/close", func() any {
			return map[string]any{"request_id": uuid.NewString(), "expected_revision": apitest.IssueLastSeq(t, database, past)}
		}},
	} {
		before := chainPastLimitLines(logged, past)
		refused := apitest.DispatchRequest(t, handler, write.method, write.path, write.body(), "alice")
		t.Logf("the v2 %s write to %s answered %d %s", write.name, past, refused.Code, refused.Body)
		if refused.Code != http.StatusConflict {
			t.Errorf("the v2 %s write to %s answered %d, want 409", write.name, past, refused.Code)
		}
		apitest.WantCode(t, refused, "PARENT_TOO_DEEP")
		if !strings.Contains(refused.Body.String(), past) {
			t.Errorf("the refusal of the v2 %s write does not name %s: %s", write.name, past, refused.Body)
		}
		requireIssueOpen(t, database, past)
		if got := chainPastLimitLines(logged, past) - before; got != 1 {
			t.Errorf("the refused v2 %s write to %s wrote %d server log lines naming it and the cause, want 1; log:\n%s", write.name, past, got, logged)
		}
	}
}

// TestAV2CloseOfAnIssueNestedPastTheDepthLimitIsRefusedOnAServerThatReadsGitHub holds the v2 close to the
// same refusal on a server with a GitHub client. There the close first reads the merge inclusions that the
// issue's task workflow owes, and that read resolves the issue's repository too. The refusal names the
// issue, the issue stays open, and the close writes one server log line that names it and the cause.
func TestAV2CloseOfAnIssueNestedPastTheDepthLimitIsRefusedOnAServerThatReadsGitHub(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	options := testserver.ResultsGitHubOptions(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.Logger = logger
	handler, database, _ := testserver.NewTestServer(t, options)
	past, _ := seedChainPastLimit(t, handler, database)
	before := chainPastLimitLines(logged, past)
	refused := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+past+"/close",
		map[string]any{"request_id": uuid.NewString(), "expected_revision": apitest.IssueLastSeq(t, database, past)}, "alice")
	t.Logf("the v2 close of %s on a server that reads GitHub answered %d %s", past, refused.Code, refused.Body)
	if refused.Code != http.StatusConflict {
		t.Errorf("the v2 close of %s answered %d, want 409", past, refused.Code)
	}
	apitest.WantCode(t, refused, "PARENT_TOO_DEEP")
	if !strings.Contains(refused.Body.String(), past) {
		t.Errorf("the refusal of the v2 close does not name %s: %s", past, refused.Body)
	}
	requireIssueOpen(t, database, past)
	if got := chainPastLimitLines(logged, past) - before; got != 1 {
		t.Errorf("the refused v2 close of %s wrote %d server log lines naming it and the cause, want 1; log:\n%s", past, got, logged)
	}
}

// seedChainPastLimit writes, with SQL, a chain of issues in a new project DEEP with one issue a link
// past the depth limit, and a second child of the issue at the limit. It returns both keys.
func seedChainPastLimit(t *testing.T, handler http.Handler, database *store.Store) (past, atLimit string) {
	t.Helper()
	apitest.CreateTestProject(t, handler, "DEEP")
	testserver.SetDefaultRepository(t, handler, "DEEP", "acme/widgets")
	limit := core.ParentDepthCapForTest
	// DEEP-n sits n-1 links below DEEP-1, so DEEP-(limit+2) is one link past the limit. DEEP-1000 is a
	// second child of DEEP-limit and sits at the limit itself.
	past, atLimit = fmt.Sprintf("DEEP-%d", limit+2), "DEEP-1000"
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
	return past, atLimit
}

// chainPastLimitLines counts the server log lines that name issue and the cause of a refusal for a
// stored parent chain past the limit.
func chainPastLimitLines(logged *apitest.LogBuffer, issue string) int {
	count := 0
	for line := range strings.SplitSeq(logged.String(), "\n") {
		if strings.Contains(line, " issue="+issue+" ") && strings.Contains(line, "cause=parent_chain_past_limit") {
			count++
		}
	}
	return count
}

func requireIssueOpen(t *testing.T, database *store.Store, key string) {
	t.Helper()
	var status string
	if err := database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, key).Scan(&status); err != nil {
		t.Fatalf("read %s's status: %v", key, err)
	}
	if status == "done" {
		t.Errorf("after the refused close %s is done; want it open", key)
	}
}
