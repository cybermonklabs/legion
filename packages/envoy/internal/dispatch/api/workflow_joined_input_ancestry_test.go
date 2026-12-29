package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
	taskSettlementFixture
	h    *mergewindowtest.Harness
	work string
	base string
	deps Deps
}

func newJoinedInputRig(t *testing.T) joinedInputRig {
	t.Helper()
	f := taskSettlementFixture{taskWorkflowRig: newTaskWorkflowRig(t), team: uuid.NewString()}
	f.serveRepositoryRead(mergewindowtest.Repo)
	setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), mergewindowtest.Repo)
	h := mergewindowtest.NewHarness(t, f.database)
	work := h.Origin.Clone(t)
	transport := &joinedContentGitTransport{dir: work, env: h.Origin.Environment(), compared: make(map[[2]string]int)}
	deps := f.served.deps
	deps.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: transport}))
	deps.ConflictWorker = nil
	owner, name, _ := strings.Cut(mergewindowtest.Repo, "/")
	token, _, err := deps.GitHub.RepositoryContentsToken(t.Context(), owner, name)
	if err != nil {
		t.Fatal(err)
	}
	transport.contentsToken = token
	return joinedInputRig{taskSettlementFixture: f, h: h, work: work, base: h.Origin.SHA("main"), deps: deps}
}

func (r joinedInputRig) git(t *testing.T, args ...string) string {
	t.Helper()
	return r.h.Origin.Git(t, r.work, args...)
}

func (r joinedInputRig) commit(t *testing.T, parent, message string, files map[string]string) string {
	t.Helper()
	return r.h.Origin.Commit(t, r.work, parent, message, files)
}

// contains reports whether commit is an ancestor of head in the origin.
func (r joinedInputRig) contains(t *testing.T, head, commit string) bool {
	t.Helper()
	return r.git(t, "merge-base", commit, head) == commit
}

// open pushes head to branch and opens pull request number from it into main.
func (r joinedInputRig) open(t *testing.T, number int, branch, head string) {
	t.Helper()
	r.git(t, "push", "--quiet", "origin", head+":refs/heads/"+branch)
	r.h.Open(number, r.issue.Key, head, branch, "main")
	r.serveTaskPullIdentity(mergewindowtest.Repo, number)
	verifyFixturePullRepository(t, r.database, mergewindowtest.Repo, number)
}

// run takes task, binds its launch to head on pull request number and reports a pass at head.
func (r joinedInputRig) run(t *testing.T, task, session, head string, number int, body string) report.Receipt {
	t.Helper()
	attempt := r.take(t, task, r.team)
	worker := r.worker(t, session)
	binding := uuid.NewString()
	wantStatus(t, "confirm "+task+" at its exact head", r.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, r.daemon, map[string]any{
		"team_run": r.team, "session": session, "agent_key": session, "binding_id": binding,
		"repository": mergewindowtest.Repo, "pull_request": number, "revision": head,
		"readiness_revision": r.launchRevision(t, attempt),
	}), http.StatusOK)
	return r.reportFor(t, attempt, binding, worker, report.Facts{Summary: "Finished " + task, Verdict: "pass", Commit: head, Body: body})
}

// writeFact records GitHub's fact about pull request number as the intake does: its state, and its
// merge commit when merge is not empty. The time is the database's clock, so the fact is newer than
// every fact before it.
func (r joinedInputRig) writeFact(t *testing.T, number int, branch, head, state, merge string) {
	t.Helper()
	var at time.Time
	if err := r.database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	fact := delivery.PullRequestHead{
		Repo: mergewindowtest.Repo, Number: number, HeadSHA: head, HeadRef: branch, BaseRef: "main",
		PullRepositoryID: mergewindowtest.RepositoryID, PullRequestID: mergewindowtest.PullRequestID(number),
		IssueKey: &r.issue.Key, AttributionSource: "title", AttributionComplete: true, VerifiedHeadRepository: mergewindowtest.Repo,
		State: state, EventAt: &at, CheckedAt: &at,
	}
	if merge != "" {
		fact.MergeCommitSHA, fact.MergedAt = merge, &at
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), r.database.Pool, r.served.deps.Events, fact); err != nil {
		t.Fatalf("record pull request #%d %s at %s: %v", number, state, head, err)
	}
	verifyFixturePullRepository(t, r.database, mergewindowtest.Repo, number)
}

// mergeCarries returns, sorted, the receipts the issue's merged pull request number carries at head
// from a post-merge proof: plain carry rows, with no joined scope, whose base is the merge commit.
func (r joinedInputRig) mergeCarries(t *testing.T, number int, head, merge string) []string {
	t.Helper()
	var receipts []string
	if err := r.database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(receipt_id::text order by receipt_id::text), '{}')
		from workflow_task_carried_heads
		where issue_key = $1 and repository = lower($2) and pull_request = $3 and base_ref = 'main'
		  and head_sha = $4 and base_sha = $5 and joined_scopes is null and not joined_withdrawn`,
		r.issue.Key, mergewindowtest.Repo, number, head, merge).Scan(&receipts); err != nil {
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
			r := newJoinedInputRig(t)
			const joinedPull, aPull, bPull = 70, 71, 72
			aHead := r.commit(t, r.base, "Contribute a", map[string]string{"a.txt": "a\n"})
			bHead := r.commit(t, r.base, "Contribute b", map[string]string{"b.txt": "b\n"})
			var joinedHead string
			if tc.joinsB {
				r.git(t, "checkout", "--quiet", "--detach", aHead)
				r.git(t, "merge", "--quiet", "--no-ff", "-m", "Join a and b", bHead)
				joinedHead = r.git(t, "rev-parse", "HEAD")
			} else {
				joinedHead = r.commit(t, aHead, "Join a alone", map[string]string{"joined.txt": "a alone\n"})
			}
			if !r.contains(t, joinedHead, aHead) || r.contains(t, joinedHead, bHead) != tc.joinsB {
				t.Fatalf("joined head %s: contains a=%t b=%t, want a and b=%t",
					joinedHead, r.contains(t, joinedHead, aHead), r.contains(t, joinedHead, bHead), tc.joinsB)
			}
			r.open(t, aPull, "input-a", aHead)
			r.open(t, bPull, "input-b", bHead)
			r.open(t, joinedPull, "joined", joinedHead)
			r.setPlan(t, map[string]any{"id": "a", "role": "implementer"}, map[string]any{"id": "b", "role": "implementer"},
				map[string]any{"id": "joined", "role": "joiner", "needs": []string{"a", "b"}, "merges": true})
			a := r.run(t, "a", "session-a", aHead, aPull, "{}")
			b := r.run(t, "b", "session-b", bHead, bPull, "{}")
			joined := r.run(t, "joined", "session-joined", joinedHead, joinedPull, "")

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

			closer := closeRig{routeTour: r.routeTour, project: legionProjectOf(r.issue.Key), issue: r.issue.Key, daemon: r.daemon}
			before := r.workflow(t)
			if got := taskAttemptIn(t, before, joined.Run); got.Delivered || got.Report == nil || got.Report.ID != joined.ID {
				t.Fatalf("a joined merge that no carry and no post-merge read proves counts as delivered: %+v", got)
			}
			if pull := before.Pull(mergewindowtest.Repo, joinedPull); pull == nil || !pull.Protected || pull.Merge != merge || pull.Head != joinedHead {
				t.Fatalf("the joined pull request is not the protected merge %s of head %s: %+v", merge, joinedHead, pull)
			}
			for _, input := range []report.Receipt{a, b} {
				if got := taskAttemptIn(t, before, input.Run); !got.PassStands || got.Delivered || got.Report == nil || got.Report.ID != input.ID {
					t.Fatalf("after its pull request closed, input %s must keep its standing pass and get no delivery credit: %+v", input.Run, got)
				}
			}
			if got := r.mergeCarries(t, joinedPull, joinedHead, merge); len(got) != 0 {
				t.Fatalf("the merge carries %v before any read, want none", got)
			}
			wantCloseRefused(t, closer.close(t, closer.daemon, uuid.NewString(), closer.revision(t)), apicode.CloseDeliveryMissing, "joined")

			// The forward-merge read never answers: the settler's gate has no forward-merge worker.
			marks, _, err := dueMarksOf(t.Context(), r.database.Pool, r.issue.Key)
			if err != nil || len(marks) == 0 {
				t.Fatalf("the merge and the closes left no due settlement: marks=%v err=%v", marks, err)
			}
			settler := newCheckStatesSettler(r.deps, nil, checkStatesTestSchedule, checkStatesHooks{})
			for round := 1; ; round++ {
				more, err := settler.settleRound(t.Context(), r.issue.Key)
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

			after := r.workflow(t)
			got := taskAttemptIn(t, after, joined.Run)
			carried := r.mergeCarries(t, joinedPull, joinedHead, merge)
			if !tc.landsB {
				if got.Delivered || len(carried) != 0 {
					t.Fatalf("a protected merge %s whose tree lacks input b at %s: delivered=%t carried=%v, want no delivery and no carry", merge, bHead, got.Delivered, carried)
				}
				if input := taskAttemptIn(t, after, b.Run); input.Delivered || !input.PassStands {
					t.Fatalf("input b, absent from the landed tree, must stay unsettled: %+v", input)
				}
				wantCloseRefused(t, closer.close(t, closer.daemon, uuid.NewString(), closer.revision(t)), apicode.CloseDeliveryMissing, "joined")
				if state := closer.closeState(t, closer.daemon); state.State != "open" || closer.events(t, "issue.closed") != 0 {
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
			wantClosed(t, closer.close(t, closer.daemon, uuid.NewString(), closer.revision(t)), closeOutcomeClosed)
		})
	}
}

// TestAJoinedReviewDoesNotWaitOnItsInputPullRequestsReadiness reads the successor of a review of a
// joined input that passed on the input's own pull request. After the review, that pull request
// takes a forward merge of main, or closes before the joined merge. Once Dispatch reads GitHub
// readiness for the repository, the input's pull request no longer stands at the reviewed head (or
// is closed), and it never merges. When the joined pull request holds the review, the review's
// successor does not wait on the input's pull request. When the joined pull request does not hold
// the review, the successor still waits.
func TestAJoinedReviewDoesNotWaitOnItsInputPullRequestsReadiness(t *testing.T) {
	for _, tc := range []struct {
		name        string
		forward     bool
		joinedHolds bool
	}{
		{name: "a forward merge moved the input pull request", forward: true, joinedHolds: true},
		{name: "the input pull request closed before the joined merge", joinedHolds: true},
		{name: "the joined pull request does not hold the review", joinedHolds: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newJoinedInputRig(t)
			const joinedPull, aPull = 70, 71
			aHead := r.commit(t, r.base, "Contribute a", map[string]string{"a.txt": "a\n"})
			r.open(t, aPull, "input-a", aHead)
			r.setPlan(t, map[string]any{"id": "a", "role": "implementer"},
				map[string]any{"id": "a-review", "role": "reviewer", "attests": []string{"a"}},
				map[string]any{"id": "joined", "role": "joiner", "needs": []string{"a"}, "merges": true},
				map[string]any{"id": "accept", "role": "acceptance", "needs": []string{"a-review"}})
			r.run(t, "a", "session-a", aHead, aPull, "{}")
			review := r.run(t, "a-review", "session-a-review", aHead, aPull, "{}")
			if tc.forward {
				advanced := r.commit(t, r.base, "Advance main", map[string]string{"main.txt": "main\n"})
				r.git(t, "checkout", "--quiet", "--detach", aHead)
				r.git(t, "merge", "--quiet", "--no-ff", "-m", "Merge main into a", advanced)
				moved := r.git(t, "rev-parse", "HEAD")
				if moved == aHead || !r.contains(t, moved, aHead) || !r.contains(t, moved, advanced) {
					t.Fatalf("forward merge %s must contain the reviewed head %s and main %s", moved, aHead, advanced)
				}
				r.git(t, "push", "--quiet", "origin", moved+":refs/heads/input-a")
				r.h.Push(aPull, moved)
				verifyFixturePullRepository(t, r.database, mergewindowtest.Repo, aPull)
			} else {
				r.writeFact(t, aPull, "input-a", aHead, "closed", "")
			}
			joinedHead := aHead
			if !tc.joinedHolds {
				joinedHead = r.commit(t, aHead, "Join a", map[string]string{"joined.txt": "joined\n"})
			}
			r.open(t, joinedPull, "joined", joinedHead)
			r.run(t, "joined", "session-joined", joinedHead, joinedPull, "")

			acceptanceReady := func(stage string, want bool) {
				t.Helper()
				w := r.workflow(t)
				if got := taskAttemptIn(t, w, review.Run); !got.PassStands || got.Report == nil || got.Report.ID != review.ID || got.Report.Commit != aHead {
					t.Fatalf("%s: the input review's pass at %s does not stand: %+v", stage, aHead, got)
				}
				input := w.Pull(mergewindowtest.Repo, aPull)
				if input == nil || tc.forward && (input.State != "open" || input.Head == aHead) || !tc.forward && input.State != "closed" {
					t.Fatalf("%s: the input pull request is %+v, want it moved by the forward merge (%t) or closed", stage, input, tc.forward)
				}
				if got := taskSlotIn(t, w, "accept"); got.Ready != want {
					t.Fatalf("%s: the review's successor is ready=%t, want %t: %+v", stage, got.Ready, want, got)
				}
			}
			acceptanceReady("before Dispatch reads GitHub readiness for the repository", true)
			if err := delivery.ConfigureTaskReadinessRepositories(t.Context(), r.database.Pool, []string{mergewindowtest.Repo}); err != nil {
				t.Fatal(err)
			}
			acceptanceReady("with GitHub readiness read for the repository", tc.joinedHolds)
		})
	}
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
			r := newJoinedInputRig(t)
			const joinedPull, aPull = 70, 71
			const ciRun, ciSuite = int64(9101), int64(9100)
			aHead := r.commit(t, r.base, "Contribute a", map[string]string{"a.txt": "a\n"})
			r.open(t, aPull, "input-a", aHead)
			r.setPlan(t, map[string]any{"id": "a", "role": "implementer"},
				map[string]any{"id": "a-review", "role": "reviewer", "attests": []string{"a"}},
				map[string]any{"id": "joined", "role": "joiner", "needs": []string{"a"}, "merges": true})
			r.run(t, "a", "session-a", aHead, aPull, "{}")
			ci := cieventstest.New(t, r.database.Pool)
			ci.Runs(cieventstest.Run{Repo: mergewindowtest.Repo, SHA: aHead, Name: "ci-ok", ID: ciRun, SuiteID: ciSuite, Status: "in_progress"})
			review := r.run(t, "a-review", "session-a-review", aHead, aPull, "{}")
			reviewIs := func(stage string, decision report.TaskDecision, number int, reason string, checks ...string) {
				t.Helper()
				got := taskAttemptIn(t, r.workflow(t), review.Run)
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
				advanced := r.commit(t, r.base, "Advance main", map[string]string{"main.txt": "main\n"})
				r.git(t, "checkout", "--quiet", "--detach", aHead)
				r.git(t, "merge", "--quiet", "--no-ff", "-m", "Merge main into a", advanced)
				moved := r.git(t, "rev-parse", "HEAD")
				if moved == aHead || !r.contains(t, moved, aHead) || !r.contains(t, moved, advanced) {
					t.Fatalf("forward merge %s must contain the reviewed head %s and main %s", moved, aHead, advanced)
				}
				r.git(t, "push", "--quiet", "origin", moved+":refs/heads/input-a")
				r.h.Push(aPull, moved)
				verifyFixturePullRepository(t, r.database, mergewindowtest.Repo, aPull)
			} else {
				r.writeFact(t, aPull, "input-a", aHead, "closed", "")
			}
			var joinedHead string
			if tc.joined != noJoin {
				switch tc.joined {
				case joinedAtInput:
					joinedHead = aHead
				case joinCommit:
					joinedHead = r.commit(t, aHead, "Join a", map[string]string{"joined.txt": "joined\n"})
				case joinedApart:
					joinedHead = r.commit(t, r.base, "Join a apart from its reviewed commit", map[string]string{"a.txt": "a\n", "joined.txt": "joined\n"})
				}
				if contains := r.contains(t, joinedHead, aHead); contains == (tc.joined == joinedApart) || (joinedHead == aHead) != (tc.joined == joinedAtInput) {
					t.Fatalf("joined head %s for %q: contains the reviewed commit %s=%t", joinedHead, tc.joined, aHead, contains)
				}
				r.open(t, joinedPull, "joined", joinedHead)
				r.run(t, "joined", "session-joined", joinedHead, joinedPull, "")
			}
			current := r.workflow(t)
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
			if err := r.database.Pool.QueryRow(t.Context(), `
				select coalesce(array_agg(receipt::text order by receipt::text), '{}')
				from workflow_review_checks_owed where issue_key = $1`, r.issue.Key).Scan(&owed); err != nil ||
				!slices.Equal(owed, []string{review.ID}) {
				t.Fatalf("the end of the CI owes the review checks of %v, want the review %s: %v", owed, review.ID, err)
			}
			settler := newCheckStatesSettler(r.deps, nil, checkStatesTestSchedule, checkStatesHooks{})
			for round := 1; ; round++ {
				more, err := settler.settleRound(t.Context(), r.issue.Key)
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
			reviewKey := taskSlotIn(t, r.workflow(t), "a-review").Key
			gate, err := NewGateReader(r.deps, nil).ResultsAt(t.Context(), r.issue.Key, joinedHead, mergewindowtest.Repo, r.base, joinedPull)
			if err != nil {
				t.Fatalf("the gate's answer for #%d at %s: %v", joinedPull, joinedHead, err)
			}
			want := []workflowstore.MissingEvidence{{Kind: workflowstore.MissingTaskCheck, Task: reviewKey, Slug: "a-review", Expected: joinedHead, Found: aHead}}
			if got := evidenceOfKind(gate.MissingEvidence, workflowstore.MissingTaskCheck); gate.EvidenceHead != joinedHead || !slices.Equal(got, want) {
				t.Fatalf("the gate at %s, which lacks the reviewed commit %s, names the task checks %+v at %s; want %+v", joinedHead, aHead, got, gate.EvidenceHead, want)
			}
			var carried bool
			if err := r.database.Pool.QueryRow(t.Context(), `
				select exists (select from workflow_task_carried_heads
				where issue_key = $1 and repository = lower($2) and pull_request = $3 and receipt_id = $4::uuid)`,
				r.issue.Key, mergewindowtest.Repo, joinedPull, review.ID).Scan(&carried); err != nil || carried {
				t.Fatalf("#%d at %s, which lacks the reviewed commit, carries the review %s=%t: %v", joinedPull, joinedHead, review.ID, carried, err)
			}
		})
	}
}

func TestTheJoinGateRequiresEvidenceOnlyForInputsItDelivers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		delivered bool
		withB     bool
	}{
		{name: "a delivered input needs no new check", delivered: true},
		{name: "an undelivered input still needs its check"},
		{name: "a delivered input joins a reviewed undelivered input", delivered: true, withB: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newJoinedInputRig(t)
			const repo, aPull, bPull, joinedPull = mergewindowtest.Repo, 71, 72, 70
			if err := delivery.RecordProjectRepository(t.Context(), r.database.Pool, r.served.deps.Events, r.served.deps.GitHub, repo); err != nil {
				t.Fatalf("record the project's GitHub repository: %v", err)
			}
			a := r.commit(t, r.base, "Implement input a", map[string]string{"a.txt": "the first contribution\n"})
			joined := r.commit(t, a, "Join a and add work", map[string]string{"join.txt": "the joined contribution\n"})
			r.open(t, aPull, "input-a", a)
			needs := []string{"a"}
			tasks := []map[string]any{{"id": "a", "role": "implementer", "merges": false}}
			var b string
			if tc.withB {
				b = r.commit(t, r.base, "Implement input b", map[string]string{"b.txt": "the second contribution\n"})
				r.git(t, "checkout", "--quiet", "--detach", joined)
				r.git(t, "merge", "--quiet", "--no-ff", "-m", "Join input b", b)
				joined = r.git(t, "rev-parse", "HEAD")
				needs = append(needs, "b")
				tasks = append(tasks,
					map[string]any{"id": "b", "role": "implementer", "merges": false},
					map[string]any{"id": "check-b", "role": "reviewer", "attests": []string{"b"}})
			}
			r.open(t, joinedPull, "joined", joined)
			tasks = append(tasks,
				map[string]any{"id": "joined", "role": "joiner", "needs": needs, "merges": true},
				map[string]any{"id": "check-a", "role": "reviewer", "needs": []string{"joined"}, "attests": []string{"a"}},
				map[string]any{"id": "check-joined", "role": "reviewer", "needs": []string{"joined"}, "attests": []string{"joined"}})
			r.setPlan(t, tasks...)
			finish := func(task, session string, number int, facts report.Facts) report.Receipt {
				t.Helper()
				attempt := r.take(t, task, r.team)
				worker := r.worker(t, session)
				binding := uuid.NewString()
				wantStatus(t, "confirm "+task+" for durable reporting", r.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, r.daemon, report.Binding{
					TeamRun: r.team, Session: worker.Token, AgentKey: worker.Token, BindingID: binding,
					Repository: repo, PullRequest: number, Revision: facts.Commit, ReadinessRevision: r.launchRevision(t, attempt),
				}), http.StatusOK)
				return r.reportFor(t, attempt, binding, worker, facts)
			}
			first := finish("a", "session-author-a", aPull, report.Facts{
				Summary: "Implemented input a", Commit: a, Body: "{}",
				PullRequest: &report.ResultPullRequest{Repository: repo, Number: aPull},
			})
			base := r.base
			if tc.delivered {
				r.git(t, "push", "--quiet", "origin", a+":refs/heads/main")
				r.h.PushMain(r.base, a)
				r.writeFact(t, aPull, "input-a", a, "merged", a)
				base = a
			}
			requireInput := func(view workflowstore.TaskWorkflow, receipt report.Receipt, number int, head string, delivered bool) {
				t.Helper()
				got := taskAttemptIn(t, view, receipt.Run)
				if got.Delivered != delivered || !got.PassStands ||
					got.Report == nil || got.Report.ID != receipt.ID || got.Report.Commit != head {
					t.Fatalf("input attempt = %+v, want standing report %s at %s with delivered=%t", got, receipt.ID, head, delivered)
				}
				if ref := got.Report.PullRequest; ref == nil || ref.Repository != repo || ref.Number != number {
					t.Fatalf("input report %s names pull request %+v, want %s#%d", receipt.ID, ref, repo, number)
				}
				state, merge := "open", ""
				if delivered {
					state, merge = "merged", head
				}
				if pull := view.Pull(repo, number); pull == nil || pull.Head != head || pull.State != state ||
					pull.Protected != delivered || pull.Merge != merge {
					t.Fatalf("input pull request #%d = %+v, want head %s, state %s, merge %q, and protected=%t", number, pull, head, state, merge, delivered)
				}
			}
			requireInput(r.workflow(t), first, aPull, a, tc.delivered)
			inputs := []workflowstore.AttemptInput{{Attempt: first.Run}}
			var second report.Receipt
			if tc.withB {
				r.open(t, bPull, "input-b", b)
				r.h.Exec(`update pull_request_heads
					set base_sha = $3, base_sha_head = head_sha, base_sha_ref = base_ref, base_sha_event_at = event_at
					where repo = $1 and number = $2`, repo, bPull, base)
				second = finish("b", "session-author-b", bPull, report.Facts{
					Summary: "Implemented input b", Commit: b, Body: "{}",
					PullRequest: &report.ResultPullRequest{Repository: repo, Number: bPull},
				})
				inputs = append(inputs, workflowstore.AttemptInput{Attempt: second.Run})
			}
			slices.SortFunc(inputs, func(a, b workflowstore.AttemptInput) int { return strings.Compare(a.Attempt, b.Attempt) })
			join := finish("joined", "session-joiner", joinedPull, report.Facts{
				Summary: "Joined the inputs", Verdict: "pass", Commit: joined,
				PullRequest: &report.ResultPullRequest{Repository: repo, Number: joinedPull},
			})
			review := finish("check-joined", "session-joined-reviewer", joinedPull, report.Facts{
				Summary: "Reviewed the joined contribution", Verdict: "pass", Commit: joined, Body: "{}",
			})
			view := r.workflow(t)
			joinKey := taskSlotIn(t, view, "joined").Key
			if got := taskAttemptIn(t, view, join.Run); !got.PassStands || got.Report == nil || got.Report.ID != join.ID ||
				got.Report.Commit != joined || !slices.Equal(got.Inputs, inputs) {
				t.Fatalf("joined attempt = %+v, want standing report %s at %s using inputs %+v", got, join.ID, joined, inputs)
			}
			if got := taskAttemptIn(t, view, review.Run); !got.PassStands || got.Report == nil || got.Report.ID != review.ID ||
				got.Report.Commit != joined || !slices.Equal(got.Independent, []string{joinKey}) {
				t.Fatalf("joined check = %+v, want standing report %s at %s attesting only %s", got, review.ID, joined, joinKey)
			}
			gate := NewGateReader(r.deps, r.h.Evaluator.Worker)
			requireGate := func(missingInput, inputHead string) {
				t.Helper()
				var want []workflowstore.MissingEvidence
				if missingInput != "" {
					check := taskSlotIn(t, view, "check-"+missingInput)
					input := taskSlotIn(t, view, missingInput)
					want = []workflowstore.MissingEvidence{
						{Kind: workflowstore.MissingTaskCheck, Task: check.Key, Slug: check.ID, Expected: joined},
						{Kind: workflowstore.MissingIndependentPass, Task: joinKey, Input: input.Key, Slug: input.ID, Expected: inputHead},
					}
				}
				got, err := gate.ResultsAt(t.Context(), r.issue.Key, joined, repo, base, joinedPull)
				if err != nil {
					t.Fatalf("read the joined delivery's merge gate: %v", err)
				}
				items := evidenceFailingView(t, got, joined)
				ready := botReadiness(r.issue.Key, joined, joinedPull, got)
				if wantReady := len(want) == 0; !slices.Equal(items, want) || !got.Read || ready.Ready != wantReady {
					t.Fatalf("the join gate answered %+v with readiness %+v, want exactly the missing evidence %+v and ready=%t", got, ready, want, wantReady)
				}
			}
			if !tc.delivered {
				requireGate("a", a)
				return
			}
			if tc.withB {
				requireGate("b", b)
				check := finish("check-b", "session-b-reviewer", bPull, report.Facts{
					Summary: "Reviewed input b", Verdict: "pass", Commit: b, Body: "{}",
				})
				after := r.workflow(t)
				requireInput(after, second, bPull, b, false)
				bKey := taskSlotIn(t, after, "b").Key
				got := taskAttemptIn(t, after, check.Run)
				if !got.PassStands || got.Report == nil || got.Report.ID != check.ID || got.Report.Commit != b ||
					!slices.Equal(got.Independent, []string{bKey}) ||
					!slices.Equal(got.Inputs, []workflowstore.AttemptInput{{Attempt: second.Run, Attests: true}}) {
					t.Fatalf("input b check = %+v, want standing independent report %s at %s attesting attempt %s", got, check.ID, b, second.Run)
				}
				if launch := got.LatestLaunch(); launch == nil || launch.Placement == nil || launch.Placement.Repository != repo ||
					launch.Placement.PullRequest != bPull || launch.Placement.Revision != b {
					t.Fatalf("input b check launch = %+v, want placement at %s#%d head %s", launch, repo, bPull, b)
				}
			}
			requireGate("", "")
		})
	}
}
