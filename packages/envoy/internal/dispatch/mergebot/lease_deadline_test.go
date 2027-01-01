package mergebot_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type leaseBoundWrites struct{ *landingGitHub }

func (w leaseBoundWrites) PostCheck(ctx context.Context, repo string, post githubapp.CheckRunPost, beforeSend func(context.Context) error) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return w.landingGitHub.PostCheck(ctx, repo, post, beforeSend)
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
		r.landSteps(t, g, 4)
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
		r.landSteps(t, g, 4)
		if !landed(t, r) {
			t.Fatalf("with the whole lease: staging=%+v calls=%v", r.first(t), g.calls)
		}
	})
}

func TestMergeBotJustInTimeCheckMintsTheMergeCredentialBeforeItsPost(t *testing.T) {
	t.Run("before each unit's post", func(t *testing.T) {
		r, g := newLandingRig(t)
		r.landSteps(t, g, 4)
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

// leaseOutlastingChecks answers each read of the checks at the staging commit after the staging's
// verdict, the landing's, with an error, and once hang is set runs each such read until the
// context the bot gives it ends.
type leaseOutlastingChecks struct {
	*landingGitHub
	landing func() bool
	hang    atomic.Bool
}

func (g *leaseOutlastingChecks) ChecksAt(ctx context.Context, repo, sha string, names []string) ([]mergebot.StagingCheck, []mergewindow.CommitStatus, error) {
	if !g.landing() {
		return g.landingGitHub.ChecksAt(ctx, repo, sha, names)
	}
	if g.hang.Load() {
		<-ctx.Done()
		return nil, nil, ctx.Err()
	}
	return nil, nil, errors.New("check runs unreadable")
}

// A landing's read of the checks at the staging commit cannot use up the window's lease: after both
// waits from the staging's pass (CheckWait), a read that GitHub does not answer before the lease
// would end leaves the lease the time to end the landing, with a reason and no merge.
func TestMergeBotLandingCheckReadLeavesTheLeaseTimeToEndIt(t *testing.T) {
	r := newStagingRig(t)
	g := wireLandingGitHub(r)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	r.b.NewStagingTester = mergebot.TesterGitHub
	r.checksAfterThePass(t, g, nil)
	reads := &leaseOutlastingChecks{landingGitHub: g, landing: func() bool {
		all := r.all(t)
		return len(all) > 0 && all[len(all)-1].Verdict != ""
	}}
	r.b.StagingGitHub = reads
	lease := r.b.WindowLease
	r.b.WindowLease = func(ctx context.Context, fn func(context.Context) error) (bool, error) {
		return lease(ctx, func(ctx context.Context) error {
			ctx, cancel := context.WithTimeout(ctx, 33*time.Second)
			defer cancel()
			return fn(ctx)
		})
	}
	r.landSteps(t, g, 4)
	if s := r.first(t); s.Verdict != mergebot.StagingPassed || len(g.merges()) != 0 || landingFailure(t, r) != "" {
		t.Fatalf("staging = %+v, merges %v, failure %q; want a passed staging whose landing waits", s, g.merges(), landingFailure(t, r))
	}
	if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set tested_at=tested_at-interval '21 minutes' where id=$1`, r.first(t).ID); err != nil {
		t.Fatal(err)
	}
	reads.hang.Store(true)
	r.landSteps(t, g, 1)
	failure := landingFailure(t, r)
	if len(g.merges()) != 0 || !strings.Contains(failure, "could not be read within 20m0s") {
		t.Fatalf("merges %v, landing failure %q; want the landing ended in the lease of the read that outlasted it, with no merge", g.merges(), failure)
	}
	r.landSteps(t, g, 3)
	if s := r.first(t); s.EndedAt.IsZero() || landed(t, r) || len(g.merges()) != 0 {
		t.Fatalf("staging = %+v, merges %v; want the landing ended with no merge", s, g.merges())
	}
}

// A lease that leaves the landing's read less than its budget at every step does not defer the proof
// past the wait: after both waits from the staging's pass (CheckWait), the landing reads the checks
// with the time the lease has left. Here ci-ok failed after the pass, so the read ends the landing
// with that failure and no merge.
func TestMergeBotLandingReadsTheChecksInAShortLeaseAfterTheWait(t *testing.T) {
	r := newStagingRig(t)
	g := wireLandingGitHub(r)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	r.b.NewStagingTester = mergebot.TesterGitHub
	r.checksAfterThePass(t, g, func() ([]mergebot.StagingCheck, []mergewindow.CommitStatus) {
		runs, statuses := passedStagingCommit()
		runs[0].Conclusion = "failure"
		return runs, statuses
	})
	lease := r.b.WindowLease
	r.b.WindowLease = func(ctx context.Context, fn func(context.Context) error) (bool, error) {
		return lease(ctx, func(ctx context.Context) error {
			ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
			defer cancel()
			return fn(ctx)
		})
	}
	r.landSteps(t, g, 4)
	if s := r.first(t); s.Verdict != mergebot.StagingPassed || len(g.merges()) != 0 || landingFailure(t, r) != "" {
		t.Fatalf("staging = %+v, merges %v, failure %q; want a passed staging whose landing waits for a lease with time to read", s, g.merges(), landingFailure(t, r))
	}
	if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set tested_at=tested_at-interval '21 minutes' where id=$1`, r.first(t).ID); err != nil {
		t.Fatal(err)
	}
	r.landSteps(t, g, 2)
	if failure := landingFailure(t, r); len(g.merges()) != 0 || !strings.Contains(failure, "did not pass") {
		t.Fatalf("merges %v, landing failure %q; want the landing to read the checks in the short lease and end on the failed check", g.merges(), failure)
	}
}
