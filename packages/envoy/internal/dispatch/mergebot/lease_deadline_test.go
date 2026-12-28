package mergebot_test

import (
	"context"
	"log/slog"
	"maps"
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

func sweptProcess(t *testing.T, r *stagingRig, g *landingGitHub) *stagingRig {
	t.Helper()
	next := &stagingRig{s: r.s, p: r.p, g: r.g, d: r.d, builder: r.builder, tokens: r.tokens, group: r.group, readiness: r.readiness}
	next.b = &mergebot.Bot{Modes: r.b.Modes, Stacks: r.b.Stacks, Store: r.s, Stagings: r.s, StagingGitHub: g, Builder: r.builder, Tokens: r.tokens,
		Teller: stagingTeller{r.p}, Writes: g, WindowLease: landingLease(r.p), Log: slog.New(slog.NewTextHandler(&next.logs, nil))}
	g.failPrepare = true
	next.step(t)
	g.failPrepare = false
	if posts := g.posts(); len(posts) != 0 {
		t.Fatalf("setup: the other process's start sweep posted %v", posts)
	}
	return next
}

func ageIntents(t *testing.T, r *stagingRig) {
	t.Helper()
	if _, err := r.p.Exec(t.Context(), `update merge_bot_merges set intended_at=intended_at - interval '1 minute' where repo=$1`, stagingRepo); err != nil {
		t.Fatal(err)
	}
}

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
			ageIntents(t, r)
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
			failure, err := r.s.LandingFailure(t.Context(), stagingRepo, r.first(t).ID)
			if err != nil {
				t.Fatal(err)
			}
			var departures int
			if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_staging_left where repo=$1`, stagingRepo).Scan(&departures); err != nil {
				t.Fatal(err)
			}
			if !taken || failure != "" || departures != 0 {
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
	for _, tc := range []struct {
		after string
		posts []string
	}{
		{"head-2", []string{"post #1 head-1 success", "post #2 head-2 success"}},
		{"head-3", []string{"post #1 head-1 success", "post #2 head-2 success", "post #3 head-3 success"}},
	} {
		t.Run("the lease moves after a stack's post on "+tc.after, func(t *testing.T) {
			t.Parallel()
			r, g := newLandingRig(t, 2, 3)
			next := sweptProcess(t, r, g)
			r.b.Writes = aroundSuccess{landingGitHub: g, head: tc.after, before: func() {}, after: func() { moveLease(t, r, next) }}
			r.step(t)
			failures := []string{"post #2 head-2 failure", "post #3 head-3 failure"}
			want := slices.Concat(tc.posts, failures, failures)
			if posts, merges := g.posts(), g.merges(); !slices.Equal(posts, want) || !slices.Equal(merges, []string{"merge #1 head-1"}) {
				t.Fatalf("posts = %v, want %v, the failures from each process; merges = %v, want #1's alone", posts, want, merges)
			}
		})
	}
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
			if c := g.check("head-2"); c != "failure" {
				t.Fatalf("head-2 did not merge, and after the first pass of the lease's new holder its merge-bot = %q, want failure: calls=%v", c, g.calls)
			}
			arrive()
			testwait.Receive(t, "the late process to end", ended)
			if c := g.check("head-2"); c != "success" {
				t.Fatalf("setup: head-2 merge-bot = %q, want the late success: calls=%v", c, g.calls)
			}
			ageIntents(t, r)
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

type leaseBoundWrites struct{ *landingGitHub }

func (w leaseBoundWrites) PostCheck(ctx context.Context, repo string, post githubapp.CheckRunPost) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return w.landingGitHub.PostCheck(ctx, repo, post)
}

func (w leaseBoundWrites) SquashMerge(ctx context.Context, repo string, number int, head, message string, workflows bool) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return w.landingGitHub.SquashMerge(ctx, repo, number, head, message, workflows)
}

func TestMergeBotJustInTimeCheckLeavesNoSuccessWhenTheLeaseEnds(t *testing.T) {
	cutAfterSuccess := func(r *stagingRig, g *landingGitHub) {
		lease := r.b.WindowLease
		r.b.WindowLease = func(ctx context.Context, fn func(context.Context) error) (bool, error) {
			return lease(ctx, func(ctx context.Context) error {
				ctx, cancel := context.WithCancel(ctx)
				defer cancel()
				g.mu.Lock()
				g.onPost = func(p githubapp.CheckRunPost) {
					if p.Conclusion == "success" {
						cancel()
					}
				}
				g.mu.Unlock()
				defer func() {
					g.mu.Lock()
					g.onPost = nil
					g.mu.Unlock()
				}()
				return fn(ctx)
			})
		}
	}
	standing := func(g *landingGitHub) []string {
		g.mu.Lock()
		defer g.mu.Unlock()
		var heads []string
		for _, n := range slices.Sorted(maps.Keys(g.pulls)) {
			if p := g.pulls[n]; !p.merged && g.checks[p.head] == "success" {
				heads = append(heads, p.head)
			}
		}
		return heads
	}
	t.Run("control", func(t *testing.T) {
		r, g := newLandingRig(t)
		r.b.Writes = leaseBoundWrites{g}
		r.step(t)
		if heads := standing(g); len(heads) != 0 || !landed(t, r) {
			t.Fatalf("with the whole lease: successes standing on unmerged heads %v, staging=%+v calls=%v", heads, r.first(t), g.calls)
		}
	})
	t.Run("the lease ends right after a success post", func(t *testing.T) {
		r, g := newLandingRig(t)
		r.b.Writes = leaseBoundWrites{g}
		cutAfterSuccess(r, g)
		r.step(t)
		if heads := standing(g); len(heads) != 0 {
			t.Fatalf("after the step, merge-bot success stands on unmerged heads %v; calls=%v", heads, g.calls)
		}
		if !slices.Contains(g.merges(), "merge #1 head-1") {
			t.Fatalf("the unit whose success went out did not run to its merge: calls=%v", g.calls)
		}
	})
	t.Run("the lease ends after a success post and the merge's outcome is unknown", func(t *testing.T) {
		r, g := newLandingRig(t)
		r.b.Writes = leaseBoundWrites{g}
		g.fail[1] = true
		cutAfterSuccess(r, g)
		r.step(t)
		if heads := standing(g); len(heads) != 0 || g.check("head-1") != "failure" {
			t.Fatalf("after the step, successes stand on unmerged heads %v and head-1 reads %q, want failure; calls=%v", heads, g.check("head-1"), g.calls)
		}
	})
	t.Run("a lease with less than a unit's time left starts no unit", func(t *testing.T) {
		r, g := newLandingRig(t)
		lease := r.b.WindowLease
		r.b.WindowLease = func(ctx context.Context, fn func(context.Context) error) (bool, error) {
			return lease(ctx, func(ctx context.Context) error {
				ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
				defer cancel()
				return fn(ctx)
			})
		}
		r.step(t)
		var rows int
		if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_merges where repo=$1`, stagingRepo).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if rows != 0 || len(g.merges()) != 0 || slices.ContainsFunc(g.posts(), func(p string) bool { return strings.HasSuffix(p, " success") }) {
			t.Fatalf("with 20 s of the lease left the bot journalled %d units, posted %v and merged %v", rows, g.posts(), g.merges())
		}
		r.b.WindowLease = lease
		r.step(t)
		if !landed(t, r) {
			t.Fatalf("with the whole lease: staging=%+v calls=%v", r.first(t), g.calls)
		}
	})
}

func TestMergeBotJustInTimeCheckMintsTheMergeCredentialBeforeItsPost(t *testing.T) {
	t.Run("before each unit's post", func(t *testing.T) {
		r, g := newLandingRig(t)
		r.step(t)
		if !landed(t, r) {
			t.Fatalf("the group did not land: staging=%+v calls=%v", r.first(t), g.calls)
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		var posts, merges []int
		for i, call := range g.calls {
			switch {
			case strings.HasPrefix(call, "post ") && strings.HasSuffix(call, " success"):
				posts = append(posts, i)
			case strings.HasPrefix(call, "merge "):
				merges = append(merges, i)
			}
		}
		if len(g.prepares) != len(posts) || len(posts) != len(merges) {
			t.Fatalf("%d mints for %d success posts and %d merges; calls=%v", len(g.prepares), len(posts), len(merges), g.calls)
		}
		for k, at := range g.prepares {
			if at > posts[k] || k > 0 && at <= merges[k-1] {
				t.Errorf("unit %d's credential was minted after %d calls, its success post is call %d; calls=%v", k+1, at, posts[k], g.calls)
			}
		}
	})
	t.Run("a credential that cannot be minted", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.failPrepare = true
		r.step(t)
		var rows int
		if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_merges where repo=$1`, stagingRepo).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if rows != 0 || len(g.posts()) != 0 || len(g.merges()) != 0 {
			t.Fatalf("with no merge credential the bot journalled %d units, posted %v and merged %v", rows, g.posts(), g.merges())
		}
	})
}
