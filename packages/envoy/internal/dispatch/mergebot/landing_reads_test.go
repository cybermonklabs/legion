package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type countingLandReads struct {
	*landingGitHub
	mu    sync.Mutex
	reads map[string]int
}

func (c *countingLandReads) count(kind string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads[kind]++
}

func (c *countingLandReads) counted() (map[string]int, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	out, total := make(map[string]int, len(c.reads)), 0
	for kind, n := range c.reads {
		out[kind] = n
		total += n
	}
	return out, total
}

func (c *countingLandReads) PullRequest(ctx context.Context, repo string, number int) (mergebot.PullRequestState, error) {
	c.count("pull")
	return c.landingGitHub.PullRequest(ctx, repo, number)
}

func (c *countingLandReads) OpenPullRequests(ctx context.Context, repo string) ([]mergebot.HeadCheck, error) {
	c.count("open")
	return c.landingGitHub.OpenPullRequests(ctx, repo)
}

func (c *countingLandReads) BranchHead(ctx context.Context, repo, branch string) (string, error) {
	c.count("main")
	return c.landingGitHub.BranchHead(ctx, repo, branch)
}

func (c *countingLandReads) Commit(ctx context.Context, repo, sha string) (mergebot.Commit, error) {
	c.count("commit")
	return c.landingGitHub.Commit(ctx, repo, sha)
}

func (c *countingLandReads) MergeBotCheck(ctx context.Context, repo, head string) (string, error) {
	c.count("check")
	return c.landingGitHub.MergeBotCheck(ctx, repo, head)
}

func (c *countingLandReads) Changes(ctx context.Context, repo string, number int, head string) (mergebot.MemberChange, error) {
	c.count("changes")
	return c.landingGitHub.Changes(ctx, repo, number, head)
}

func newIssueLandingRig(t *testing.T, n int) (*stagingRig, *landingGitHub, *countingLandReads) {
	t.Helper()
	r := newStagingRig(t)
	r.group.Members, r.group.Size = nil, n
	for i := 1; i <= n; i++ {
		r.group.Members = append(r.group.Members, mergebot.Member{Number: i, Head: fmt.Sprintf("head-%d", i)})
	}
	r.recordGroup(t)
	publishOpenGate(t, r, "READ-1")
	for i := range r.readiness.Snapshot.PullRequests {
		r.readiness.Snapshot.PullRequests[i].Rank.HasIssue = true
		r.readiness.Snapshot.PullRequests[i].Rank.IssueKey = "READ-1"
	}
	c := &countingLandReads{reads: map[string]int{}}
	counting := false
	r.b.Results = func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
		if counting {
			c.count("issue")
		}
		return acceptedIssueResults(), nil
	}
	_, g := passedLanding(t, r)
	c.landingGitHub = g
	r.b.StagingGitHub = c
	counting = true
	return r, g, c
}

const landingReadMembers = 10

func TestMergeBotLandingReadsGrowWithTheGroupNotItsSquare(t *testing.T) {
	r, g, c := newIssueLandingRig(t, landingReadMembers)
	r.step(t)
	if got := len(g.merges()); got != landingReadMembers || !landed(t, r) {
		t.Fatalf("one step merged %d of %d units: staging=%+v calls=%v logs=%s", got, landingReadMembers, r.first(t), g.calls, r.logs.String())
	}
	reads, total := c.counted()
	if reads["issue"] != 2*landingReadMembers-1 || reads["pull"] != 2*landingReadMembers || total > 9*landingReadMembers {
		t.Fatalf("the landing step for %d members read %d times (%v), want %d issue reads (every member before the first merge, then each member before its own), %d pull request reads (each member before its merge and after it) and at most %d reads in all",
			landingReadMembers, total, reads, 2*landingReadMembers-1, 2*landingReadMembers, 9*landingReadMembers)
	}
}

func TestMergeBotRechecksEachMemberBeforeItsOwnMerge(t *testing.T) {
	for _, source := range []string{"issue_result", "own_ci", "group_target"} {
		t.Run(source, func(t *testing.T) {
			r, g, _ := newIssueLandingRig(t, 3)
			var firstMerged atomic.Bool
			switch source {
			case "issue_result":
				r.b.Results = func(_ context.Context, _, _, _, _ string, number int) (mergebot.IssueResults, error) {
					if number == 2 && firstMerged.Load() {
						return acceptedIssueResults("before_merge"), nil
					}
					return acceptedIssueResults(), nil
				}
			case "own_ci":
				r.b.OwnCI = func(_ context.Context, _ string, number int, _, _ string) mergebot.OwnCI {
					if number == 2 && firstMerged.Load() {
						return mergebot.OwnCI{State: mergebot.OwnCINotPassed}
					}
					return mergebot.OwnCI{State: mergebot.OwnCIPassed}
				}
			case "group_target":
				r.b.Results = func(_ context.Context, _, _, _, _ string, number int) (mergebot.IssueResults, error) {
					result := acceptedIssueResults()
					if number == 2 && firstMerged.Load() {
						result.GroupTargets = []mergebot.GroupTargetCheck{{ID: "staged-test", Target: "//pkg:regression"}}
					}
					return result, nil
				}
			}
			g.onMerge = func() { firstMerged.Store(true) }

			r.step(t)

			if source == "group_target" {
				if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) || landingFailure(t, r) == "" {
					t.Fatalf("merges = %v failure=%q, want #1 merged and the landing stopped on a check its proof lacks; calls=%v", got, landingFailure(t, r), g.calls)
				}
			} else {
				d := departures(t, r, r.first(t).ID)[2]
				if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge #3 head-3"}) || d.reason != mergebot.LeftNotReady {
					t.Fatalf("merges = %v #2 departure=%+v, want #2 read again before its merge, gone, and #3 merged; calls=%v", got, d, g.calls)
				}
			}
			if g.check("head-2") == "success" {
				t.Fatalf("#2 holds a successful merge check; calls=%v", g.calls)
			}
		})
	}
}

type changeHook struct {
	*landingGitHub
	onChanges func(number int) error
}

func (h changeHook) Changes(ctx context.Context, repo string, number int, head string) (mergebot.MemberChange, error) {
	if err := h.onChanges(number); err != nil {
		return mergebot.MemberChange{}, err
	}
	return h.landingGitHub.Changes(ctx, repo, number, head)
}

func TestMergeBotLandingCountsAMergeDoneWithoutItsChangeList(t *testing.T) {
	r, g := newLandingRig(t)
	g.lose[1] = true
	r.step(t)
	r.b.StagingGitHub = changeHook{landingGitHub: g, onChanges: func(number int) error {
		if number == 1 {
			return errors.New("injected change list read failure")
		}
		return nil
	}}
	r.landSteps(t, g, 3)
	want := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
	if got := g.merges(); !slices.Equal(got, want) || !landed(t, r) {
		t.Fatalf("merges=%v want %v staging=%+v failure=%q logs=%s", got, want, r.first(t), landingFailure(t, r), r.logs.String())
	}
}

func TestMergeBotLandingStopsAMemberThatChangesMidStep(t *testing.T) {
	for _, row := range []struct {
		name, failure string
		change        func(r *stagingRig, g *landingGitHub)
		called        bool
	}{
		// GitHub refuses the direct merge of #3, whose head moved after the bot read it. The bot
		// calls a refused direct merge once more after the wait; before that call it reads #3
		// again and finds the new head, so #3 leaves without a second call.
		{"head moved before its reads", "member head, state or base changed", func(_ *stagingRig, g *landingGitHub) {
			g.onMerge = func() {
				if slices.Equal(g.applied, []int{1}) {
					g.pulls[3].head = "head-3-moved"
				}
			}
		}, false},
		{"retargeted during its change list read", "member head, state or base changed", func(r *stagingRig, g *landingGitHub) {
			r.b.StagingGitHub = changeHook{landingGitHub: g, onChanges: func(number int) error {
				if number == 3 {
					g.mu.Lock()
					defer g.mu.Unlock()
					g.pulls[3].base = "release"
				}
				return nil
			}}
		}, false},
		{"head moved after its pull request read", "member head, state or base changed", func(_ *stagingRig, g *landingGitHub) {
			g.onPost = func(post githubapp.CheckRunPost) {
				if post.HeadSHA == "head-3" && post.Conclusion == "success" {
					g.pulls[3].head = "head-3-moved"
				}
			}
		}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			row.change(r, g)
			r.landSteps(t, g, 2)
			moveMergeCallEndsBack(t, r, 16)
			r.landSteps(t, g, 2)
			if d := departures(t, r, r.first(t).ID)[3]; !slices.Equal(g.applied, []int{1, 2, 4}) || !landed(t, r) || landingFailure(t, r) != "" || !strings.Contains(d.test, row.failure) {
				t.Fatalf("merged %v, staging=%+v failure=%q #3 departure=%+v, want #3 gone naming %q and the others merged; calls=%v logs=%s", g.applied, r.first(t), landingFailure(t, r), d, row.failure, g.calls, r.logs.String())
			}
			for _, head := range []string{"head-3", "head-3-moved"} {
				if g.check(head) == "success" {
					t.Fatalf("unmerged head %s holds merge-bot success; calls=%v", head, g.calls)
				}
			}
			posted := slices.ContainsFunc(g.calls, func(c string) bool { return strings.HasSuffix(c, " head-3 success") })
			asked := slices.Contains(g.merges(), "merge #3 head-3")
			if posted != row.called || asked != row.called || slices.ContainsFunc(g.merges(), func(m string) bool { return strings.HasPrefix(m, "merge #3 ") && m != "merge #3 head-3" }) {
				t.Fatalf("success on #3's tested head %t and its pinned merge asked %t, want both %t, and no merge of #3 at another head; calls=%v", posted, asked, row.called, g.calls)
			}
		})
	}
}

// The bot reads readiness again just before each merge (INFRA-7964's "Readiness facts", and R16's
// recheck before each merge, dispatch://INFRA-7964/spec#b-r-timeout-ready). Here #3's issue
// facts stop passing once the landing's first merge is done, and #3's results rest on no CI. After
// #1's merge each member is read again before its own merge: #3 is read not ready and leaves, and
// the next pass reads the members left, #4 and #5, before #4's merge and #5 again before its own. A
// landing that, after its first merge, reads again only the members whose results rest on CI merges
// #3 on the answer it read before #1's merge.
func TestMergeBotLandingReadsEachMembersReadinessAgainBeforeItsMerge(t *testing.T) {
	r, g, _ := newIssueLandingRig(t, 5)
	var mu sync.Mutex
	failing := false
	reads := map[int]int{}
	r.b.Results = func(_ context.Context, _, _, _, _ string, number int) (mergebot.IssueResults, error) {
		mu.Lock()
		defer mu.Unlock()
		reads[number]++
		if failing && number == 3 {
			return acceptedIssueResults("c-acceptance"), nil
		}
		return acceptedIssueResults(), nil
	}
	g.onMerge = func() {
		if slices.Equal(g.applied, []int{1}) {
			mu.Lock()
			failing = true
			clear(reads)
			mu.Unlock()
		}
	}
	r.landSteps(t, g, 3)
	requireThirdLeftNotReady(t, r, g)
	mu.Lock()
	defer mu.Unlock()
	if want := map[int]int{2: 1, 3: 1, 4: 1, 5: 2}; !maps.Equal(reads, want) {
		t.Fatalf("after #1's merge the landing read the issue results %v; want %v", reads, want)
	}
}

func requireThirdLeftNotReady(t *testing.T, r *stagingRig, g *landingGitHub) {
	t.Helper()
	d := departures(t, r, r.first(t).ID)[3]
	if !slices.Equal(g.applied, []int{1, 2, 4, 5}) || !landed(t, r) || d.reason != mergebot.LeftNotReady || !strings.Contains(d.test, "member #3 is not ready") {
		t.Fatalf("merged %v, #3 departure %+v; want #3 read again before its merge, gone not ready, and the others merged; calls=%v logs=%s",
			g.applied, d, g.calls, r.logs.String())
	}
	if slices.Contains(g.merges(), "merge #3 head-3") || g.check("head-3") == "success" {
		t.Fatalf("#3 was asked to merge or holds merge-bot success after its readiness stopped passing; calls=%v", g.calls)
	}
}

// The same rule with R16's own fact: #3's own ci stops passing once the landing's first merge is
// done. Before #3's merge the landing reads it again, finds its own ci not passed, and #3 leaves.
func TestMergeBotLandingReadsEachMembersOwnCIAgainBeforeItsMerge(t *testing.T) {
	r, g, _ := newIssueLandingRig(t, 5)
	var mu sync.Mutex
	failing := false
	reads := map[int]int{}
	r.b.OwnCI = func(_ context.Context, _ string, number int, _, _ string) mergebot.OwnCI {
		mu.Lock()
		defer mu.Unlock()
		reads[number]++
		if failing && number == 3 {
			return mergebot.OwnCI{State: mergebot.OwnCINotPassed, Run: 2, Why: "unfinished"}
		}
		return mergebot.OwnCI{State: mergebot.OwnCIPassed, Run: 1}
	}
	g.onMerge = func() {
		if slices.Equal(g.applied, []int{1}) {
			mu.Lock()
			failing = true
			clear(reads)
			mu.Unlock()
		}
	}
	r.landSteps(t, g, 3)
	requireThirdLeftNotReady(t, r, g)
	mu.Lock()
	defer mu.Unlock()
	if want := map[int]int{2: 1, 3: 1, 4: 1, 5: 2}; !maps.Equal(reads, want) {
		t.Fatalf("after #1's merge the landing read the own ci %v; want %v", reads, want)
	}
}
