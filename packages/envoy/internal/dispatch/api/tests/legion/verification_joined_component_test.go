//go:build testhooks

package legion_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/verification"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// TestTheVerificationDecisionCountsAJoinedComponentThatMergesOfMainCarryToTheHead decides a joined
// delivery through real git and the real conflict worker. The API component is built off main's
// parent and reviewed at its own commit. The join is that commit with main merged in, and it joins
// no other component. The decision reads no protected merge candidate from GitHub, so the
// component's review can count at the join's head only through the worker's answer that merges of
// main alone lead from the component's commit to that head.
//
// The decision counts an attestation of a task that the delivery task needs also where its run
// names that task's own pull request (spec R25 (2)), not only where it names none. Both rows prove
// it with the carry. In one, the component's tasks name no pull request: the daemon confirms each
// with the repository alone, as it confirms any task that names none. In the other, they run on the
// component's own pull request, #71, which the decision does not refuse as a run that names another
// pull request.
//
// Two controls guard the pass. The merge gate's reads of the same workflow, with no merge candidate
// tree, name joined_merge_content as the one missing item: the fixture has a joined scope, and the
// decision passes by skipping that item, not because the delivery joins nothing. A decision with no
// conflict worker fails on the component: the pass comes from the worker's carry.
//
// A third row places api-review's launch on a third pull request, #72, at the component's commit,
// while its report names the component's pull request #71. The merge gate counts it, but its checks
// were read for #72, which is neither the join's pull request nor the attested task's own, so the
// decision refuses it and names #72 (spec R25).
func TestTheVerificationDecisionCountsAJoinedComponentThatMergesOfMainCarryToTheHead(t *testing.T) {
	t.Parallel()
	const joinPull = apitest.SettlementPull
	contract := testserver.NewTourContract(t)
	for _, row := range []joinedComponentRow{
		{name: "components that name no pull request"},
		{name: "components on their own pull request", componentPull: joinPull + 1},
		{name: "a review launched on a third pull request that names the component's", componentPull: joinPull + 1, thirdPull: joinPull + 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			testJoinedComponentDecision(t, contract, row)
		})
	}
}

// joinedComponentRow places one row's component tasks: api and api-review run on componentPull, 0
// for none. Where thirdPull is set, api-review's report names componentPull and its launch is then
// placed on thirdPull.
type joinedComponentRow struct {
	name                     string
	componentPull, thirdPull int
}

// testJoinedComponentDecision builds one row's fixture in its own rig and harness, so the rows run
// in parallel, and makes the row's checks.
func testJoinedComponentDecision(t *testing.T, contract *testserver.TourContract, row joinedComponentRow) {
	t.Helper()
	ctx := t.Context()
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: testserver.NewTaskWorkflowRig(t), Team: uuid.NewString()}
	h := mergewindowtest.NewHarness(t, f.Database, mergewindowtest.CountGitHub())
	const (
		repo       = mergewindowtest.Repo
		joinPull   = apitest.SettlementPull
		apiBranch  = "joined-verification-api"
		sinkBranch = "joined-verification-sink"
		apiPath    = "api-component.txt"
	)
	// GitHub's reads of Repo and of each pull a report names answer the harness's ids, so the
	// project records Repo's id and each report confirms its pull as production does.
	componentPull, thirdPull := row.componentPull, row.thirdPull
	f.ServeTaskPullIdentity(repo, joinPull)
	if componentPull != 0 {
		f.ServeTaskPullIdentity(repo, componentPull)
	}
	testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), repo)
	// The decision of a Legion pull request names a design gate that is not open as missing.
	h.Exec(`insert into design_gate_publications(issue, published_at, open, open_present) values ($1, now(), true, true)
		on conflict(issue) do update set open = excluded.open, open_present = excluded.open_present`, f.Issue.Key)

	work := h.Origin.Clone(t)
	git := func(args ...string) string { return h.Origin.Git(t, work, args...) }
	base := h.Origin.SHA("main")
	fork := git("rev-parse", base+"^1")
	apiHead := h.Origin.Commit(t, work, fork, "Implement API component", map[string]string{apiPath: "api\n"})
	git("checkout", "--quiet", "--detach", apiHead)
	git("merge", "--quiet", "--no-ff", "-m", "Merge main into the API component", base)
	joinHead := git("rev-parse", "HEAD")
	// The range from the component to the join must be one merge of main, or the worker's answer
	// would not be the forward-merge-only carry this test is about.
	if apiHead == joinHead || git("merge-base", base, apiHead) == base {
		t.Fatalf("the API component %s must be its own commit that lacks main %s; join=%s", apiHead, base, joinHead)
	}
	if parents := git("show", "-s", "--format=%P", joinHead); parents != apiHead+" "+base {
		t.Fatalf("the join %s has parents %s, want the API component %s then main %s", joinHead, parents, apiHead, base)
	}
	if git("show", joinHead+":"+apiPath) != "api" {
		t.Fatalf("the join %s does not keep the reviewed API content", joinHead)
	}

	openPull := func(number int, branch, head string) {
		t.Helper()
		ref := "refs/heads/" + branch
		git("push", "--quiet", "origin", head+":"+ref)
		if observed := h.Origin.Git(t, h.Origin.Repository(), "rev-parse", ref); observed != head {
			t.Fatalf("observed %s at %s, want %s", ref, observed, head)
		}
		if number == 0 {
			return
		}
		h.Open(number, f.Issue.Key, head, branch, "main")
		apitest.VerifyFixturePullRepository(t, f.Database, repo, number)
		h.Exec(`update pull_request_heads
			set base_sha = $3, base_sha_head = head_sha, base_sha_ref = base_ref, base_sha_event_at = event_at
			where repo = $1 and number = $2`, repo, number, base)
	}
	// The component's commit is pushed to its own branch, so the origin holds it apart from the
	// join. Its pull request, where the row has one, is open on main at B, as the join's is.
	openPull(componentPull, apiBranch, apiHead)
	if thirdPull != 0 {
		openPull(thirdPull, "joined-verification-third", apiHead)
	}
	openPull(joinPull, sinkBranch, joinHead)

	f.SetPlan(t,
		map[string]any{"id": "api", "role": "implementer", "merges": false},
		map[string]any{"id": "api-review", "role": "reviewer", "attests": []string{"api"}},
		apitest.WithFields(apitest.JoinedTask(), map[string]any{"needs": []string{"api"}}),
		apitest.ReviewOfJoin("final-review"),
		map[string]any{"id": "accept", "role": "acceptance", "needs": []string{"final-review"}},
	)
	launchConfirm := f.RequireMounted(t, http.MethodPut, "/issues/{key}/runs/{run}/launches/{number}")
	// run takes task and reports its pass at commit. With pull 0 it confirms the launch as the
	// daemon confirms a task that names no pull request: the repository alone, with no revision.
	// With names set, the report names that pull request of the repository.
	run := func(task string, worker testserver.TourCaller, commit string, pull, names int, body string) report.Receipt {
		t.Helper()
		attempt := testserver.TakeGeneratedRolesTask(t, f, apitest.TaskSlotIn(t, heldTaskWorkflow(t, contract, f.TaskWorkflowRig), task))
		binding := uuid.NewString()
		input := report.Binding{
			TeamRun: f.Team, Session: worker.Token, AgentKey: worker.Token, BindingID: binding,
			Repository: repo, ReadinessRevision: f.LaunchRevision(t, attempt),
		}
		if pull != 0 {
			input.PullRequest, input.Revision = pull, commit
		}
		response := apitest.WantStatus(t, "confirm "+task,
			f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, input), http.StatusOK)
		contract.Hold(t, launchConfirm, response)
		// Each launch freezes main at B as its review base: a review on a pull request takes that
		// pull's base, and every other launch the window's base. The component's joined scope is then
		// {B, apiHead}, which the control below names.
		if got := apitest.DecodeBody[report.Confirmation](t, response); got.ReportWriteRoute != report.DurableWriteRoute || got.ReviewBase != base {
			t.Fatalf("%s's confirmation has report route %q and review base %s, want %q and main %s",
				task, got.ReportWriteRoute, got.ReviewBase, report.DurableWriteRoute, base)
		}
		facts := report.Facts{Summary: "Finished " + task, Verdict: "pass", Commit: commit, Body: body}
		if names != 0 {
			facts.PullRequest = &report.ResultPullRequest{Repository: repo, Number: names}
		}
		return f.ReportFor(t, attempt, binding, worker, facts)
	}
	apiWork := run("api", f.Worker(t, "session-joined-api"), apiHead, componentPull, 0, "{}")
	reviewNames := 0
	if thirdPull != 0 {
		reviewNames = componentPull
	}
	apiReview := run("api-review", f.Worker(t, "session-joined-api-review"), apiHead, componentPull, reviewNames, "{}")
	join := run("join", f.Worker(t, "session-joined-joiner"), joinHead, joinPull, 0, "")
	finalReview := run("final-review", f.Worker(t, "session-joined-final-review"), joinHead, joinPull, 0, "{}")
	owner := f.Worker(t, "session-joined-architect")
	apitest.WantStatus(t, "the daemon names the architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []core.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
	accept := run("accept", owner, joinHead, joinPull, 0, "")
	if thirdPull != 0 {
		_, pullID := apitest.TestPullIDs(repo, thirdPull)
		h.Exec(`update workflow_run_launches
			set placement = placement || jsonb_build_object('pull_request', $3::integer, 'pull_id', $4::bigint)
			where issue_key = $1 and run_id::text = $2`, f.Issue.Key, apiReview.Run, thirdPull, pullID)
	}

	// The decision's one base lookup must read main at B, the base the worker's range is read
	// against, with no newer pushed tip of main kept.
	if carryBase, err := workflowstore.ReadCarryBase(ctx, f.Database.Pool, repo, joinPull); err != nil ||
		carryBase != (workflowstore.CarryBase{Ref: "main", SHA: base}) {
		t.Fatalf("the carry base of %s#%d = %+v, err=%v; want main at %s", repo, joinPull, carryBase, err, base)
	}
	// The decision takes the pull request from its stored head row, as GET /api/v2/verification does.
	var storedHead, storedRef, state string
	var owning *string
	if err := f.Database.Pool.QueryRow(ctx, `select head_sha, head_ref, state, verification_pr_issue($1, $2)
		from pull_request_heads where lower(repo) = $1 and number = $2`, repo, joinPull).Scan(&storedHead, &storedRef, &state, &owning); err != nil ||
		storedHead != joinHead || storedRef != sinkBranch || state != "open" || owning == nil || *owning != f.Issue.Key {
		t.Fatalf("the stored head of %s#%d is %s on %q (%s) for issue %v, err=%v; want %s on %q, open, for %s",
			repo, joinPull, storedHead, storedRef, state, owning, err, joinHead, sinkBranch, f.Issue.Key)
	}
	pr := verification.PR{Repo: repo, Number: joinPull, Head: joinHead, HeadRef: sinkBranch}

	// The served route's deps have no conflict worker and another GitHub. The decision reads the
	// carry through the harness's real worker, with a contents token of the harness's App.
	deps := *api.ServerDepsForTest(f.Served)
	deps.GitHub = h.GitHubClient(githubapptest.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t)))
	w, err := apiMoveDelivery.NewVerificationReader(deps).TaskWorkflow(ctx, f.Issue.Key)
	if err != nil {
		t.Fatalf("read the task workflow: %v", err)
	}
	if sink := apitest.TaskAttemptIn(t, *w, join.Run); !slices.Equal(sink.Inputs, []workflowstore.AttemptInput{{Attempt: apiWork.Run}}) {
		t.Fatalf("the join's inputs are %+v, want the API component attempt %s alone", sink.Inputs, apiWork.Run)
	}
	// namedElsewhere reads this pull request: the component's reports must name exactly the row's
	// pull request, so the row decides the placement the decision sees.
	for _, component := range []struct {
		receipt report.Receipt
		names   int
	}{{apiWork, componentPull}, {apiReview, componentPull}} {
		attempt := apitest.TaskAttemptIn(t, *w, component.receipt.Run)
		named := workflowstore.ResultPullRequest(&attempt)
		if component.names == 0 && named != nil ||
			component.names != 0 && (named == nil || named.Number != component.names || !strings.EqualFold(named.Repository, repo)) {
			t.Fatalf("the component report %s names %+v, want %s#%d (0 for none)", component.receipt.ID, named, repo, component.names)
		}
	}

	// Control of the fixture: with the gate's joined reads answered true and no merge candidate
	// tree, the merge gate misses exactly the candidate's content for the component's scope.
	gateReads := &joinedGateReads{}
	gated, err := w.MergeEvidence(ctx, gateReads, joinHead, repo, base, joinPull)
	wantGateMissing := []workflowstore.MissingEvidence{
		workflowstore.NewMissingJoinedMergeContent(apitest.TaskAttemptIn(t, *w, join.Run).TaskKey, joinHead, joinHead),
	}
	wantScopes := [][]workflowstore.JoinedContentScope{{{Base: base, Commit: apiHead}}}
	if err != nil || !gated.Accepted || !slices.Equal(gated.Missing, wantGateMissing) ||
		!slices.EqualFunc(gateReads.scopes, wantScopes, slices.Equal[[]workflowstore.JoinedContentScope]) {
		t.Fatalf("the merge gate's task evidence at %s = %+v (err=%v), asking the tree for scopes %v; want it accepted, missing only %+v, for scopes %v",
			joinHead, gated, err, gateReads.scopes, wantGateMissing, wantScopes)
	}

	// Control of the carry: with no conflict worker the range is unread, so the component's review
	// does not count and the decision fails.
	noWorker := deps
	noWorker.ConflictWorker = nil
	refused, err := verification.Decide(ctx, apiMoveDelivery.NewVerificationReader(noWorker), f.Issue.Key, pr)
	namesNoWorker := func(m verification.Missing) bool {
		return strings.Contains(m.Detail, "Dispatch has no conflict worker")
	}
	if err != nil || refused.Pass || countedRecord(refused, apiReview.ID) != nil || !slices.ContainsFunc(refused.Missing, namesNoWorker) {
		t.Fatalf("with no conflict worker the decision at %s = %+v (err=%v); want a failure that counts no report %s and names the missing worker",
			joinHead, refused, err, apiReview.ID)
	}

	worker, asked := recordForwardMerges(t, h.Evaluator.Worker)
	deps.ConflictWorker = worker
	decision, err := verification.Decide(ctx, apiMoveDelivery.NewVerificationReader(deps), f.Issue.Key, pr)
	if err != nil {
		t.Fatalf("decide %s#%d at %s: %v", repo, joinPull, joinHead, err)
	}
	// The asked ranges come from the decision's first pass, whatever it then counts, so they are
	// checked first: a failed pass below still shows what the worker was asked.
	wantAsks := []forwardMergeAsk{{base: base, pairs: []conflicts.ForwardMergePair{{From: apiHead, To: joinHead}}}}
	if got := asked(); !slices.EqualFunc(got, wantAsks, func(a, b forwardMergeAsk) bool {
		return a.base == b.base && slices.Equal(a.pairs, b.pairs)
	}) {
		t.Fatalf("the decision asked the conflict worker %+v; want one request against main %s for the range %s..%s alone",
			got, base, apiHead, joinHead)
	}
	if thirdPull != 0 {
		want := verification.Missing{Kind: verification.KindAttestation, Detail: fmt.Sprintf("task api-review (reviewer): report %s names %s#%d, not #%d",
			apiReview.ID, repo, thirdPull, joinPull)}
		if decision.Pass || countedRecord(decision, apiReview.ID) != nil || !slices.Contains(decision.Missing, want) {
			t.Fatalf("with api-review launched on %s#%d: the decision at %s = %+v; want a failure that counts no report %s and names %+v",
				repo, thirdPull, joinHead, decision, apiReview.ID, want)
		}
		return
	}
	if !decision.Pass || !decision.LegionPR || len(decision.Missing) != 0 {
		t.Fatalf("the decision at %s = %+v; want a pass on a Legion pull request with no missing item", joinHead, decision)
	}
	wantCarry := verification.Carry{From: apiHead, Answer: verification.CarryForwardMergeOnly}
	if review := countedRecord(decision, apiReview.ID); review == nil || review.Kind != verification.KindAttestation ||
		review.Commit != apiHead || review.Carried == nil || *review.Carried != wantCarry {
		t.Fatalf("the decision counted %+v for the API component's review %s; want an attestation at %s carried as %+v",
			review, apiReview.ID, apiHead, wantCarry)
	}
	for _, at := range []struct {
		receipt report.Receipt
		kind    string
	}{{finalReview, verification.KindAttestation}, {accept, verification.KindAcceptance}} {
		if record := countedRecord(decision, at.receipt.ID); record == nil || record.Kind != at.kind || record.Commit != joinHead || record.Carried != nil {
			t.Fatalf("the decision counted %+v for report %s; want an uncarried %s at the head %s", record, at.receipt.ID, at.kind, joinHead)
		}
	}
}

// joinedGateReads answers the merge gate's revision reads as the gate answers them for a join that
// keeps its reviewed components: each carry and each joined component reads true. Like the
// decision, it reads no protected merge candidate, so JoinedTree answers "". It keeps the scopes
// that MergeEvidence asks that tree for.
type joinedGateReads struct {
	scopes [][]workflowstore.JoinedContentScope
}

func (*joinedGateReads) Carries(context.Context, string, string) (bool, error) { return true, nil }

func (*joinedGateReads) JoinedContains(context.Context, string, string, string) (bool, error) {
	return true, nil
}

func (g *joinedGateReads) JoinedTree(_ context.Context, _, _ string, scopes []workflowstore.JoinedContentScope) (string, error) {
	g.scopes = append(g.scopes, slices.Clone(scopes))
	return "", nil
}

// forwardMergeAsk is one forward-merge request the conflict worker took: its base and its ranges.
type forwardMergeAsk struct {
	base  string
	pairs []conflicts.ForwardMergePair
}

// recordForwardMerges serves the conflict worker's protocol through worker, the real worker, and
// keeps each forward-merge request, so a test sees exactly which ranges a caller asked. Any other
// request fails the test: the decision asks the worker nothing else.
func recordForwardMerges(t *testing.T, worker *conflicts.Client) (*conflicts.Client, func() []forwardMergeAsk) {
	t.Helper()
	var mu sync.Mutex
	var asks []forwardMergeAsk
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/forward-merges" {
			t.Errorf("the conflict worker got %s %s; want only POST /v1/forward-merges", r.Method, r.URL.Path)
			http.Error(w, "not a forward-merge read", http.StatusNotFound)
			return
		}
		var req conflicts.ForwardMergeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		asks = append(asks, forwardMergeAsk{base: req.Base, pairs: slices.Clone(req.Pairs)})
		mu.Unlock()
		answer, err := worker.ForwardMerges(r.Context(), req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			t.Errorf("answer the forward-merge request: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	return conflicts.NewClient(server.URL, server.Client()), func() []forwardMergeAsk {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(asks)
	}
}

// countedRecord is the record decision counted for receipt id, or nil.
func countedRecord(decision verification.Decision, id string) *verification.Record {
	for i := range decision.Counted {
		if decision.Counted[i].ID == id {
			return &decision.Counted[i]
		}
	}
	return nil
}
