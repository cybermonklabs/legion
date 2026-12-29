package mergebot

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type windowInputOnly struct {
	StagingStore
}

func (windowInputOnly) StagingWindowInput(context.Context, string) (string, error) {
	return "input", nil
}

func TestAMemberTheWindowHoldsLeavesItsStagingAndItsLanding(t *testing.T) {
	t.Parallel()
	const repo = "cybermonklabs/legion"
	held := []mergewindow.HeadVerdict{{Head: "head-1", PullRequests: []mergewindow.PullRequestVerdict{{Number: 1, Kind: mergewindow.Held}}}}
	for _, mode := range []string{ModeStage, ModeLand} {
		for _, tc := range []struct {
			name    string
			heads   []mergewindow.HeadVerdict
			fact    string
			landing string
		}{
			{"held", held, string(LeftOutHeld), "is not ready: held"},
			{"absent", nil, "no merge window admission at this head", "has no current window admission"},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				b := &Bot{Modes: Modes{repo: mode}, Stagings: windowInputOnly{}}
				pr := mergewindow.PullRequest{Number: 1, Head: "head-1", FactsHead: "head-1", ChecksHead: "head-1", BaseRef: "main"}
				StagingEvaluationForTest(b, repo, mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: "base", PullRequests: []mergewindow.PullRequest{pr}},
					mergewindow.Evaluation{Judgement: 1, PassAt: time.Now(), InputFingerprint: "input", Heads: tc.heads})
				s := Staging{Repo: repo, Members: []Member{{Number: 1, Head: "head-1"}}}
				notReady, ready, judged, _ := b.notReadyAtConclusion(t.Context(), s, 7)
				if ready || !judged || len(notReady) != 1 || notReady[0].Number != 1 || notReady[0].Reason != LeftNotReady || notReady[0].Run != 7 || notReady[0].Test != tc.fact {
					t.Fatalf("conclusion = %+v, ready %t, judged %t; want #1 alone, not ready at run 7 for %q", notReady, ready, judged, tc.fact)
				}
				if _, named, err := b.landingMemberReady(t.Context(), s, b.latest[repo], s.Members[0]); err == nil || !strings.Contains(err.Error(), tc.landing) || named == nil || len(named) != 0 {
					t.Fatalf("landing recheck = %v, which names %#v; want a refusal of %q that names no other", err, named, tc.landing)
				}
			})
		}
	}
}

func TestALandingDoesNotKnowWhomAFailedReadOfItsIssueNames(t *testing.T) {
	t.Parallel()
	const repo = "cybermonklabs/legion"
	b := &Bot{Modes: Modes{repo: ModePrint}, Stagings: windowInputOnly{}}
	pr := mergewindow.PullRequest{Number: 1, Head: "head-1", FactsHead: "head-1", ChecksHead: "head-1", BaseRef: "main", Mergeable: mergewindow.MergeableYes, StackKnown: true,
		Approvals: []mergewindow.Approval{{Reviewer: "alice", Commit: "head-1"}}, Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "TEST-1"}}
	StagingEvaluationForTest(b, repo, mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: "base", PullRequests: []mergewindow.PullRequest{pr}},
		mergewindow.Evaluation{Judgement: 1, PassAt: time.Now(), InputFingerprint: "input", Admissions: []mergewindow.Admission{{Number: 1, Head: "head-1", Kind: mergewindow.Free}}})
	member := Member{Number: 1, Head: "head-1"}
	if _, named, err := b.landingMemberReady(t.Context(), Staging{Repo: repo, Members: []Member{member}}, b.latest[repo], member); err == nil || !strings.Contains(err.Error(), "issue facts are unreadable") || named != nil {
		t.Fatalf("landing recheck = %v, which names %#v; want unreadable issue facts and names that are not known", err, named)
	}
}
