//go:build testhooks

package dependencies_test

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func aCloseRepeatsWhileItsTreeIsHeld(t *testing.T) {
	const branch = "main"
	rig := testserver.NewAfterMergeRig(t)
	issue := rig.Issue(t, "A close on checks", ":::check{#k1 when=\"default_branch\"}\nThe trunk builds.\n:::\n")
	rig.Github.Carry(branch, apitest.MergeCommit)
	rig.Github.SetPull(31, apitest.AfterMergePull(issue, 31, apitest.HeadCommit, "legion/work", branch, apitest.MergeCommit, "2026-11-20T12:00:00Z"), 0)
	apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 31, apitest.HeadCommit, issue, branch, apitest.MergeCommit)
	apitest.VerifyFixturePullRepository(t, rig.Database, "acme/widgets", 31)
	fail := apitest.RecordBranchResultAsPerson(t, rig.Handler, issue, "alice", apitest.ResultBody("k1", "fail", apitest.MergeCommit, map[string]any{"failed": 1, "run_branch": branch}))
	pass := apitest.RecordBranchResultAsPerson(t, rig.Handler, issue, "bob", apitest.ResultBody("k1", "pass", apitest.MergeCommit, map[string]any{"run_branch": branch}))
	apitest.WantStatus(t, "say that the pass supersedes the fail",
		apitest.DispatchRequest(t, rig.Handler, http.MethodPut, "/api/v2/results/"+pass.ID+"/supersession", apitest.SupersessionBody(fail.ID, "The repaired environment passed."), "alice"), http.StatusOK)
	if _, err := api.ServerReadCloseChecksForTest(rig.Served, t.Context(), issue, nil, false); err != nil {
		t.Fatal(err)
	}
	testserver.SettledResultsCut(t, rig.Database, rig.Served)

	var asked atomic.Int32
	rig.Github.Mu.Lock()
	rig.Github.BeforeExactBranch = func() { asked.Add(1) }
	rig.Github.Mu.Unlock()
	body := map[string]any{"request_id": uuid.NewString(), "expected_revision": apitest.IssueLastSeq(t, rig.Database, issue)}
	closes := func() *http.Request {
		return apitest.NewDispatchRequest(t, http.MethodPost, "/api/v2/issues/"+issue+"/close", body, "alice")
	}
	holding := func() holder {
		return hold(t, rig.Database, func(ctx context.Context, tx pgx.Tx) error { return exclusive(issue).take(ctx, tx) })
	}
	const askedByAnAttempt = 2
	registry := metrics.New()
	api.ServerDepsForTest(rig.Served).TreeLocks.Trees = registry.NewFixedHistogram("trees", "The issue trees that each write needed.", []float64{1})

	held := holding()
	refused := start(t, rig.Handler, closes(), nil).answers(t)
	apitest.CloseCheckRefusal(t, refused, http.StatusServiceUnavailable, "ISSUE_CHECKS_CHANGED", "Retry the close")
	apitest.CloseCheckStatus(t, rig.Database, issue, "triage", false)
	if attempts := asked.Load() / askedByAnAttempt; attempts < 2 {
		t.Errorf("the close gave up after %d attempts, want one repeat at least", attempts)
	}
	if counted := string(registry.Text("trees")); !strings.Contains(counted, "\ntrees_sum 1\ntrees_count 1\n") {
		t.Errorf("the refused close, which needed one tree, is counted as:\n%s", counted)
	}
	held.release(t)

	held = holding()
	asked.Store(0)
	write := start(t, rig.Handler, closes(), nil)
	testwait.Eventually(t, "the close to start again while its tree is held", func() bool { return asked.Load() > askedByAnAttempt })
	held.release(t)
	apitest.WantStatus(t, "the close whose tree came free", write.answers(t), http.StatusOK)
	apitest.CloseCheckStatus(t, rig.Database, issue, "done", true)
}
