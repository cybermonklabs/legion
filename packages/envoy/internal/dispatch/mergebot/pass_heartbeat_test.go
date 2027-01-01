package mergebot_test

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func TestUnchangedWindowPassesKeepResultsLivePastAnHour(t *testing.T) {
	t.Parallel()
	w := newBotWindow(t, mergebot.ModePrint)
	stable, err := w.h.Evaluator.Load(t.Context(), mergewindowtest.Repo, w.h.Clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	w.h.Evaluator.Load = func(_ context.Context, _ string, now time.Time) (mergewindow.Snapshot, error) {
		snapshot := stable
		snapshot.GitHubReadinessCompleteAt = &now
		return snapshot, nil
	}
	w.h.Pass()
	w.bot.Step(t.Context())
	for range 4 {
		w.h.Clock.Advance(20 * time.Minute)
		w.h.Pass()
		w.bot.Step(t.Context())
	}
	w.requireHooked(t, "unchanged passes", 1)
	w.mu.Lock()
	w.failing = true
	w.mu.Unlock()
	w.h.Pass()
	w.bot.Step(t.Context())
	groups := w.groups(t)
	if len(groups) != 2 || len(groups[1].Members) != 0 {
		t.Fatalf("unchanged lease-held passes stopped rechecking results: %+v", groups)
	}
}
