package mergebot_test

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// The bot's view keeps each WouldTake answer that read every fact (mergebot.TakeCache), so a pass
// that judges the repository again with nothing of #1 changed reads none of #1's results, and a
// change of #1's issue reads them again. An event of the issue's conversation (a comment) moves
// no input, so the window judges nothing. A view that keeps no answer reads #1's results at every
// judging pass; a revision that counts every event judges the repository at the comment.
func TestMergeBotViewReadsAPullRequestsResultsOnlyWhenTheirInputsMove(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	w := newBotWindow(t, mergebot.ModePrint)
	w.h.Evaluator.Bot = mergebot.View{Bot: w.bot, Store: w.store, Takes: new(mergebot.TakeCache)}
	attributor := delivery.NewAttributor()
	w.h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		return attributor.LoadEveryWindowSnapshot(ctx, w.h.Store.Pool, repo, now)
	}
	asked := func() int {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.asked
	}

	w.h.Pass()
	w.requireHooked(t, "the first pass", 1)
	if got := asked(); got != 1 {
		t.Fatalf("the first pass read #1's results %d times; want 1", got)
	}

	w.h.Evaluator.Build = "another release"
	w.h.Pass()
	w.requireHooked(t, "the pass of another release", 2)
	if got := asked(); got != 1 {
		t.Fatalf("a pass with nothing of #1 changed read #1's results again (%d reads); want the kept answer", got)
	}

	appendEvent(t, w, "ACME-1", "comment.created")
	w.h.Pass()
	w.requireHooked(t, "the pass after a comment", 2)

	appendEvent(t, w, "ACME-1", "result.recorded")
	w.h.Pass()
	w.requireHooked(t, "the pass after a result", 3)
	if got := asked(); got != 2 {
		t.Fatalf("the pass after #1's result read #1's results %d times in all; want 2", got)
	}
}

// appendEvent appends an event of kind to issue's events, as a write of it does.
func appendEvent(t *testing.T, w *botWindow, issue, kind string) {
	t.Helper()
	if _, err := w.h.Store.Pool.Exec(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify)
		values ($1, (select coalesce(max(seq), 0) + 1 from events where issue_key = $1), $2, '{"kind":"system","id":"bot-view-test"}', jsonb_build_object('issue', $1::text), false)`,
		issue, kind); err != nil {
		t.Fatalf("append %s to %s: %v", kind, issue, err)
	}
}
