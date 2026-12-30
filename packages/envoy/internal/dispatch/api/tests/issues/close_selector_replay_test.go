//go:build testhooks

package issues_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type closeSelectorFlip struct {
	stage atomic.Int32
	on    func()
	off   func()
}

type closeSelectorFlipKey struct{}

func (f *closeSelectorFlip) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "close_candidates as (") && f.stage.CompareAndSwap(1, 2) {
		return context.WithValue(ctx, closeSelectorFlipKey{}, 1)
	}
	if strings.Contains(data.SQL, "where check_artifact_id = $1::uuid") && f.stage.CompareAndSwap(2, 3) {
		return context.WithValue(ctx, closeSelectorFlipKey{}, 2)
	}
	return ctx
}

func (f *closeSelectorFlip) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if data.Err != nil {
		return
	}
	switch ctx.Value(closeSelectorFlipKey{}) {
	case 1:
		f.on()
	case 2:
		f.off()
		f.stage.Store(4)
	}
}

func TestACloseBindsItsLiveChecksToTheCapturedApprovalSelector(t *testing.T) {
	t.Parallel()
	for _, path := range closeRequestPaths {
		for _, flips := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/off_on_off=%t", path.name, flips), func(t *testing.T) {
				t.Parallel()
				flip := &closeSelectorFlip{}
				options, _ := testserver.ResultsGitHubCountedOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", closeBehind())
				options.Store, options.Tracer = storetest.Open(t), flip
				handler, _, _, _ := testserver.NewRegisteredTestServer(t, options)
				database := options.Store
				issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A close uses the captured Verification selector").Key
				apitest.PublishGatedSteps(t, handler, "CLOSE", []string{model.GatedStepCriteria})
				document := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.CiCheckBlock("k1", `when="after_merge"`)).Artifact.ID
				apitest.WriteKnownMergeOnBase(t, database, apitest.CloseCheckRepo, 12, apitest.MergeCommit, issue, "main", apitest.MergeCommit)
				testserver.CloseCheckResult(t, handler, issue, "k1", "pass", apitest.HeadCommit)
				apitest.WriteBranchAnswer(t, database, apitest.CloseCheckRepo, "main", apitest.HeadCommit, true)
				closeHolds(t, database, apitest.CloseCheckRepo, apitest.HeadCommit, apitest.MergeCommit, true)
				apitest.ApproveVersion(t, handler, document, "alice", 1)
				apitest.RequireTaken(t, "add a check with no result", apitest.EditDocument(t, handler, document, map[string]any{
					"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": apitest.CiCheckBlock("k2", `when="after_merge"`)}},
				}), http.StatusOK)
				apitest.WaitForArtifactVersion(t, handler, document, 2)
				if flips {
					flip.off = func() {
						apitest.SeedExec(t, database, "select the current Verification", `update projects set gated_steps = '{}' where key = 'CLOSE'`)
					}
					flip.on = func() {
						apitest.SeedExec(t, database, "select the approved Verification", `update projects set gated_steps = '{criteria}' where key = 'CLOSE'`)
					}
					flip.off()
					flip.stage.Store(1)
				}
				answer := closeRequestClose(t, handler, issue, path.statusChange)
				if flips {
					apitest.CloseCheckRefusal(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, "k2 (no, no_result)")
					if got := flip.stage.Load(); got != 4 {
						t.Fatalf("selector flip reached stage %d, want both writes during the live read", got)
					}
					apitest.CloseCheckStatus(t, database, issue, "triage", false)
					if got := apitest.CountRows(t, database, `select count(*) from events where issue_key = $1 and type = 'issue.closed'`, issue); got != 0 {
						t.Errorf("the refused close appended %d issue.closed events, want none", got)
					}
					return
				}
				apitest.RequireTaken(t, "close on the stable approved passing version", answer, http.StatusOK)
				apitest.CloseCheckStatus(t, database, issue, "done", true)
			})
		}
	}
}

func TestAClosePreservesAFrozenRefusalAtAnExistingPullRequestNumber(t *testing.T) {
	t.Parallel()
	passed := fmt.Sprintf("%040d", 113)
	for _, path := range closeRequestPaths {
		for _, row := range []struct {
			name, state, sha string
			changes          bool
		}{
			{name: "different_head", state: "open", sha: passed},
			{name: "different_state", state: "closed", sha: apitest.HeadCommit},
			{name: "changed_stored_proof", state: "open", sha: passed, changes: true},
		} {
			t.Run(path.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				handler, database, served, fake := testserver.ReadThroughGitHub(t, apitest.CloseCheckRepo)
				issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A held refusal keeps its exact pull request head").Key
				apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
				merged := apitest.CloseCheckStoredMerge(t, database, issue)
				testserver.CloseCheckResult(t, handler, issue, "k1", "pass", merged)
				testserver.CloseCheckResult(t, handler, issue, "k1", "pass", passed)
				testserver.CloseCheckResult(t, handler, issue, "k1", "fail", apitest.HeadCommit)
				apitest.WritePullRequestHeads(t, database, apitest.PullRequestHead{Repo: apitest.CloseCheckRepo, Number: 13, State: row.state, Issue: issue})
				apitest.SeedExec(t, database, "store a different head or state for the same pull request", `
					update pull_request_heads set head_sha = $1 where repo = $2 and number = 13
				`, row.sha, apitest.CloseCheckRepo)
				fake.Answers(closeAnswerAt(apitest.HeadCommit, apitest.OpenPullAt(13, issue)(apitest.CloseCheckRepo, apitest.HeadCommit)))
				testserver.ForgetCommitPullReads(t, served)
				finish := closeCheckHoldDiscovery(t, handler, served, issue, apitest.CloseCheckRepo, apitest.HeadCommit)
				defer finish()
				closeUnstoredPredicate(t, database, apitest.CloseCheckRepo, apitest.HeadCommit, issue)
				check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue), "k1")
				if check.PassStands.Answer != model.PassStandsNo || len(check.PassStands.Subjects) != 1 ||
					check.PassStands.Subjects[0].Basis.Commit != apitest.HeadCommit {
					t.Fatalf("the held live answer = %+v, want only the failing request head", check.PassStands)
				}
				var confirmations atomic.Int64
				(*api.ServerCloseConfirmingForTest(served)) = func(context.Context, string) func() {
					if confirmations.Add(1) == 1 && row.changes {
						apitest.SeedExec(t, database, "persist the newly observed head before confirmation", `
							update pull_request_heads set head_sha = $1 where repo = $2 and number = 13
						`, apitest.HeadCommit, apitest.CloseCheckRepo)
					}
					return nil
				}
				apitest.CloseCheckRefusal(t, closeRequestClose(t, handler, issue, path.statusChange), http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, fail)")
				if got := confirmations.Load(); row.changes && got < 2 {
					t.Errorf("the changed stored proof was confirmed %d times, want a reread", got)
				}
				apitest.CloseCheckStatus(t, database, issue, "triage", false)
				if got := apitest.CountRows(t, database, `select count(*) from events where issue_key = $1 and type = 'issue.closed'`, issue); got != 0 {
					t.Errorf("the refused close appended %d issue.closed events, want none", got)
				}
			})
		}
	}
}
