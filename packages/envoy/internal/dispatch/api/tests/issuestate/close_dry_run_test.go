//go:build testhooks

package issuestate_test

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

type closeDryRunRig struct {
	handler      http.Handler
	database     *store.Store
	served       *api.ServerForTest
	issue, check string
	change       func()
}

func newDeployDryRunRig(t *testing.T) closeDryRunRig {
	t.Helper()
	rig := newCloseDeployRig(t, testserver.CloseDeployProgram, true, false)
	return closeDryRunRig{handler: rig.Handler, database: rig.Database, served: rig.Served, issue: rig.Key, check: "live", change: func() {
		if err := testserver.FloorRecordRun(t.Context(), rig.Database, apitest.AfterMergeC2, apitest.DatabaseClock(t, rig.Database)); err != nil {
			t.Errorf("record a newer deploy: %v", err)
		}
	}}
}

func newBranchDryRunRig(t *testing.T) closeDryRunRig {
	t.Helper()
	const (
		merge      = "1111111111111111111111111111111111111111"
		descendant = "2222222222222222222222222222222222222222"
		later      = "3333333333333333333333333333333333333333"
	)
	handler, database, served := testserver.ResultsGitHubServed(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
		func(base, head string) (int, string) {
			if ((base == descendant || base == later) && head == merge) ||
				(base == "main" && (head == merge || head == descendant)) {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		})
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Preview a close using stored branch membership").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k9", `when="after_merge"`))
	apitest.WriteKnownMergeOnBase(t, database, apitest.CloseCheckRepo, 12, merge, issue, "main", merge)
	testserver.RecordAfterMerge(t, handler, issue, "k9", "tester", "pass", descendant)
	testserver.RecordAfterMerge(t, handler, issue, "k9", "tester", "fail", later)
	if got := apitest.ReadAfterMerge(t, handler, issue)["k9"].PassStands.Answer; got != "yes" {
		t.Fatalf("before the dry run the check stands %s, want yes", got)
	}
	return closeDryRunRig{handler: handler, database: database, served: served, issue: issue, check: "k9", change: func() {
		apitest.WriteBranchAnswer(t, database, apitest.CloseCheckRepo, "main", later, true)
	}}
}

func TestAnIssueStateDryRunReadsAgainWhenAStoredFactItReadChanges(t *testing.T) {
	t.Parallel()
	for _, fact := range []struct {
		name string
		rig  func(t *testing.T) closeDryRunRig
	}{
		{"deploy", newDeployDryRunRig},
		{"stored branch answer", newBranchDryRunRig},
	} {
		for _, changes := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s changes %t", fact.name, changes), func(t *testing.T) {
				t.Parallel()
				rig := fact.rig(t)
				var confirmations atomic.Int64
				(*api.ServerCloseConfirmingForTest(rig.served)) = func(context.Context, string) func() {
					if confirmations.Add(1) == 1 && changes {
						rig.change()
					}
					return nil
				}
				response := apitest.DispatchRequest(t, rig.handler, http.MethodPut, apitest.IssueStatePath(rig.issue),
					map[string]any{"state": "done", "dry_run": true}, "alice")
				want := int64(1)
				if changes {
					want = 2
					apitest.CloseCheckRefusal(t, response, http.StatusConflict, apitest.CloseCheckNotPassing, rig.check)
				} else {
					apitest.RequireTaken(t, "the dry run whose read stands", response, http.StatusOK)
				}
				if got := confirmations.Load(); got != want {
					t.Errorf("the dry run confirmed %d reads, want %d", got, want)
				}
				apitest.CloseCheckStatus(t, rig.database, rig.issue, "triage", false)
			})
		}
	}
}
