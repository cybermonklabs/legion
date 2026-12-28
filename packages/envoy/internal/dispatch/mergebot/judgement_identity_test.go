package mergebot_test

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
)

func TestWindowIssuesJudgementsUnderItsLeaseDespiteClockReversal(t *testing.T) {
	t.Parallel()
	w := newBotWindow(t, mergebot.ModePrint)
	var ids []int64
	w.h.Evaluator.OnEvaluation = func(ctx context.Context, repo string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
		held, err := duty.LeaseHeld(ctx, w.h.Store.Pool, "merge-window")
		if err != nil || !held {
			t.Fatalf("judgement callback is outside the window lease: held=%t error=%v", held, err)
		}
		if e.PassAt.IsZero() {
			t.Fatal("the database judgement has no decision timestamp")
		}
		ids = append(ids, e.Judgement)
		w.bot.OnEvaluation(ctx, repo, s, e)
	}
	w.bot.Now = func() time.Time { return w.h.Clock.Now().Add(time.Hour) }
	w.h.Pass()
	w.bot.Now = func() time.Time { return w.h.Clock.Now().Add(-time.Hour) }
	w.h.Evaluator.Build = "second evaluator build"
	w.h.Pass()
	if len(ids) != 2 || ids[0] <= 0 || ids[1] <= ids[0] {
		t.Fatalf("judgement order follows clocks instead of the database: %v", ids)
	}
	var issued int64
	if err := w.h.Store.Pool.QueryRow(t.Context(), `select last_value from merge_window_judgements`).Scan(&issued); err != nil || issued != ids[1] {
		t.Fatalf("last sequence value=%d callback ids=%v error=%v", issued, ids, err)
	}
}
