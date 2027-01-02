package mergebot_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func holdNewStagings(r *stagingRig) {
	r.g.mu.Lock()
	defer r.g.mu.Unlock()
	for run := int64(200); run <= 3000; run += 100 {
		r.g.jobs[run] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "in_progress"}}
	}
}

func TestMergeBotJustInTimeCheckPostsOnlyOnTheHeadAboutToMerge(t *testing.T) {
	r, g := newLandingRig(t)
	r.landSteps(t, g, 4)
	var want []string
	for i, m := range r.group.Members {
		want = append(want, "read main", fmt.Sprintf("post #%d %s success", m.Number, m.Head), fmt.Sprintf("merge #%d %s", m.Number, m.Head))
		if i < len(r.group.Members)-1 {
			want = append(want, "read main")
		}
	}
	if !slices.Equal(g.calls, want) {
		t.Fatalf("calls =\n%s\nwant\n%s", strings.Join(g.calls, "\n"), strings.Join(want, "\n"))
	}
}

func TestLandingConflictExceptionKeepsGitHubChecksAndReviews(t *testing.T) {
	t.Parallel()
	t.Run("ci-ok passed only on the test merge", func(t *testing.T) {
		w := newWaitingLanding(t, 1)
		w.noConflictResult(1)
		p := w.pull(1)
		check := *observedCheck(p, mergebot.CIOKCheck)
		removeObservedCheck(p, mergebot.CIOKCheck)
		o := p.GitHubReadiness
		o.MergeCommit = "test-merge"
		o.MergeChecks = &mergewindow.GitHubReadinessChecks{Commit: o.MergeCommit, Contexts: []mergewindow.GitHubCheckEvidence{check}}

		w.step(t)
		w.stepAfter(t, mergebot.MergeCallWait)
		if got := w.g.merges(); len(got) != 0 || w.g.check(p.Head) == "success" {
			t.Fatalf("with ci-ok only on the test merge, merges = %v and posts = %v", got, w.g.posts())
		}
		if got := departures(t, w.stagingRig, w.staging)[1]; got.reason != mergebot.LeftNotReady || got.test != "member #1 is not ready: ci_ok_not_passed" {
			t.Fatalf("departure = %+v, want the missing ci-ok on the tested head", got)
		}
	})
	t.Run("the required review was withdrawn", func(t *testing.T) {
		w := newWaitingLanding(t, 1)
		w.conflictAtGitHub(1, mergewindow.MergeableConflicting, mergewindow.PullRequestVerdict{Number: 1, Kind: mergewindow.Free})
		w.pull(1).GitHubReadiness.Review = "REVIEW_REQUIRED"

		w.step(t)
		if got := w.g.merges(); len(got) != 0 || w.g.check("head-1") == "success" {
			t.Fatalf("with the required review withdrawn, merges = %v and posts = %v", got, w.g.posts())
		}
	})
}

// TestLandingConflictExceptionKeepsAnUnreadWindowDecision: #1's change conflicts with main and with
// the change of #3, whose Dispatch issue is not read. Read above #1, #3 would hold it, so the window
// judges #1 Not judged and publishes that as a conflict with main. The landing's conflict exception
// must not take that published conflict for the window's leave to land #1. A peer that conflicts
// with nothing of #1 leaves its base conflict judged, so #3's conflict is what keeps the decision
// unread.
func TestLandingConflictExceptionKeepsAnUnreadWindowDecision(t *testing.T) {
	t.Parallel()
	w := newWaitingLanding(t, 1)
	pr := w.pull(1)
	pr.GitHubReadiness.Conflict = mergewindow.MergeableConflicting
	subject := *pr
	subject.Rank = readyPull(1, 30).Rank
	peer := readyPull(3, 10)
	peer.Head = fmt.Sprintf("%040x", peer.Number)
	setStagingGitHubInputs(&peer, "base")
	peer.Rank = mergewindow.DeliveryRank{Unread: "the Dispatch issue of #3", LinkUnread: true}
	other := readyPull(9, 5)
	other.Head = fmt.Sprintf("%040x", other.Number)
	setStagingGitHubInputs(&other, "base")
	s := w.readiness.Snapshot
	s.PullRequests = []mergewindow.PullRequest{subject, peer, other}
	s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{9: {Take: true}, 3: {Unread: peer.Rank.Unread}}}
	worker := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		var request conflicts.Request
		if err := json.NewDecoder(req.Body).Decode(&request); err != nil {
			t.Errorf("decode conflict request: %v", err)
			rw.WriteHeader(http.StatusBadRequest)
			return
		}
		response := conflicts.Response{}
		for _, q := range request.Questions {
			verdict := conflicts.VerdictClean
			switch {
			case q.Head == pr.Head && q.Protected == peer.Head:
				verdict = conflicts.VerdictConflict
			case q.Head == pr.Head:
				verdict = conflicts.VerdictChangeConflictsBase
			}
			response.Answers = append(response.Answers, conflicts.Answer{Question: q, Verdict: verdict, Method: conflicts.MethodVersion})
		}
		if err := json.NewEncoder(rw).Encode(response); err != nil {
			t.Errorf("encode conflict response: %v", err)
		}
	}))
	t.Cleanup(worker.Close)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	s.Repo = mergewindowtest.Repo
	h.Evaluator.Rules = nil
	h.Evaluator.Worker = conflicts.NewClient(worker.URL, worker.Client())
	h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return s, nil }
	var window mergewindow.Evaluation
	h.Evaluator.OnEvaluation = func(_ context.Context, _ string, _ mergewindow.Snapshot, e mergewindow.Evaluation) { window = e }
	h.Pass()
	if !slices.ContainsFunc(window.Heads, func(h mergewindow.HeadVerdict) bool {
		return h.Head == pr.Head && h.Conclusion == "action_required" && slices.ContainsFunc(h.PullRequests, func(v mergewindow.PullRequestVerdict) bool {
			return v.Number == 1 && v.Kind == mergewindow.ConflictsWithBase
		})
	}) {
		t.Fatalf("fixture did not display the base conflict over an unread judgement: %+v", window)
	}
	w.readiness.Evaluation.Heads, w.readiness.Evaluation.Admissions = window.Heads, window.Admissions

	w.step(t)
	if got := w.g.merges(); len(got) != 0 || w.g.check(pr.Head) == "success" {
		t.Fatalf("with an unread window decision, merges = %v and posts = %v", got, w.g.posts())
	}
	w.requireOpen(t, "while a peer's fact is unread")
}

func TestMergeBotJustInTimeCheckPostsOnNoHeadTheGroupDidNotTest(t *testing.T) {
	r, g := newLandingRig(t)
	g.mu.Lock()
	g.pulls[2].head = "pushed-after-the-test"
	g.mu.Unlock()
	r.step(t)
	if c := g.check("pushed-after-the-test"); c != "" {
		t.Fatalf("the bot posted merge-bot %s on a head its group did not test; calls=%v", c, g.calls)
	}
	if c := g.check("head-2"); c == "success" {
		t.Fatalf("head-2 holds merge-bot success though its pull request moved; calls=%v", g.calls)
	}
	r.landSteps(t, g, 2)
	d := departures(t, r, r.first(t).ID)[2]
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge #3 head-3", "merge #4 head-4"}) || !landed(t, r) || d.reason != mergebot.LeftNotReady {
		t.Fatalf("merges=%v staging=%+v #2 departure=%+v; want #2 gone and the others merged", got, r.first(t), d)
	}
}

func TestMergeBotJustInTimeCheckJournalsEachSuccessBeforeItsPost(t *testing.T) {
	r, g := newLandingRig(t, 3, 4)
	var unjournalled []string
	successes := 0
	g.onPost = func(post githubapp.CheckRunPost) {
		if post.Conclusion != "success" {
			return
		}
		successes++
		var rows int
		if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_merges a where repo=$1 and action='merge' and confirmed_at is null and main_before=$3
			and exists (select 1 from jsonb_array_elements(a.layers) l where l->>'head'=$2 and l->>'commit'='')`,
			stagingRepo, post.HeadSHA, g.main).Scan(&rows); err != nil || rows != 1 {
			unjournalled = append(unjournalled, fmt.Sprintf("%s on main %s (%d rows, %v)", post.HeadSHA, g.main, rows, err))
		}
	}
	r.landSteps(t, g, 3)
	r.step(t)
	if !landed(t, r) || successes != len(r.group.Members) || len(unjournalled) != 0 {
		t.Fatalf("successes=%d, unjournalled=%v; staging=%+v calls=%v", successes, unjournalled, r.first(t), g.calls)
	}
}

func TestMergeBotJustInTimeCheckResetsEachHeadItPostedAndDidNotMerge(t *testing.T) {
	t.Run("refused", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.refuse[2] = "Pull Request is not mergeable"
		r.landSteps(t, g, 2)
		if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge #2 head-2"}) || landed(t, r) || landingFailure(t, r) != "" {
			t.Fatalf("refusal: merges=%v staging=%+v failure=%q", got, r.first(t), landingFailure(t, r))
		}
		if c := g.check("head-2"); c != "failure" {
			t.Fatalf("refused head-2 merge-bot = %q, want failure", c)
		}
		holdNewStagings(r)
		r.step(t)
		if got := g.merges(); len(got) != 2 {
			t.Fatalf("the bot called again at once, or merged another member before the refused one: %v", got)
		}
	})
	t.Run("unknown outcome, not applied", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.fail[2] = true
		r.landSteps(t, g, 2)
		if c := g.check("head-2"); c != "failure" || len(g.merges()) != 2 {
			t.Fatalf("after an unknown outcome: head-2 merge-bot = %q merges=%v", c, g.merges())
		}
		r.later(mergebot.MergeCallWait)
		r.landSteps(t, g, 3)
		want := []string{"merge #1 head-1", "merge #2 head-2", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
		if got := g.merges(); !slices.Equal(got, want) || !landed(t, r) {
			t.Fatalf("retry: merges=%v want %v staging=%+v logs=%s", got, want, r.first(t), r.logs.String())
		}
	})
	t.Run("check post outcome unknown", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.failPostFor["success"] = true
		r.step(t)
		if c := g.check("head-1"); c != "failure" || len(g.merges()) != 0 {
			t.Fatalf("after a check post of unknown outcome: head-1 merge-bot = %q merges=%v logs=%s", c, g.merges(), r.logs.String())
		}
		g.mu.Lock()
		delete(g.failPostFor, "success")
		g.mu.Unlock()
		r.landSteps(t, g, 4)
		if !landed(t, r) {
			t.Fatalf("retry after a check post of unknown outcome: merges=%v staging=%+v logs=%s", g.merges(), r.first(t), r.logs.String())
		}
	})
	t.Run("a stack layer's post outcome unknown", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		g.failPostAt["head-3"] = true
		r.landSteps(t, g, 2)
		if c := g.check("head-2"); c != "failure" || slices.Contains(g.merges(), "merge-async #3 head-3") {
			t.Fatalf("after a layer's post of unknown outcome: head-2 merge-bot = %q merges=%v", c, g.merges())
		}
	})
}

// GitHub may have taken a stack merge whose answer the bot did not get, and may still run it, so
// the bot posts nothing on the unit's heads: the landing ends in doubt, which frees the staging.
func TestMergeBotJustInTimeCheckStopsWhenAStackOutcomeIsUnknown(t *testing.T) {
	r, g := newLandingRig(t, 2, 3)
	g.failStack = true
	holdNewStagings(r)
	r.landSteps(t, g, 2)
	for _, head := range []string{"head-2", "head-3"} {
		if c := g.check(head); c != "success" {
			t.Fatalf("after a stack merge of unknown outcome: layer %s merge-bot = %q, want its success left while GitHub may run the merge; calls=%v", head, c, g.calls)
		}
	}
	if landed(t, r) || landingFailure(t, r) == "" || !discarded(t, r) ||
		!slices.Equal(g.merges(), []string{"merge #1 head-1", "merge-async #3 head-3"}) {
		t.Fatalf("unknown stack outcome: merges=%v staging=%+v failure=%q", g.merges(), r.first(t), landingFailure(t, r))
	}
}

func TestMergeBotJustInTimeCheckEndsALandingInDoubtAfterARestart(t *testing.T) {
	r, g := lostStackRequest(t)
	holdNewStagings(r)
	r.step(t)
	r.step(t)
	if failed := failurePosts(g, "head-2", "head-3"); len(failed) != 0 || landingFailure(t, r) == "" || !discarded(t, r) {
		t.Fatalf("a landing whose stack merge GitHub may still run: posted %v, failure=%q, staging=%+v", failed, landingFailure(t, r), r.first(t))
	}
	if unsettled := unsettledMerges(t, r); unsettled != 1 {
		t.Fatalf("the stack merge in doubt left %d rows unsettled, want 1", unsettled)
	}
	mergebot.RestartForTest(r.b)
	r.step(t)
	r.step(t)
	if failed := failurePosts(g, "head-2", "head-3"); len(failed) != 0 {
		t.Fatalf("the next start's sweep posted %v on the heads of a stack merge in doubt", failed)
	}
}

// A stack merge in doubt holds its pull requests: GitHub may still run that merge, and the bot
// cannot read its request. So the bot starts no staging for the repository while a row is in
// doubt. Without that, a later group holds the same pull requests, posts merge-bot success on
// their heads and calls merge-async again, which GitHub answers 409 for a pending request, and
// each try posts failure on heads whose merge may be running.
func TestMergeBotJustInTimeCheckStartsNoStagingWhileAStackMergeIsInDoubt(t *testing.T) {
	r, g := lostStackRequest(t)
	for range 6 {
		r.step(t)
	}
	if failed := failurePosts(g, "head-2", "head-3"); len(failed) != 0 {
		t.Errorf("a later group posted %v on heads that a stack merge in doubt holds", failed)
	}
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge-async #3 head-3"}) {
		t.Errorf("a later group called a merge on heads that a stack merge in doubt holds: %v", got)
	}
	if all := r.all(t); len(all) != 1 {
		t.Fatalf("the bot started %d stagings while a stack merge was in doubt, want 1: %+v", len(all), all)
	}
	if requestStatus(g, "request-1") != mergebot.StackMergePending {
		t.Fatalf("control: GitHub's stack merge is no longer pending: %s", requestStatus(g, "request-1"))
	}
}

func TestMergeBotJustInTimeCheckLeavesEachMergedHeadItsSuccess(t *testing.T) {
	failedOn := func(g *landingGitHub, heads ...string) []string {
		var out []string
		for _, p := range g.posts() {
			for _, head := range heads {
				if strings.HasSuffix(p, " "+head+" failure") {
					out = append(out, p)
				}
			}
		}
		return out
	}
	t.Run("a whole landing", func(t *testing.T) {
		r, g := newLandingRig(t)
		r.landSteps(t, g, 4)
		r.step(t)
		for _, m := range r.group.Members {
			if c := g.check(m.Head); c != "success" {
				t.Fatalf("merged head %s merge-bot = %q", m.Head, c)
			}
		}
		if got := failedOn(g, "head-1", "head-2", "head-3", "head-4"); !landed(t, r) || len(got) != 0 {
			t.Fatalf("landed=%t failures on merged heads: %v", landed(t, r), got)
		}
	})
	t.Run("a stop of its group", func(t *testing.T) {
		r, g := newLandingRig(t)
		r.landSteps(t, g, 2)
		holdNewStagings(r)
		g.mu.Lock()
		g.pulls[3].head = "pushed-after-the-test"
		g.mu.Unlock()
		g.mergeOutside(3)
		r.step(t)
		r.step(t)
		if got := failedOn(g, "head-1", "head-2"); len(got) != 0 || g.check("head-3") != "" || g.check("head-4") != "failure" {
			t.Fatalf("failures on merged heads %v; head-3 %q head-4 %q", got, g.check("head-3"), g.check("head-4"))
		}
		var merged int
		if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_merges where repo=$1 and staging=$2 and (layers->0->>'number')::integer in (1,2) and confirmed_at is not null`,
			stagingRepo, r.first(t).ID).Scan(&merged); err != nil || merged != 2 {
			t.Fatalf("the journal holds %d confirmed merges of #1 and #2 after the stop (%v)", merged, err)
		}
	})
	t.Run("a lower layer merged by another token while the stack call was pending", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		g.pending = 5
		r.landSteps(t, g, 2)
		g.mergeOutside(2)
		g.mu.Lock()
		for _, req := range g.requests {
			req.status, req.reason = mergebot.StackMergeFailed, "Merge conflict"
		}
		g.mu.Unlock()
		r.step(t)
		holdNewStagings(r)
		r.step(t)
		if got := failedOn(g, "head-1", "head-2"); len(got) != 0 || g.check("head-3") != "failure" || landed(t, r) {
			t.Fatalf("failures on merged heads %v; head-3 %q; staging=%+v", got, g.check("head-3"), r.first(t))
		}
	})
	t.Run("a stack call that resolves merged", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		g.pending = 1
		r.landSteps(t, g, 4)
		if got := failedOn(g, "head-2", "head-3"); !landed(t, r) || len(got) != 0 {
			t.Fatalf("landed=%t failures on merged layers: %v", landed(t, r), got)
		}
	})
}

type lostStackAnswer struct {
	*landingGitHub
	afterLower func(message string)
}

func (g lostStackAnswer) MergeStack(ctx context.Context, repo string, top int, head, message string, workflows bool) (string, error) {
	if _, err := g.landingGitHub.MergeStack(ctx, repo, top, head, message, workflows); err != nil {
		return "", err
	}
	g.applyLostSquash(2, message)
	if g.afterLower != nil {
		g.afterLower(message)
	}
	return "", fmt.Errorf("merge-async's 202 answer was lost")
}

type refusedStackAnswer struct{ *landingGitHub }

func (g refusedStackAnswer) MergeStack(_ context.Context, _ string, top int, head, _ string, _ bool) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.record("merge-async #%d %s", top, head)
	return "", &mergebot.MergeRefusal{Reason: "stack is no longer mergeable"}
}

func TestMergeBotJustInTimeCheckCountsTheLowerLayerWhenAStackCallIsRefused(t *testing.T) {
	for _, moved := range []bool{false, true} {
		t.Run(fmt.Sprintf("main moved before the merge %t", moved), func(t *testing.T) {
			r, g := newLandingRig(t, 2, 3)
			g.autoMerge[2] = true
			if moved {
				g.onPost = func(post githubapp.CheckRunPost) {
					if post.HeadSHA == "head-2" && post.Conclusion == "success" {
						g.commitN++
						sha := fmt.Sprintf("outside-%d", g.commitN)
						g.commits[sha] = mergebot.Commit{Tree: "outside", Parents: []string{g.main}}
						g.main = sha
					}
				}
			}
			r.b.Writes = refusedStackAnswer{g}
			r.landSteps(t, g, 3)
			rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
			if err != nil || len(rows) != 2 {
				t.Fatalf("journal = %+v, err=%v", rows, err)
			}
			var lowerDepartures int
			if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_staging_left where repo=$1 and staging=$2 and number=2`, stagingRepo, r.first(t).ID).Scan(&lowerDepartures); err != nil {
				t.Fatal(err)
			}
			if lowerDepartures != 0 || rows[1].RefusedKind != mergebot.RefusedByGitHub ||
				rows[1].Action != mergebot.MergeFailurePosted || rows[1].Layers[0].Commit != g.pulls[2].mergeCommit ||
				g.check("head-2") != "success" || g.check("head-3") != "failure" || landingFailure(t, r) == "" {
				t.Fatalf("refused partial stack: lower departures=%d row=%+v lower=%q upper=%q failure=%q",
					lowerDepartures, rows[1], g.check("head-2"), g.check("head-3"), landingFailure(t, r))
			}
		})
	}
}

func TestMergeBotJustInTimeCheckCountsAStackPrefixWhenThe202IsLost(t *testing.T) {
	r, g := newLandingRig(t, 2, 3)
	r.b.Writes = lostStackAnswer{landingGitHub: g}
	r.landSteps(t, g, 2)
	rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
	if err != nil || len(rows) != 2 || rows[1].Request != "" || rows[1].Main != "squash-1-of-1" || !rows[1].StackCall ||
		len(rows[1].Layers) != 2 || !rows[1].ConfirmedAt.IsZero() || rows[1].Action != mergebot.MergeSuccessPosted {
		t.Fatalf("setup journal = %+v, err=%v", rows, err)
	}
	if g.check("head-2") != "success" || g.check("head-3") != "success" {
		t.Fatalf("after lost 202, with the upper layer's merge in doubt: lower=%q upper=%q calls=%v", g.check("head-2"), g.check("head-3"), g.calls)
	}
	holdNewStagings(r)
	r.step(t)
	var lowerDepartures int
	if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_staging_left where repo=$1 and staging=$2 and number=2`, stagingRepo, r.first(t).ID).Scan(&lowerDepartures); err != nil {
		t.Fatal(err)
	}
	if lowerDepartures != 0 || landingFailure(t, r) == "" || landed(t, r) || !discarded(t, r) ||
		g.check("head-2") != "success" || g.check("head-3") != "success" ||
		!slices.Equal(g.merges(), []string{"merge #1 head-1", "merge-async #3 head-3"}) {
		t.Fatalf("lost 202: lower departures=%d failure=%q lower=%q upper=%q merges=%v journal=%v",
			lowerDepartures, landingFailure(t, r), g.check("head-2"), g.check("head-3"), g.merges(), journal(t, r))
	}
}

func TestMergeBotJustInTimeCheckRejectsAWrongTrailerOnAFoundStackPrefix(t *testing.T) {
	r, g := newLandingRig(t, 2, 3)
	r.b.Writes = lostStackAnswer{landingGitHub: g, afterLower: func(string) {
		squash := g.commits[g.main]
		squash.Message = "Lower layer\n\nTrain-Member: #2 wrong-head"
		g.commits[g.main] = squash
	}}
	r.landSteps(t, g, 2)
	rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
	if err != nil || len(rows) != 2 || !rows[1].ConfirmedAt.IsZero() || !g.pulls[2].merged || g.pulls[3].merged ||
		!strings.Contains(landingFailure(t, r), "#2's squash "+g.pulls[2].mergeCommit+" "+noTrailers) {
		t.Fatalf("the found lower layer did not refuse its wrong trailer: rows=%+v err=%v failure=%q calls=%v", rows, err, landingFailure(t, r), g.calls)
	}
}

func TestMergeBotJustInTimeCheckFindsAStackDoneWhenThe202IsLost(t *testing.T) {
	for _, change := range []string{"none", "parent", "head"} {
		t.Run(change, func(t *testing.T) {
			r, g := newLandingRig(t, 2, 3)
			holdNewStagings(r)
			r.b.Writes = lostStackAnswer{landingGitHub: g, afterLower: func(message string) {
				switch change {
				case "parent":
					g.pushMain()
				case "head":
					g.mu.Lock()
					g.pulls[3].head = "new-head-3"
					g.mu.Unlock()
				}
				g.applyLostSquash(3, message)
			}}
			r.landSteps(t, g, 2)
			rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
			if err != nil || len(rows) < 2 || rows[1].Main != "squash-1-of-1" || rows[1].Request != "" {
				t.Fatalf("journal = %+v, err=%v", rows, err)
			}
			a := rows[1]
			got := a.Action == mergebot.MergeFoundDone && !a.ConfirmedAt.IsZero()
			if got != (change == "none") {
				t.Fatalf("found done = %t, journal row = %+v", got, a)
			}
			if change == "none" {
				if a.Layers[0].Commit != "squash-2-of-2" || a.Layers[1].Commit != "squash-3-of-3" ||
					g.check("head-2") != "success" || g.check("head-3") != "success" {
					t.Fatalf("valid merge changed its check or commit: row=%+v lower=%q upper=%q", a, g.check("head-2"), g.check("head-3"))
				}
				r.landSteps(t, g, 1)
				if !landed(t, r) || !slices.Contains(g.merges(), "merge #4 head-4") {
					t.Fatalf("landing did not continue after finding the stack merged: calls=%v staging=%+v", g.calls, r.first(t))
				}
				return
			}
			if change == "head" {
				if !a.StackCall || a.Action != mergebot.MergeSuccessPosted || !a.ConfirmedAt.IsZero() || a.FailurePlan.Reason != "" {
					t.Fatalf("a different top head without a recorded push must leave the stack in doubt: %+v", a)
				}
				if lower, top := g.check("head-2"), g.check("head-3"); lower != "success" || top != "success" {
					t.Fatalf("the in-doubt stack must keep its successes: head-2 %q, head-3 %q", lower, top)
				}
			}
			if !discarded(t, r) || slices.Contains(g.merges(), "merge #4 head-4") {
				t.Fatalf("lost reply did not stop the group: calls=%v staging=%+v", g.calls, r.first(t))
			}
		})
	}
}

type notSentStackAnswer struct{ *landingGitHub }

func (g notSentStackAnswer) MergeStack(_ context.Context, _ string, top int, head, _ string, _ bool) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.record("merge-async #%d %s", top, head)
	return "", &mergebot.MergeNotSent{Reason: "Proxy Authentication Required: the grant this tunnel was opened with has ended"}
}

func TestMergeBotJustInTimeCheckTakesAStackCallNeverSentAsFailed(t *testing.T) {
	r, g := newLandingRig(t, 2, 3)
	r.b.Writes = notSentStackAnswer{g}
	r.landSteps(t, g, 2)
	rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
	if err != nil || len(rows) != 2 {
		t.Fatalf("journal = %+v, err=%v", rows, err)
	}
	pending, err := r.s.UnsettledMerges(t.Context(), stagingRepo)
	if err != nil {
		t.Fatal(err)
	}
	const detail = "the grant this tunnel was opened with has ended"
	if g.check("head-2") != "failure" || g.check("head-3") != "failure" || landingFailure(t, r) != "" || !strings.Contains(r.logs.String(), detail) ||
		strings.Contains(g.text("head-2"), detail) || strings.Contains(g.text("head-3"), detail) || strings.Contains(g.text("head-4"), detail) ||
		rows[1].Action != mergebot.MergeFailurePosted ||
		slices.ContainsFunc(pending, func(a mergebot.MergeAction) bool { return a.ID == rows[1].ID }) {
		t.Fatalf("a stack call never sent: head-2 %q head-3 %q (%q) failure=%q row=%+v unsettled=%v",
			g.check("head-2"), g.check("head-3"), g.text("head-3"), landingFailure(t, r), rows[1], pending)
	}
}

func TestMergeBotJustInTimeCheckWaitsForAPendingStackCall(t *testing.T) {
	r, g := newLandingRig(t, 2, 3)
	g.pending = 3
	r.landSteps(t, g, 2)
	r.step(t)
	if g.check("head-2") != "success" || g.check("head-3") != "success" || slices.Contains(g.merges(), "merge #4 head-4") || !r.first(t).EndedAt.IsZero() {
		t.Fatalf("while the call was pending: head-2 %q head-3 %q merges=%v staging=%+v", g.check("head-2"), g.check("head-3"), g.merges(), r.first(t))
	}
	g.mu.Lock()
	for _, req := range g.requests {
		req.status, req.reason = mergebot.StackMergeFailed, "Merge conflict"
	}
	g.mu.Unlock()
	r.step(t)
	if landed(t, r) || landingFailure(t, r) != "" || g.check("head-2") != "failure" || g.check("head-3") != "failure" {
		t.Fatalf("failed stack merge: staging=%+v failure=%q head-2 %q head-3 %q", r.first(t), landingFailure(t, r), g.check("head-2"), g.check("head-3"))
	}
}

func TestMergeBotJustInTimeCheckPostsNothingInPrintOrStage(t *testing.T) {
	for _, mode := range []string{mergebot.ModePrint, mergebot.ModeStage} {
		t.Run(mode, func(t *testing.T) {
			r, g := newLandingRig(t)
			if _, err := r.s.IntendMerge(t.Context(), stagingRepo, r.first(t).ID, []mergebot.Member{{Number: 1, Head: "head-1"}}, "base"); err != nil {
				t.Fatal(err)
			}
			g.checks["head-1"], g.checks["head-3"] = "success", "success"
			r.b.Modes[stagingRepo] = mode
			r.step(t)
			r.step(t)
			if posts := g.posts(); len(posts) != 0 || len(g.merges()) != 0 {
				t.Fatalf("%s posted %v and merged %v", mode, posts, g.merges())
			}
		})
	}
	t.Run("land_control", func(t *testing.T) {
		r, g := newLandingRig(t)
		r.step(t)
		if !slices.Contains(g.posts(), "post #1 head-1 success") ||
			!slices.Contains(g.merges(), "merge #1 head-1") {
			t.Fatalf("land mode did not post and merge the tested first head: %v", g.calls)
		}
	})
}

func TestMergeBotJustInTimeCheckSweepsAtEachStart(t *testing.T) {
	before := func(t *testing.T, g *landingGitHub, post, merge string) {
		t.Helper()
		i, j := slices.Index(g.calls, post), slices.Index(g.calls, merge)
		if i < 0 || j >= 0 && j < i {
			t.Fatalf("want %q before %q; calls=\n%s", post, merge, strings.Join(g.calls, "\n"))
		}
	}
	checkReads := func(g *landingGitHub) []string {
		g.mu.Lock()
		defer g.mu.Unlock()
		return slices.Clone(g.checkReads)
	}
	unpageAll := func(g *landingGitHub) {
		g.mu.Lock()
		defer g.mu.Unlock()
		for _, p := range g.pulls {
			g.unpaged[p.head] = true
		}
	}
	t.Run("a success its journal does not hold", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.checks["head-3"] = "success"
		r.landSteps(t, g, 4)
		before(t, g, "post #3 head-3 failure", "merge #1 head-1")
		if reads := checkReads(g); len(reads) != 0 {
			t.Errorf("the list's pages read every open head's check runs whole, yet the sweep read %v alone", reads)
		}
		if !landed(t, r) {
			t.Fatalf("the group did not land after the sweep: staging=%+v calls=%v", r.first(t), g.calls)
		}
	})
	t.Run("a head whose page of check runs is not whole is read alone", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.unpaged["head-3"] = true
		g.checks["head-3"] = "success"
		r.landSteps(t, g, 4)
		before(t, g, "post #3 head-3 failure", "merge #1 head-1")
		if reads := checkReads(g); !slices.Equal(reads, []string{"head-3 success"}) {
			t.Errorf("the sweep read %v alone, want head-3 once: every other head's page was whole", reads)
		}
		if !landed(t, r) {
			t.Fatalf("the group did not land after the sweep: staging=%+v calls=%v", r.first(t), g.calls)
		}
	})
	t.Run("a list that cannot be read merges nothing", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.listFail = true
		r.step(t)
		if len(g.merges()) != 0 || len(g.posts()) != 0 {
			t.Fatalf("with the open pull request list unreadable the bot merged %v and posted %v", g.merges(), g.posts())
		}
		g.mu.Lock()
		g.listFail = false
		g.mu.Unlock()
		r.landSteps(t, g, 4)
		if !landed(t, r) {
			t.Fatalf("after the list came back: staging=%+v calls=%v", r.first(t), g.calls)
		}
	})
	t.Run("a journalled success on a closed pull request or an earlier head", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.pulls[9] = &landingPull{head: "head-9", base: botBranch, closed: true}
		for _, row := range []struct {
			number int
			head   string
		}{{3, "old-head-3"}, {9, "head-9"}} {
			if _, err := r.p.Exec(t.Context(), `insert into merge_bot_merges(repo,staging,action,main_before,layers)
				values ($1,$2,'success_posted','base',jsonb_build_array(jsonb_build_object('number',$3::integer,'head',$4::text,'commit','')))`,
				stagingRepo, r.first(t).ID, row.number, row.head); err != nil {
				t.Fatal(err)
			}
			g.checks[row.head] = "success"
		}
		if _, err := r.s.DiscardStaging(t.Context(), stagingRepo, r.first(t).ID, "stopped before the restart"); err != nil {
			t.Fatal(err)
		}
		r.step(t)
		before(t, g, "post #0 old-head-3 failure", "merge #1 head-1")
		before(t, g, "post #9 head-9 failure", "merge #1 head-1")
	})
	t.Run("a journal head whose row records the failure posted", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.pulls[9] = &landingPull{head: "head-9", base: botBranch, closed: true}
		for _, row := range []struct {
			number int
			head   string
		}{{3, "old-head-3"}, {9, "head-9"}} {
			if _, err := r.p.Exec(t.Context(), `insert into merge_bot_merges(repo,staging,action,main_before,posted_at,layers)
				values ($1,$2,'failure_posted','base',now(),jsonb_build_array(jsonb_build_object('number',$3::integer,'head',$4::text,'commit','')))`,
				stagingRepo, r.first(t).ID, row.number, row.head); err != nil {
				t.Fatal(err)
			}
			g.checks[row.head] = "failure"
		}
		r.landSteps(t, g, 4)
		g.mu.Lock()
		reads := slices.Clone(g.checkReads)
		g.mu.Unlock()
		if slices.ContainsFunc(reads, func(read string) bool {
			return strings.HasPrefix(read, "old-head-3 ") || strings.HasPrefix(read, "head-9 ")
		}) {
			t.Fatalf("the sweep read a head whose failure the journal records: reads=%v", reads)
		}
		if !landed(t, r) {
			t.Fatalf("the group did not land after the sweep: staging=%+v calls=%v", r.first(t), g.calls)
		}
	})
	t.Run("an open pull request the window holds no read of", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.pulls[7] = &landingPull{head: "head-7", base: botBranch}
		g.checks["head-7"] = "success"
		r.landSteps(t, g, 4)
		before(t, g, "post #7 head-7 failure", "merge #1 head-1")
		if !landed(t, r) {
			t.Fatalf("the group did not land after the sweep: staging=%+v calls=%v", r.first(t), g.calls)
		}
	})
	t.Run("a merge its journal shows done at the tested head", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.onMerge = func() {
			if len(g.applied) == 1 {
				g.fail[2] = true
			}
		}
		r.landSteps(t, g, 2)
		if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge #2 head-2"}) {
			t.Fatalf("setup merges = %v", got)
		}
		mergebot.RestartForTest(r.b)
		g.mu.Lock()
		g.onMerge = nil
		g.mu.Unlock()
		r.later(mergebot.MergeCallWait)
		r.landSteps(t, g, 3)
		if slices.Contains(g.calls, "post #1 head-1 failure") || !landed(t, r) {
			t.Fatalf("after a restart: calls=%v staging=%+v", g.calls, r.first(t))
		}
	})
	t.Run("an in-flight stack call resolves first", func(t *testing.T) {
		for _, tc := range []struct {
			name          string
			recordedProof bool
		}{
			{name: "recorded target checks", recordedProof: true},
			{name: "missing target checks"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				r, g := newLandingRig(t, 1, 2)
				staging := r.first(t)
				if tc.recordedProof {
					checks := make(map[int][]mergebot.GroupTargetCheck, len(staging.Members))
					for _, member := range staging.Members {
						checks[member.Number] = []mergebot.GroupTargetCheck{}
					}
					ok, _, err := r.s.BindLandingTargetChecks(t.Context(), staging, staging.Pushes[0].N, checks, true)
					if err != nil || !ok {
						t.Fatalf("record target checks before the seeded stack call: %t, %v", ok, err)
					}
				} else {
					var missingProof bool
					err := r.p.QueryRow(t.Context(), `select landing_target_checks is null
						from merge_bot_stagings where repo=$1 and id=$2 and tester='build'`, staging.Repo, staging.ID).Scan(&missingProof)
					if err != nil || !missingProof {
						t.Fatalf("seeded Build Service staging must have no recorded target checks: missing=%t, err=%v", missingProof, err)
					}
				}
				id, err := r.s.IntendMerge(t.Context(), stagingRepo, staging.ID, []mergebot.Member{{Number: 1, Head: "head-1"}, {Number: 2, Head: "head-2"}}, "base")
				if err != nil {
					t.Fatal(err)
				}
				if err := r.s.RecordStackMerge(t.Context(), id, "request-before-the-stop"); err != nil {
					t.Fatal(err)
				}
				g.checks["head-1"], g.checks["head-2"] = "success", "success"
				message := fmt.Sprintf("Train-Run: build:%s/%d\nTrain-Member: #1 head-1\nTrain-Member: #2 head-2", staging.ID, staging.Pushes[0].N)
				g.requests["request-before-the-stop"] = &stackRequest{top: 2, status: mergebot.StackMergePending, message: message}
				g.checks["head-4"] = "success"
				g.pending = 4
				r.step(t)
				r.step(t)
				if posts := g.posts(); len(posts) != 0 || len(g.merges()) != 0 {
					t.Fatalf("while the call was pending the bot posted %v and merged %v", posts, g.merges())
				}
				r.landSteps(t, g, 4)
				if !slices.Contains(g.calls, "stack #2 merged") ||
					slices.Contains(g.calls, "post #1 head-1 failure") || slices.Contains(g.calls, "post #2 head-2 failure") {
					t.Fatalf("the stack did not resolve before the remaining members were checked: calls=%v", g.calls)
				}
				if tc.recordedProof {
					before(t, g, "post #4 head-4 failure", "merge #3 head-3")
					if !landed(t, r) {
						t.Fatalf("after the call merged: calls=%v staging=%+v failure=%q", g.calls, r.first(t), landingFailure(t, r))
					}
					return
				}
				if st := r.first(t); st.Verdict != mergebot.StagingNotReady || len(g.merges()) != 0 {
					t.Fatalf("resume without proof: verdict=%s failure=%q calls=%v; want refusal before any remaining merge", st.Verdict, landingFailure(t, r), g.calls)
				}
			})
		}
	})
	t.Run("an unreadable check run merges nothing", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.unpaged["head-2"], g.checkReadFail["head-2"] = true, true
		r.step(t)
		if len(g.merges()) != 0 || len(g.posts()) != 0 {
			t.Fatalf("with a check run unreadable the bot merged %v and posted %v", g.merges(), g.posts())
		}
		g.mu.Lock()
		delete(g.checkReadFail, "head-2")
		g.mu.Unlock()
		r.landSteps(t, g, 4)
		if !landed(t, r) {
			t.Fatalf("after the read came back: staging=%+v calls=%v", r.first(t), g.calls)
		}
	})
	t.Run("a step that cannot read every head keeps what it read", func(t *testing.T) {
		r, g := newLandingRig(t)
		unpageAll(g)
		g.checkReadFail["head-3"] = true
		r.step(t)
		g.mu.Lock()
		first := slices.Clone(g.checkReads)
		delete(g.checkReadFail, "head-3")
		from := len(g.checkReads)
		g.mu.Unlock()
		if len(g.merges()) != 0 || !slices.Contains(first, "head-3 unreadable") {
			t.Fatalf("setup: with head-3 unreadable the bot read %v and merged %v", first, g.merges())
		}
		r.landSteps(t, g, 4)
		g.mu.Lock()
		again := slices.Clone(g.checkReads[from:])
		g.mu.Unlock()
		for _, read := range first {
			head, answer, _ := strings.Cut(read, " ")
			if answer != "unreadable" && slices.ContainsFunc(again, func(r string) bool { return strings.HasPrefix(r, head+" ") }) {
				t.Errorf("the next step read %s again, which the step before read: reads %v, then %v", head, first, again)
			}
		}
		if !slices.Contains(again, "head-3 ") || !landed(t, r) {
			t.Fatalf("after the read came back: reads=%v staging=%+v calls=%v", again, r.first(t), g.calls)
		}
	})
	t.Run("a head that moved after a step read it is read again", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.pulls[7] = &landingPull{head: "head-7", base: botBranch}
		g.pulls[8] = &landingPull{head: "head-8", base: botBranch}
		unpageAll(g)
		g.checkReadFail["head-8"] = true
		r.step(t)
		g.mu.Lock()
		read := slices.Contains(g.checkReads, "head-7 ")
		delete(g.checkReadFail, "head-8")
		g.pulls[7].head = "head-7b"
		g.checks["head-7b"] = "success"
		g.mu.Unlock()
		if !read || len(g.merges()) != 0 {
			t.Fatalf("setup: the first step read %v and merged %v", g.checkReads, g.merges())
		}
		r.landSteps(t, g, 4)
		before(t, g, "post #7 head-7b failure", "merge #1 head-1")
		if !landed(t, r) {
			t.Fatalf("the group did not land after the sweep: staging=%+v calls=%v", r.first(t), g.calls)
		}
	})
	t.Run("a lease about to end reads no more heads", func(t *testing.T) {
		r, g := newLandingRig(t)
		unpageAll(g)
		lease := r.b.WindowLease
		r.b.WindowLease = func(ctx context.Context, fn func(context.Context) error) (bool, error) {
			return lease(ctx, func(ctx context.Context) error {
				ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				return fn(ctx)
			})
		}
		r.step(t)
		g.mu.Lock()
		reads := slices.Clone(g.checkReads)
		g.mu.Unlock()
		if len(reads) != 0 || len(g.posts()) != 0 || len(g.merges()) != 0 || strings.Contains(r.logs.String(), "sweep cannot read") {
			t.Fatalf("with 5 s of its lease left the bot read %v, posted %v and merged %v; logs:\n%s", reads, g.posts(), g.merges(), r.logs.String())
		}
		r.b.WindowLease = lease
		r.landSteps(t, g, 4)
		if !landed(t, r) {
			t.Fatalf("with the whole lease: staging=%+v calls=%v", r.first(t), g.calls)
		}
	})
}
