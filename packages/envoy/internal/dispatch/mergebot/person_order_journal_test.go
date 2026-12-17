package mergebot

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// groupWriteStore answers one valid Next order for #1 at its head, keeps each order journal entry,
// and fails the group write when fail is set.
type groupWriteStore struct {
	BotStore
	fail    bool
	journal []PersonOrderJournal
}

func (f *groupWriteStore) LatestJudgement(context.Context, string) (int64, error) { return 0, nil }

func (f *groupWriteStore) PersonOrderCandidates(context.Context) ([]PersonOrderCandidate, error) {
	return []PersonOrderCandidate{{
		AskID: "ask", IssueKey: "TEST-1", Question: PersonOrderQuestionPrefix + "cybermonklabs/legion#1 at " + strings.Repeat("a", 40),
		Options:  []string{string(PersonOrderNext), string(PersonOrderAtRank), string(PersonOrderKeepHold)},
		Answered: true, Selected: []string{string(PersonOrderNext)}, AnsweredAt: time.Now(), AnswerEventID: 1,
		ProvenPerson: true, ApproveScope: true,
	}}, nil
}

func (f *groupWriteStore) RecordPersonOrder(_ context.Context, entry PersonOrderJournal) error {
	f.journal = append(f.journal, entry)
	return nil
}

func (f *groupWriteStore) RecordGroup(context.Context, Group) (bool, error) {
	if f.fail {
		return false, errors.New("group write failed")
	}
	return true, nil
}

// The order journal says the bot followed an order only once the group that follows it is
// recorded: a failed group write journals no followed order. A recorded group journals it (the
// control: the order is followed in this setup).
func TestAFailedGroupWriteJournalsNoFollowedOrder(t *testing.T) {
	t.Parallel()
	const repo = "cybermonklabs/legion"
	head := strings.Repeat("a", 40)
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "recorded", true: "write fails"}[fail], func(t *testing.T) {
			store := &groupWriteStore{fail: fail}
			b := &Bot{Modes: Modes{repo: ModeLand}, GroupSizes: GroupSizes{repo: 4}, Store: store}
			pr := mergewindow.PullRequest{Number: 1, Head: head, FactsHead: head, ChecksHead: head, BaseRef: "main",
				Mergeable: mergewindow.MergeableYes, Rank: mergewindow.DeliveryRank{Known: true},
				Approvals: []mergewindow.Approval{{Reviewer: "alice", Commit: head, At: time.Now().Add(-time.Hour), Proof: mergewindow.Readiness{Ready: true}}}}
			evaluation := mergewindow.Evaluation{Judgement: 1, PassAt: time.Now(), InputFingerprint: "input",
				Heads: []mergewindow.HeadVerdict{{Head: head, PullRequests: []mergewindow.PullRequestVerdict{{Number: 1, Kind: mergewindow.Held}}}}}
			StagingEvaluationForTest(b, repo, mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: "base", PullRequests: []mergewindow.PullRequest{pr}}, evaluation)
			recorded := b.recordGroup(t.Context(), repo, b.latest[repo])
			followed := false
			for _, entry := range store.journal {
				followed = followed || entry.Followed
			}
			if recorded == fail || followed == fail {
				t.Fatalf("group write fails=%t: recordGroup answered %t, journal %+v; want the order followed only once the group is recorded", fail, recorded, store.journal)
			}
		})
	}
}
