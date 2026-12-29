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

func TestMergeBotDoesNotRereadTheLastGroupWithoutAWindowPass(t *testing.T) {
	t.Parallel()
	s := &modeStepStore{}
	ready := true
	reads := 0
	bot := &mergebot.Bot{
		Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s,
		Now: func() time.Time { return botPassAt },
		Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
			reads++
			return mergebot.IssueResults{Read: true, AcceptanceRequired: true, AcceptancePassed: ready}, nil
		},
	}
	input := botInput([]mergewindow.PullRequest{readyPull(1, 1)}, 4)
	input.Evaluation.Judgement = 1
	bot.OnEvaluation(t.Context(), botRepo, input.Snapshot, input.Evaluation)
	bot.Step(t.Context())
	if reads != 1 || len(s.groups) != 1 || len(s.groups[0].Members) != 1 {
		t.Fatalf("first judgement read results %d times and recorded %v, want one group with one member", reads, s.groups)
	}

	bot.Step(t.Context())
	if reads != 1 {
		t.Errorf("an idle timer step increased the result-read count to %d, want 1", reads)
	}

	ready = false
	bot.OnPass(t.Context(), botRepo)
	bot.Step(t.Context())
	last := s.groups[len(s.groups)-1]
	if reads != 2 || len(last.Members) != 0 || len(last.LeftOut) != 1 || last.LeftOut[0].Reason != mergebot.LeftOutIssueAcceptanceNotPassed {
		t.Errorf("the next window pass left %v after %d reads, want 2 reads and a group held for acceptance", last, reads)
	}
}

func TestMergeBotBuildReadsExclusionsOnlyForStageAndLand(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{mergebot.ModeOff, mergebot.ModePrint, mergebot.ModeStage, mergebot.ModeLand} {
		t.Run(mode, func(t *testing.T) {
			s := &modeStepStore{excluded: map[int][]string{1: {botHead(1)}}}
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mode}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s,
				Stagings: s, GitHub: newFakeReads(t), Writes: &modeWritePaths{}, Builder: &modeWritePaths{}, Tokens: &modeWritePaths{},
				Now: func() time.Time { return botPassAt }, Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
					return mergebot.IssueResults{Read: true}, nil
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
