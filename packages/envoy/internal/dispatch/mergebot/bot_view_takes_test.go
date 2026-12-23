package mergebot_test

import (
	"context"
	"sync"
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

func TestMergeBotViewRereadsWhenADaemonStepFirstNamesThePullRequest(t *testing.T) {
	t.Parallel()
	w := newBotWindow(t, mergebot.ModePrint)
	w.h.Evaluator.Bot = mergebot.View{Bot: w.bot, Store: w.store, Takes: new(mergebot.TakeCache)}
	attributor := delivery.NewAttributor()
	pool := w.h.Store.Pool
	w.h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		return attributor.LoadEveryWindowSnapshot(ctx, pool, repo, now)
	}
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
	w := newBotWindow(t, mergebot.ModePrint)
	w.undecided = true
	w.h.Evaluator.Bot = mergebot.View{Bot: w.bot, Store: w.store, Takes: new(mergebot.TakeCache)}
	attributor := delivery.NewAttributor()
	w.h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		return attributor.LoadEveryWindowSnapshot(ctx, w.h.Store.Pool, repo, now)
	}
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

func TestMergeBotViewReadsAgainOnceARecordItsReadFoldedIsWritten(t *testing.T) {
	t.Parallel()
	w := newBotWindow(t, mergebot.ModePrint)
	const merged = "acme.widgets.pr2.0000000000000000000000000000000000000002"
	w.records = []string{merged}
	revisions := &fakeRevisions{revisions: map[string]uint64{merged: 5}}
	w.h.Evaluator.Bot = mergebot.View{Bot: w.bot, Store: w.store, Takes: new(mergebot.TakeCache), Records: revisions}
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
	w.h.Pass()
	w.h.Evaluator.Build = "another release"
	w.h.Pass()
	if got := asked(); got != 1 {
		t.Fatalf("passes with no record written read #1's results %d times; want 1, the answer kept", got)
	}
	const unrelated = "acme.widgets.pr3.0000000000000000000000000000000000000003"
	revisions.set(unrelated, 7)
	w.h.Evaluator.Build = "another release after an unrelated record"
	w.h.Pass()
	if got := asked(); got != 1 {
		t.Fatalf("an unrelated record's write discarded the quiet answer: %d reads, want 1", got)
	}
	judged := w.hooked.Load()

	revisions.set(merged, 9)
	w.h.Pass()
	if w.hooked.Load() != judged+1 {
		t.Fatalf("the pass after the record's write judged the repository %d times; want once", w.hooked.Load()-judged)
	}
	if got := asked(); got != 2 {
		t.Fatalf("the pass after the record's write read #1's results %d times in all; want 2", got)
	}

	t.Run("write-during-read", func(t *testing.T) {
		w := newBotWindow(t, mergebot.ModePrint)
		w.records = []string{merged}
		revisions := &fakeRevisions{revisions: map[string]uint64{merged: 5}}
		w.h.Evaluator.Bot = mergebot.View{Bot: w.bot, Store: w.store, Takes: new(mergebot.TakeCache), Records: revisions}
		attributor := delivery.NewAttributor()
		w.h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
			return attributor.LoadEveryWindowSnapshot(ctx, w.h.Store.Pool, repo, now)
		}
		lower := w.h.Commit(w.h.Origin.SHA("main"), "the lower pull request edits p", map[string]string{"p.txt": "lower\n"})
		w.h.Issue("ACME-3", "ACME", 3, "N")
		w.h.OpenLinked(3, "ACME-3", lower, "b3", "main")
		w.h.GitHub.Edit(3, func(p *mergewindowtest.Pull) { p.Mergeable = "MERGEABLE" })
		w.h.Approve(3, lower)
		w.h.Settle(3, lower)
		w.h.Reconcile()
		read := w.bot.Results
		w.bot.Results = func(ctx context.Context, issue, head, repo, base string, number int) (mergebot.IssueResults, error) {
			if number != 1 {
				return mergebot.IssueResults{Read: true}, nil
			}
			result, err := read(ctx, issue, head, repo, base, number)
			w.mu.Lock()
			first := w.asked == 1
			if first {
				w.failing = true
			}
			w.mu.Unlock()
			if first {
				revisions.set(merged, 9)
			}
			return result, err
		}
		var verdict mergewindow.PullRequestVerdict
		w.h.Evaluator.OnEvaluation = func(ctx context.Context, repo string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
			for _, head := range e.Heads {
				for _, pr := range head.PullRequests {
					if pr.Number == 3 {
						verdict = pr
					}
				}
			}
			w.bot.OnEvaluation(ctx, repo, s, e)
		}
		w.h.Pass()
		if verdict.Number != 3 || verdict.Kind != mergewindow.Held {
			t.Fatalf("the passing answer left the lower pull request %+v; want held by #1", verdict)
		}
		w.h.Evaluator.Build = "another release forces a judging pass"
		w.h.Pass()
		w.mu.Lock()
		reads := w.asked
		w.mu.Unlock()
		if reads != 2 {
			t.Errorf("a folded record changed before the read returned: %d results reads, want 2 on the next judging pass", reads)
		}
		if verdict.Number != 3 || verdict.Kind != mergewindow.Free {
			t.Errorf("a failing folded record left the lower pull request %+v; want free, with #1 no longer holding by rank", verdict)
		}
	})

	t.Run("watch-gap", func(t *testing.T) {
		w := newBotWindow(t, mergebot.ModePrint)
		w.records = []string{merged}
		revisions := &fakeRevisions{revisions: map[string]uint64{merged: 5}}
		w.h.Evaluator.Bot = mergebot.View{Bot: w.bot, Store: w.store, Takes: new(mergebot.TakeCache), Records: revisions}
		attributor := delivery.NewAttributor()
		w.h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
			return attributor.LoadEveryWindowSnapshot(ctx, w.h.Store.Pool, repo, now)
		}
		w.h.Pass()
		revisions.mu.Lock()
		revisions.unwatched = true
		revisions.generation++
		revisions.mu.Unlock()
		w.h.Pass()
		var completed string
		var retryAt *time.Time
		if err := w.h.Store.Pool.QueryRow(t.Context(), `select completed, retry_at from merge_window_passes where repo=$1`, mergewindowtest.Repo).Scan(&completed, &retryAt); err != nil {
			t.Fatal(err)
		}
		if completed != "" || retryAt == nil {
			t.Fatalf("the unwatched record revisions certified a completed input: completed %q, retry at %v; want pending with a retry until the watch catches up", completed, retryAt)
		}
		retry := *retryAt
		judged := w.hooked.Load()
		w.h.Pass()
		if w.hooked.Load() != judged || !retry.After(w.h.Clock.Now()) {
			t.Errorf("the unwatched input retried before its bound: judgements %d -> %d, retry %s, now %s", judged, w.hooked.Load(), retry, w.h.Clock.Now())
		}
		w.mu.Lock()
		w.failing = true
		w.mu.Unlock()
		revisions.set(merged, 9)
		w.h.Pass()
		w.h.Clock.Advance(retry.Sub(w.h.Clock.Now()))
		w.h.Pass()
		if w.hooked.Load() != judged+1 {
			t.Errorf("the unwatched input was not judged again at its retry bound: %d -> %d", judged, w.hooked.Load())
		}
		revisions.mu.Lock()
		revisions.unwatched = false
		revisions.generation++
		revisions.mu.Unlock()
		w.h.Pass()
		w.mu.Lock()
		reads := w.asked
		w.mu.Unlock()
		if reads != 2 {
			t.Errorf("a record changed across a watch gap: %d results reads, want 2 after the watch catches up", reads)
		}
	})
}

// fakeRevisions is a watch of CI record revisions (mergebot.RecordRevisions) that a test sets.
type fakeRevisions struct {
	mu         sync.Mutex
	revisions  map[string]uint64
	generation uint64
	unwatched  bool
}

func (f *fakeRevisions) Revisions(keys []string) (map[string]uint64, uint64, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.unwatched {
		return nil, f.generation, false
	}
	if len(keys) == 0 {
		return nil, f.generation, true
	}
	got := make(map[string]uint64, len(keys))
	for _, key := range keys {
		got[key] = f.revisions[key]
	}
	return got, f.generation, true
}

func (f *fakeRevisions) set(key string, revision uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if revision > f.revisions[key] {
		f.revisions[key] = revision
		f.generation++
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
