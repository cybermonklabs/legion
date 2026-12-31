//go:build testhooks

package issuestate_test

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A close of a group, and its dry run, reads the CI of each member as a read of its own: where a
// parent and its child each hold a merged pull request at one head, and GitHub answers that head's
// check runs with a success to the first member's read and a failure after, the second member that
// is read, the parent, sees the failure and refuses the group.
func TestAGroupCloseReadsTheCIOfEachMember(t *testing.T) {
	t.Parallel()
	for _, path := range closeRequestPaths[1:] {
		for _, row := range []struct {
			name          string
			fails, dryRun bool
		}{
			{name: "dry run, the head fails between the members", fails: true, dryRun: true},
			{name: "the head fails between the members", fails: true},
			{name: "the head stays green"},
		} {
			t.Run(path.name+", "+row.name, func(t *testing.T) {
				t.Parallel()
				groupCloseAtOneHead(t, path, row.fails, row.dryRun)
			})
		}
	}
}

const closeRunsHead = "5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c"

type closeRunsRig struct {
	handler  http.Handler
	database *store.Store
	served   *api.ServerForTest
	runs     *apitest.CheckRunsFake
	fails    atomic.Bool
	failed   func()
}

func newCloseRunsRig(t *testing.T) *closeRunsRig {
	t.Helper()
	rig := &closeRunsRig{runs: apitest.NewCheckRunsFake(), failed: func() {}}
	rig.runs.Set(closeRunsHead, apitest.CompletedRun(20, apitest.CiCheckRun, "success"))
	rig.handler, rig.database, rig.served = closeCheckRunsServed(t, func(w http.ResponseWriter, r *http.Request) {
		rig.runs.Serve(w, r)
		if rig.fails.CompareAndSwap(true, false) {
			rig.runs.Set(closeRunsHead, apitest.CompletedRun(20, apitest.CiCheckRun, "failure"))
			rig.failed()
		}
	}, nil)
	return rig
}

func (rig *closeRunsRig) wantPassing(t *testing.T, issues ...string) {
	t.Helper()
	for _, issue := range issues {
		if stands := apitest.CheckOf(t, apitest.ReadResults(t, rig.handler, issue), "k1").PassStands; stands.Answer != model.PassStandsYes {
			t.Fatalf("before the close %s's k1 stands %+v, want yes", issue, stands)
		}
	}
}

func TestACloseReadsTheCIAgainAfterAStaleAttempt(t *testing.T) {
	t.Parallel()
	const merge = "5c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c"
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseRunsRig(t)
			issue := testserver.IssueInRepository(t, rig.handler, "CLOSE", apitest.CloseCheckRepo, "An issue whose head turns red while it closes").Key
			apitest.CloseCheckDocument(t, rig.handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckKept))
			apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 12, closeRunsHead, issue, "main", merge)
			rig.wantPassing(t, issue)
			confirmations := closeRequestStaleOnce(t, rig.served, rig.database, issue, 12)
			rig.fails.Store(true)
			apitest.CloseCheckRefusal(t, closeRequestClose(t, rig.handler, issue, path), http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, fail)")
			if confirmations.Load() == 0 {
				t.Fatal("premise: the close confirmed no read, so no attempt went stale")
			}
			apitest.CloseCheckStatus(t, rig.database, issue, "triage", false)
		})
	}
}

func TestAStateWriteReadsTheCIAgainWhenItsVerificationChanges(t *testing.T) {
	t.Parallel()
	rig := newCloseRunsRig(t)
	issue := testserver.IssueInRepository(t, rig.handler, "CLOSE", apitest.CloseCheckRepo, "An issue whose Verification changes while it closes").Key
	check := apitest.CiCheckBlock("k1", apitest.CiCheckKept)
	apitest.CloseCheckDocument(t, rig.handler, issue, check+"\nA note beside the check.\n")
	apitest.WriteHeadOnBase(t, rig.database, apitest.CloseCheckRepo, 12, closeRunsHead, "merged", issue, "main")
	rig.wantPassing(t, issue)
	testserver.AwaitBackgroundWrites(t, rig.served)
	testserver.AwaitSettledDocuments(t, rig.database)
	before := rig.runs.Reads(closeRunsHead)
	rig.failed = func() {
		if changed := apitest.UploadVerification(t, rig.handler, issue, check+"\nA changed note beside the check.\n"); changed.Code >= http.StatusMultipleChoices {
			t.Errorf("change the Verification during the close: %d %s", changed.Code, changed.Body.String())
		}
	}
	rig.fails.Store(true)

	answer := apitest.DispatchRequest(t, rig.handler, http.MethodPut, apitest.IssueStatePath(issue), map[string]any{"state": "done", "reason": "Delivered."}, "alice")
	apitest.CloseCheckRefusal(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, fail)")
	if got := rig.runs.Reads(closeRunsHead) - before; got != 2 {
		t.Errorf("the state write read the check runs at %s %d times, want once for each of its two reads of the issue", closeRunsHead, got)
	}
	apitest.CloseCheckStatus(t, rig.database, issue, "triage", false)
}

func groupCloseAtOneHead(t *testing.T, path closeRequestPath, headFails, dryRun bool) {
	t.Helper()
	rig := newCloseRunsRig(t)
	handler, database := rig.handler, rig.database
	parent := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A parent whose merge has its child's head").Key
	child := apitest.CreateChildIssue(t, handler, "CLOSE", parent, "A child whose merge has its parent's head\n").Key
	for number, issue := range map[int]string{12: parent, 13: child} {
		apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckKept))
		apitest.WriteHead(t, database, apitest.CloseCheckRepo, number, closeRunsHead, "merged", issue)
	}
	rig.wantPassing(t, parent, child)
	before := rig.runs.Reads(closeRunsHead)
	rig.fails.Store(headFails)

	answer := apitest.DispatchRequest(t, handler, path.method, path.path(parent),
		map[string]any{path.field: "done", "include_children": true, "dry_run": dryRun}, "alice")
	if !headFails {
		apitest.RequireTaken(t, "the group close", answer, http.StatusOK)
		for _, issue := range []string{parent, child} {
			apitest.CloseCheckStatus(t, database, issue, "done", true)
		}
		return
	}
	apitest.CloseCheckRefusal(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, fail)", "dispatch results --issue "+parent)
	if got := rig.runs.Reads(closeRunsHead) - before; got != 2 {
		t.Errorf("the close read the check runs at %s %d times, want once for each of its two members", closeRunsHead, got)
	}
	for _, issue := range []string{parent, child} {
		apitest.CloseCheckStatus(t, database, issue, "triage", false)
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
