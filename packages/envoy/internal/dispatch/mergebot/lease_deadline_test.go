package mergebot_test

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// leaseBoundWrites is the stand-in's writes refusing a call whose context ended, as GitHub's client
// and pgx do: the window lease's context (LeasedPass, one minute) ends whatever the step is doing.
type leaseBoundWrites struct{ *landingGitHub }

func (w leaseBoundWrites) PostCheck(ctx context.Context, repo string, post githubapp.CheckRunPost, beforeSend func(context.Context) error) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return w.landingGitHub.PostCheck(ctx, repo, post, beforeSend)
}

func (w leaseBoundWrites) SquashMerge(ctx context.Context, repo string, number int, head string, workflows bool) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return w.landingGitHub.SquashMerge(ctx, repo, number, head, workflows)
}

// The window lease's context ends wherever a landing step stands, and no success may stand on a
// head that did not merge once the step ends: a unit the bot started, journalled and posted
// success on runs to its merge or its reset on a context of its own, and the bot starts no unit
// with less than a unit's time of the lease left.
func TestMergeBotJustInTimeCheckLeavesNoSuccessWhenTheLeaseEnds(t *testing.T) {
	// cutAfterSuccess runs each landing step under a lease whose context ends right after the
	// bot's first merge-bot success of the step went out.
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

// The bot mints each unit's merge credential before its success post, so no mint stands in the
// time from the post to the merge, when any token with contents write can merge the head. A unit
// whose credential cannot be minted is not journalled and gets no post.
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
