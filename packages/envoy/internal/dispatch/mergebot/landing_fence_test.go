package mergebot_test

import (
	"context"
	"errors"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/testwait"
)

type intendedThen struct {
	landingStore
	then func(id int64)
}

func (s intendedThen) IntendMerge(ctx context.Context, repo string, staging uuid.UUID, unit []mergebot.Member, main string) (int64, error) {
	id, err := s.landingStore.IntendMerge(ctx, repo, staging, unit, main)
	s.then(id)
	return id, err
}

type failingThen struct {
	landingStore
	then func()
}

func (s failingThen) FailLanding(ctx context.Context, repo string, staging uuid.UUID, reason string, lefts ...mergebot.StagingLeft) error {
	s.then()
	return s.landingStore.FailLanding(ctx, repo, staging, reason, lefts...)
}

func (s failingThen) RecordLandingDeparture(ctx context.Context, left ...mergebot.StagingLeft) error {
	s.then()
	return s.landingStore.RecordLandingDeparture(ctx, left...)
}

// stopsAtTheFirstDeparture stops the process at the landing's first departure, before the
// departure is written.
type stopsAtTheFirstDeparture struct {
	landingStore
	stopped *bool
}

func (s stopsAtTheFirstDeparture) RecordLandingDeparture(ctx context.Context, left ...mergebot.StagingLeft) error {
	if !*s.stopped {
		*s.stopped = true
		return errors.New("the process stopped before the departure")
	}
	return s.landingStore.RecordLandingDeparture(ctx, left...)
}

type planningThen struct {
	landingStore
	before, after func()
}

func (s planningThen) PlanFailure(ctx context.Context, id int64, layers []mergebot.MergeLayer, reason, call string) (mergebot.MergeAction, error) {
	s.before()
	saved, err := s.landingStore.PlanFailure(ctx, id, layers, reason, call)
	s.after()
	return saved, err
}

type intentErrs struct {
	landingStore
	asked *int
	at    int
}

func (s intentErrs) IntentStands(ctx context.Context, id int64) error {
	*s.asked++
	if *s.asked == s.at {
		return errors.New("the database gave no answer")
	}
	return s.landingStore.IntentStands(ctx, id)
}

type preparedThen struct {
	*landingGitHub
	then func()
}

func (w preparedThen) PrepareMerge(ctx context.Context, repo string, workflows bool) (context.Context, error) {
	ctx, err := w.landingGitHub.PrepareMerge(ctx, repo, workflows)
	w.then()
	return ctx, err
}

type aroundSuccess struct {
	*landingGitHub
	head          string
	before, after func()
}

func (w aroundSuccess) PostCheck(ctx context.Context, repo string, post githubapp.CheckRunPost, beforeSend func(context.Context) error) (int64, error) {
	if post.HeadSHA != w.head || post.Conclusion != "success" {
		return w.landingGitHub.PostCheck(ctx, repo, post, beforeSend)
	}
	w.before()
	id, err := w.landingGitHub.PostCheck(ctx, repo, post, beforeSend)
	w.after()
	return id, err
}

type answeredMerge struct {
	*landingGitHub
	stackErr error
	then     func()
}

func (w answeredMerge) MergeStack(context.Context, string, int, string, string, bool) (string, error) {
	w.then()
	return "", w.stackErr
}

func windowTakesTheLease(t *testing.T, r *stagingRig) func() {
	t.Helper()
	return sync.OnceFunc(func() {
		dutytest.LoseLease(t, r.p, "merge-window")
		if !(&mergewindow.Evaluator{}).WindowPass(t.Context(), r.p, func(context.Context) {}) {
			t.Error("setup: the window's pass did not take the lease")
		}
	})
}

func sendHeldSuccess(t *testing.T, r *stagingRig, g *landingGitHub, head string) (arrive func(), ended <-chan struct{}) {
	t.Helper()
	sent, arrives, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	arrive = sync.OnceFunc(func() { close(arrives) })
	t.Cleanup(func() {
		arrive()
		testwait.ReceiveInCleanup(t, "the former process to end", done)
	})
	r.b.Writes = aroundSuccess{landingGitHub: g, head: head, before: func() { close(sent); <-arrives }, after: runtime.Goexit}
	go func() {
		defer close(done)
		r.step(t)
	}()
	testwait.Receive(t, "the success on "+head+" to be sent", sent)
	return arrive, done
}

func sweptProcess(t *testing.T, r *stagingRig, g *landingGitHub) *stagingRig {
	t.Helper()
	next := &stagingRig{s: r.s, p: r.p, g: r.g, d: r.d, builder: r.builder, tokens: r.tokens, group: r.group, readiness: r.readiness, finish: r.finish}
	next.b = &mergebot.Bot{Modes: r.b.Modes, Stacks: r.b.Stacks, Store: r.s, Stagings: r.s, StagingGitHub: g, Builder: r.builder, Tokens: r.tokens,
		BuildTester: r.b.BuildTester, NewStagingTester: r.b.NewStagingTester,
		Teller: r.b.Teller, Writes: g, WindowLease: landingLease(r.p), Rules: judgedRules{next}, Log: slog.New(slog.NewTextHandler(&next.logs, nil))}
	g.failPrepare = true
	next.step(t)
	g.failPrepare = false
	if posts := g.posts(); len(posts) != 0 {
		t.Fatalf("setup: the other process's start sweep posted %v", posts)
	}
	return next
}

func afterTheLastSend() time.Time { return time.Now().Add(mergewindow.CheckCreateSettledAfter) }

// A lost lease connection does not end the pass under it, so the process that lost the lease and the
// one that took it run beside each other. The rules let anyone merge a head while its merge-bot
// success stands, so the former's success goes to no head, or the latter takes it back.
func TestMergeBotJustInTimeCheckLeavesNoSuccessOnceAnotherProcessHoldsTheLease(t *testing.T) {
	t.Parallel()
	moveLease := func(t *testing.T, r, next *stagingRig) {
		t.Helper()
		dutytest.LoseLease(t, r.p, "merge-window")
		next.readiness = r.readiness
		next.step(t)
	}
	for _, moves := range []string{"before the intent", "between the intent and the post"} {
		t.Run("the window's pass takes the lease "+moves, func(t *testing.T) {
			t.Parallel()
			r, g := newLandingRig(t)
			next := sweptProcess(t, r, g)
			take, rows := windowTakesTheLease(t, r), 1
			if moves == "before the intent" {
				r.b.Writes, rows = preparedThen{landingGitHub: g, then: take}, 0
			} else {
				r.b.Stagings = intendedThen{landingStore: r.s, then: func(int64) { take() }}
			}
			r.step(t)
			if posts, merges := g.posts(), g.merges(); len(posts) != 0 || len(merges) != 0 {
				t.Fatalf("the process that lost the lease posted %v and merged %v", posts, merges)
			}
			if got := journal(t, r); len(got) != rows {
				t.Fatalf("the process that lost the lease journalled %v, want %d rows", got, rows)
			}
			if rows == 1 {
				for range 2 {
					next.step(t)
					if posts, merges := g.posts(), g.merges(); len(posts) != 0 || len(merges) != 0 ||
						!strings.Contains(next.logs.String(), "waiting for a success that an earlier pass may have sent") {
						t.Fatalf("while the former holder's success can still arrive, the lease's holder posted %v and merged %v; logs=%s", posts, merges, next.logs.String())
					}
				}
				next.b.Now = afterTheLastSend
			}
			next.landSteps(t, g, 4)
			if !landed(t, r) {
				t.Fatalf("the lease's holder did not land the group: staging=%+v calls=%v logs=%s", r.first(t), g.calls, next.logs.String())
			}
		})
	}
	for _, tc := range []struct {
		finds  string
		change func(*landingGitHub)
	}{
		{"main moved", (*landingGitHub).pushMain},
		{"a member's head changed", func(g *landingGitHub) { g.pulls[1].head = "head-1-new" }},
	} {
		t.Run("the process that lost the lease finds that "+tc.finds, func(t *testing.T) {
			t.Parallel()
			r, g := newLandingRig(t)
			r.b.Stagings = failingThen{landingStore: r.s, then: windowTakesTheLease(t, r)}
			tc.change(g)
			r.step(t)
			var departures int
			if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_staging_left where repo=$1`, stagingRepo).Scan(&departures); err != nil {
				t.Fatal(err)
			}
			if failure := landingFailure(t, r); failure != "" || departures != 0 {
				t.Fatalf("the process that lost the lease failed the landing with %q and recorded %d departures, want neither", failure, departures)
			}
		})
	}
	t.Run("a stop before a member's not-ready departure is written leaves no departure", func(t *testing.T) {
		t.Parallel()
		r, g := newLandingRig(t)
		stopped := false
		r.b.Stagings = stopsAtTheFirstDeparture{landingStore: r.s, stopped: &stopped}
		g.pulls[1].head = "head-1-new"
		r.step(t)
		if !stopped {
			t.Fatalf("the landing did not try to record #1's departure on its new head; logs=%s", r.logs.String())
		}
		g.pulls[1].head = "head-1"
		r.landSteps(t, g, 4)
		var departures int
		if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_staging_left where repo=$1`, stagingRepo).Scan(&departures); err != nil {
			t.Fatal(err)
		}
		if departures != 0 || !landed(t, r) {
			t.Fatalf("after the stop, %d departures are recorded and landed is %t; want no not-ready departure, and the group, ready again, landed",
				departures, landed(t, r))
		}
	})
	t.Run("the lease moves during the start sweep", func(t *testing.T) {
		t.Parallel()
		r, g := newLandingRig(t)
		g.checks["head-2"] = "success"
		take := windowTakesTheLease(t, r)
		g.onPullRead = func(int) { take() }
		r.step(t)
		if posts := g.posts(); len(posts) != 0 {
			t.Fatalf("the process that lost the lease posted %v on heads the lease's holder may merge", posts)
		}
		r.landSteps(t, g, 4)
		if posts := g.posts(); len(posts) == 0 || posts[0] != "post #2 head-2 failure" || !landed(t, r) {
			t.Fatalf("with the lease again: posts=%v staging=%+v, want the sweep's failure on head-2 and then the landing", posts, r.first(t))
		}
	})
	t.Run("the intent ends before the post", func(t *testing.T) {
		t.Parallel()
		r, g := newLandingRig(t)
		var ended error
		r.b.Stagings = intendedThen{landingStore: r.s, then: func(id int64) {
			ended = r.s.PostedFailure(t.Context(), id, []mergebot.MergeLayer{{Number: 1, Head: "head-1"}})
		}}
		r.step(t)
		if posts, merges := g.posts(), g.merges(); ended != nil || len(posts) != 0 || len(merges) != 0 {
			t.Fatalf("with its intent ended (%v) the bot posted %v and merged %v", ended, posts, merges)
		}
	})
	t.Run("the lease moves between a stack's posts", func(t *testing.T) {
		t.Parallel()
		r, g := newLandingRig(t, 2, 3)
		next := sweptProcess(t, r, g)
		r.b.Writes = aroundSuccess{landingGitHub: g, head: "head-2", before: func() {}, after: func() { moveLease(t, r, next) }}
		r.landSteps(t, g, 2)
		want := []string{"post #1 head-1 success", "post #2 head-2 success", "post #2 head-2 failure"}
		if posts, merges := g.posts(), g.merges(); !slices.Equal(posts, want) || !slices.Equal(merges, []string{"merge #1 head-1"}) {
			t.Fatalf("posts = %v, want %v, the failure from the lease's holder; merges = %v, want #1's alone", posts, want, merges)
		}
		next.b.Now = afterTheLastSend
		next.landSteps(t, g, 4)
		if !slices.Contains(g.posts(), "post #3 head-3 failure") || !landed(t, r) {
			t.Fatalf("after the former holder's last post could arrive: staging=%+v calls=%v logs=%s", r.first(t), g.calls, next.logs.String())
		}
	})
	t.Run("the lease moves after a stack's last post", func(t *testing.T) {
		t.Parallel()
		r, g := newLandingRig(t, 2, 3)
		next := sweptProcess(t, r, g)
		r.b.Writes = aroundSuccess{landingGitHub: g, head: "head-3", before: func() {}, after: func() { moveLease(t, r, next) }}
		r.landSteps(t, g, 2)
		next.landSteps(t, g, 3)
		want := []string{"post #1 head-1 success", "post #2 head-2 success", "post #3 head-3 success", "post #2 head-2 failure", "post #3 head-3 failure",
			"post #2 head-2 success", "post #3 head-3 success"}
		posts := g.posts()
		if merges := g.merges(); len(posts) < len(want) || !slices.Equal(posts[:len(want)], want) || !landed(t, r) ||
			!slices.Equal(merges, []string{"merge #1 head-1", "merge-async #3 head-3", "merge #4 head-4"}) {
			t.Fatalf("posts = %v, want %v first; merges = %v, want the stack's once, by the lease's holder; staging=%+v", posts, want, merges, r.first(t))
		}
	})
	t.Run("the question before a stack's second post fails", func(t *testing.T) {
		t.Parallel()
		r, g := newLandingRig(t, 2, 3)
		r.b.Stagings = intentErrs{landingStore: r.s, asked: new(int), at: 3}
		r.landSteps(t, g, 1)
		if merges := g.merges(); !slices.Contains(g.posts(), "post #2 head-2 success") || g.check("head-2") != "failure" || g.check("head-3") == "success" ||
			!slices.Equal(merges, []string{"merge #1 head-1"}) {
			t.Fatalf("after the step, head-2's merge-bot = %q and head-3's = %q, want no success on an unmerged head; posts=%v merges=%v",
				g.check("head-2"), g.check("head-3"), g.posts(), merges)
		}
		r.landSteps(t, g, 3)
		if !landed(t, r) {
			t.Fatalf("the next two steps did not land the group: calls=%v logs=%s", g.calls, r.logs.String())
		}
	})
	for _, tc := range []struct {
		answer  string
		err     error
		refused bool
	}{
		{"GitHub refused", &mergebot.MergeRefusal{Reason: "Repository rule violations found"}, true},
		{"that was never sent", &mergebot.MergeNotSent{Reason: "no route to the proxy"}, false},
		{"that GitHub did not act on", &mergebot.MergeNotApplied{Reason: "Bad credentials"}, false},
	} {
		t.Run("the lease moves during a stack call "+tc.answer, func(t *testing.T) {
			t.Parallel()
			r, g := newLandingRig(t, 2, 3)
			g.autoMerge[2] = true
			next := sweptProcess(t, r, g)
			r.b.Writes = answeredMerge{landingGitHub: g, stackErr: tc.err, then: windowTakesTheLease(t, r)}
			r.landSteps(t, g, 1)
			if g.check("head-3") != "success" {
				t.Fatalf("setup: the former holder took head-3's success back itself: calls=%v", g.calls)
			}
			next.b.Now = afterTheLastSend
			next.landSteps(t, g, 1)
			if g.check("head-2") != "success" || g.check("head-3") != "failure" || (landingFailure(t, r) != "") != tc.refused {
				t.Fatalf("after the holder's step, head-2, which merged, has merge-bot %q and head-3 has %q, want success and failure; landing failure=%q, want one only after a refusal; journal=%v",
					g.check("head-2"), g.check("head-3"), landingFailure(t, r), journal(t, r))
			}
			if tc.refused {
				return
			}
			moveMergeCallEndsBack(t, r, 16)
			next.landSteps(t, g, 1)
			if failure := landingFailure(t, r); !strings.Contains(failure, "merged only in part") || g.check("head-3") != "failure" {
				t.Fatalf("after the unit's wait, landing failure=%q and head-3 has %q, want the stack merged only in part and failure; merges=%v journal=%v",
					failure, g.check("head-3"), g.merges(), journal(t, r))
			}
		})
	}
	for _, moves := range []struct {
		when  string
		store func(landingStore, func()) landingStore
	}{
		{"before the failure is planned", func(s landingStore, take func()) landingStore {
			return planningThen{landingStore: s, before: take, after: func() {}}
		}},
		{"after the failure is planned", func(s landingStore, take func()) landingStore {
			return planningThen{landingStore: s, before: func() {}, after: take}
		}},
		{"after the failure is posted", func(s landingStore, take func()) landingStore {
			return failingThen{landingStore: s, then: take}
		}},
	} {
		t.Run("GitHub refuses a merge and the lease moves "+moves.when, func(t *testing.T) {
			t.Parallel()
			r, g := newLandingRig(t)
			g.refuse[2] = "Pull Request is not mergeable"
			next := sweptProcess(t, r, g)
			r.b.Stagings = moves.store(r.s, windowTakesTheLease(t, r))
			r.landSteps(t, g, 1)
			if merges := g.merges(); !slices.Equal(merges, []string{"merge #1 head-1", "merge #2 head-2"}) || g.check("head-3") == "success" {
				t.Fatalf("the process that lost the lease merged %v and left head-3 %q, want no merge after #2's refusal", merges, g.check("head-3"))
			}
			next.b.Now = afterTheLastSend
			next.landSteps(t, g, 1)
			if calls := slices.DeleteFunc(g.merges(), func(m string) bool { return m != "merge #2 head-2" }); len(calls) != 1 || g.check("head-2") != "failure" || landed(t, r) {
				t.Fatalf("merges = %v, want one call for #2 before its wait; head-2 merge-bot = %q; staging=%+v", g.merges(), g.check("head-2"), r.first(t))
			}
			moveMergeCallEndsBack(t, r, 16)
			next.landSteps(t, g, 2)
			calls := slices.DeleteFunc(g.merges(), func(m string) bool { return m != "merge #2 head-2" })
			if d := departures(t, r, r.first(t).ID)[2]; len(calls) != 2 || g.check("head-2") != "failure" || d.reason != mergebot.LeftNotReady ||
				!strings.Contains(d.test, "Pull Request is not mergeable") || !landed(t, r) {
				t.Fatalf("merges = %v, want two calls for #2; head-2 merge-bot = %q; #2 departure %+v; staging=%+v", g.merges(), g.check("head-2"), d, r.first(t))
			}
		})
		t.Run("GitHub fails a stack merge and the lease moves "+moves.when, func(t *testing.T) {
			t.Parallel()
			r, g := newLandingRig(t, 2, 3)
			g.pending = 5
			next := sweptProcess(t, r, g)
			r.landSteps(t, g, 2)
			g.mu.Lock()
			g.requests["request-1"].status, g.requests["request-1"].reason = mergebot.StackMergeFailed, "Merge conflict"
			g.stacks[2], g.pending = []int{2}, 0
			g.mu.Unlock()
			r.b.Stagings = moves.store(r.s, windowTakesTheLease(t, r))
			r.landSteps(t, g, 1)
			if merges := g.merges(); !slices.Equal(merges, []string{"merge #1 head-1", "merge-async #3 head-3"}) || g.check("head-4") == "success" {
				t.Fatalf("the process that lost the lease merged %v and left head-4 %q, want no merge after the failed stack", merges, g.check("head-4"))
			}
			next.landSteps(t, g, 4)
			calls := slices.DeleteFunc(g.merges(), func(m string) bool { return m != "merge-async #3 head-3" })
			d := departures(t, r, r.first(t).ID)
			if len(calls) != 1 || g.check("head-3") != "failure" || len(d) != 1 || d[3].reason != mergebot.LeftRefused ||
				!strings.Contains(d[3].test, "GitHub failed the stack merge of #3") || !slices.Contains(g.merges(), "merge-async #2 head-2") || !landed(t, r) {
				t.Fatalf("merges = %v, want one call for the stack, then #2 alone; merge-bot of head-3 = %q; departures %+v; staging=%+v",
					g.merges(), g.check("head-3"), d, r.first(t))
			}
		})
	}
	t.Run("the lease moves after a merge landed on another commit", func(t *testing.T) {
		t.Parallel()
		r, g := newLandingRig(t)
		next := sweptProcess(t, r, g)
		r.b.Writes = aroundSuccess{landingGitHub: g, head: "head-1", before: g.pushMain, after: func() {}}
		r.b.Stagings = failingThen{landingStore: r.s, then: windowTakesTheLease(t, r)}
		r.step(t)
		next.step(t)
		if merges, failure := g.merges(), landingFailure(t, r); !slices.Equal(merges, []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}) || failure != "" || !landed(t, r) {
			t.Fatalf("after #1 merged on a moved main, the lease's holder merged %v with landing failure %q, want the others merged on the new main", merges, failure)
		}
	})
	for _, landing := range []string{"in flight", "ended"} {
		t.Run("the post arrives after the lease moved, its process ends and its landing is "+landing, func(t *testing.T) {
			t.Parallel()
			r, g := newLandingRig(t)
			holdNewStagings(r)
			next := sweptProcess(t, r, g)
			sent, arrives, ended := make(chan struct{}), make(chan struct{}), make(chan struct{})
			arrive := sync.OnceFunc(func() { close(arrives) })
			defer arrive()
			r.b.Writes = aroundSuccess{landingGitHub: g, head: "head-2", before: func() { close(sent); <-arrives }, after: runtime.Goexit}
			go func() {
				defer close(ended)
				r.landSteps(t, g, 2)
			}()
			testwait.Receive(t, "the success on head-2 to be sent", sent)
			if landing == "ended" {
				if stopped, err := r.s.DiscardStaging(t.Context(), stagingRepo, next.first(t).ID, "stopped"); err != nil || !stopped {
					t.Fatalf("setup: end the landing: %t, %v", stopped, err)
				}
			} else {
				g.pushMain()
			}
			moveLease(t, r, next)
			next.step(t)
			arrive()
			testwait.Receive(t, "the late process to end", ended)
			if c := g.check("head-2"); c != "success" {
				t.Fatalf("setup: head-2 merge-bot = %q, want the late success: calls=%v", c, g.calls)
			}
			next.step(t)
			late, back, merge := slices.Index(g.calls, "post #2 head-2 success"), slices.Index(g.calls, "post #2 head-2 failure"), slices.Index(g.calls, "merge #2 head-2")
			if back < late || merge >= 0 && merge < back || landing == "ended" && (merge >= 0 || g.check("head-2") != "failure") {
				t.Fatalf("the holder's next pass did not take the late success on head-2 back before any merge of #2: calls=%v logs=%s", g.calls, next.logs.String())
			}
			if !g.pulls[1].merged || slices.Contains(g.calls, "post #1 head-1 failure") || g.check("head-1") != "success" {
				t.Fatalf("head-1 merged %t and its merge-bot = %q, want merged with its success kept: calls=%v", g.pulls[1].merged, g.check("head-1"), g.calls)
			}
		})
	}
}

func TestMergeBotTheWaitHoldsAcrossLooksUntilTwoMinutes(t *testing.T) {
	t.Parallel()
	r, g := newLandingRig(t)
	next := sweptProcess(t, r, g)
	r.b.Stagings = intendedThen{landingStore: r.s, then: func(int64) {
		dutytest.LoseLease(t, r.p, "merge-window")
		next.step(t)
	}}
	r.step(t)
	rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("setup: merge intents = %+v, %v, want one", rows, err)
	}
	for _, after := range []time.Duration{time.Second, 30 * time.Second, 61 * time.Second, 90 * time.Second, 119 * time.Second} {
		next.b.Now = func() time.Time { return rows[0].IntendedAt.Add(after) }
		next.step(t)
		if posts, merges := g.posts(), g.merges(); len(posts) != 0 || len(merges) != 0 {
			t.Fatalf("%s after the intent: posts = %v, merges = %v, want neither", after, posts, merges)
		}
	}
	next.b.Now = func() time.Time { return rows[0].IntendedAt.Add(121 * time.Second) }
	next.landSteps(t, g, 4)
	wantPosts := []string{"post #1 head-1 failure", "post #1 head-1 success", "post #2 head-2 success", "post #3 head-3 success", "post #4 head-4 success"}
	wantMerges := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
	if posts, merges := g.posts(), g.merges(); !slices.Equal(posts, wantPosts) || !slices.Equal(merges, wantMerges) || !landed(t, r) {
		t.Fatalf("121s after the intent: posts = %v, want %v; merges = %v, want %v; staging = %+v, want a completed landing",
			posts, wantPosts, merges, wantMerges, r.first(t))
	}
}

func TestMergeBotALaterLandingWaitsForAnEarlierLandingsSuccess(t *testing.T) {
	t.Parallel()
	r, g := newLandingRig(t)
	next := sweptProcess(t, r, g)
	arrive, ended := sendHeldSuccess(t, r, g, "head-1")
	rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("setup: merge intents = %+v, %v, want one", rows, err)
	}
	next.b.Now = func() time.Time { return rows[0].IntendedAt.Add(time.Second) }
	earlier := next.first(t).ID
	if ok, err := r.s.DiscardStaging(t.Context(), stagingRepo, earlier, "stopped"); err != nil || !ok {
		t.Fatalf("setup: end the earlier landing: %t, %v", ok, err)
	}
	dutytest.LoseLease(t, r.p, "merge-window")
	next.step(t)
	// The later staging is a build-service staging: one look sends it, the build service's result
	// arrives, and the next look judges it.
	if all := next.all(t); len(all) == 2 && all[1].Verdict == "" {
		next.finish(all[1], nil)
		next.step(t)
	}
	later, _, found, err := r.s.InFlightStaging(t.Context(), stagingRepo)
	if err != nil || !found || later.ID == earlier || later.Verdict != mergebot.StagingPassed || !later.EndedAt.IsZero() {
		t.Fatalf("before the earlier success arrives: staging in flight = %+v, found %t, %v, want a later one that passed and has not ended", later, found, err)
	}
	if posts, merges := g.posts(), g.merges(); len(posts) != 0 || len(merges) != 0 {
		t.Fatalf("before the earlier success arrives: posts = %v, merges = %v, want neither", posts, merges)
	}
	arrive()
	testwait.Receive(t, "the former process to end", ended)
	next.landSteps(t, g, 4)
	wantPosts := []string{"post #1 head-1 success", "post #1 head-1 failure", "post #1 head-1 success", "post #2 head-2 success", "post #3 head-3 success", "post #4 head-4 success"}
	wantMerges := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
	if posts, merges := g.posts(), g.merges(); !slices.Equal(posts, wantPosts) || !slices.Equal(merges, wantMerges) {
		t.Fatalf("after the earlier success arrives: posts = %v, want %v; merges = %v, want %v", posts, wantPosts, merges, wantMerges)
	}
	later, found, err = r.s.Staging(t.Context(), stagingRepo, later.ID)
	if err != nil || !found || later.Verdict != mergebot.StagingPassed || later.EndedAt.IsZero() {
		t.Fatalf("after the earlier success arrives: later staging = %+v, found %t, %v, want a completed landing", later, found, err)
	}
}
