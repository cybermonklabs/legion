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

func (s *modeStepStore) InFlightStaging(context.Context, string) (mergebot.Staging, time.Time, bool, error) {
	return mergebot.Staging{}, time.Time{}, false, nil
}
func (s *modeStepStore) LatestJudgement(context.Context, string) (int64, error) { return 0, nil }
func (s *modeStepStore) RecordGroup(_ context.Context, g mergebot.Group) (bool, error) {
	s.groups = append(s.groups, g)
	return true, nil
}
func (s *modeStepStore) ExcludedHeads(context.Context, string, []mergebot.Member) (map[int][]string, error) {
	return s.excluded, s.exclusionError
}
func (s *modeStepStore) SilentHeads(context.Context, string, []mergebot.Member) ([]mergebot.SilentHead, error) {
	return nil, nil
}
func (s *modeStepStore) ForgetSilentHeads(context.Context, string, []mergebot.Member, []mergebot.Member) error {
	return nil
}
func (s *modeStepStore) LandedHeads(context.Context, string, []mergebot.Member) (map[int][]string, error) {
	return nil, nil
}
func (s *modeStepStore) StagingEvidenceNumbers(context.Context, string) ([]int, error) {
	return nil, nil
}
func (s *modeStepStore) StagingMemberCooldowns(context.Context, string, []mergebot.Member) (map[int]mergebot.StagingCooldown, error) {
	return nil, nil
}
func (s *modeStepStore) LastGroup(context.Context, string) (mergebot.Group, bool, error) {
	if len(s.groups) == 0 {
		return mergebot.Group{}, false, nil
	}
	return s.groups[len(s.groups)-1], true, nil
}
func (*modeStepStore) IsLegionPR(context.Context, string, string, int, string) (bool, error) {
	return true, nil
}
func (*modeStepStore) TaskDesignReady(context.Context, string) (bool, bool, error) {
	return false, false, nil
}
func (s *modeStepStore) DesignGate(context.Context, string) (*bool, bool, bool, error) {
	return new(true), true, true, nil
}
func (s *modeStepStore) ClaimOutcomeStep(context.Context, string, time.Duration) (bool, error) {
	return false, nil
}
func (s *modeStepStore) ClaimStagingStep(context.Context, string, time.Duration) (mergebot.StagingClaim, error) {
	s.stagingClaims++
	return mergebot.StagingClaim{}, nil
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

	bot.Step(t.Context())
	if reads != 2 {
		t.Errorf("idle timer step after reading the acceptance rejection increased the result-read count to %d, want 2", reads)
	}
}

func TestMergeBotRetriesAGroupSavedWithUnreadResults(t *testing.T) {
	t.Parallel()
	passed := mergebot.IssueResults{Read: true, AcceptanceRequired: true, AcceptancePassed: true}
	for _, tc := range []struct {
		name    string
		results mergebot.IssueResults
		err     error
		ownCI   mergebot.OwnCIState
		fact    string
	}{
		{name: "read error", err: errors.New("results temporarily unavailable"), fact: mergebot.LeftOutFactIssueResults},
		{name: "unread issue results", fact: mergebot.LeftOutFactIssueResults},
		{name: "unread own CI", results: passed, ownCI: mergebot.OwnCIUnread, fact: mergebot.LeftOutFactOwnCI},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &modeStepStore{}
			unread := false
			reads := 0
			bot := &mergebot.Bot{
				Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s,
				Now: func() time.Time { return botPassAt },
				Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
					reads++
					if unread {
						return tc.results, tc.err
					}
					return passed, nil
				},
				OwnCI: func(context.Context, string, int, string, string) mergebot.OwnCI {
					if unread {
						return mergebot.OwnCI{State: tc.ownCI}
					}
					return mergebot.OwnCI{State: mergebot.OwnCIPassed}
				},
			}
			input := botInput([]mergewindow.PullRequest{readyPull(1, 1)}, 4)
			input.Evaluation.Judgement = 1
			bot.OnEvaluation(t.Context(), botRepo, input.Snapshot, input.Evaluation)
			bot.Step(t.Context())
			if reads != 1 || len(s.groups) != 1 || len(s.groups[0].Members) != 1 {
				t.Fatalf("first judgement made %d reads and saved %v, want one read and a group with one member", reads, s.groups)
			}

			unread = true
			bot.OnPass(t.Context(), botRepo)
			bot.Step(t.Context())
			if reads != 2 || len(s.groups) != 2 {
				t.Fatalf("window refresh made %d total reads and saved %d groups, want two of each", reads, len(s.groups))
			}
			incomplete := s.groups[1]
			if len(incomplete.Members) != 0 || len(incomplete.LeftOut) != 1 ||
				incomplete.LeftOut[0].Reason != mergebot.LeftOutFactNotRead || incomplete.LeftOut[0].Fact != tc.fact {
				t.Fatalf("window refresh saved %+v, want the member left out for unread %s", incomplete, tc.fact)
			}

			unread = false
			bot.Step(t.Context())
			if reads != 3 || len(s.groups) != 3 || len(s.groups[2].Members) != 1 || s.groups[2].Members[0].Number != 1 {
				t.Fatalf("next timer step made %d total reads and last saved %+v, want a third read and pull request 1 restored", reads, s.groups[len(s.groups)-1])
			}

			bot.Step(t.Context())
			if reads != 3 {
				t.Errorf("timer step after recovery made %d total reads, want 3", reads)
			}
		})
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

func TestMergeBotAdmitsOnACompletedReadOfAnyAge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		complete *time.Time
		groups   int
	}{
		{"completed 20 minutes before", new(botPassAt.Add(-20 * time.Minute)), 1},
		{"completed a day before", new(botPassAt.Add(-24 * time.Hour)), 1},
		{"never completed", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := new(modeStepStore)
			bot := &mergebot.Bot{
				Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, Store: store, GitHub: newFakeReads(t),
				GroupSizes: mergebot.GroupSizes{botRepo: 4}, Now: func() time.Time { return botPassAt },
				Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
					return acceptedIssueResults(), nil
				},
			}
			in := botInput([]mergewindow.PullRequest{readyPull(1, 1)}, 4)
			in.Evaluation.Judgement = 1
			in.Evaluation.InputFingerprint = "unchanged-window"
			in.Snapshot.GitHubReadinessCompleteAt = tc.complete
			bot.OnEvaluation(t.Context(), botRepo, in.Snapshot, in.Evaluation)
			bot.Step(t.Context())
			if len(store.groups) != tc.groups {
				t.Fatalf("groups %+v; want %d", store.groups, tc.groups)
			}
		})
	}
}
