//go:build testhooks

package legion_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// joinedInputRig is one issue whose joined task merges inputs that each passed on a pull request of
// its own, over a real Git origin. The joined reads (JoinedComponentPreserved) compare that origin.
// The gate's forward-merge worker is absent, so a forward-merge read never answers.
type joinedInputRig struct {
	testserver.TaskSettlementFixture
	h    *mergewindowtest.Harness
	work string
	base string
	deps core.Deps
}

func newJoinedInputRig(t *testing.T) joinedInputRig {
	t.Helper()
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: testserver.NewTaskWorkflowRig(t), Team: uuid.NewString()}
	f.ServeRepositoryRead(mergewindowtest.Repo)
	testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), mergewindowtest.Repo)
	h := mergewindowtest.NewHarness(t, f.Database)
	work := h.Origin.Clone(t)
	transport := &apitest.JoinedContentGitTransport{Dir: work, Env: h.Origin.Environment(), Compared: make(map[[2]string]int)}
	deps := (*api.ServerDepsForTest(f.Served))
	deps.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: transport}))
	deps.ConflictWorker = nil
	owner, name, _ := strings.Cut(mergewindowtest.Repo, "/")
	token, _, err := deps.GitHub.RepositoryContentsToken(t.Context(), owner, name)
	if err != nil {
		t.Fatal(err)
	}
	transport.ContentsToken = token
	return joinedInputRig{TaskSettlementFixture: f, h: h, work: work, base: h.Origin.SHA("main"), deps: deps}
}

func (r joinedInputRig) git(t *testing.T, args ...string) string {
	t.Helper()
	return r.h.Origin.Git(t, r.work, args...)
}

func (r joinedInputRig) Commit(t *testing.T, parent, message string, files map[string]string) string {
	t.Helper()
	return r.h.Origin.Commit(t, r.work, parent, message, files)
}

// contains reports whether commit is an ancestor of head in the origin.
func (r joinedInputRig) contains(t *testing.T, head, commit string) bool {
	t.Helper()
	return r.git(t, "merge-base", commit, head) == commit
}

// open pushes head to branch and opens pull request number from it into main.
func (r joinedInputRig) Open(t *testing.T, number int, branch, head string) {
	t.Helper()
	r.git(t, "push", "--quiet", "origin", head+":refs/heads/"+branch)
	r.h.Open(number, r.Issue.Key, head, branch, "main")
	r.ServeTaskPullIdentity(mergewindowtest.Repo, number)
	apitest.VerifyFixturePullRepository(t, r.Database, mergewindowtest.Repo, number)
}

// run takes task, binds its launch to head on pull request number and reports a pass at head.
func (r joinedInputRig) Run(t *testing.T, task, session, head string, number int, body string) report.Receipt {
	t.Helper()
	attempt := r.Take(t, task, r.Team)
	worker := r.Worker(t, session)
	binding := uuid.NewString()
	apitest.WantStatus(t, "confirm "+task+" at its exact head", r.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, r.Daemon, map[string]any{
		"team_run": r.Team, "session": session, "agent_key": session, "binding_id": binding,
		"repository": mergewindowtest.Repo, "pull_request": number, "revision": head,
		"readiness_revision": r.LaunchRevision(t, attempt),
	}), http.StatusOK)
	return r.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Finished " + task, Verdict: "pass", Commit: head, Body: body})
}

// writeFact records GitHub's fact about pull request number as the intake does: its state, and its
// merge commit when merge is not empty. The time is the database's clock, so the fact is newer than
// every fact before it.
func (r joinedInputRig) writeFact(t *testing.T, number int, branch, head, state, merge string) {
	t.Helper()
	r.writeFactAt(t, number, branch, head, state, merge, r.clock(t))
}

func (r joinedInputRig) clock(t *testing.T) time.Time {
	t.Helper()
	var at time.Time
	if err := r.Database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}

func (r joinedInputRig) writeFactAt(t *testing.T, number int, branch, head, state, merge string, at time.Time) {
	t.Helper()
	fact := delivery.PullRequestHead{
		Repo: mergewindowtest.Repo, Number: number, HeadSHA: head, HeadRef: branch, BaseRef: "main",
		PullRepositoryID: mergewindowtest.RepositoryID, PullRequestID: mergewindowtest.PullRequestID(number),
		IssueKey: &r.Issue.Key, AttributionSource: "title", AttributionComplete: true, VerifiedHeadRepository: mergewindowtest.Repo,
		State: state, EventAt: &at, CheckedAt: &at,
	}
	if merge != "" {
		fact.MergeCommitSHA, fact.MergedAt = merge, &at
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), r.Database.Pool, api.ServerDepsForTest(r.Served).Events, fact); err != nil {
		t.Fatalf("record pull request #%d %s at %s: %v", number, state, head, err)
	}
	apitest.VerifyFixturePullRepository(t, r.Database, mergewindowtest.Repo, number)
}

// mergeCarries returns, sorted, the receipts the issue's merged pull request number carries at head
// from a post-merge proof: plain carry rows, with no joined scope, whose base is the merge commit.
func (r joinedInputRig) mergeCarries(t *testing.T, number int, head, merge string) []string {
	t.Helper()
	var receipts []string
	if err := r.Database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(receipt_id::text order by receipt_id::text), '{}')
		from workflow_task_carried_heads
		where issue_key = $1 and repository = lower($2) and pull_request = $3 and base_ref = 'main'
		  and head_sha = $4 and base_sha = $5 and joined_scopes is null and not joined_withdrawn`,
		r.Issue.Key, mergewindowtest.Repo, number, head, merge).Scan(&receipts); err != nil {
		t.Fatalf("read the carry of #%d at %s: %v", number, head, err)
	}
	return receipts
}

// TestAJoinedMergeDeliversOnlyInputsItsHeadContains follows a joined pull request merged outside
// the gate, so no joined carry exists for its head, through the order the merged-PR close bug of
// the earlier daemon (closeOtherTaskPullRequests) took: the merge event, then the close of every
// input's own pull request, then a forward-merge read that never answers. The joined delivery is
// not credited before a read proves its inputs (R51: unknown evidence is not delivery). The
// check-state settlement the merge wakes then reads each input's passed commit against the
// protected merge commit, the tree that landed, with no forward-merge read. When the landed tree
// holds every input, the merged pull request carries each input's receipt, the joined task is
// delivered and verified close succeeds. When the merged head lacks input b, or the head holds b but
// the protected merge lands a tree without it, nothing is carried, the joined task stays undelivered
// and verified close names it.
func TestAJoinedMergeDeliversOnlyInputsItsHeadContains(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		joinsB bool
		landsB bool
	}{
		{name: "the merged head contains every input", joinsB: true, landsB: true},
		{name: "the merged head lacks input b", joinsB: false, landsB: false},
		{name: "the head holds input b but the landed tree drops it", joinsB: true, landsB: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newJoinedInputRig(t)
			const joinedPull, aPull, bPull = 70, 71, 72
			aHead := r.Commit(t, r.base, "Contribute a", map[string]string{"a.txt": "a\n"})
			bHead := r.Commit(t, r.base, "Contribute b", map[string]string{"b.txt": "b\n"})
			var joinedHead string
			if tc.joinsB {
				r.git(t, "checkout", "--quiet", "--detach", aHead)
				r.git(t, "merge", "--quiet", "--no-ff", "-m", "Join a and b", bHead)
				joinedHead = r.git(t, "rev-parse", "HEAD")
			} else {
				joinedHead = r.Commit(t, aHead, "Join a alone", map[string]string{"joined.txt": "a alone\n"})
			}
			if !r.contains(t, joinedHead, aHead) || r.contains(t, joinedHead, bHead) != tc.joinsB {
				t.Fatalf("joined head %s: contains a=%t b=%t, want a and b=%t",
					joinedHead, r.contains(t, joinedHead, aHead), r.contains(t, joinedHead, bHead), tc.joinsB)
			}
			r.Open(t, aPull, "input-a", aHead)
			r.Open(t, bPull, "input-b", bHead)
			r.Open(t, joinedPull, "joined", joinedHead)
			r.SetPlan(t, map[string]any{"id": "a", "role": "implementer"}, map[string]any{"id": "b", "role": "implementer"},
				map[string]any{"id": "joined", "role": "joiner", "needs": []string{"a", "b"}, "merges": true})
			a := r.Run(t, "a", "session-a", aHead, aPull, "{}")
			b := r.Run(t, "b", "session-b", bHead, bPull, "{}")
			joined := r.Run(t, "joined", "session-joined", joinedHead, joinedPull, "")

			// The merge event: GitHub merged the joined pull request into main outside the gate.
			tree := r.git(t, "merge-tree", "--write-tree", r.base, joinedHead)
			if tc.joinsB && !tc.landsB {
				// The landed tree is a's alone. The joined head stays a parent of the merge, so b stays an
				// ancestor of the merge where the joined head joins it, but b's file does not land.
				tree = r.git(t, "rev-parse", aHead+"^{tree}")
			}
			merge := r.git(t, "commit-tree", tree, "-p", r.base, "-p", joinedHead, "-m", "Merge the joined pull request outside the gate")
			if lands := r.git(t, "ls-tree", "--name-only", merge, "b.txt") == "b.txt"; lands != tc.landsB || r.contains(t, merge, bHead) != tc.joinsB {
				t.Fatalf("protected merge %s: lands b.txt=%t and contains b=%t, want %t and %t", merge, lands, r.contains(t, merge, bHead), tc.landsB, tc.joinsB)
			}
			r.writeFact(t, joinedPull, "joined", joinedHead, "merged", merge)
			// The closure consumer: each input's own pull request closes after the merge.
			r.writeFact(t, aPull, "input-a", aHead, "closed", "")
			r.writeFact(t, bPull, "input-b", bHead, "closed", "")

			closer := testserver.CloseRig{RouteTour: r.RouteTour, Project: core.LegionProjectOfForTest(r.Issue.Key), Issue: r.Issue.Key, Daemon: r.Daemon}
			before := r.Workflow(t)
			if got := apitest.TaskAttemptIn(t, before, joined.Run); got.Delivered || got.Report == nil || got.Report.ID != joined.ID {
				t.Fatalf("a joined merge that no carry and no post-merge read proves counts as delivered: %+v", got)
			}
			if pull := before.Pull(mergewindowtest.Repo, joinedPull); pull == nil || !pull.Protected || pull.Merge != merge || pull.Head != joinedHead {
				t.Fatalf("the joined pull request is not the protected merge %s of head %s: %+v", merge, joinedHead, pull)
			}
			for _, input := range []report.Receipt{a, b} {
				if got := apitest.TaskAttemptIn(t, before, input.Run); !got.PassStands || got.Delivered || got.Report == nil || got.Report.ID != input.ID {
					t.Fatalf("after its pull request closed, input %s must keep its standing pass and get no delivery credit: %+v", input.Run, got)
				}
			}
			if got := r.mergeCarries(t, joinedPull, joinedHead, merge); len(got) != 0 {
				t.Fatalf("the merge carries %v before any read, want none", got)
			}
			testserver.WantCloseRefused(t, closer.Close(t, closer.Daemon, uuid.NewString(), closer.Revision(t)), apicode.CloseDeliveryMissing, "joined")

			// The forward-merge read never answers: the settler's gate has no forward-merge worker.
			marks, _, err := apidelivery.DueMarksOfForTest(t.Context(), r.Database.Pool, r.Issue.Key)
			if err != nil || len(marks) == 0 {
				t.Fatalf("the merge and the closes left no due settlement: marks=%v err=%v", marks, err)
			}
			settler := apidelivery.NewCheckStatesSettlerForTest(r.deps, nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
			for round := 1; ; round++ {
				more, err := apidelivery.CheckStatesSettlerSettleRoundForTest(settler, t.Context(), r.Issue.Key)
				if err != nil {
					t.Fatalf("settle round %d after the merge: %v", round, err)
				}
				if !more {
					break
				}
				if round == 5 {
					t.Fatal("the settlement after the merge still owed work after five rounds")
				}
			}

			after := r.Workflow(t)
			got := apitest.TaskAttemptIn(t, after, joined.Run)
			carried := r.mergeCarries(t, joinedPull, joinedHead, merge)
			if !tc.landsB {
				if got.Delivered || len(carried) != 0 {
					t.Fatalf("a protected merge %s whose tree lacks input b at %s: delivered=%t carried=%v, want no delivery and no carry", merge, bHead, got.Delivered, carried)
				}
				if input := apitest.TaskAttemptIn(t, after, b.Run); input.Delivered || !input.PassStands {
					t.Fatalf("input b, absent from the landed tree, must stay unsettled: %+v", input)
				}
				testserver.WantCloseRefused(t, closer.Close(t, closer.Daemon, uuid.NewString(), closer.Revision(t)), apicode.CloseDeliveryMissing, "joined")
				if state := closer.CloseState(t, closer.Daemon); state.State != "open" || closer.Events(t, "issue.closed") != 0 {
					t.Fatalf("a joined merge that lacks an input closed the issue: %+v", state)
				}
				return
			}
			want := []string{a.ID, b.ID}
			slices.Sort(want)
			if !slices.Equal(carried, want) {
				t.Fatalf("the post-merge read carried %v at merge %s, want the input receipts %v", carried, merge, want)
			}
			if !got.Delivered || got.Report == nil || got.Report.ID != joined.ID {
				t.Fatalf("the merged head %s contains every input, yet the joined task is not delivered: %+v", joinedHead, got)
			}
			testserver.WantClosed(t, closer.Close(t, closer.Daemon, uuid.NewString(), closer.Revision(t)), core.CloseOutcomeClosedForTest)
		})
	}
}

type approvedJoin struct {
	joinedInputRig
	input, head   string
	inputReceipt  report.Receipt
	join, receipt string
	gate          *apidelivery.GateReader
}

const joinInputPull, joinOutputPull = 71, 72

func newApprovedJoin(t *testing.T) approvedJoin {
	t.Helper()
	r := newJoinedInputRig(t)
	const repo = mergewindowtest.Repo
	input := r.Commit(t, r.base, "Write the input", map[string]string{"input.txt": "input\n"})
	head := r.Commit(t, input, "Join the checked input", map[string]string{"joined.txt": "joined\n"})
	r.Open(t, joinInputPull, "input", input)
	r.Open(t, joinOutputPull, "output", head)
	r.SetPlan(t, map[string]any{"id": "input", "role": "implementer", "merges": false},
		map[string]any{"id": "join", "role": "joiner", "attests": []string{"input"}, "merges": true,
			"repository": repo, "pull_request": joinOutputPull},
		map[string]any{"id": "follow", "role": "reviewer", "attests": []string{"join"}})
	inputReceipt := r.Run(t, "input", "session-input", input, joinInputPull, "{}")
	join := r.Take(t, "join", r.Team)
	worker, binding := r.Worker(t, "session-join"), uuid.NewString()
	apitest.WantStatus(t, "confirm the joining attester as review", r.Call(t, http.MethodPut,
		"/runs/"+join+"/launches/1"+apitest.DurableReportBind, r.Daemon, report.Binding{
			TeamRun: r.Team, Session: worker.Token, AgentKey: worker.Token, BindingID: binding, RoleType: "review",
			Repository: repo, PullRequest: joinOutputPull, Revision: head, ReadinessRevision: r.LaunchRevision(t, join),
		}), http.StatusOK)
	receipt := r.ReportFor(t, join, binding, worker, report.Facts{
		Summary: "Checked the input and published the join", Commit: head, Verdict: "pass", Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: repo, Number: joinOutputPull, RepositoryID: mergewindowtest.RepositoryID,
			PullID: mergewindowtest.PullRequestID(joinOutputPull)},
	})
	r.Run(t, "follow", "session-follow", head, joinOutputPull, "{}")
	return approvedJoin{joinedInputRig: r, input: input, head: head, inputReceipt: inputReceipt,
		join: join, receipt: receipt.ID, gate: apidelivery.NewGateReader(r.deps, nil)}
}

func (r approvedJoin) settle(t *testing.T) {
	t.Helper()
	if err := apidelivery.GateReaderSettleJoinedTaskMergesForTest(r.gate, t.Context(), r.Issue.Key); err != nil {
		t.Fatal(err)
	}
}

func (r approvedJoin) read(t *testing.T) *workflowstore.TaskWorkflow {
	t.Helper()
	w, err := workflowstore.ReadTaskWorkflow(t.Context(), r.Database.Pool, r.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func (r approvedJoin) approve(t *testing.T) {
	t.Helper()
	const repo = mergewindowtest.Repo
	r.settle(t)
	before := r.read(t)
	if !before.HasJoinedApproval(before.Pull(repo, joinOutputPull), r.receipt) {
		t.Error("the gate's scan did not approve the distinct input in the attester's output")
		if results, err := r.gate.ResultsAt(t.Context(), r.Issue.Key, r.head, repo, r.base, joinOutputPull); err != nil || !results.AcceptancePassed {
			t.Fatalf("the exact pull's gate could not approve the joined content either: %+v, %v", results, err)
		}
		before = r.read(t)
	}
	if !before.HasJoinedApproval(before.Pull(repo, joinOutputPull), r.receipt) {
		t.Fatal("the exact pull has no joined approval to settle after the merge")
	}
}

func (r approvedJoin) merge(t *testing.T, tree string) string {
	t.Helper()
	merge := r.git(t, "commit-tree", tree, "-p", r.base, "-p", r.head, "-m", "Merge the checked join")
	r.git(t, "push", "--quiet", "origin", merge+":refs/heads/main")
	return merge
}

func TestARecordedAttesterLandsItsJoinedApproval(t *testing.T) {
	t.Parallel()
	r := newApprovedJoin(t)
	const repo = mergewindowtest.Repo
	r.approve(t)
	merge := r.merge(t, r.git(t, "rev-parse", r.head+"^{tree}"))
	r.h.PushMain(r.base, merge)
	r.writeFact(t, joinOutputPull, "output", r.head, "merged", merge)
	r.writeFact(t, joinInputPull, "input", r.input, "closed", "")
	unsettled := r.read(t)
	if !unsettled.JoinedDeliveryOwed(unsettled.Pull(repo, joinOutputPull), unsettled.Attempt(r.join).Report) {
		t.Fatal("the protected merge did not leave the checked joined approval to settle")
	}
	r.settle(t)
	landed := r.read(t)
	if landed.JoinedDeliveryOwed(landed.Pull(repo, joinOutputPull), landed.Attempt(r.join).Report) ||
		landed.AttemptDeliveryMerge(landed.Attempt(r.join)) != merge {
		t.Fatalf("the approved tree landed, but the joiner's delivery is still held: %+v", landed.Attempt(r.join))
	}
	testserver.CloseRig{RouteTour: r.RouteTour, Issue: r.Issue.Key, Daemon: r.Daemon}.RequireVerifiedCloseOnce(t)
}

// TestAJoinMergedBeforeItsApprovalIsProvedAtTheMerge: GitHub merges the joined pull request, and
// Dispatch, which still reads it as open, approves the join before it hears of the merge. That
// approval did not hold at the merge, so its landing can never verify it. The join stands as one the
// gate never approved: it is not delivered on the approval's word, the read of the merge commit
// proves its input, and the issue closes. Where the landed tree lacks the input, the delivery stays
// held.
func TestAJoinMergedBeforeItsApprovalIsProvedAtTheMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		unconfirmed bool
		drops       bool
	}{
		{name: "the approval is confirmed after the merge"},
		{name: "Dispatch records the merge before the approval is confirmed", unconfirmed: true},
		{name: "the landed tree drops the input", drops: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newApprovedJoin(t)
			tree := r.git(t, "rev-parse", r.head+"^{tree}")
			if tc.drops {
				tree = r.git(t, "rev-parse", r.base+"^{tree}")
			}
			var merge string
			var mergedAt time.Time
			land := func() { merge, mergedAt = r.merge(t, tree), r.clock(t) }
			if !tc.unconfirmed {
				land()
			}
			r.approve(t)
			if tc.unconfirmed {
				apitest.SeedExec(t, r.Database, "stop the gate between an approval and its confirmation", `
					update workflow_task_carried_heads
					set joined_approvals = joined_approvals #- '{-1,confirmed_at}' where issue_key = $1`, r.Issue.Key)
				land()
			}
			r.h.PushMain(r.base, merge)
			r.writeFactAt(t, joinOutputPull, "output", r.head, "merged", merge, mergedAt)
			r.writeFact(t, joinInputPull, "input", r.input, "closed", "")
			if got := r.read(t).Attempt(r.join); got.Delivered {
				t.Fatalf("a merge that no approval held at and no read proved counts as delivered: %+v", got)
			}

			r.settle(t)
			got, carried := r.read(t).Attempt(r.join), r.mergeCarries(t, joinOutputPull, r.head, merge)
			closer := testserver.CloseRig{RouteTour: r.RouteTour, Project: core.LegionProjectOfForTest(r.Issue.Key), Issue: r.Issue.Key, Daemon: r.Daemon}
			if tc.drops {
				if got.Delivered || len(carried) != 0 {
					t.Fatalf("the protected merge %s lacks the input, yet delivered=%t and carried=%v", merge, got.Delivered, carried)
				}
				testserver.WantCloseRefused(t, closer.Close(t, closer.Daemon, uuid.NewString(), closer.Revision(t)), apicode.CloseDeliveryMissing, "join")
				return
			}
			if !got.Delivered || !slices.Equal(carried, []string{r.inputReceipt.ID}) {
				t.Fatalf("the protected merge %s holds the input, yet delivered=%t and carried=%v, want the input's receipt %s",
					merge, got.Delivered, carried, r.inputReceipt.ID)
			}
			closer.RequireVerifiedCloseOnce(t)
		})
	}
}

type joinedReviewReadinessCase struct {
	forward     bool
	joinedHolds bool
}

// TestAJoinedReviewDoesNotWaitOnItsInputPullRequestsReadinessAfterAForwardMerge: a review of a
// joined input passed on the input's own pull request, which then takes a forward merge of main.
// Once Dispatch reads GitHub readiness, that pull request no longer stands at the reviewed head, and
// it never merges. The joined pull request holds the review, so the review's successor does not
// wait on the input's pull request.
func TestAJoinedReviewDoesNotWaitOnItsInputPullRequestsReadinessAfterAForwardMerge(t *testing.T) {
	t.Parallel()
	joinedReviewReadiness(t, joinedReviewReadinessCase{forward: true, joinedHolds: true})
}

// TestAJoinedReviewDoesNotWaitOnItsInputPullRequestsReadinessOnceItClosed: a review of a joined
// input passed on the input's own pull request, which then closes before the joined merge. The
// joined pull request holds the review, so the review's successor does not wait on the input's
// pull request.
func TestAJoinedReviewDoesNotWaitOnItsInputPullRequestsReadinessOnceItClosed(t *testing.T) {
	t.Parallel()
	joinedReviewReadiness(t, joinedReviewReadinessCase{joinedHolds: true})
}

// TestAJoinedReviewWaitsOnItsInputPullRequestsReadinessWhereTheJoinedPullRequestLacksIt: a review of
// a joined input passed on the input's own pull request, which then closes before the joined merge.
// The joined pull request does not hold the review, so the review's successor still waits on the
// input's pull request.
func TestAJoinedReviewWaitsOnItsInputPullRequestsReadinessWhereTheJoinedPullRequestLacksIt(t *testing.T) {
	t.Parallel()
	joinedReviewReadiness(t, joinedReviewReadinessCase{joinedHolds: false})
}

func joinedReviewReadiness(t *testing.T, tc joinedReviewReadinessCase) {
	r := newJoinedInputRig(t)
	const joinedPull, aPull = 70, 71
	aHead := r.Commit(t, r.base, "Contribute a", map[string]string{"a.txt": "a\n"})
	r.Open(t, aPull, "input-a", aHead)
	r.SetPlan(t, map[string]any{"id": "a", "role": "implementer"},
		map[string]any{"id": "a-review", "role": "reviewer", "attests": []string{"a"}},
		map[string]any{"id": "joined", "role": "joiner", "needs": []string{"a"}, "merges": true},
		map[string]any{"id": "accept", "role": "acceptance", "needs": []string{"a-review"}})
	r.Run(t, "a", "session-a", aHead, aPull, "{}")
	review := r.Run(t, "a-review", "session-a-review", aHead, aPull, "{}")
	if tc.forward {
		advanced := r.Commit(t, r.base, "Advance main", map[string]string{"main.txt": "main\n"})
		r.git(t, "checkout", "--quiet", "--detach", aHead)
		r.git(t, "merge", "--quiet", "--no-ff", "-m", "Merge main into a", advanced)
		moved := r.git(t, "rev-parse", "HEAD")
		if moved == aHead || !r.contains(t, moved, aHead) || !r.contains(t, moved, advanced) {
			t.Fatalf("forward merge %s must contain the reviewed head %s and main %s", moved, aHead, advanced)
		}
		r.git(t, "push", "--quiet", "origin", moved+":refs/heads/input-a")
		r.h.Push(aPull, moved)
		apitest.VerifyFixturePullRepository(t, r.Database, mergewindowtest.Repo, aPull)
	} else {
		r.writeFact(t, aPull, "input-a", aHead, "closed", "")
	}
	joinedHead := aHead
	if !tc.joinedHolds {
		joinedHead = r.Commit(t, aHead, "Join a", map[string]string{"joined.txt": "joined\n"})
	}
	r.Open(t, joinedPull, "joined", joinedHead)
	r.Run(t, "joined", "session-joined", joinedHead, joinedPull, "")

	acceptanceReady := func(stage string, want bool) {
		t.Helper()
		w := r.Workflow(t)
		if got := apitest.TaskAttemptIn(t, w, review.Run); !got.PassStands || got.Report == nil || got.Report.ID != review.ID || got.Report.Commit != aHead {
			t.Fatalf("%s: the input review's pass at %s does not stand: %+v", stage, aHead, got)
		}
		input := w.Pull(mergewindowtest.Repo, aPull)
		if input == nil || tc.forward && (input.State != "open" || input.Head == aHead) || !tc.forward && input.State != "closed" {
			t.Fatalf("%s: the input pull request is %+v, want it moved by the forward merge (%t) or closed", stage, input, tc.forward)
		}
		if got := apitest.TaskSlotIn(t, w, "accept"); got.Ready != want {
			t.Fatalf("%s: the review's successor is ready=%t, want %t: %+v", stage, got.Ready, want, got)
		}
	}
	acceptanceReady("before Dispatch reads GitHub readiness for the repository", true)
	if err := delivery.ConfigureTaskReadinessRepositories(t.Context(), r.Database.Pool, []string{mergewindowtest.Repo}); err != nil {
		t.Fatal(err)
	}
	acceptanceReady("with GitHub readiness read for the repository", tc.joinedHolds)
}

// TestAJoinedReviewSettlesItsChecksOnTheJoiningPullRequest follows a review of a joined input that
// passed on the input's own pull request while CI still ran at the reviewed head, so the review
// waits on its checks. Before that CI ends, the input's pull request takes a forward merge of main,
// or closes: it never merges, because the joined pull request carries the input. Once the pull
// request of the joined task, which joins the reviewed input, is open, the review reads its own CI
// at the reviewed commit and names the joined pull request. That is so where the joined head is
// the reviewed commit, where it is a join commit on that commit, and where it lacks that commit.
// The end of the CI then settles the review to a standing pass. The gate's joined containment
// proof still decides the joined merge: where the joined head lacks the reviewed commit, the gate
// names the standing review a missing task check, and the joined pull request carries nothing.
// When no joined pull request joins the input, the review keeps reading the input's pull request,
// which no longer stands at the reviewed head, and keeps waiting.
func TestAJoinedReviewSettlesItsChecksOnTheJoiningPullRequest(t *testing.T) {
	t.Parallel()
	const (
		joinedAtInput = "the joined head is the reviewed commit"
		joinCommit    = "the joined head is a join commit on the reviewed commit"
		joinedApart   = "the joined head lacks the reviewed commit"
		noJoin        = "no joined pull request"
	)
	for _, tc := range []struct {
		name    string
		forward bool
		joined  string
	}{
		{name: "a forward merge moved the input pull request", forward: true, joined: joinedAtInput},
		{name: "the input pull request closed before the joined merge", joined: joinedAtInput},
		{name: "a join commit on the input after its forward merge", forward: true, joined: joinCommit},
		{name: "a join commit on the input after it closed", joined: joinCommit},
		{name: "the joined head does not contain the reviewed commit", joined: joinedApart},
		{name: "no joined pull request joins the input", joined: noJoin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newJoinedInputRig(t)
			const joinedPull, aPull = 70, 71
			const ciRun, ciSuite = int64(9101), int64(9100)
			aHead := r.Commit(t, r.base, "Contribute a", map[string]string{"a.txt": "a\n"})
			r.Open(t, aPull, "input-a", aHead)
			r.SetPlan(t, map[string]any{"id": "a", "role": "implementer"},
				map[string]any{"id": "a-review", "role": "reviewer", "attests": []string{"a"}},
				map[string]any{"id": "joined", "role": "joiner", "needs": []string{"a"}, "merges": true})
			r.Run(t, "a", "session-a", aHead, aPull, "{}")
			ci := cieventstest.New(t, r.Database.Pool)
			ci.Runs(cieventstest.Run{Repo: mergewindowtest.Repo, SHA: aHead, Name: "ci-ok", ID: ciRun, SuiteID: ciSuite, Status: "in_progress"})
			review := r.Run(t, "a-review", "session-a-review", aHead, aPull, "{}")
			reviewIs := func(stage string, decision report.TaskDecision, number int, reason string, checks ...string) {
				t.Helper()
				got := apitest.TaskAttemptIn(t, r.Workflow(t), review.Run)
				if got.Report == nil || got.Report.ID != review.ID || got.Report.Commit != aHead || got.Decision != decision ||
					got.PassStands != (decision == report.TaskPass) {
					t.Fatalf("%s: the review is %+v, want report %s at %s decided %s", stage, got, review.ID, aHead, decision)
				}
				if len(got.ReviewChecks) != 1 || got.ReviewChecks[0].Number != number ||
					!strings.EqualFold(got.ReviewChecks[0].Repository, mergewindowtest.Repo) || got.ReviewChecks[0].Head != aHead ||
					got.ReviewChecks[0].Reason != reason || !slices.Equal(got.ReviewChecks[0].Checks, checks) {
					t.Fatalf("%s: the review reads its checks as %+v, want #%d at %s: %s %v", stage, got.ReviewChecks, number, aHead, reason, checks)
				}
			}
			reviewIs("CI still runs at the reviewed head", report.TaskWaiting, aPull, "checks_pending", "ci-ok")

			if tc.forward {
				advanced := r.Commit(t, r.base, "Advance main", map[string]string{"main.txt": "main\n"})
				r.git(t, "checkout", "--quiet", "--detach", aHead)
				r.git(t, "merge", "--quiet", "--no-ff", "-m", "Merge main into a", advanced)
				moved := r.git(t, "rev-parse", "HEAD")
				if moved == aHead || !r.contains(t, moved, aHead) || !r.contains(t, moved, advanced) {
					t.Fatalf("forward merge %s must contain the reviewed head %s and main %s", moved, aHead, advanced)
				}
				r.git(t, "push", "--quiet", "origin", moved+":refs/heads/input-a")
				r.h.Push(aPull, moved)
				apitest.VerifyFixturePullRepository(t, r.Database, mergewindowtest.Repo, aPull)
			} else {
				r.writeFact(t, aPull, "input-a", aHead, "closed", "")
			}
			var joinedHead string
			if tc.joined != noJoin {
				switch tc.joined {
				case joinedAtInput:
					joinedHead = aHead
				case joinCommit:
					joinedHead = r.Commit(t, aHead, "Join a", map[string]string{"joined.txt": "joined\n"})
				case joinedApart:
					joinedHead = r.Commit(t, r.base, "Join a apart from its reviewed commit", map[string]string{"a.txt": "a\n", "joined.txt": "joined\n"})
				}
				if contains := r.contains(t, joinedHead, aHead); contains == (tc.joined == joinedApart) || (joinedHead == aHead) != (tc.joined == joinedAtInput) {
					t.Fatalf("joined head %s for %q: contains the reviewed commit %s=%t", joinedHead, tc.joined, aHead, contains)
				}
				r.Open(t, joinedPull, "joined", joinedHead)
				r.Run(t, "joined", "session-joined", joinedHead, joinedPull, "")
			}
			current := r.Workflow(t)
			input := current.Pull(mergewindowtest.Repo, aPull)
			if input == nil || tc.forward && (input.State != "open" || input.Head == aHead) || !tc.forward && input.State != "closed" {
				t.Fatalf("the input pull request is %+v, want it moved by the forward merge (%t) or closed", input, tc.forward)
			}
			if tc.joined == noJoin {
				reviewIs("no joined pull request joins the input while CI runs", report.TaskWaiting, aPull, "pull_not_current")
			} else {
				reviewIs("the joined pull request joins the input while CI runs", report.TaskWaiting, joinedPull, "checks_pending", "ci-ok")
			}

			// The CI at the reviewed head ends. That owes this review a read of its checks, and the
			// check-state settlement runs.
			ci.Runs(cieventstest.Run{Repo: mergewindowtest.Repo, SHA: aHead, Name: "ci-ok", ID: ciRun, SuiteID: ciSuite, Conclusion: "success"})
			var owed []string
			if err := r.Database.Pool.QueryRow(t.Context(), `
				select coalesce(array_agg(receipt::text order by receipt::text), '{}')
				from workflow_review_checks_owed where issue_key = $1`, r.Issue.Key).Scan(&owed); err != nil ||
				!slices.Equal(owed, []string{review.ID}) {
				t.Fatalf("the end of the CI owes the review checks of %v, want the review %s: %v", owed, review.ID, err)
			}
			settler := apidelivery.NewCheckStatesSettlerForTest(r.deps, nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
			for round := 1; ; round++ {
				more, err := apidelivery.CheckStatesSettlerSettleRoundForTest(settler, t.Context(), r.Issue.Key)
				if err != nil {
					t.Fatalf("settle round %d after the CI ended: %v", round, err)
				}
				if !more {
					break
				}
				if round == 5 {
					t.Fatal("the settlement after the CI ended still owed work after five rounds")
				}
			}
			if tc.joined == noJoin {
				reviewIs("the CI ended", report.TaskWaiting, aPull, "pull_not_current")
				return
			}
			reviewIs("the CI ended", report.TaskPass, joinedPull, "checks_complete")
			if tc.joined != joinedApart {
				return
			}
			// The review's own CI credits the joined merge with nothing: the gate's joined containment
			// proof finds the reviewed commit outside the joined head, so it names the review.
			reviewKey := apitest.TaskSlotIn(t, r.Workflow(t), "a-review").Key
			gate, err := apidelivery.NewGateReader(r.deps, nil).ResultsAt(t.Context(), r.Issue.Key, joinedHead, mergewindowtest.Repo, r.base, joinedPull)
			if err != nil {
				t.Fatalf("the gate's answer for #%d at %s: %v", joinedPull, joinedHead, err)
			}
			want := []workflowstore.MissingEvidence{{Kind: workflowstore.MissingTaskCheck, Task: reviewKey, Slug: "a-review", Expected: joinedHead, Found: aHead}}
			if got := apitest.EvidenceOfKind(gate.MissingEvidence, workflowstore.MissingTaskCheck); gate.EvidenceHead != joinedHead || !slices.Equal(got, want) {
				t.Fatalf("the gate at %s, which lacks the reviewed commit %s, names the task checks %+v at %s; want %+v", joinedHead, aHead, got, gate.EvidenceHead, want)
			}
			var carried bool
			if err := r.Database.Pool.QueryRow(t.Context(), `
				select exists (select from workflow_task_carried_heads
				where issue_key = $1 and repository = lower($2) and pull_request = $3 and receipt_id = $4::uuid)`,
				r.Issue.Key, mergewindowtest.Repo, joinedPull, review.ID).Scan(&carried); err != nil || carried {
				t.Fatalf("#%d at %s, which lacks the reviewed commit, carries the review %s=%t: %v", joinedPull, joinedHead, review.ID, carried, err)
			}
		})
	}
}

func TestAJoinedReviewCoalescesWithACIGapRefresh(t *testing.T) {
	t.Parallel()
	const (
		joinedAtInput = "the joined head is the reviewed commit"
		joinCommit    = "the joined head is a join commit on the reviewed commit"
		joinedApart   = "the joined head lacks the reviewed commit"
		noJoin        = "no joined pull request"
	)
	for _, tc := range []struct {
		name    string
		forward bool
		ciOnly  bool
		joined  string
	}{
		{name: "a gap refresh coalesces with the joined review", joined: joinCommit, ciOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newJoinedInputRig(t)
			const joinedPull, aPull = 70, 71
			const ciRun, ciSuite = int64(9101), int64(9100)
			aHead := r.Commit(t, r.base, "Contribute a", map[string]string{"a.txt": "a\n"})
			r.Open(t, aPull, "input-a", aHead)
			r.SetPlan(t, map[string]any{"id": "a", "role": "implementer"},
				map[string]any{"id": "a-review", "role": "reviewer", "attests": []string{"a"}},
				map[string]any{"id": "joined", "role": "joiner", "needs": []string{"a"}, "merges": true})
			r.Run(t, "a", "session-a", aHead, aPull, "{}")
			ci := cieventstest.New(t, r.Database.Pool)
			ci.Runs(cieventstest.Run{Repo: mergewindowtest.Repo, SHA: aHead, Name: "ci-ok", ID: ciRun, SuiteID: ciSuite, Status: "in_progress"})
			review := r.Run(t, "a-review", "session-a-review", aHead, aPull, "{}")
			reviewIs := func(stage string, decision report.TaskDecision, number int, reason string, checks ...string) {
				t.Helper()
				got := apitest.TaskAttemptIn(t, r.Workflow(t), review.Run)
				if got.Report == nil || got.Report.ID != review.ID || got.Report.Commit != aHead || got.Decision != decision ||
					got.PassStands != (decision == report.TaskPass) {
					t.Fatalf("%s: the review is %+v, want report %s at %s decided %s", stage, got, review.ID, aHead, decision)
				}
				if len(got.ReviewChecks) != 1 || got.ReviewChecks[0].Number != number ||
					!strings.EqualFold(got.ReviewChecks[0].Repository, mergewindowtest.Repo) || got.ReviewChecks[0].Head != aHead ||
					got.ReviewChecks[0].Reason != reason || !slices.Equal(got.ReviewChecks[0].Checks, checks) {
					t.Fatalf("%s: the review reads its checks as %+v, want #%d at %s: %s %v", stage, got.ReviewChecks, number, aHead, reason, checks)
				}
			}
			reviewIs("CI still runs at the reviewed head", report.TaskWaiting, aPull, "checks_pending", "ci-ok")

			if tc.forward {
				advanced := r.Commit(t, r.base, "Advance main", map[string]string{"main.txt": "main\n"})
				r.git(t, "checkout", "--quiet", "--detach", aHead)
				r.git(t, "merge", "--quiet", "--no-ff", "-m", "Merge main into a", advanced)
				moved := r.git(t, "rev-parse", "HEAD")
				if moved == aHead || !r.contains(t, moved, aHead) || !r.contains(t, moved, advanced) {
					t.Fatalf("forward merge %s must contain the reviewed head %s and main %s", moved, aHead, advanced)
				}
				r.git(t, "push", "--quiet", "origin", moved+":refs/heads/input-a")
				r.h.Push(aPull, moved)
				apitest.VerifyFixturePullRepository(t, r.Database, mergewindowtest.Repo, aPull)
			} else {
				r.writeFact(t, aPull, "input-a", aHead, "closed", "")
			}
			var joinedHead string
			if tc.joined != noJoin {
				switch tc.joined {
				case joinedAtInput:
					joinedHead = aHead
				case joinCommit:
					joinedHead = r.Commit(t, aHead, "Join a", map[string]string{"joined.txt": "joined\n"})
				case joinedApart:
					joinedHead = r.Commit(t, r.base, "Join a apart from its reviewed commit", map[string]string{"a.txt": "a\n", "joined.txt": "joined\n"})
				}
				if contains := r.contains(t, joinedHead, aHead); contains == (tc.joined == joinedApart) || (joinedHead == aHead) != (tc.joined == joinedAtInput) {
					t.Fatalf("joined head %s for %q: contains the reviewed commit %s=%t", joinedHead, tc.joined, aHead, contains)
				}
				r.Open(t, joinedPull, "joined", joinedHead)
				r.Run(t, "joined", "session-joined", joinedHead, joinedPull, "")
			}
			current := r.Workflow(t)
			input := current.Pull(mergewindowtest.Repo, aPull)
			if input == nil || tc.forward && (input.State != "open" || input.Head == aHead) || !tc.forward && input.State != "closed" {
				t.Fatalf("the input pull request is %+v, want it moved by the forward merge (%t) or closed", input, tc.forward)
			}
			if tc.joined == noJoin {
				reviewIs("no joined pull request joins the input while CI runs", report.TaskWaiting, aPull, "pull_not_current")
			} else {
				reviewIs("the joined pull request joins the input while CI runs", report.TaskWaiting, joinedPull, "checks_pending", "ci-ok")
			}
			if tc.ciOnly {
				if _, err := r.Database.Pool.Exec(t.Context(), `delete from check_states_owed where issue_key = $1`, r.Issue.Key); err != nil {
					t.Fatal(err)
				}
			}

			// The CI at the reviewed head ends. That owes this review a read of its checks, and the
			// check-state settlement runs.
			ci.Runs(cieventstest.Run{Repo: mergewindowtest.Repo, SHA: aHead, Name: "ci-ok", ID: ciRun, SuiteID: ciSuite, Conclusion: "success"})
			var owed []string
			if err := r.Database.Pool.QueryRow(t.Context(), `
				select coalesce(array_agg(receipt::text order by receipt::text), '{}')
				from workflow_review_checks_owed where issue_key = $1`, r.Issue.Key).Scan(&owed); err != nil ||
				!slices.Equal(owed, []string{review.ID}) {
				t.Fatalf("the end of the CI owes the review checks of %v, want the review %s: %v", owed, review.ID, err)
			}
			marks := func() (int, int) {
				t.Helper()
				var all, ordinary int
				if err := r.Database.Pool.QueryRow(t.Context(), `select count(*), count(*) filter (where not ci_only)
					from check_states_owed where issue_key = $1 and due_at <= now()`, r.Issue.Key).Scan(&all, &ordinary); err != nil {
					t.Fatal(err)
				}
				return all, ordinary
			}
			if tc.ciOnly {
				if all, _ := marks(); all != 0 {
					t.Fatalf("the review evidence made %d due issue marks, want only the independent review wake", all)
				}
				if err := cievents.MarkOpenHeadsCIStateOwed(t.Context(), r.Database.Pool); err != nil {
					t.Fatal(err)
				}
				if all, ordinary := marks(); all != 1 || ordinary != 0 {
					t.Fatalf("the gap wake left %d marks, %d ordinary, want one CI-only mark", all, ordinary)
				}
			}
			settler := apidelivery.NewCheckStatesSettlerForTest(r.deps, nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
			for round := 1; ; round++ {
				more, err := apidelivery.CheckStatesSettlerSettleRoundForTest(settler, t.Context(), r.Issue.Key)
				if err != nil {
					t.Fatalf("settle round %d after the CI ended: %v", round, err)
				}
				if tc.ciOnly && round == 1 {
					reviewIs("the first settlement with the gap wake", report.TaskPass, joinedPull, "checks_complete")
					if all, ordinary := marks(); !more || all != 1 || ordinary != 1 {
						t.Fatalf("the passing review left more=%t, %d due marks, %d ordinary, want one ordinary joined-merge follow-up",
							more, all, ordinary)
					}
				}
				if !more {
					break
				}
				if round == 5 {
					t.Fatal("the settlement after the CI ended still owed work after five rounds")
				}
			}
			if tc.joined == noJoin {
				reviewIs("the CI ended", report.TaskWaiting, aPull, "pull_not_current")
				return
			}
			reviewIs("the CI ended", report.TaskPass, joinedPull, "checks_complete")
			if tc.joined != joinedApart {
				return
			}
			// The review's own CI credits the joined merge with nothing: the gate's joined containment
			// proof finds the reviewed commit outside the joined head, so it names the review.
			reviewKey := apitest.TaskSlotIn(t, r.Workflow(t), "a-review").Key
			gate, err := apidelivery.NewGateReader(r.deps, nil).ResultsAt(t.Context(), r.Issue.Key, joinedHead, mergewindowtest.Repo, r.base, joinedPull)
			if err != nil {
				t.Fatalf("the gate's answer for #%d at %s: %v", joinedPull, joinedHead, err)
			}
			want := []workflowstore.MissingEvidence{{Kind: workflowstore.MissingTaskCheck, Task: reviewKey, Slug: "a-review", Expected: joinedHead, Found: aHead}}
			if got := apitest.EvidenceOfKind(gate.MissingEvidence, workflowstore.MissingTaskCheck); gate.EvidenceHead != joinedHead || !slices.Equal(got, want) {
				t.Fatalf("the gate at %s, which lacks the reviewed commit %s, names the task checks %+v at %s; want %+v", joinedHead, aHead, got, gate.EvidenceHead, want)
			}
			var carried bool
			if err := r.Database.Pool.QueryRow(t.Context(), `
				select exists (select from workflow_task_carried_heads
				where issue_key = $1 and repository = lower($2) and pull_request = $3 and receipt_id = $4::uuid)`,
				r.Issue.Key, mergewindowtest.Repo, joinedPull, review.ID).Scan(&carried); err != nil || carried {
				t.Fatalf("#%d at %s, which lacks the reviewed commit, carries the review %s=%t: %v", joinedPull, joinedHead, review.ID, carried, err)
			}
		})
	}
}

// TestAReleasedReviewThatWaitsOnItsChecksKeepsItsReceipt stops a review that passed while CI still ran
// at the reviewed head: its task closes, its launch ends, and the task opens again. Open keeps the
// waiting review as the task's result, so no second review can take the task, and the end of the CI
// settles that same receipt to a standing pass.
func TestAReleasedReviewThatWaitsOnItsChecksKeepsItsReceipt(t *testing.T) {
	t.Parallel()
	r := newJoinedInputRig(t)
	const aPull = 71
	const ciRun, ciSuite = int64(9201), int64(9200)
	aHead := r.Commit(t, r.base, "Contribute a", map[string]string{"a.txt": "a\n"})
	r.Open(t, aPull, "input-a", aHead)
	r.SetPlan(t, map[string]any{"id": "a", "role": "implementer"},
		map[string]any{"id": "a-review", "role": "reviewer", "attests": []string{"a"}})
	r.Run(t, "a", "session-a", aHead, aPull, "{}")
	ci := cieventstest.New(t, r.Database.Pool)
	ci.Runs(cieventstest.Run{Repo: mergewindowtest.Repo, SHA: aHead, Name: "ci-ok", ID: ciRun, SuiteID: ciSuite, Status: "in_progress"})
	attempt := r.Take(t, "a-review", r.Team)
	worker := r.Worker(t, "session-a-review")
	binding := uuid.NewString()
	apitest.WantStatus(t, "confirm the review at its exact head", r.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, r.Daemon, map[string]any{
		"team_run": r.Team, "session": "session-a-review", "agent_key": "session-a-review", "binding_id": binding,
		"repository": mergewindowtest.Repo, "pull_request": aPull, "revision": aHead,
		"readiness_revision": r.LaunchRevision(t, attempt),
	}), http.StatusOK)
	review := r.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Reviewed a", Verdict: "pass", Commit: aHead, Body: "{}"})
	if got := apitest.TaskAttemptIn(t, r.Workflow(t), attempt); got.Decision != report.TaskWaiting {
		t.Fatalf("the review passed while CI ran at its head, but it is decided %s", got.Decision)
	}

	closed := testserver.CloseReportedTask(t, r.TaskSettlementFixture, "a-review", attempt)
	ended := slices.Clone(closed.Launches)
	ended[0].BindingID = binding
	apitest.WantStatus(t, "open the stopped review after its launch ended", r.Call(t, http.MethodPost, "/tasks/a-review/release/open", r.Daemon,
		report.TaskOpenInput{TeamRun: r.Team, ReleaseID: closed.ReleaseID, Ended: ended}), http.StatusOK)
	opened := r.Workflow(t)
	if slot := apitest.TaskSlotIn(t, opened, "a-review"); slot.ClosedAt != nil || slot.Attempt != "" || slot.Ready {
		t.Fatalf("the opened task of a review waiting on its checks is %+v, want it open, held by no attempt and not ready to take", slot)
	}
	if got := apitest.TaskAttemptIn(t, opened, attempt); got.Report == nil || got.Report.ID != review.ID || got.Decision != report.TaskWaiting {
		t.Fatalf("the open changed the waiting review: %+v", got)
	}

	ci.Runs(cieventstest.Run{Repo: mergewindowtest.Repo, SHA: aHead, Name: "ci-ok", ID: ciRun, SuiteID: ciSuite, Conclusion: "success"})
	var owed []string
	if err := r.Database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(receipt::text order by receipt::text), '{}')
		from workflow_review_checks_owed where issue_key = $1`, r.Issue.Key).Scan(&owed); err != nil ||
		!slices.Equal(owed, []string{review.ID}) {
		t.Fatalf("the end of the CI owes the review checks of %v, want the kept review %s: %v", owed, review.ID, err)
	}
	settler := apidelivery.NewCheckStatesSettlerForTest(r.deps, nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
	for round := 1; ; round++ {
		more, err := apidelivery.CheckStatesSettlerSettleRoundForTest(settler, t.Context(), r.Issue.Key)
		if err != nil {
			t.Fatalf("settle round %d after the CI ended: %v", round, err)
		}
		if !more {
			break
		}
		if round == 5 {
			t.Fatal("the settlement after the CI ended still owed work after five rounds")
		}
	}
	settled := r.Workflow(t)
	if got := apitest.TaskAttemptIn(t, settled, attempt); got.Report == nil || got.Report.ID != review.ID || got.Decision != report.TaskPass || !got.PassStands {
		t.Fatalf("the end of the CI did not settle the kept review to a standing pass: %+v", got)
	}
	if slot := apitest.TaskSlotIn(t, settled, "a-review"); slot.Attempt != "" || slot.Ready {
		t.Fatalf("the task of the settled review is %+v, want no second review to take it", slot)
	}
}
