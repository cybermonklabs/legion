package mergebot_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type modeStepStore struct {
	mergebot.BotStore
	mergebot.StagingStore
	groups         []mergebot.Group
	excluded       map[int][]string
	exclusionError error
	stagingClaims  int
}

func (s *modeStepStore) LatestJudgement(context.Context, string) (int64, error) { return 0, nil }
func (s *modeStepStore) RecordGroup(_ context.Context, g mergebot.Group) (bool, error) {
	s.groups = append(s.groups, g)
	return true, nil
}
func (s *modeStepStore) ExcludedHeads(context.Context, string, []mergebot.Member) (map[int][]string, error) {
	return s.excluded, s.exclusionError
}
func (s *modeStepStore) StagingEvidenceNumbers(context.Context, string) ([]int, error) {
	return nil, nil
}
func (*modeStepStore) IsLegionPR(context.Context, string, string, int, string) (bool, error) {
	return true, nil
}
func (s *modeStepStore) DesignGate(context.Context, string) (*bool, bool, bool, error) {
	return new(true), true, true, nil
}
func (s *modeStepStore) ClaimOutcomeStep(context.Context, string, time.Duration) (bool, error) {
	return false, nil
}
func (s *modeStepStore) ClaimStagingStep(context.Context, string, time.Duration) (bool, error) {
	s.stagingClaims++
	return false, nil
}

func TestMergeBotBuildReadsExclusionsOnlyForStageAndLand(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{mergebot.ModeOff, mergebot.ModePrint, mergebot.ModeStage, mergebot.ModeLand} {
		t.Run(mode, func(t *testing.T) {
			s := &modeStepStore{excluded: map[int][]string{1: {botHead(1)}}}
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mode}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s,
				Stagings: s, GitHub: newFakeReads(t), Writes: &modeWritePaths{}, Builder: &modeWritePaths{}, Tokens: &modeWritePaths{},
				Now: func() time.Time { return botPassAt }, Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
					return acceptedIssueResults(), nil
				}}
			in := botInput([]mergewindow.PullRequest{readyPull(1, 1)}, 4)
			in.Evaluation.Judgement = 1
			bot.OnEvaluation(t.Context(), botRepo, in.Snapshot, in.Evaluation)
			bot.Step(t.Context())
			if mode == mergebot.ModeOff {
				if len(s.groups) != 0 || s.stagingClaims != 0 {
					t.Fatal("off mode performed work")
				}
				return
			}
			if len(s.groups) != 1 {
				t.Fatalf("groups = %v; want one decision", s.groups)
			}
			if mode == mergebot.ModePrint {
				if len(s.groups[0].Members) != 1 || s.stagingClaims != 0 {
					t.Fatalf("print decision = %+v, staging claims = %d", s.groups[0], s.stagingClaims)
				}
			} else if len(s.groups[0].Members) != 0 || len(s.groups[0].LeftOut) != 1 || s.groups[0].LeftOut[0].Reason != mergebot.LeftOutLeftStaging || s.stagingClaims != 1 {
				t.Fatalf("active decision = %+v, staging claims = %d", s.groups[0], s.stagingClaims)
			}
		})
	}
}

func TestMergeBotBuildWaitsWhenExclusionsAreUnreadable(t *testing.T) {
	s := &modeStepStore{exclusionError: errors.New("exclusions unavailable")}
	bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModeStage}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, Stagings: s, Now: func() time.Time { return botPassAt }}
	in := botInput([]mergewindow.PullRequest{readyPull(1, 1)}, 4)
	in.Evaluation.Judgement = 1
	bot.OnEvaluation(t.Context(), botRepo, in.Snapshot, in.Evaluation)
	bot.Step(t.Context())
	if len(s.groups) != 0 {
		t.Fatal("unread exclusions admitted a group")
	}
}

func TestMergeBotExpiresAnEvaluationWithoutAnotherWindowPass(t *testing.T) {
	t.Parallel()
	started := botPassAt
	now := started.Add(mergewindow.GitHubReadBound)
	store := new(modeStepStore)
	bot := &mergebot.Bot{
		Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, Store: store, GitHub: newFakeReads(t),
		GroupSizes: mergebot.GroupSizes{botRepo: 4}, Now: func() time.Time { return now },
		Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
			return acceptedIssueResults(), nil
		},
	}
	in := botInput([]mergewindow.PullRequest{readyPull(1, 1)}, 4)
	in.Evaluation.Judgement = 1
	in.Evaluation.InputFingerprint = "unchanged-window"
	in.Snapshot.GitHubReadinessCompleteAt = &started
	bot.OnEvaluation(t.Context(), botRepo, in.Snapshot, in.Evaluation)
	bot.Step(t.Context())
	if len(store.groups) != 1 || len(store.groups[0].Members) != 1 {
		t.Fatalf("the complete sweep did not admit #1 at the bound: %+v", store.groups)
	}
	now = now.Add(time.Nanosecond)
	bot.Step(t.Context())
	if len(store.groups) != 1 {
		t.Fatalf("the cached evaluation admitted work after expiry: %+v", store.groups)
	}
	complete := now
	bot.OnReadinessConfirmed(botRepo, "different-window", complete)
	bot.Step(t.Context())
	if len(store.groups) != 1 {
		t.Fatalf("coverage for another input renewed the cached evaluation: %+v", store.groups)
	}
	bot.OnReadinessConfirmed(botRepo, "unchanged-window", complete)
	bot.Step(t.Context())
	if len(store.groups) != 2 || len(store.groups[1].Members) != 1 {
		t.Fatalf("a complete sweep of the same input did not restore admission: %+v", store.groups)
	}
}
