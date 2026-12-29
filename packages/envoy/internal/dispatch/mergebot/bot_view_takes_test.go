package mergebot_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// The bot's view keeps each WouldTake answer that read every fact (mergebot.TakeCache), so a pass
// that judges the repository again with nothing of #1 changed reads none of #1's results, and a
// change of #1's issue reads them again. An event of the issue's conversation (a comment) moves no input, so the window judges nothing. A view that keeps no
// answer reads #1's results at every judging pass; a revision that counts every event judges the
// repository at the comment.
func TestMergeBotViewReadsAPullRequestsResultsOnlyWhenTheirInputsMove(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	w := takesWindow(t)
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

func TestMergeBotViewRereadsCIWithTheSameIssueRevision(t *testing.T) {
	t.Parallel()
	r, evidence := ciGateStaging(t)
	r.b.Modes[stagingRepo] = mergebot.ModePrint
	view := mergebot.View{Bot: r.b, Store: r.s, Takes: new(mergebot.TakeCache)}
	ctx := t.Context()
	snapshot := r.readiness.Snapshot
	pr := snapshot.PullRequests[0]
	facts, err := view.Facts(ctx, snapshot)
	if err != nil {
		t.Fatalf("read the merge window's facts: %v", err)
	}
	revision := facts.Revisions[pr.Number]
	if revision == "" {
		t.Fatal("the merge window did not read the issue revision")
	}
	snapshot.Bot = facts
	if got := view.WouldTake(ctx, snapshot, pr); !got.Take || got.Unread != "" {
		t.Fatalf("with an available CI record at %s, WouldTake = %+v; want ready", pr.Head, got)
	}

	evidence.unavailable.Store(true)
	uncached := mergebot.View{Bot: r.b, Store: r.s}
	if got := uncached.WouldTake(ctx, snapshot, pr); got.Take || got.Unread == "" || !got.ResultsUnread || evidence.failures.Load() != 1 {
		t.Fatalf("control with the failed CI read: WouldTake = %+v, failed reads = %d; want an unread answer of the results",
			got, evidence.failures.Load())
	}
	current, err := view.Facts(ctx, snapshot)
	if err != nil {
		t.Fatalf("read the merge window's facts during the CI outage: %v", err)
	}
	if got := current.Revisions[pr.Number]; got != revision {
		t.Fatalf("the issue revision moved from %q to %q during a CI-only read failure", revision, got)
	}
	if got := view.WouldTake(ctx, snapshot, pr); got.Take || got.Unread == "" {
		t.Fatalf("WouldTake reused a ready answer at %s after the CI read failed with the same issue revision %q: %+v",
			pr.Head, revision, got)
	}
}

func TestMergeBotViewRereadsWhenADaemonStepFirstNamesThePullRequest(t *testing.T) {
	t.Parallel()
	w := takesWindow(t)
	pool := w.h.Store.Pool
	ctx := t.Context()
	step := workflowstore.StepWrite{
		ID: uuid.NewString(), Issue: "ACME-1", Task: new("build"), Place: new(1),
		Kind: new(workflowstore.StepKindStep), Role: new("implementer"), Generation: new(int64(1)),
		StartedAt: new(w.h.Clock.Now()),
	}
	daemon := model.Actor{Kind: "session", ID: "legion-daemon:ACME"}
	check := func(name string, wantChanges, wantReads int) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, _, err := workflowstore.PutStep(ctx, tx, step, daemon, w.h.Clock.Now()); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		var changes int
		if err := pool.QueryRow(ctx, `select count(*) from merge_window_dispatch_changes where issue=$1 and source_id=$2`,
			step.Issue, step.ID).Scan(&changes); err != nil {
			t.Fatal(err)
		}
		if changes != wantChanges {
			t.Errorf("%s queued %d issue changes; want %d", name, changes, wantChanges)
		}
		w.h.Pass()
		w.mu.Lock()
		reads := w.asked
		w.mu.Unlock()
		if reads != wantReads {
			t.Errorf("%s: the window read #1's issue %d times; want %d", name, reads, wantReads)
		}
	}

	w.h.Pass()
	w.requireHooked(t, "the first pass", 1)
	check("the daemon starts an unlinked step", 0, 1)
	step.PullRequest = &workflowstore.StepPullRequest{Repo: mergewindowtest.Repo, Number: 1}
	check("the daemon names #1", 1, 2)
	step.EndedAt, step.Result = new(w.h.Clock.Now()), new(workflowstore.ResultPassed)
	check("the daemon finishes the same linked step", 0, 2)
}

// The bot's view keeps no WouldTake answer that a check the listener's CI record cannot decide yet
// decided (IssueResults.RecordUndecided): the record's late facts change no input of the kept
// answer's digest, so a pass that judges the repository again with nothing of #1 changed reads #1's
// results again.
func TestMergeBotViewKeepsNoAnswerARecordGapDecided(t *testing.T) {
	t.Parallel()
	w := takesWindow(t)
	w.undecided = true
	w.h.Pass()
	w.requireHooked(t, "the first pass", 1)
	w.h.Evaluator.Build = "another release"
	w.h.Pass()
	w.requireHooked(t, "the pass of another release", 2)
	w.mu.Lock()
	reads := w.asked
	w.mu.Unlock()
	if reads != 2 {
		t.Fatalf("two judging passes over a record gap read #1's results %d times; want 2, none kept", reads)
	}
}

func takesWindow(t *testing.T) *botWindow {
	t.Helper()
	w := newBotWindow(t, mergebot.ModePrint)
	w.h.Evaluator.Bot = mergebot.View{Bot: w.bot, Store: w.store, Takes: new(mergebot.TakeCache)}
	attributor := delivery.NewAttributor()
	w.h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		return attributor.LoadEveryWindowSnapshot(ctx, w.h.Store.Pool, repo, now)
	}
	return w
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
