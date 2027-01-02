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
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func newJoinedInputRig(t *testing.T) testserver.JoinedInputRig {
	t.Helper()
	return testserver.NewJoinedInputRigOn(t, testserver.NewTaskWorkflowRig(t))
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
			aHead := r.Commit(t, r.Base, "Contribute a", map[string]string{"a.txt": "a\n"})
			bHead := r.Commit(t, r.Base, "Contribute b", map[string]string{"b.txt": "b\n"})
			var joinedHead string
			if tc.joinsB {
				r.Git(t, "checkout", "--quiet", "--detach", aHead)
				r.Git(t, "merge", "--quiet", "--no-ff", "-m", "Join a and b", bHead)
				joinedHead = r.Git(t, "rev-parse", "HEAD")
			} else {
				joinedHead = r.Commit(t, aHead, "Join a alone", map[string]string{"joined.txt": "a alone\n"})
			}
			if !r.Contains(t, joinedHead, aHead) || r.Contains(t, joinedHead, bHead) != tc.joinsB {
				t.Fatalf("joined head %s: contains a=%t b=%t, want a and b=%t",
					joinedHead, r.Contains(t, joinedHead, aHead), r.Contains(t, joinedHead, bHead), tc.joinsB)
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
			tree := r.Git(t, "merge-tree", "--write-tree", r.Base, joinedHead)
			if tc.joinsB && !tc.landsB {
				// The landed tree is a's alone. The joined head stays a parent of the merge, so b stays an
				// ancestor of the merge where the joined head joins it, but b's file does not land.
				tree = r.Git(t, "rev-parse", aHead+"^{tree}")
			}
			merge := r.Git(t, "commit-tree", tree, "-p", r.Base, "-p", joinedHead, "-m", "Merge the joined pull request outside the gate")
			if lands := r.Git(t, "ls-tree", "--name-only", merge, "b.txt") == "b.txt"; lands != tc.landsB || r.Contains(t, merge, bHead) != tc.joinsB {
				t.Fatalf("protected merge %s: lands b.txt=%t and contains b=%t, want %t and %t", merge, lands, r.Contains(t, merge, bHead), tc.landsB, tc.joinsB)
			}
			r.WriteFact(t, joinedPull, "joined", joinedHead, "merged", merge)
			// The closure consumer: each input's own pull request closes after the merge.
			r.WriteFact(t, aPull, "input-a", aHead, "closed", "")
			r.WriteFact(t, bPull, "input-b", bHead, "closed", "")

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
			if got := r.MergeCarries(t, joinedPull, joinedHead, merge); len(got) != 0 {
				t.Fatalf("the merge carries %v before any read, want none", got)
			}
			testserver.WantCloseRefused(t, closer.Close(t, closer.Daemon, uuid.NewString(), closer.Revision(t)), apicode.CloseDeliveryMissing, "joined")

			// The forward-merge read never answers: the settler's gate has no forward-merge worker.
			marks, _, err := apidelivery.DueMarksOfForTest(t.Context(), r.Database.Pool, r.Issue.Key)
			if err != nil || len(marks) == 0 {
				t.Fatalf("the merge and the closes left no due settlement: marks=%v err=%v", marks, err)
			}
			settler := apidelivery.NewCheckStatesSettlerForTest(r.Deps, nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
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
			carried := r.MergeCarries(t, joinedPull, joinedHead, merge)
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
	testserver.JoinedInputRig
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
	input := r.Commit(t, r.Base, "Write the input", map[string]string{"input.txt": "input\n"})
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
	return approvedJoin{JoinedInputRig: r, input: input, head: head, inputReceipt: inputReceipt,
		join: join, receipt: receipt.ID, gate: apidelivery.NewGateReader(r.Deps, nil)}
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
		if results, err := r.gate.ResultsAt(t.Context(), r.Issue.Key, r.head, repo, r.Base, joinOutputPull); err != nil || !results.AcceptancePassed {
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
	merge := r.Git(t, "commit-tree", tree, "-p", r.Base, "-p", r.head, "-m", "Merge the checked join")
	r.Git(t, "push", "--quiet", "origin", merge+":refs/heads/main")
	return merge
}

func TestARecordedAttesterLandsItsJoinedApproval(t *testing.T) {
	t.Parallel()
	r := newApprovedJoin(t)
	const repo = mergewindowtest.Repo
	r.approve(t)
	merge := r.merge(t, r.Git(t, "rev-parse", r.head+"^{tree}"))
	r.H.PushMain(r.Base, merge)
	r.WriteFact(t, joinOutputPull, "output", r.head, "merged", merge)
	r.WriteFact(t, joinInputPull, "input", r.input, "closed", "")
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
			tree := r.Git(t, "rev-parse", r.head+"^{tree}")
			if tc.drops {
				tree = r.Git(t, "rev-parse", r.Base+"^{tree}")
			}
			var merge string
			var mergedAt time.Time
			land := func() { merge, mergedAt = r.merge(t, tree), r.Clock(t) }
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
			r.H.PushMain(r.Base, merge)
			r.WriteFactAt(t, joinOutputPull, "output", r.head, "merged", merge, mergedAt)
			r.WriteFact(t, joinInputPull, "input", r.input, "closed", "")
			if got := r.read(t).Attempt(r.join); got.Delivered {
				t.Fatalf("a merge that no approval held at and no read proved counts as delivered: %+v", got)
			}

			r.settle(t)
			got, carried := r.read(t).Attempt(r.join), r.MergeCarries(t, joinOutputPull, r.head, merge)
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
	aHead := r.Commit(t, r.Base, "Contribute a", map[string]string{"a.txt": "a\n"})
	r.Open(t, aPull, "input-a", aHead)
	r.SetPlan(t, map[string]any{"id": "a", "role": "implementer"},
		map[string]any{"id": "a-review", "role": "reviewer", "attests": []string{"a"}},
		map[string]any{"id": "joined", "role": "joiner", "needs": []string{"a"}, "merges": true},
		map[string]any{"id": "accept", "role": "acceptance", "needs": []string{"a-review"}})
	r.Run(t, "a", "session-a", aHead, aPull, "{}")
	review := r.Run(t, "a-review", "session-a-review", aHead, aPull, "{}")
	if tc.forward {
		advanced := r.Commit(t, r.Base, "Advance main", map[string]string{"main.txt": "main\n"})
		r.Git(t, "checkout", "--quiet", "--detach", aHead)
		r.Git(t, "merge", "--quiet", "--no-ff", "-m", "Merge main into a", advanced)
		moved := r.Git(t, "rev-parse", "HEAD")
		if moved == aHead || !r.Contains(t, moved, aHead) || !r.Contains(t, moved, advanced) {
			t.Fatalf("forward merge %s must contain the reviewed head %s and main %s", moved, aHead, advanced)
		}
		r.Git(t, "push", "--quiet", "origin", moved+":refs/heads/input-a")
		r.H.Push(aPull, moved)
		apitest.VerifyFixturePullRepository(t, r.Database, mergewindowtest.Repo, aPull)
	} else {
		r.WriteFact(t, aPull, "input-a", aHead, "closed", "")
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
			aHead := r.Commit(t, r.Base, "Contribute a", map[string]string{"a.txt": "a\n"})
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
				advanced := r.Commit(t, r.Base, "Advance main", map[string]string{"main.txt": "main\n"})
				r.Git(t, "checkout", "--quiet", "--detach", aHead)
				r.Git(t, "merge", "--quiet", "--no-ff", "-m", "Merge main into a", advanced)
				moved := r.Git(t, "rev-parse", "HEAD")
				if moved == aHead || !r.Contains(t, moved, aHead) || !r.Contains(t, moved, advanced) {
					t.Fatalf("forward merge %s must contain the reviewed head %s and main %s", moved, aHead, advanced)
				}
				r.Git(t, "push", "--quiet", "origin", moved+":refs/heads/input-a")
				r.H.Push(aPull, moved)
				apitest.VerifyFixturePullRepository(t, r.Database, mergewindowtest.Repo, aPull)
			} else {
				r.WriteFact(t, aPull, "input-a", aHead, "closed", "")
			}
			var joinedHead string
			if tc.joined != noJoin {
				switch tc.joined {
				case joinedAtInput:
					joinedHead = aHead
				case joinCommit:
					joinedHead = r.Commit(t, aHead, "Join a", map[string]string{"joined.txt": "joined\n"})
				case joinedApart:
					joinedHead = r.Commit(t, r.Base, "Join a apart from its reviewed commit", map[string]string{"a.txt": "a\n", "joined.txt": "joined\n"})
				}
				if contains := r.Contains(t, joinedHead, aHead); contains == (tc.joined == joinedApart) || (joinedHead == aHead) != (tc.joined == joinedAtInput) {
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
			settler := apidelivery.NewCheckStatesSettlerForTest(r.Deps, nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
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
			gate, err := apidelivery.NewGateReader(r.Deps, nil).ResultsAt(t.Context(), r.Issue.Key, joinedHead, mergewindowtest.Repo, r.Base, joinedPull)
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
	aHead := r.Commit(t, r.Base, "Contribute a", map[string]string{"a.txt": "a\n"})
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
	settler := apidelivery.NewCheckStatesSettlerForTest(r.Deps, nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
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
