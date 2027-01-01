package mergewindow

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

func observedRankStack() Snapshot {
	pull := func(number int, head, branch, base, rank string) PullRequest {
		place := deliveryrank.Base{Board: rank}
		baseHead := "base"
		if base == "one" {
			baseHead = "bottom"
		}
		return PullRequest{
			Number: number, Head: head, HeadRef: branch, BaseRef: base, FactsHead: head, ChecksHead: head,
			Rank:       DeliveryRank{Known: true, HasIssue: true, Ranked: deliveryrank.Ranked{Own: place, Effective: place}},
			StackKnown: true,
			GitHubReadiness: &GitHubReadiness{
				Head: head, BaseRef: base, Base: baseHead, Review: "APPROVED", Conflict: MergeableYes,
				Rules: &GitHubReadinessRules{Ref: "main", Checks: BranchRules{Read: true}},
			},
			GitConflict: &GitConflict{Head: head, Verdict: conflicts.VerdictClean},
		}
	}
	bottom := pull(1, "bottom", "one", "main", "90")
	top := pull(2, "top", "two", "one", "10")
	bottom.Stack, top.Stack = &StackPlace{Number: 7, Trunk: "main"}, &StackPlace{Number: 7, Trunk: "main"}
	middle := pull(3, "middle", "three", "main", "30")
	return Snapshot{Repo: "o/r", DefaultBranch: "main", BaseSHA: "base", PullRequests: []PullRequest{bottom, top, middle}}
}

func TestStackHolderUsesTheLendersGitHubReviewDecision(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, review string
		backlog      bool
		want         VerdictKind
	}{
		{"GitHub approves", "APPROVED", false, Held},
		{"GitHub requests changes", "CHANGES_REQUESTED", false, Free},
		{"backlog cannot lend rank", "APPROVED", true, Free},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := observedRankStack()
			s.PullRequests[1].GitHubReadiness.Review = row.review
			s.PullRequests[1].IssueBacklog = row.backlog
			w := newWindow(s)
			answers := Answers{}
			for _, q := range w.needed() {
				verdict := conflicts.VerdictClean
				if q.Head == "middle" && q.Protected == "bottom" {
					verdict = conflicts.VerdictConflict
				}
				answers[ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = conflicts.Answer{Question: q, Verdict: verdict}
			}
			for _, head := range w.evaluate(answers).Heads {
				if head.Head != "middle" {
					continue
				}
				if len(head.PullRequests) != 1 || head.PullRequests[0].Kind != row.want {
					t.Fatalf("middle's verdict = %+v, want %v", head, row.want)
				}
				return
			}
			t.Fatal("no verdict for the middle-ranked head")
		})
	}
}

func TestUnreadCurrentChecksCannotBeSettledByGitHubApproval(t *testing.T) {
	t.Parallel()
	s := observedRankStack()
	s.PullRequests = s.PullRequests[1:]
	top := &s.PullRequests[0]
	top.BaseRef, top.Stack = "main", nil
	top.GitHubReadiness.BaseRef, top.GitHubReadiness.Base = "main", s.BaseSHA
	top.GitHubReadiness.Rules.Required = []string{"ci-ok"}
	answer := conflicts.Answer{Verdict: conflicts.VerdictConflict}
	got := Evaluate(s, Answers{{Base: s.BaseSHA, Head: "middle", Protected: "top"}: answer}).Heads
	for _, head := range got {
		if head.Head == "middle" {
			if head.Title != "Not judged: #3 waits for whether #2 holds it; the required checks of #2" {
				t.Fatalf("middle's check = %q, want an unread current-check verdict", head.Title)
			}
			return
		}
	}
	t.Fatal("no verdict for the middle-ranked head")
}
