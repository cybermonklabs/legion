package mergebot_test

import (
	"context"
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

func (s failingThen) FailLanding(ctx context.Context, repo string, staging uuid.UUID, reason string) error {
	s.then()
	return s.landingStore.FailLanding(ctx, repo, staging, reason)
}

func (s failingThen) RecordLandingDeparture(ctx context.Context, left mergebot.StagingLeft) error {
	s.then()
	return s.landingStore.RecordLandingDeparture(ctx, left)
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

func (w aroundSuccess) PostCheck(ctx context.Context, repo string, post githubapp.CheckRunPost) (int64, error) {
	if post.HeadSHA != w.head || post.Conclusion != "success" {
		return w.landingGitHub.PostCheck(ctx, repo, post)
	}
	w.before()
	id, err := w.landingGitHub.PostCheck(ctx, repo, post)
	w.after()
	return id, err
}

func sweptProcess(t *testing.T, r *stagingRig, g *landingGitHub) *stagingRig {
	t.Helper()
	next := &stagingRig{s: r.s, p: r.p, g: r.g, d: r.d, builder: r.builder, tokens: r.tokens, group: r.group, readiness: r.readiness}
	next.b = &mergebot.Bot{Modes: r.b.Modes, Stacks: r.b.Stacks, Store: r.s, Stagings: r.s, StagingGitHub: g, Builder: r.builder, Tokens: r.tokens,
		Teller: r.b.Teller, Writes: g, WindowLease: landingLease(r.p), Log: slog.New(slog.NewTextHandler(&next.logs, nil))}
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
		next.step(t)
	}
	for _, moves := range []string{"before the intent", "between the intent and the post"} {
		t.Run("the window's pass takes the lease "+moves, func(t *testing.T) {
			t.Parallel()
			r, g := newLandingRig(t)
			next := sweptProcess(t, r, g)
			taken, rows := false, 1
			take := sync.OnceFunc(func() {
				dutytest.LoseLease(t, r.p, "merge-window")
				taken = (&mergewindow.Evaluator{}).WindowPass(t.Context(), r.p, func(context.Context) {})
			})
			if moves == "before the intent" {
				r.b.Writes, rows = preparedThen{landingGitHub: g, then: take}, 0
			} else {
				r.b.Stagings = intendedThen{landingStore: r.s, then: func(int64) { take() }}
			}
			r.step(t)
			if posts, merges := g.posts(), g.merges(); !taken || len(posts) != 0 || len(merges) != 0 {
				t.Fatalf("the window's pass took the lease %t, and the process that lost it posted %v and merged %v", taken, posts, merges)
			}
			if got := journal(t, r); len(got) != rows {
				t.Fatalf("the process that lost the lease journalled %v, want %d rows", got, rows)
			}
			if rows == 1 {
				next.step(t)
				if posts, merges := g.posts(), g.merges(); len(posts) != 0 || len(merges) != 0 ||
					!strings.Contains(next.logs.String(), "waiting for a success that an earlier pass may have sent") {
					t.Fatalf("while the former holder's success can still arrive, the lease's holder posted %v and merged %v; logs=%s", posts, merges, next.logs.String())
				}
				next.b.Now = afterTheLastSend
			}
			next.step(t)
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
			taken := false
			r.b.Stagings = failingThen{landingStore: r.s, then: sync.OnceFunc(func() {
				dutytest.LoseLease(t, r.p, "merge-window")
				taken = (&mergewindow.Evaluator{}).WindowPass(t.Context(), r.p, func(context.Context) {})
			})}
			tc.change(g)
			r.step(t)
			var departures int
			if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_staging_left where repo=$1`, stagingRepo).Scan(&departures); err != nil {
				t.Fatal(err)
			}
			if failure := landingFailure(t, r); !taken || failure != "" || departures != 0 {
				t.Fatalf("the lease was taken %t; the process that lost it failed the landing with %q and recorded %d departures, want neither", taken, failure, departures)
			}
		})
	}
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
		r.step(t)
		want := []string{"post #1 head-1 success", "post #2 head-2 success", "post #2 head-2 failure"}
		if posts, merges := g.posts(), g.merges(); !slices.Equal(posts, want) || !slices.Equal(merges, []string{"merge #1 head-1"}) {
			t.Fatalf("posts = %v, want %v, the failure from the lease's holder; merges = %v, want #1's alone", posts, want, merges)
		}
		next.b.Now = afterTheLastSend
		next.step(t)
		next.step(t)
		if !slices.Contains(g.posts(), "post #3 head-3 failure") || !landed(t, r) {
			t.Fatalf("after the former holder's last post could arrive: staging=%+v calls=%v logs=%s", r.first(t), g.calls, next.logs.String())
		}
	})
	t.Run("the lease moves after a stack's last post", func(t *testing.T) {
		t.Parallel()
		r, g := newLandingRig(t, 2, 3)
		next := sweptProcess(t, r, g)
		r.b.Writes = aroundSuccess{landingGitHub: g, head: "head-3", before: func() {}, after: func() { moveLease(t, r, next) }}
		r.step(t)
		next.step(t)
		want := []string{"post #1 head-1 success", "post #2 head-2 success", "post #3 head-3 success", "post #2 head-2 failure", "post #3 head-3 failure",
			"post #2 head-2 success", "post #3 head-3 success"}
		if posts, merges := g.posts()[:len(want)], g.merges(); !slices.Equal(posts, want) || !slices.Equal(merges[:2], []string{"merge #1 head-1", "merge-async #3 head-3"}) ||
			slices.Contains(merges[2:], "merge-async #3 head-3") || !landed(t, r) {
			t.Fatalf("posts = %v, want %v first; merges = %v, want the stack's once, by the lease's holder; staging=%+v", g.posts(), want, merges, r.first(t))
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
				r.step(t)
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
			arrive()
			testwait.Receive(t, "the late process to end", ended)
			if c := g.check("head-2"); c != "success" {
				t.Fatalf("setup: head-2 merge-bot = %q, want the late success: calls=%v", c, g.calls)
			}
			next.step(t)
			if c := g.check("head-2"); c != "failure" {
				t.Fatalf("head-2 did not merge, and after the holder's next pass its merge-bot = %q, want failure: calls=%v logs=%s", c, g.calls, next.logs.String())
			}
			if !g.pulls[1].merged || slices.Contains(g.calls, "post #1 head-1 failure") || g.check("head-1") != "success" {
				t.Fatalf("head-1 merged %t and its merge-bot = %q, want merged with its success kept: calls=%v", g.pulls[1].merged, g.check("head-1"), g.calls)
			}
		})
	}
}
