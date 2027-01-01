//go:build testhooks

package issuestate_test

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
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"

	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type closeSnapshotMutation struct {
	armed atomic.Bool
	fired atomic.Bool
	then  func()
}

type closeSnapshotMutationKey struct{}

func (m *closeSnapshotMutation) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "close_candidates as (") && m.armed.CompareAndSwap(true, false) {
		return context.WithValue(ctx, closeSnapshotMutationKey{}, true)
	}
	return ctx
}

func (m *closeSnapshotMutation) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(closeSnapshotMutationKey{}) != nil && data.Err == nil {
		m.then()
		m.fired.Store(true)
	}
}

func TestACloseUsesCapturedMergeContainment(t *testing.T) {
	t.Parallel()
	const (
		first  = "ad1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d"
		second = "ad2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d"
		passed = "ad3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d"
		failed = "ad4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d"
	)
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			mutation := &closeSnapshotMutation{}
			options, _ := testserver.ResultsGitHubCountedOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", closeBehind())
			options.Store, options.Tracer = storetest.Open(t), mutation
			handler, _, _, served := testserver.NewRegisteredTestServer(t, options)
			database := options.Store
			issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A close reads containment and branch placement together").Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", `when="after_merge"`))
			apitest.WriteKnownMergeOnBase(t, database, apitest.CloseCheckRepo, 11, first, issue, "main", first)
			apitest.WriteKnownMergeOnBase(t, database, apitest.CloseCheckRepo, 12, second, issue, "main", second)
			testserver.CloseCheckResult(t, handler, issue, "k1", "pass", passed)
			testserver.CloseCheckResult(t, handler, issue, "k1", "fail", failed)
			apitest.WriteBranchAnswer(t, database, apitest.CloseCheckRepo, "main", passed, true)
			apitest.WriteBranchAnswer(t, database, apitest.CloseCheckRepo, "main", failed, false)
			apitest.SeedExec(t, database, "set the result ancestry of both candidate merges", `
				insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
				values ($1, $2, $4, true, now()), ($1, $2, $5, true, now()),
				       ($1, $3, $4, false, now()), ($1, $3, $5, true, now())
				on conflict (repo, commit_sha, merge_sha) do update set holds = excluded.holds
			`, apitest.CloseCheckRepo, passed, failed, first, second)
			if got := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue), "k1").PassStands.Answer; got != model.PassStandsYes {
				t.Fatalf("before the close k1 = %s, want yes", got)
			}
			mutation.then = func() {
				closeHolds(t, database, apitest.CloseCheckRepo, first, second, true)
				apitest.SeedExec(t, database, "the failure also holds the containing merge", `
					update commit_holds set holds = true where repo = $1 and commit_sha = $2 and merge_sha = $3
				`, apitest.CloseCheckRepo, failed, first)
			}
			var confirmations atomic.Int64
			(*api.ServerCloseConfirmingForTest(served)) = func(context.Context, string) func() {
				if confirmations.Add(1) == 1 {
					apitest.WriteBranchAnswer(t, database, apitest.CloseCheckRepo, "main", failed, true)
					mutation.armed.Store(true)
				}
				return nil
			}
			apitest.CloseCheckRefusal(t, closeRequestClose(t, handler, issue, path), http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, fail)")
			if !mutation.fired.Load() || confirmations.Load() < 2 {
				t.Fatalf("mutation fired=%t, confirmations=%d; want the captured refusal to cause a reread", mutation.fired.Load(), confirmations.Load())
			}
			apitest.CloseCheckStatus(t, database, issue, "triage", false)
		})
	}
}

func TestARefusalFreezesItsBranchObservationBeforeFill(t *testing.T) {
	t.Parallel()
	const (
		head   = "ae1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e"
		passed = "ae2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e"
	)
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			hook := &branchReadHook{sha: passed}
			options, _ := testserver.ResultsGitHubCountedOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", closeBehind([2]string{"main", passed}))
			options.Store, options.Tracer = storetest.Open(t), hook
			handler, _, _, _ := testserver.NewRegisteredTestServer(t, options)
			database := options.Store
			issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A fill cannot replace the live refusal's observation").Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", `when="after_merge"`))
			apitest.WriteKnownMergeOnBase(t, database, apitest.CloseCheckRepo, 12, head, issue, "main", head)
			testserver.CloseCheckResult(t, handler, issue, "k1", "pass", passed)
			apitest.WriteBranchAnswer(t, database, apitest.CloseCheckRepo, "main", passed, false)
			apitest.SeedExec(t, database, "the pass holds the merge", `
				insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at) values ($1, $2, $3, true, now())
				on conflict (repo, commit_sha, merge_sha) do update set holds = true
			`, apitest.CloseCheckRepo, passed, head)
			hook.then = func() {
				apitest.SeedExec(t, database, "expire the negative answer after the live lookup", `
					update branch_commits set checked_at = now() - interval '6 minutes' where repo = $1 and branch = 'main' and sha = $2
				`, apitest.CloseCheckRepo, passed)
			}
			hook.armed.Store(true)
			apitest.RequireTaken(t, "the close after its negative observation expired", closeRequestClose(t, handler, issue, path), http.StatusOK)
			if !hook.fired.Load() {
				t.Fatal("the live read never looked up the negative branch answer")
			}
		})
	}
}

func TestAStoredLandingSetDoesNotSpendAnAttemptPerLanding(t *testing.T) {
	t.Parallel()
	runCloseCases(t, []closeCase{{name: "three_stored_landings", want: byPath(closeTaken.atOnce(), closeTaken.atOnce(), closeTaken), build: closeLinkedLandingsRig(3, true)}})
}

func TestARecoveredDefaultBranchPrecedesAMemoizedFailure(t *testing.T) {
	t.Parallel()
	var failing atomic.Bool
	failing.Store(true)
	var failed atomic.Int32
	options := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
		closeBehind([2]string{"main", apitest.MergeCommit}),
		apitest.GitHubRoute{Pattern: "GET /repos/" + apitest.CloseCheckRepo, Handler: func(w http.ResponseWriter, _ *http.Request) {
			if failing.Load() {
				failed.Add(1)
				w.WriteHeader(http.StatusBadGateway)
				fmt.Fprint(w, `{"message":"bad gateway"}`)
				return
			}
			fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, apitest.TestRepositoryIDOf(apitest.CloseCheckRepo), apitest.CloseCheckRepo)
		}})
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A close whose default branch the process recovers in its transaction").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CloseDocumentCheck)
	apitest.WriteKnownMergeOnBase(t, database, apitest.CloseCheckRepo, 12, apitest.HeadCommit, issue, "main", apitest.MergeCommit)
	testserver.CloseCheckResult(t, handler, issue, "d1", "pass", apitest.MergeCommit)
	var loads atomic.Int32
	var recovered atomic.Bool
	var failedFirst atomic.Int32
	(*api.ServerAfterIssueLoadForTest(served)) = func(ctx context.Context, key string) {
		if key != issue || loads.Add(1) != 1 {
			return
		}
		failing.Store(false)
		branch, read, _ := (*api.ServerBranchesForTest(served)).DefaultBranchOf(ctx, (*api.ServerDepsForTest(served)).ResultsGitHubForAPI(), nil, apitest.CloseCheckRepo, api.ServerResultsNowForTest(served))
		recovered.Store(branch == "main" && read == delivery.RepositoryReadable)
		failing.Store(true)
		failedFirst.Store(failed.Load())
	}
	failed.Store(0)
	answer := closeCheckPatch(t, handler, issue, "done")
	if failedFirst.Load() == 0 || !recovered.Load() || loads.Load() < 2 {
		t.Fatalf("premise: the close met %d failed repository reads, a process cache recovered to main inside its transaction (%t) and %d issue loads; want a failed read, the recovery and a second attempt",
			failedFirst.Load(), recovered.Load(), loads.Load())
	}
	if got := failed.Load() - failedFirst.Load(); got != 0 {
		t.Errorf("after the process recovered the default branch the close asked GitHub for the repository %d times, want none", got)
	}
	apitest.RequireTaken(t, "the close after the process recovered its default branch", answer, http.StatusOK)
	apitest.CloseCheckStatus(t, database, issue, "done", true)
}

// The close's first read finds no repository: GitHub answers 404. Inside its transaction the process
// reads the repository again and keeps main, which the confirmation compares against what the read
// saw, so the close reads again and takes main rather than its own unseen answer.
func TestARecoveredDefaultBranchPrecedesAMemoizedUnseenAnswer(t *testing.T) {
	t.Parallel()
	var hidden atomic.Bool
	hidden.Store(true)
	var unseen atomic.Int32
	options := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
		closeBehind([2]string{"main", apitest.MergeCommit}),
		apitest.GitHubRoute{Pattern: "GET /repos/" + apitest.CloseCheckRepo, Handler: func(w http.ResponseWriter, _ *http.Request) {
			if hidden.Load() {
				unseen.Add(1)
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"message":"Not Found"}`)
				return
			}
			fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, apitest.TestRepositoryIDOf(apitest.CloseCheckRepo), apitest.CloseCheckRepo)
		}})
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A close whose default branch the process sees after the close saw none").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CloseDocumentCheck)
	apitest.WriteKnownMergeOnBase(t, database, apitest.CloseCheckRepo, 12, apitest.HeadCommit, issue, "main", apitest.MergeCommit)
	testserver.CloseCheckResult(t, handler, issue, "d1", "pass", apitest.MergeCommit)
	(*api.ServerBranchesForTest(served)) = delivery.Branches{}
	var loads atomic.Int32
	var recovered atomic.Bool
	(*api.ServerAfterIssueLoadForTest(served)) = func(ctx context.Context, key string) {
		if key != issue || loads.Add(1) != 1 {
			return
		}
		hidden.Store(false)
		branch, read, _ := (*api.ServerBranchesForTest(served)).DefaultBranchOf(ctx, (*api.ServerDepsForTest(served)).ResultsGitHubForAPI(), nil, apitest.CloseCheckRepo,
			api.ServerResultsNowForTest(served).Add(delivery.BranchCommitStaleAfter))
		recovered.Store(branch == "main" && read == delivery.RepositoryReadable)
	}
	unseen.Store(0)
	answer := closeCheckPatch(t, handler, issue, "done")
	if unseen.Load() == 0 || !recovered.Load() || loads.Load() < 2 {
		t.Fatalf("premise: the close met %d unseen repository reads, a process cache recovered to main inside its transaction (%t) and %d issue loads; want an unseen read, the recovery and a second attempt",
			unseen.Load(), recovered.Load(), loads.Load())
	}
	apitest.RequireTaken(t, "the close after the process saw its default branch", answer, http.StatusOK)
	apitest.CloseCheckStatus(t, database, issue, "done", true)
}

func TestACloseReadsAgainADefaultBranchTheProcessReplacedOnce(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		branch string
		fails  bool
		status int
		code   string
		names  []string
	}{
		"moves":              {branch: "trunk", status: http.StatusConflict, code: apitest.CloseCheckNotPassing, names: []string{"d1 (no, no_result)"}},
		"one_refresh_failed": {branch: "main", fails: true, status: http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var branch atomic.Value
			branch.Store("main")
			var failing atomic.Bool
			options := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
				closeBehind([2]string{"main", apitest.MergeCommit}),
				apitest.GitHubRoute{Pattern: "GET /repos/" + apitest.CloseCheckRepo, Handler: func(w http.ResponseWriter, _ *http.Request) {
					if failing.Load() {
						w.WriteHeader(http.StatusBadGateway)
						fmt.Fprint(w, `{"message":"bad gateway"}`)
						return
					}
					fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":%q}`, apitest.TestRepositoryIDOf(apitest.CloseCheckRepo), apitest.CloseCheckRepo, branch.Load())
				}})
			handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
			issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A close whose default branch another reader refreshes").Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CloseDocumentCheck)
			apitest.WriteKnownMergeOnBase(t, database, apitest.CloseCheckRepo, 12, apitest.HeadCommit, issue, "main", apitest.MergeCommit)
			testserver.CloseCheckResult(t, handler, issue, "d1", "pass", apitest.MergeCommit)
			var loads atomic.Int32
			(*api.ServerAfterIssueLoadForTest(served)) = func(ctx context.Context, key string) {
				if key != issue || loads.Add(1) != 1 {
					return
				}
				branch.Store(c.branch)
				failing.Store(c.fails)
				(*api.ServerBranchesForTest(served)).DefaultBranchOf(ctx, (*api.ServerDepsForTest(served)).ResultsGitHubForAPI(), nil, apitest.CloseCheckRepo,
					api.ServerResultsNowForTest(served).Add(delivery.BranchCommitStaleAfter))
				failing.Store(false)
			}
			answer := closeCheckPatch(t, handler, issue, "done")
			if loads.Load() < 2 {
				t.Fatalf("premise: the close loaded its issue %d times, want a second attempt after the refresh", loads.Load())
			}
			if c.status == http.StatusOK {
				apitest.RequireTaken(t, "the close after another reader's failed refresh", answer, http.StatusOK)
			} else {
				apitest.CloseCheckRefusal(t, answer, c.status, c.code, c.names...)
			}
		})
	}
}

func TestACapturedCloseViewDecidesAsCapturedAfterLaterWrites(t *testing.T) {
	t.Parallel()
	const (
		merge  = "a01f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f"
		passed = "a02f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f"
	)
	handler, database, served := testserver.ResultsGitHubServed(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", closeBehind())
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A captured view decides as it was captured").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", `when="after_merge"`))
	apitest.WriteKnownMergeOnBase(t, database, apitest.CloseCheckRepo, 12, merge, issue, "main", merge)
	testserver.CloseCheckResult(t, handler, issue, "k1", "pass", passed)
	apitest.WriteBranchAnswer(t, database, apitest.CloseCheckRepo, "main", passed, true)
	apitest.SeedExec(t, database, "the pass holds the merge", `
		insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at) values ($1, $2, $3, true, now())
		on conflict (repo, commit_sha, merge_sha) do update set holds = true
	`, apitest.CloseCheckRepo, passed, merge)

	ctx := store.WithoutBeforeCommit(checkkit.WithCloseRequest(t.Context()))
	_, reader, err := closeDifferentialLive(ctx, served, issue)
	if err != nil {
		t.Fatalf("the live read: %v", err)
	}
	read := checkkit.NewCloseCheckReadForTest(checkkit.CloseCheckReadFieldsForTest{Copies: checkkit.CloseCopiesOfForTest(reader)})
	if (*checkkit.CloseCheckReadRunForTest(read)), err = issuekit.ServerCloseRunOfForTest(served.Server, ctx, reader); err != nil {
		t.Fatalf("the close's run: %v", err)
	}
	capture := func() *issuekit.CloseViewForTest {
		view, err := issuekit.ServerCaptureCloseViewForTest(served.Server, ctx, (*api.ServerDepsForTest(served)).Store.Pool, issue, read, checkkit.CloseRunQueriesForTest((*checkkit.CloseCheckReadRunForTest(read)), nil, checkkit.CloseCheckReadCopiesForTest(read)))
		if err != nil {
			t.Fatalf("capture the close's view: %v", err)
		}
		return view
	}
	decide := func(view *issuekit.CloseViewForTest) checkkit.StoredDecisionForTest {
		decided, err := issuekit.ServerDecideFromStorageForTest(served.Server, ctx, issue, read, view, false, checkkit.CloseCheckReadRemoteForTest(read, ctx), nil)
		if err != nil {
			t.Fatalf("decide over the view: %v", err)
		}
		return decided
	}
	view := capture()
	before := decide(view)
	if checkkit.StoredDecisionAnswersForTest(&before)["k1"] != model.PassStandsYes || checkkit.CloseMissesAnyForTest((*checkkit.StoredDecisionMissesForTest(&before))) {
		t.Fatalf("the captured view decides %v with misses %+v, want k1 yes with none", checkkit.StoredDecisionAnswersForTest(&before), (*checkkit.StoredDecisionMissesForTest(&before)))
	}
	inputs, err := issuekit.CloseViewInputsOfForTest(*view, issue, false)
	if err != nil {
		t.Fatalf("the captured inputs: %v", err)
	}
	repo := strings.ToLower(apitest.CloseCheckRepo)

	apitest.WriteBranchAnswer(t, database, apitest.CloseCheckRepo, "main", passed, false)
	testserver.CloseCheckResult(t, handler, issue, "k1", "fail", passed)
	apitest.SeedExec(t, database, "gate the project's Verification", `update projects set gated_steps = '{criteria}' where key = 'CLOSE'`)
	apitest.SeedExec(t, database, "store a CI checks map for the repository", `
		with stored as (
			insert into ci_check_maps (repo, commit_sha, blob_sha, app_id, apps) values ($1, 'c0', 'b0', 15368, '{}') returning id
		)
		insert into ci_check_map_heads (repo, map_id, commit_sha, read_seq) select $1, id, 'c0', 1 from stored
	`, repo)

	if after := decide(view); !checkkit.StoredDecisionDecidesAsForTest(after, checkkit.StoredDecisionAnswersForTest(&before), checkkit.StoredDecisionReasonsForTest(&before)) {
		t.Errorf("after later writes the captured view decides %v (%v) with misses %+v, want %v (%v)",
			checkkit.StoredDecisionAnswersForTest(&after), checkkit.StoredDecisionReasonsForTest(&after), (*checkkit.StoredDecisionMissesForTest(&after)), checkkit.StoredDecisionAnswersForTest(&before), checkkit.StoredDecisionReasonsForTest(&before))
	}
	if got, err := issuekit.CloseViewInputsOfForTest(*view, issue, false); err != nil || !got.Equal(inputs) {
		t.Errorf("after later writes the captured inputs are %+v, %v; want %+v", got, err, inputs)
	}
	capturedMaps, err := cichecks.DecodeHeads(checkkit.CloseCIMapsForTest((*issuekit.CloseViewStoredForTest(view))))
	if err != nil {
		t.Fatal(err)
	}
	if _, mapped := capturedMaps[repo]; mapped || checkkit.CloseInputsRowApprovalRequiredForTest(issuekit.CloseViewInputsForTest(view)) {
		t.Errorf("after later writes the captured view holds the CI map %t and an approval requirement %t, want neither", mapped, checkkit.CloseInputsRowApprovalRequiredForTest(issuekit.CloseViewInputsForTest(view)))
	}
	fresh := capture()
	if checkkit.StoredDecisionAnswersOfForTest(decide(fresh))["k1"] == model.PassStandsYes {
		t.Error("a capture after the writes still passes k1, so the writes changed no decision")
	}
	if got, err := issuekit.CloseViewInputsOfForTest(*fresh, issue, false); err != nil || got.Equal(inputs) {
		t.Errorf("a capture after the writes holds the inputs %+v, %v; want other results than %+v", got, err, inputs)
	}
	freshMaps, err := cichecks.DecodeHeads(checkkit.CloseCIMapsForTest((*issuekit.CloseViewStoredForTest(fresh))))
	if err != nil {
		t.Fatal(err)
	}
	if _, mapped := freshMaps[repo]; !mapped || !checkkit.CloseInputsRowApprovalRequiredForTest(issuekit.CloseViewInputsForTest(fresh)) {
		t.Errorf("a capture after the writes holds the CI map %t and an approval requirement %t, want both", mapped, checkkit.CloseInputsRowApprovalRequiredForTest(issuekit.CloseViewInputsForTest(fresh)))
	}
}

func TestACloseReadsAgainWhenItsApprovalSelectorChanges(t *testing.T) {
	t.Parallel()
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			handler, database, served := testserver.ResultsGitHubServed(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", closeBehind())
			issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A close confirms which Verification version it read").Key
			apitest.PublishGatedSteps(t, handler, "CLOSE", []string{model.GatedStepCriteria})
			document := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.CiCheckBlock("k1", `when="after_merge"`)).Artifact.ID
			apitest.WriteKnownMergeOnBase(t, database, apitest.CloseCheckRepo, 12, apitest.MergeCommit, issue, "main", apitest.MergeCommit)
			testserver.CloseCheckResult(t, handler, issue, "k1", "pass", apitest.HeadCommit)
			apitest.WriteBranchAnswer(t, database, apitest.CloseCheckRepo, "main", apitest.HeadCommit, true)
			closeHolds(t, database, apitest.CloseCheckRepo, apitest.HeadCommit, apitest.MergeCommit, true)
			apitest.ApproveVersion(t, handler, document, "alice", 1)
			apitest.RequireTaken(t, "save a version that adds k2", apitest.EditDocument(t, handler, document, map[string]any{
				"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": apitest.CiCheckBlock("k2", `when="after_merge"`)}},
			}), http.StatusOK)
			apitest.WaitForArtifactVersion(t, handler, document, 2)
			before := apitest.ReadResults(t, handler, issue)
			if len(before.Checks) != 1 || apitest.CheckOf(t, before, "k1").PassStands.Answer != model.PassStandsYes {
				t.Fatalf("the approved version's checks = %+v, want only k1 passing", before.Checks)
			}
			var confirmations atomic.Int64
			(*api.ServerCloseConfirmingForTest(served)) = func(context.Context, string) func() {
				if confirmations.Add(1) == 1 {
					apitest.SeedExec(t, database, "the project no longer selects the approved version", `update projects set gated_steps = '{}' where key = 'CLOSE'`)
				}
				return nil
			}
			apitest.CloseCheckRefusal(t, closeRequestClose(t, handler, issue, path), http.StatusConflict, apitest.CloseCheckNotPassing, "k2")
			if got := confirmations.Load(); got < 2 {
				t.Errorf("the close confirmed %d times, want a reread of the newly selected version", got)
			}
			apitest.CloseCheckStatus(t, database, issue, "triage", false)
		})
	}
}

func TestACapturedCloseViewHoldsTheDeploysItsStatementRead(t *testing.T) {
	t.Parallel()
	mutation := &closeSnapshotMutation{}
	options, github := testserver.AfterMergeGitHubOptions(t, nil)
	options.Store, options.Tracer = storetest.Open(t), mutation
	handler, _, _, served := testserver.NewRegisteredTestServer(t, options)
	rig := &testserver.AfterMergeRig{Handler: handler, Database: options.Store, Github: github, Served: served}
	issue := rig.Issue(t, "A captured close reads its deploys with its other facts",
		":::check{#live when=\"after_merge\" subject=\"production\" program=\"worker\"}\nThe worker answers.\n:::\n")
	apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 200, apitest.HeadCommit, issue, "main", apitest.AfterMergeM)
	github.Carry("main", apitest.AfterMergeM, apitest.AfterMergeC1, apitest.AfterMergeC2)
	github.Hold(apitest.AfterMergeM, apitest.AfterMergeC1, apitest.AfterMergeC2)
	deployed := apitest.PostDeploy(t, handler, apitest.DeployBody("worker", apitest.AfterMergeC1), http.StatusCreated)
	rig.Record(t, issue, "live", "tester", "pass", apitest.AfterMergeC1)

	ctx := store.WithoutBeforeCommit(checkkit.WithCloseRequest(t.Context()))
	_, reader, err := closeDifferentialLive(ctx, served, issue)
	if err != nil {
		t.Fatalf("the live read: %v", err)
	}
	read := checkkit.NewCloseCheckReadForTest(checkkit.CloseCheckReadFieldsForTest{Copies: checkkit.CloseCopiesOfForTest(reader)})
	if (*checkkit.CloseCheckReadRunForTest(read)), err = issuekit.ServerCloseRunOfForTest(served.Server, ctx, reader); err != nil {
		t.Fatalf("the close's run: %v", err)
	}
	capture := func() *issuekit.CloseViewForTest {
		view, err := issuekit.ServerCaptureCloseViewForTest(served.Server, ctx, (*api.ServerDepsForTest(served)).Store.Pool, issue, read, checkkit.CloseRunQueriesForTest((*checkkit.CloseCheckReadRunForTest(read)), nil, checkkit.CloseCheckReadCopiesForTest(read)))
		if err != nil {
			t.Fatalf("capture the close's view: %v", err)
		}
		return view
	}
	decide := func(view *issuekit.CloseViewForTest) string {
		decided, err := issuekit.ServerDecideFromStorageForTest(served.Server, ctx, issue, read, view, false, checkkit.CloseCheckReadRemoteForTest(read, ctx), nil)
		if err != nil {
			t.Fatalf("decide over the view: %v", err)
		}
		return checkkit.StoredDecisionAnswersForTest(&decided)["live"]
	}
	mutation.then = func() {
		apitest.PostDeploy(t, handler, apitest.DeployBody("worker", apitest.AfterMergeC2), http.StatusCreated)
	}
	mutation.armed.Store(true)
	view := capture()
	if !mutation.fired.Load() {
		t.Fatal("no deploy was recorded after the capture statement")
	}
	if got := issuekit.CloseViewDeploysForTest(view)["acme/widgets"]; checkkit.CurrentDeploysAnswerErrForTest(&got) != nil || len(checkkit.CurrentDeploysAnswerDeploysForTest(&got)) != 1 || checkkit.CurrentDeploysAnswerDeploysForTest(&got)[0].ID != deployed.ID {
		t.Errorf("the view captured the deploys %+v (%v), want only deploy %d, current when its statement ran", checkkit.CurrentDeploysAnswerDeploysForTest(&got), checkkit.CurrentDeploysAnswerErrForTest(&got), deployed.ID)
	}
	if got := decide(view); got != model.PassStandsYes {
		t.Errorf("the captured view decides live %s, want yes on the deploy its statement read", got)
	}
	fresh := capture()
	if got := issuekit.CloseViewDeploysForTest(fresh)["acme/widgets"]; len(checkkit.CurrentDeploysAnswerDeploysForTest(&got)) != 1 || checkkit.CurrentDeploysAnswerDeploysForTest(&got)[0].ID == deployed.ID {
		t.Errorf("a capture after the newer deploy holds %+v, want only the newer deploy", checkkit.CurrentDeploysAnswerDeploysForTest(&got))
	}
	if got := decide(fresh); got == model.PassStandsYes {
		t.Error("a capture after the newer deploy still passes the live check on the superseded deploy")
	}
}
