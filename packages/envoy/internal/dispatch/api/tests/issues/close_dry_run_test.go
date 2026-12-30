//go:build testhooks

package issues_test

import (
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A status change's dry run reads each issue it would close as a read of its own, its group's
// members too: where a parent and its child each hold a merged pull request at one head, and GitHub
// answers that head's check runs with a success to the dry run's first read and a failure after,
// the second member the dry run reads, the parent, sees the failure, and the preview refuses it.
func TestAStatusChangeDryRunReadsTheCIOfEachMemberOfItsGroup(t *testing.T) {
	t.Parallel()
	const head = "5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c"
	runs := apitest.NewCheckRunsFake()
	runs.Set(head, apitest.CompletedRun(20, apitest.CiCheckRun, "success"))
	var armed atomic.Bool
	var fails sync.Once
	handler, database, _ := closeCheckRunsServed(t, func(w http.ResponseWriter, r *http.Request) {
		runs.Serve(w, r)
		if armed.Load() {
			fails.Do(func() { runs.Set(head, apitest.CompletedRun(20, apitest.CiCheckRun, "failure")) })
		}
	}, nil)
	parent := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A parent whose merge has its child's head").Key
	child := apitest.CreateChildIssue(t, handler, "CLOSE", parent, "A child whose merge has its parent's head\n").Key
	for number, issue := range map[int]string{12: parent, 13: child} {
		apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckKept))
		apitest.WriteHead(t, database, apitest.CloseCheckRepo, number, head, "merged", issue)
	}
	for _, issue := range []string{parent, child} {
		if stands := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue), "k1").PassStands; stands.Answer != model.PassStandsYes {
			t.Fatalf("before the dry run %s's k1 stands %+v, want yes", issue, stands)
		}
	}
	before := runs.Reads(head)
	armed.Store(true)

	answer := apitest.DispatchRequest(t, handler, http.MethodPost, apitest.LegionStatusChangePath(parent),
		map[string]any{"status": "done", "include_children": true, "dry_run": true}, "alice")
	apitest.CloseCheckRefusal(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, fail)", "dispatch results --issue "+parent)
	if got := runs.Reads(head) - before; got != 2 {
		t.Errorf("the dry run read the check runs at %s %d times, want once for each of its two members", head, got)
	}
}
