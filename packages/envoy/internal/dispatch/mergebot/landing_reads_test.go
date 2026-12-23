package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// countingLandReads is the stand-in GitHub of a landing, counting each read the bot makes of it by
// kind, and each read of a member's Dispatch issue results (Bot.Results) as "issue".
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

// counted is each kind's count, and total the sum over every kind.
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

// newIssueLandingRig is a landing rig whose group of n members, each with a Dispatch issue, has
// passed its staging, with every read of the landing counted from here on. No member is a Legion
// pull request, so the bot classifies each and reads no design gate (Bot.designGateReady): each
// issue read is one read of the issue's results.
func newIssueLandingRig(t *testing.T, n int) (*stagingRig, *landingGitHub, *countingLandReads) {
	t.Helper()
	r := newStagingRig(t)
	r.group.Members, r.group.Size = nil, n
	for i := 1; i <= n; i++ {
		r.group.Members = append(r.group.Members, mergebot.Member{Number: i, Head: fmt.Sprintf("head-%d", i)})
	}
	r.recordGroup(t)
	for i := range r.readiness.Snapshot.PullRequests {
		r.readiness.Snapshot.PullRequests[i].Rank.HasIssue = true
	}
	c := &countingLandReads{reads: map[string]int{}}
	counting := false
	r.b.Results = func(context.Context, string, string, string, string, int, mergebot.SnapshotChecks) (mergebot.IssueResults, error) {
		if counting {
			c.count("issue")
		}
		return mergebot.IssueResults{Read: true}, nil
	}
	_, g := passedLanding(t, r)
	c.landingGitHub = g
	r.b.StagingGitHub = c
	counting = true
	return r, g, c
}

// landingReadMembers is the size of the group whose landing's reads are counted: big enough that
// reads growing with the square of the group (55 issue reads for ten members) stand apart from
// reads growing with the group (ten).
const landingReadMembers = 10

// A landing's reads grow with its group, not with the square of it. Each step reads the members
// not merged yet ready once, before its first merge, not once again before each merge; and it reads
// each member's pull request once, not once to see whether it merged and again before its merge. A
// group of ten lands in one step with one issue read and one pull request read for each member, and
// at most six reads of every kind for each member.
func TestMergeBotLandingReadsGrowWithTheGroupNotItsSquare(t *testing.T) {
	r, g, c := newIssueLandingRig(t, landingReadMembers)
	r.step(t)
	if got := len(g.merges()); got != landingReadMembers || !landed(t, r) {
		t.Fatalf("the group of %d did not land in one step: %d merges, staging=%+v calls=%v logs=%s", landingReadMembers, got, r.first(t), g.calls, r.logs.String())
	}
	reads, total := c.counted()
	if reads["issue"] != landingReadMembers || reads["pull"] != landingReadMembers || total > 6*landingReadMembers {
		t.Fatalf("landing a group of %d read %d times (%v), want %d issue reads, %d pull request reads and at most %d reads in all", landingReadMembers, total, reads, landingReadMembers, landingReadMembers, 6*landingReadMembers)
	}
}

// changeHook is the stand-in GitHub of a landing with onChanges run at each read of a pull
// request's change list, before the read answers: an error it answers is the read's.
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

// A unit whose merge GitHub applied but whose answer the bot lost is the bot's own at the next
// step, also where its change list can no longer be read: a merge already made needs no profile,
// and the group lands at that step.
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
	r.step(t)
	want := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
	if got := g.merges(); !slices.Equal(got, want) || !landed(t, r) {
		t.Fatalf("merges=%v want %v staging=%+v failure=%q logs=%s", got, want, r.first(t), landingFailure(t, r), r.logs.String())
	}
}

// A member that stops being ready in the middle of a step, after the step read the members ready
// and merged the members before it, does not merge. Where its head moves, or it is retargeted to
// another base, before or while the step reads its change list, the read of its pull request that
// follows stops it before any post. Where its head moves after that read, GitHub refuses the merge
// pinned to its tested head (main moving mid-step is
// TestMergeBotLandsDirectStoppingWhenMainMovesBetweenMerges). The members before it stay merged,
// none after it merges, and no head the bot did not merge keeps merge-bot success.
func TestMergeBotLandingStopsAMemberThatChangesMidStep(t *testing.T) {
	for _, row := range []struct {
		name, failure string
		change        func(r *stagingRig, g *landingGitHub)
		// called is whether the bot posted success on #3's tested head and asked GitHub to merge
		// #3 pinned to it.
		called bool
	}{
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
		{"head moved after its pull request read", "Head branch was modified", func(_ *stagingRig, g *landingGitHub) {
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
			r.step(t)
			if !slices.Equal(g.applied, []int{1, 2}) || landed(t, r) || !strings.Contains(landingFailure(t, r), row.failure) {
				t.Fatalf("merged %v, staging=%+v failure=%q, want #1 and #2 merged and the landing stopped naming %q; calls=%v logs=%s", g.applied, r.first(t), landingFailure(t, r), row.failure, g.calls, r.logs.String())
			}
			for _, head := range []string{"head-3", "head-3-moved", "head-4"} {
				if g.check(head) == "success" {
					t.Fatalf("unmerged head %s holds merge-bot success; calls=%v", head, g.calls)
				}
			}
			// A post records the number whose head it names as GitHub holds it then, so the post on
			// a head that moved under it names no number: the head and conclusion identify it.
			posted := slices.ContainsFunc(g.calls, func(c string) bool { return strings.HasSuffix(c, " head-3 success") })
			asked := slices.Contains(g.merges(), "merge #3 head-3")
			if posted != row.called || asked != row.called || slices.ContainsFunc(g.merges(), func(m string) bool { return strings.HasPrefix(m, "merge #3 ") && m != "merge #3 head-3" }) {
				t.Fatalf("success on #3's tested head %t and its pinned merge asked %t, want both %t, and no merge of #3 at another head; calls=%v", posted, asked, row.called, g.calls)
			}
		})
	}
}
