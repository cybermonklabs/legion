package mergebot_test

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func TestGroupPassAtAndTemporalCutUseDatabaseClock(t *testing.T) {
	t.Parallel()
	for _, offset := range []time.Duration{-10 * time.Minute, 10 * time.Minute} {
		t.Run(offset.String(), func(t *testing.T) {
			t.Parallel()
			w := newBotWindow(t, mergebot.ModePrint)
			forward := w.h.Evaluator.OnEvaluation
			var evaluatedAt time.Time
			w.h.Evaluator.OnEvaluation = func(ctx context.Context, repo string, snapshot mergewindow.Snapshot, evaluation mergewindow.Evaluation) {
				evaluatedAt = evaluation.PassAt
				forward(ctx, repo, snapshot, evaluation)
			}
			var before, after time.Time
			if err := w.h.Store.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&before); err != nil {
				t.Fatal(err)
			}
			w.bot.Now = func() time.Time { return before.Add(offset) }
			w.h.Exec(`update merge_window_repositories set github_readiness_complete_at=$2 where repo=$1`, mergewindowtest.Repo, w.bot.Now())
			w.h.Pass()
			w.bot.Step(t.Context())
			if err := w.h.Store.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&after); err != nil {
				t.Fatal(err)
			}
			group, held, err := w.store.LastGroup(t.Context(), mergewindowtest.Repo)
			if err != nil || !held || group.PassAt.Before(before) || group.PassAt.After(after) {
				t.Fatalf("group PassAt follows a pod clock: group=%+v database bracket=[%v,%v] held=%t error=%v", group, before, after, held, err)
			}
			if !group.PassAt.Equal(evaluatedAt) {
				t.Fatalf("initial group did not keep its evaluation's database time: group=%v evaluation=%v", group.PassAt, evaluatedAt)
			}
			atCut, held, err := w.store.GroupAtOrBefore(t.Context(), mergewindowtest.Repo, after, nil, nil)
			if err != nil || !held || atCut.ID != group.ID {
				t.Fatalf("database-clock cut missed the judgement: %+v, %t, %v", atCut, held, err)
			}
		})
	}
}
