package mergebot_test

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

// A mode-off repository's window pass takes no bot judgement from merge_window_judgements. The
// sequence also numbers the window's stack lending passes (model.StackLendingChangedPayload),
// and the harness's project names the repository, so the pass's first lending event takes one:
// every value the pass takes must be a lending pass's. The control: the same count sees the one
// judgement a print-mode pass takes.
func TestModeOffWindowPassAllocatesNoBotJudgement(t *testing.T) {
	t.Parallel()
	w := newBotWindow(t, mergebot.ModeOff)
	taken, lending := w.passTakingJudgements(t)
	if len(w.h.Posted()) == 0 {
		t.Fatal("control: mode-off pass posted no window verdict")
	}
	if taken != lending {
		t.Fatalf("mode-off repository allocated a bot judgement: the pass took %d values of merge_window_judgements, %d of them stack lending passes", taken, lending)
	}
	if groups := w.groups(t); len(groups) != 0 {
		t.Fatalf("off-mode bot recorded groups: %+v", groups)
	}
	printing := newBotWindow(t, mergebot.ModePrint)
	if taken, lending := printing.passTakingJudgements(t); taken != lending+1 {
		t.Fatalf("control: a print-mode pass took %d values of merge_window_judgements, %d of them stack lending passes; want one judgement more", taken, lending)
	}
}

// passTakingJudgements runs one window pass and one bot step, and answers how many values of
// merge_window_judgements they took, and how many of those number a stack lending pass.
func (w *botWindow) passTakingJudgements(t *testing.T) (taken, lending int64) {
	t.Helper()
	issued := func() int64 {
		var n int64
		if err := w.h.Store.Pool.QueryRow(t.Context(), `select case when is_called then last_value else last_value - 1 end from merge_window_judgements`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := issued()
	w.h.Pass()
	w.bot.Step(t.Context())
	if err := w.h.Store.Pool.QueryRow(t.Context(), `select count(distinct (payload->>'pass')::bigint) from events
		where type = $1 and (payload->>'pass')::bigint > $2`, model.StackLendingChangedEventType, before).Scan(&lending); err != nil {
		t.Fatal(err)
	}
	return issued() - before, lending
}

func TestFailedBotAllocationStillPostsTheWindowVerdict(t *testing.T) {
	t.Parallel()
	w := newBotWindow(t, mergebot.ModePrint)
	var logs logtest.Buffer
	w.h.Evaluator.Log = slog.New(slog.NewTextHandler(&logs, nil))
	forward := w.h.Evaluator.OnEvaluation
	called := 0
	w.h.Evaluator.OnEvaluation = func(ctx context.Context, repo string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
		called++
		if e.Judgement != 0 || !e.PassAt.IsZero() {
			t.Errorf("failed allocation was presented as valid: judgement=%d passAt=%v", e.Judgement, e.PassAt)
		}
		forward(ctx, repo, s, e)
	}
	// This sequence belongs only to this test's cloned database.
	if _, err := w.h.Store.Pool.Exec(t.Context(), `drop sequence merge_window_judgements`); err != nil {
		t.Fatal(err)
	}
	w.h.Pass()
	w.bot.Step(t.Context())
	if len(w.h.Posted()) == 0 {
		t.Fatal("the print-only bot's failed allocation suppressed the window's verdict")
	}
	if called != 1 {
		t.Fatalf("allocation failure delivered %d unnumbered evaluations; want 1", called)
	}
	if groups := w.groups(t); len(groups) != 0 {
		t.Fatalf("unnumbered evaluation recorded a group: %+v", groups)
	}
	if text := logs.String(); !strings.Contains(text, "judgement") {
		t.Fatalf("allocation failure was not logged: %s", text)
	}
}

func TestUnnumberedPassCannotReuseAnOlderLocalJudgement(t *testing.T) {
	t.Parallel()
	w := newBotWindow(t, mergebot.ModePrint)
	w.h.Pass()
	w.bot.Step(t.Context())
	if groups := w.groups(t); len(groups) != 1 {
		t.Fatalf("control: numbered pass recorded %+v", groups)
	}
	w.mu.Lock()
	w.failing = true
	w.mu.Unlock()
	if _, err := w.h.Store.Pool.Exec(t.Context(), `drop sequence merge_window_judgements`); err != nil {
		t.Fatal(err)
	}
	w.h.Evaluator.Build = "new pass without a bot judgement"
	w.h.Pass()
	w.bot.Step(t.Context())
	w.bot.Step(t.Context())
	if groups := w.groups(t); len(groups) != 1 {
		t.Fatalf("unnumbered pass or its recheck reused an old judgement: %+v", groups)
	}
}
