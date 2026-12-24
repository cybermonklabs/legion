package mergebot_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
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

func TestMergeBotViewDoesNotKeepAPassAfterTheSkippedRunChanges(t *testing.T) {
	t.Parallel()
	w := newBotWindow(t, mergebot.ModePrint)
	ctx, pool := t.Context(), w.h.Store.Pool
	const repo, job = mergewindowtest.Repo, "optional"
	if err := cievents.SetServing(ctx, pool, 1, false); err != nil {
		t.Fatal(err)
	}
	w.h.RequireChecks(mergebot.CIOKCheck)
	const verifiedID = 42
	w.bot.Results = func(ctx context.Context, _, _, _, _ string, _ int) (mergebot.IssueResults, error) {
		result := mergebot.IssueResults{Read: true}
		if mergebot.LegacySnapshotChecks(ctx).SkippedRunIDs[job] != verifiedID {
			result.Failing = []string{"c-ready"}
		}
		return result, nil
	}
	view := mergebot.View{Bot: w.bot, Store: w.store, Takes: new(mergebot.TakeCache)}
	w.h.Evaluator.Bot = view
	attributor := delivery.NewAttributor()
	w.h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		return attributor.LoadEveryWindowSnapshot(ctx, pool, repo, now)
	}
	snapshotAt := func(id uint64) mergewindow.Snapshot {
		t.Helper()
		payload := fmt.Sprintf(`{"kind":"checks","repo":%q,"number":"1","sha":%q,"check_runs":[
			{"name":"ci-ok","id":41,"conclusion":"success","app_id":%d},
			{"name":%q,"id":%d,"conclusion":"skipped","app_id":%d}]}`, repo, w.head, actionsApp, job, id, actionsApp)
		if wrote, err := delivery.RecordWindowEnvelope(ctx, pool, []string{repo}, payload); err != nil || !wrote {
			t.Fatalf("record skipped run %d: wrote=%t, err=%v", id, wrote, err)
		}
		s, err := w.h.Evaluator.Load(ctx, repo, w.h.Clock.Now())
		if err != nil || len(s.PullRequests) != 1 {
			t.Fatalf("snapshot for skipped run %d: %v, pull requests=%+v", id, err, s.PullRequests)
		}
		pr := s.PullRequests[0]
		if pr.EventCIEvidence || pr.SkippedRunIDs[job] != id {
			t.Fatalf("snapshot for skipped run %d: event=%t, skipped=%v", id, pr.EventCIEvidence, pr.SkippedRunIDs)
		}
		s.Bot, err = view.Facts(ctx, s)
		if err != nil || s.Bot == nil || s.Bot.Revisions[1] == "" {
			t.Fatalf("read the issue's revision for skipped run %d: %v, facts=%+v", id, err, s.Bot)
		}
		return s
	}

	first := snapshotAt(verifiedID)
	if take, unread := view.WouldTake(ctx, first, first.PullRequests[0]); !take || unread != "" {
		t.Fatalf("with the verified skipped run, would take=%t, unread=%q", take, unread)
	}
	w.h.Pass()
	w.h.Pass()
	w.requireHooked(t, "the pass with no input change", 1)

	next := snapshotAt(verifiedID + 1)
	if next.Bot.Revisions[1] != first.Bot.Revisions[1] {
		t.Fatal("changing only the skipped run also changed the issue's revision")
	}
	w.h.Pass()
	if got := w.hooked.Load(); got != 2 {
		t.Errorf("the new skipped run left the window at %d judgements; want 2", got)
	}
	if take, unread := view.WouldTake(ctx, next, next.PullRequests[0]); take || unread != "" {
		t.Errorf("with an unverified skipped run, would take=%t, unread=%q; want refusal", take, unread)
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

// appendEvent appends an event of kind to issue's events, as a write of it does.
func appendEvent(t *testing.T, w *botWindow, issue, kind string) {
	t.Helper()
	if _, err := w.h.Store.Pool.Exec(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify)
		values ($1, (select coalesce(max(seq), 0) + 1 from events where issue_key = $1), $2, '{"kind":"system","id":"bot-view-test"}', jsonb_build_object('issue', $1::text), false)`,
		issue, kind); err != nil {
		t.Fatalf("append %s to %s: %v", kind, issue, err)
	}
}
