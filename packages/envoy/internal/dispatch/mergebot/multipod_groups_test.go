package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

func TestNewerJudgementStopsAnotherPodsStaleRechecks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		twoPods          bool
		offsetA, offsetB time.Duration
	}{
		{name: "one pod control"},
		{name: "two pods", twoPods: true},
		{name: "two pods with reversed clocks", twoPods: true, offsetA: 2 * time.Second, offsetB: -2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			s := mergebotstore.New(pool)
			aClock, bClock := &clock{}, &clock{}
			advance := func(elapsed time.Duration) {
				aClock.set(botPassAt.Add(elapsed + tc.offsetA))
				bClock.set(botPassAt.Add(elapsed + tc.offsetB))
			}
			newBot := func(now *clock) *mergebot.Bot {
				return &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: newFakeReads(t), Now: now.Now,
					Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
						return mergebot.IssueResults{Read: true}, nil
					}}
			}
			a := newBot(aClock)
			b := a
			if tc.twoPods {
				b = newBot(bClock)
			}
			first := botInput([]mergewindow.PullRequest{readyPull(1, 1)}, 4)
			if err := pool.QueryRow(t.Context(), `select nextval('merge_window_judgements'), clock_timestamp()`).Scan(&first.Evaluation.Judgement, &first.Evaluation.PassAt); err != nil {
				t.Fatal(err)
			}
			advance(0)
			deliverEvaluation(t, pool, a, botRepo, first.Snapshot, first.Evaluation)
			a.Step(t.Context())
			second := botInput([]mergewindow.PullRequest{readyPull(1, 1), readyPull(2, 1)}, 4)
			if err := pool.QueryRow(t.Context(), `select nextval('merge_window_judgements'), clock_timestamp()`).Scan(&second.Evaluation.Judgement, &second.Evaluation.PassAt); err != nil {
				t.Fatal(err)
			}
			advance(time.Second)
			deliverEvaluation(t, pool, b, botRepo, second.Snapshot, second.Evaluation)
			b.Step(t.Context())
			for minute := 1; minute <= 5; minute++ {
				advance(time.Duration(minute) * time.Minute)
				a.OnPass(t.Context(), botRepo)
				a.Step(t.Context())
				b.OnPass(t.Context(), botRepo)
				b.Step(t.Context())
			}
			groups, err := s.DayGroups(t.Context(), botRepo, first.Evaluation.PassAt)
			if err != nil || len(groups) != 2 {
				t.Fatalf("stale rechecks recorded extra groups: count=%d groups=%+v error=%v", len(groups), groups, err)
			}
			latest, held, err := s.LastGroup(t.Context(), botRepo)
			if err != nil || !held || !slices.Equal(botMembers(latest), []int{1, 2}) || latest.Judgement != second.Evaluation.Judgement {
				t.Fatalf("latest group is stale: %+v, %t, %v", latest, held, err)
			}
		})
	}
}

type failGroupRecords struct{ mergebot.BotStore }

func (s failGroupRecords) RecordGroup(context.Context, mergebot.Group) (bool, error) {
	return false, errors.New("injected persistent group record failure")
}

func TestPendingJudgementsDropTheOldestAtTheBound(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	s := mergebotstore.New(pool)
	now := &clock{now: botPassAt}
	var logs logtest.Buffer
	bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: failGroupRecords{BotStore: s}, GitHub: newFakeReads(t), Now: now.Now, Log: slog.New(slog.NewTextHandler(&logs, nil))}
	input := botInput(nil, 4)
	for n := range 100 {
		now.set(botPassAt.Add(time.Duration(n) * time.Second))
		input.Snapshot.BaseSHA = fmt.Sprintf("base-%03d", n)
		deliverEvaluation(t, pool, bot, botRepo, input.Snapshot, input.Evaluation)
	}
	bot.Step(t.Context())
	bot.Store = s
	bot.Step(t.Context())
	groups, err := s.DayGroups(t.Context(), botRepo, botPassAt)
	if err != nil || len(groups) != 64 {
		t.Fatalf("pending judgements are unbounded or were not retained: count=%d error=%v", len(groups), err)
	}
	if groups[0].BaseSHA != "base-036" || groups[63].BaseSHA != "base-099" {
		t.Fatalf("the newest 64 judgements were not retained: first=%s last=%s", groups[0].BaseSHA, groups[63].BaseSHA)
	}
	if text := logs.String(); !strings.Contains(text, "dropped=36") {
		t.Fatalf("dropped judgements have no aggregate count: %s", text)
	}
}
