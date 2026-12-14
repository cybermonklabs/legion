package mergebot

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// orderStoreFailing fails the person-order read (readErr) or, after a read of one candidate that
// is no order, the journal write that records it. Any other store call panics: nothing else may
// be asked.
type orderStoreFailing struct {
	BotStore
	readErr bool
	reads   int
}

func (f *orderStoreFailing) PersonOrderCandidates(context.Context) ([]PersonOrderCandidate, error) {
	f.reads++
	if f.readErr {
		return nil, errors.New("asks unreadable")
	}
	return []PersonOrderCandidate{{}}, nil
}

func (f *orderStoreFailing) RecordPersonOrder(context.Context, PersonOrderJournal) error {
	return errors.New("journal unwritable")
}

// windowInputOnly answers the window input the latest evaluation was judged on.
type windowInputOnly struct {
	StagingStore
}

func (windowInputOnly) StagingWindowInput(context.Context, string) (string, error) {
	return "input", nil
}

// orderWaitBot is a land-mode bot of the repository whose orders it reads, with one staged member
// that the window holds (held) or frees, and a store whose order read or journal write fails.
func orderWaitBot(held, readErr bool) (*Bot, *orderStoreFailing, Staging) {
	const repo = "cybermonklabs/legion"
	orders := &orderStoreFailing{readErr: readErr}
	b := &Bot{Modes: Modes{repo: ModeLand}, Store: orders, Stagings: windowInputOnly{}}
	pr := mergewindow.PullRequest{Number: 1, Head: "head-1", FactsHead: "head-1", ChecksHead: "head-1", BaseRef: "main"}
	evaluation := mergewindow.Evaluation{Judgement: 1, PassAt: time.Now(), InputFingerprint: "input"}
	if held {
		evaluation.Heads = []mergewindow.HeadVerdict{{Head: "head-1", PullRequests: []mergewindow.PullRequestVerdict{{Number: 1, Kind: mergewindow.Held}}}}
	} else {
		evaluation.Admissions = []mergewindow.Admission{{Number: 1, Head: "head-1", Kind: mergewindow.Free}}
	}
	StagingEvaluationForTest(b, repo, mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: "base", PullRequests: []mergewindow.PullRequest{pr}}, evaluation)
	return b, orders, Staging{Repo: repo, Members: []Member{{Number: 1, Head: "head-1"}}}
}

// An order that cannot be read, or whose journal cannot be written, is no fact against a member
// the window holds: the staging's conclusion and the landing's recheck wait for the next step
// instead of ending the staging not_ready or failing the landing.
func TestAnUnreadPersonOrderLeavesTheStagingAndTheLandingWaiting(t *testing.T) {
	t.Parallel()
	for _, readErr := range []bool{true, false} {
		t.Run(map[bool]string{true: "unreadable orders", false: "unwritable journal"}[readErr], func(t *testing.T) {
			b, orders, s := orderWaitBot(true, readErr)
			if ready, judged := b.stagingReadyAtConclusion(t.Context(), s); ready || judged {
				t.Fatalf("staging conclusion = ready %t judged %t, want a wait for the next step", ready, judged)
			}
			if err := b.landingMemberReady(t.Context(), s, b.latest[s.Repo], s.Members[0], false); !errors.Is(err, errLandingWaits) {
				t.Fatalf("landing recheck = %v, want a wait for the next step", err)
			}
			if orders.reads != 2 {
				t.Fatalf("read person orders %d times, want once at the conclusion and once before entry", orders.reads)
			}
		})
	}
}

// An order lifts only the window's hold, so a member the window frees reads no order: an
// unreadable order store changes nothing about it.
func TestAMemberTheWindowFreesReadsNoPersonOrder(t *testing.T) {
	t.Parallel()
	b, orders, s := orderWaitBot(false, true)
	if _, judged := b.stagingReadyAtConclusion(t.Context(), s); !judged {
		t.Fatal("the staging conclusion of a member the window frees waited on its person orders")
	}
	if err := b.landingMemberReady(t.Context(), s, b.latest[s.Repo], s.Members[0], false); errors.Is(err, errLandingWaits) {
		t.Fatalf("the landing recheck of a member the window frees waited on its person orders: %v", err)
	}
	if orders.reads != 0 {
		t.Fatalf("read person orders %d times for a member the window frees, want none", orders.reads)
	}
}
