package mergebot_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMergeBotRetractedResultsChangeTheNextGroup(t *testing.T) {
	for _, newJudgement := range []bool{false, true} {
		name := "without another window judgement"
		if newJudgement {
			name = "with another window judgement"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newBotWindow(t, mergebot.ModePrint)
			w.h.Pass()
			w.bot.Step(t.Context())
			if groups := w.groups(t); len(groups) != 1 || !slices.Equal(botMembers(groups[0]), []int{1}) {
				t.Fatalf("control: groups = %+v", groups)
			}
			w.mu.Lock()
			w.failing = true
			w.mu.Unlock()
			w.h.Clock.Advance(time.Second)
			if newJudgement {
				w.h.Evaluator.Build = "another release"
			}
			w.h.Pass()
			w.bot.Step(t.Context())
			groups := w.groups(t)
			if len(groups) != 2 || len(groups[1].Members) != 0 || len(groups[1].LeftOut) != 1 || groups[1].LeftOut[0].Reason != mergebot.LeftOutIssueResultsNotPassed {
				t.Fatalf("retracted gate pass left stale group: %+v", groups)
			}
		})
	}
}

type failGroupOnce struct {
	mergebot.BotStore
	fail bool
}

func (s *failGroupOnce) RecordGroup(ctx context.Context, g mergebot.Group) (bool, error) {
	if s.fail {
		s.fail = false
		return false, errors.New("injected record failure")
	}
	return s.BotStore.RecordGroup(ctx, g)
}

func TestMergeBotKeepsEveryPendingEvaluationUntilRecorded(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	s := mergebotstore.New(pool)
	now := &clock{now: botPassAt}
	failing := &failGroupOnce{BotStore: s, fail: true}
	bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: failing, GitHub: newFakeReads(t), Now: now.Now}
	input := botInput(nil, 4)
	deliverEvaluation(t, pool, bot, botRepo, input.Snapshot, input.Evaluation)
	input.Snapshot.BaseSHA = "second-base"
	now.set(botPassAt.Add(time.Second))
	deliverEvaluation(t, pool, bot, botRepo, input.Snapshot, input.Evaluation)
	bot.Step(t.Context())
	if groups, err := s.DayGroups(t.Context(), botRepo, botPassAt); err != nil || len(groups) != 0 {
		t.Fatalf("failed write: %+v, %v", groups, err)
	}
	bot.Step(t.Context())
	groups, err := s.DayGroups(t.Context(), botRepo, botPassAt)
	if err != nil || len(groups) != 2 || groups[0].BaseSHA != botBaseSHA || groups[1].BaseSHA != "second-base" {
		t.Fatalf("pending passes lost or reordered after retry: %+v, %v", groups, err)
	}
}

func TestMergeBotUnreadChangesNeverNameAnOwnFailure(t *testing.T) {
	t.Parallel()
	cause := mergebot.FindCause([][]byte{failedTargets(t, true, aTest)}, []mergebot.MemberChange{{Number: 1, Truncated: true}})
	verdict, named := cause.Verdict()
	if cause.Unknown == "" || verdict != mergebot.CauseSplits || len(named) != 0 {
		t.Fatalf("unread historical change blamed: %+v, verdict=%s named=%v", cause, verdict, named)
	}
}

func TestDepartureRequiresOneConcludedRunWithoutAgeGuess(t *testing.T) {
	for _, conclusion := range []string{"", "cancelled", "success"} {
		t.Run("latest="+conclusion, func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			s := mergebotstore.New(pool)
			gh := newFakeReads(t)
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: gh, Now: func() time.Time { return botPassAt }}
			queueRead(t, pool, botRepo, botPassAt.Add(-9*time.Hour), group("g", 1, 1))
			queueRead(t, pool, botRepo, botPassAt.Add(-8*time.Hour))
			gh.pulls[1] = mergebot.PullRequestState{Head: botHead(1)}
			gh.runs["g"] = []mergebot.GroupRun{
				{ID: 1, Attempt: 1, Completed: true, Conclusion: "failure", CompletedAt: botPassAt.Add(-8 * time.Hour)},
				{ID: 2, Attempt: 1, Completed: conclusion != "", Conclusion: conclusion, CompletedAt: botPassAt.Add(-7 * time.Hour)},
			}
			evaluate(t, pool, bot)
			bot.Step(t.Context())
			got, err := s.OutcomesBetween(t.Context(), botRepo, botPassAt.Add(-24*time.Hour), botPassAt.Add(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			wantRun := int64(0)
			if conclusion == "" {
				wantRun = 1 // only the original run has a concluded attempt
			}
			if len(got) != 1 || got[0].Run != wantRun || got[0].Kind != mergebot.OutcomeLeftOther || !got[0].At.Equal(botPassAt.Add(-8*time.Hour)) {
				t.Fatalf("departure was guessed from age or superseded by another run: %+v; want left_other run=%d at the observed exit", got, wantRun)
			}
		})
	}
}

func TestMergeBotRecordsFailedRunsWhileMembersRemainQueued(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	s := mergebotstore.New(pool)
	gh := newFakeReads(t)
	bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: gh, Now: func() time.Time { return botPassAt }}
	queueRead(t, pool, botRepo, botPassAt.Add(-time.Hour), group("g", 1, 1))
	gh.runs["g"] = []mergebot.GroupRun{
		{ID: 11, Attempt: 1, Completed: true, Conclusion: "failure", CompletedAt: botPassAt.Add(-50 * time.Minute)},
		{ID: 11, Attempt: 2, Completed: true, Conclusion: "failure", CompletedAt: botPassAt.Add(-40 * time.Minute)},
		{ID: 12, Attempt: 1, Completed: true, Conclusion: "failure", CompletedAt: botPassAt.Add(-30 * time.Minute)},
	}
	gh.files[11] = [][]byte{failedTargets(t, true, aTest)}
	gh.changes[1] = change(1, "a/a.go")
	evaluate(t, pool, bot)
	bot.Step(t.Context())
	expireOutcomeClaim(t, pool)
	bot.Step(t.Context())
	causes, err := s.RunCausesBetween(t.Context(), botRepo, botPassAt.Add(-time.Hour), botPassAt)
	if err != nil || len(causes) != 3 {
		t.Fatalf("failed attempts with no ended heads: %+v, %v", causes, err)
	}
	if causes[0].Run != 11 || causes[0].Attempt != 1 || causes[0].Verdict != "leaves" || !slices.Equal(causes[0].Named, []int{1}) || !slices.Equal(causes[0].Tests, []string{"//a:a_test"}) || causes[2].Verdict != "unknown" || len(causes[2].Named) != 0 {
		t.Fatalf("wrong recorded causes: %+v", causes)
	}
	if got := recordedOutcomes(t, s); len(got) != 0 {
		t.Fatalf("queued member ended: %v", got)
	}
}
