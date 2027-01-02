package mergebot_test

import (
	"context"
	"errors"
	"fmt"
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
	if got := len(g.merges()); got != 1 || landed(t, r) {
		t.Fatalf("the first step merged %d units before refreshing the base: staging=%+v calls=%v logs=%s", got, r.first(t), g.calls, r.logs.String())
	}
	reads, total := c.counted()
	if reads["issue"] != landingReadMembers || reads["pull"] != 2 || total > 6*landingReadMembers {
		t.Fatalf("the first landing step for %d members read %d times (%v), want %d issue reads, two pull request reads and at most %d reads in all", landingReadMembers, total, reads, landingReadMembers, 6*landingReadMembers)
	}
	r.landSteps(t, g, landingReadMembers-1)
	if got := len(g.merges()); got != landingReadMembers || !landed(t, r) {
		t.Fatalf("the group of %d did not land after refreshing each new base: %d merges, staging=%+v calls=%v logs=%s", landingReadMembers, got, r.first(t), g.calls, r.logs.String())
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
					result := acceptedIssueResults()
					if number == 2 && firstMerged.Load() {
						result.Failing = []string{"before_merge"}
					}
					return result, nil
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

			r.landSteps(t, g, 2)

			if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) {
				t.Fatalf("merges = %v, want only #1 merged before #2 failed; calls=%v", got, g.calls)
			}
			if g.check("head-2") == "success" || g.check("head-3") == "success" {
				t.Fatalf("an unmerged member still holds a successful merge check; calls=%v", g.calls)
			}
			if landed(t, r) || landingFailure(t, r) == "" {
				t.Fatalf("the landing did not stop at #2's recheck: staging=%+v calls=%v", r.first(t), g.calls)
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
		{"head moved before its reads", "member head, state or base changed: its head moved from head-3 to head-3-moved", func(_ *stagingRig, g *landingGitHub) {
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
		{"head moved after its pull request read", "member head, state or base changed: its head moved from head-3 to head-3-moved (GitHub refused the merge of #3: Head branch was modified", func(_ *stagingRig, g *landingGitHub) {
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
			r.landSteps(t, g, 3)
			if !slices.Equal(g.applied, []int{1, 2}) || landed(t, r) || !strings.Contains(landingFailure(t, r), row.failure) {
				t.Fatalf("merged %v, staging=%+v failure=%q, want #1 and #2 merged and the landing stopped naming %q; calls=%v logs=%s", g.applied, r.first(t), landingFailure(t, r), row.failure, g.calls, r.logs.String())
			}
			for _, head := range []string{"head-3", "head-3-moved", "head-4"} {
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

// A stack that merges only in part: GitHub merges the lower layer #2 at its tested head and then
// refuses the top layer #3, whose head moved after the landing read it. The landing's failure and
// #3's departure name both of #3's heads, as for a member alone, and #2, merged, gets no departure
// (INFRA-7964). A landing that reads no pull requests back from a stack merged in part fails with
// GitHub's words alone.
func TestMergeBotLandingNamesBothHeadsOfAStackMergedInPart(t *testing.T) {
	r, g := newLandingRig(t, 2, 3)
	g.onPost = func(post githubapp.CheckRunPost) {
		if post.HeadSHA == "head-3" && post.Conclusion == "success" && slices.Equal(g.applied, []int{1}) {
			g.apply(2)
			g.pulls[3].head = "head-3-moved"
		}
	}
	r.landSteps(t, g, 4)
	want := "member head, state or base changed: its head moved from head-3 to head-3-moved (GitHub refused the merge of #3: the top layer is not at the tested head of an open stack)"
	if failure := landingFailure(t, r); !slices.Equal(g.applied, []int{1, 2}) || landed(t, r) || !strings.Contains(failure, want) {
		t.Fatalf("merged %v, staging=%+v failure=%q, want #1 and #2 merged and the landing stopped naming %q; calls=%v logs=%s", g.applied, r.first(t), failure, want, g.calls, r.logs.String())
	}
	if got := departures(t, r, r.first(t).ID); len(got) != 1 || got[3].reason != mergebot.LeftNotReady || !strings.Contains(got[3].test, "its head moved from head-3 to head-3-moved") {
		t.Fatalf("departures = %+v, want #3's not-ready departure alone, naming both heads", got)
	}
}

// The bot reads readiness again just before each merge (INFRA-7964's "Readiness facts", and R16's
// recheck before each merge, dispatch://INFRA-7964/spec#b-r-timeout-ready). Here #3's issue
// facts stop passing once the landing's first merge is done, and #3's results rest on no CI. Before
// each merge the landing reads every member it has left, in order, so before #2's merge it reads #2
// and then #3, finds #3 not ready and stops; it reads #4 and #5 not at all. A landing that, after
// its first merge, reads again only the members whose results rest on CI merges #3 on the answer it
// read before #1's merge.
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
	failure := landingFailure(t, r)
	if !slices.Equal(g.applied, []int{1}) || landed(t, r) || !strings.Contains(failure, "member #3 is not ready") {
		t.Fatalf("merged %v, failure %q; want #1 merged and the landing stopped at #3, read again and not ready, before #2's merge; calls=%v logs=%s",
			g.applied, failure, g.calls, r.logs.String())
	}
	if slices.Contains(g.merges(), "merge #3 head-3") || g.check("head-3") == "success" {
		t.Fatalf("#3 was asked to merge or holds merge-bot success after its readiness stopped passing; calls=%v", g.calls)
	}
	mu.Lock()
	defer mu.Unlock()
	if reads[2] != 1 || reads[3] != 1 || reads[4] != 0 || reads[5] != 0 {
		t.Fatalf("after #1's merge the landing read the issue results %v; want #2 and #3 once each, before #2's merge, and #4 and #5 not at all", reads)
	}
}

// The same rule with R16's own fact: #3's own ci stops passing once the landing's first merge is
// done. Before #2's merge the landing reads #2 and #3 again, finds #3's own ci not passed and
// stops; it reads #4 and #5 not at all.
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
	failure := landingFailure(t, r)
	if !slices.Equal(g.applied, []int{1}) || landed(t, r) || !strings.Contains(failure, "member #3 is not ready") {
		t.Fatalf("merged %v, failure %q; want #1 merged and the landing stopped at #3, its own ci read again and not passed, before #2's merge; calls=%v",
			g.applied, failure, g.calls)
	}
	mu.Lock()
	defer mu.Unlock()
	if reads[2] != 1 || reads[3] != 1 || reads[4] != 0 || reads[5] != 0 {
		t.Fatalf("after #1's merge the landing read the own ci %v; want #2 and #3 once each, before #2's merge, and #4 and #5 not at all", reads)
	}
}
