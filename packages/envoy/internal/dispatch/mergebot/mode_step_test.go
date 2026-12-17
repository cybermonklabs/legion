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
	mergebot.TreeCheckStore
	groups         []mergebot.Group
	excluded       map[int][]string
	exclusionError error
	stagingClaims  int
	treeReads      int
	treeClaims     int
}

func (s *modeStepStore) LatestJudgement(context.Context, string) (int64, error) { return 0, nil }
func (s *modeStepStore) RecordGroup(_ context.Context, g mergebot.Group) (bool, error) {
	s.groups = append(s.groups, g)
	return true, nil
}
func (s *modeStepStore) ExcludedHeads(context.Context, string, []mergebot.Member) (map[int][]string, error) {
	return s.excluded, s.exclusionError
}
func (s *modeStepStore) DesignGate(context.Context, string) (*bool, bool, bool, error) {
	return new(true), true, true, nil
}
func (s *modeStepStore) ClaimOutcomeStep(context.Context, string, time.Duration) (bool, error) {
	return false, nil
}
func (s *modeStepStore) QueueSettings(context.Context, string) (mergebot.QueueSettings, error) {
	return botQueueSettings, nil
}
func (s *modeStepStore) ClaimStagingStep(context.Context, string, time.Duration) (bool, error) {
	s.stagingClaims++
	return false, nil
}
func (s *modeStepStore) ClaimTreeStep(context.Context, string, time.Duration) (bool, error) {
	s.treeClaims++
	return s.treeClaims == 1, nil
}
func (s *modeStepStore) UnfinishedTreeChecks(context.Context, string, int) ([]mergebot.TreeCheck, time.Time, error) {
	return nil, botPassAt, nil
}
func (s *modeStepStore) NewMergeGroups(context.Context, string, int) ([]mergebot.MergeGroup, error) {
	s.treeReads++
	return nil, nil
}
func (s *modeStepStore) TreeChecksToReconcile(context.Context, string, int) ([]mergebot.TreeCheck, time.Time, error) {
	return nil, botPassAt, nil
}
func (s *modeStepStore) TreeChecksWithRefsToDelete(context.Context, string, int) ([]mergebot.TreeCheck, error) {
	return nil, nil
}

func TestMergeBotBuildReadsExclusionsOnlyForStageAndLand(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{mergebot.ModeOff, mergebot.ModePrint, mergebot.ModeStage, mergebot.ModeLand} {
		t.Run(mode, func(t *testing.T) {
			s := &modeStepStore{excluded: map[int][]string{1: {botHead(1)}}}
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mode}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s,
				Stagings: s, TreeChecks: s, GitHub: newFakeReads(t), TreeGitHub: &treeGitHub{}, Writes: &modeWritePaths{}, Builder: &modeWritePaths{}, Tokens: &modeWritePaths{},
				Now: func() time.Time { return botPassAt }, Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
					return mergebot.IssueResults{Read: true}, nil
				}}
			in := botInput([]mergewindow.PullRequest{readyPull(1, 1)}, 4)
			in.Evaluation.Judgement = 1
			bot.OnEvaluation(t.Context(), botRepo, in.Snapshot, in.Evaluation)
			bot.Step(t.Context())
			if (s.treeReads != 0) != (mode == mergebot.ModeLand) {
				t.Fatalf("mode %s read new tree checks %d times; only land must invoke the tree step", mode, s.treeReads)
			}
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
