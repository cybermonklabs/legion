package mergebot

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type orderStoreFailing struct {
	BotStore
	readErr bool
	order   bool
	reads   int
}

func (f *orderStoreFailing) PersonOrderCandidates(context.Context) ([]PersonOrderCandidate, error) {
	f.reads++
	if f.readErr {
		return nil, errors.New("asks unreadable")
	}
	if f.order {
		return []PersonOrderCandidate{{
			AskID: "ask", IssueKey: "TEST-1", Question: PersonOrderQuestionPrefix + "cybermonklabs/legion#1 at " + strings.Repeat("a", 40),
			Options:  []string{string(PersonOrderNext), string(PersonOrderAtRank), string(PersonOrderKeepHold)},
			Answered: true, Selected: []string{string(PersonOrderNext)}, AnsweredAt: time.Now(), AnswerEventID: 1,
			ProvenPerson: true, ApproveScope: true,
		}}, nil
	}
	return []PersonOrderCandidate{{}}, nil
}

func (f *orderStoreFailing) RecordPersonOrder(context.Context, PersonOrderJournal) error {
	if f.order {
		return nil
	}
	return errors.New("journal unwritable")
}

type windowInputOnly struct {
	StagingStore
}

func (windowInputOnly) StagingWindowInput(context.Context, string) (string, error) {
	return "input", nil
}

func orderWaitBot(held, readErr bool) (*Bot, *orderStoreFailing, Staging) {
	const repo = "cybermonklabs/legion"
	orders := &orderStoreFailing{readErr: readErr}
	b := &Bot{Modes: Modes{repo: ModeLand}, Store: orders, Stagings: windowInputOnly{}}
	at := time.Now()
	pr := mergewindow.PullRequest{Number: 1, Head: "head-1", BaseRef: "main", Rank: mergewindow.DeliveryRank{Known: true},
		GitHubReadiness: &mergewindow.GitHubReadiness{Head: "head-1", BaseRef: "main", Base: "base", Review: "NONE", Conflict: mergewindow.MergeableYes,
			Rules: &mergewindow.GitHubReadinessRules{Ref: "main", Checks: mergewindow.BranchRules{Read: true}}},
	}
	evaluation := mergewindow.Evaluation{Judgement: 1, PassAt: at, InputFingerprint: "input"}
	if held {
		evaluation.Heads = []mergewindow.HeadVerdict{{Head: "head-1", PullRequests: []mergewindow.PullRequestVerdict{{Number: 1, Kind: mergewindow.Held}}}}
	} else {
		evaluation.Admissions = []mergewindow.Admission{{Number: 1, Head: "head-1", Kind: mergewindow.Free}}
	}
	StagingEvaluationForTest(b, repo, mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: "base", PullRequests: []mergewindow.PullRequest{pr}, GitHubReadinessCompleteAt: &at}, evaluation)
	return b, orders, Staging{Repo: repo, Members: []Member{{Number: 1, Head: "head-1"}}}
}

func TestAnUnreadPersonOrderLeavesTheStagingAndTheLandingWaiting(t *testing.T) {
	t.Parallel()
	for _, readErr := range []bool{true, false} {
		t.Run(map[bool]string{true: "unreadable orders", false: "unwritable journal"}[readErr], func(t *testing.T) {
			b, orders, s := orderWaitBot(true, readErr)
			if ready, judged := b.stagingReadyAtConclusion(t.Context(), s); ready || judged {
				t.Fatalf("staging conclusion = ready %t judged %t, want a wait for the next step", ready, judged)
			}
			if err := orderTestLanding(t.Context(), b, s); !errors.Is(err, errLandingWaits) {
				t.Fatalf("landing recheck = %v, want a wait for the next step", err)
			}
			if orders.reads != 2 {
				t.Fatalf("read person orders %d times, want once at the conclusion and once before entry", orders.reads)
			}
		})
	}
}

func TestAnUnreadOrderHeadProofLeavesTheStagingAndTheLandingWaiting(t *testing.T) {
	t.Parallel()
	b, orders, s := orderWaitBot(true, false)
	orders.order = true
	if ready, judged := b.stagingReadyAtConclusion(t.Context(), s); ready || judged {
		t.Fatalf("staging conclusion = ready %t judged %t, want a wait for the next step", ready, judged)
	}
	if err := orderTestLanding(t.Context(), b, s); !errors.Is(err, errLandingWaits) {
		t.Fatalf("landing recheck = %v, want a wait for the next step", err)
	}
}

func TestAMemberTheWindowFreesReadsNoPersonOrder(t *testing.T) {
	t.Parallel()
	b, orders, s := orderWaitBot(false, true)
	if ready, judged := b.stagingReadyAtConclusion(t.Context(), s); !ready || !judged {
		t.Fatalf("the staging conclusion of a member the window frees = ready %t judged %t", ready, judged)
	}
	if err := orderTestLanding(t.Context(), b, s); errors.Is(err, errLandingWaits) {
		t.Fatalf("the landing recheck of a member the window frees waited on its person orders: %v", err)
	}
	if orders.reads != 0 {
		t.Fatalf("read person orders %d times for a member the window frees, want none", orders.reads)
	}
}

func orderTestLanding(ctx context.Context, b *Bot, s Staging) error {
	seen := b.latest[s.Repo]
	pr := seen.snapshot.PullRequests[0]
	_, err := b.landingMemberReady(ctx, s, seen, s.Members[0], pr, seen.snapshot.BaseSHA)
	return err
}
