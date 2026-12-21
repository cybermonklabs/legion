package mergebot_test

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// claimTakesWindow is botWindow (newBotWindow) whose evaluator keeps WouldTake's answers
// (mergebot.TakeCache) and loads the snapshot the merge bot judges, by explicit claims; asked
// answers how many times the bot has read #1's issue results.
func claimTakesWindow(t *testing.T) (*botWindow, func() int) {
	t.Helper()
	w := newBotWindow(t, mergebot.ModePrint)
	w.h.Evaluator.Bot = mergebot.View{Bot: w.bot, Store: w.store, Takes: new(mergebot.TakeCache)}
	attributor := delivery.NewAttributor()
	w.h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		return attributor.LoadEveryWindowSnapshot(ctx, w.h.Store.Pool, repo, now)
	}
	return w, func() int {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.asked
	}
}

// A body claim of ACME-1 by another open pull request, #2 on ACME-1's part branch, changes the
// open heads the gate places for ACME-1, so the window does not keep #1's WouldTake answer across
// it: the claim changes from none to ACME-1 at the same head, and the next pass reads #1's issue
// results again.
func TestTheBotsKeptAnswerMovesWithAnotherPullRequestsClaim(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	w, asked := claimTakesWindow(t)
	head2 := w.h.Commit(w.h.Origin.SHA("main"), "q edits q", map[string]string{"q.txt": "q\n"})
	w.h.Open(2, "", head2, "legion/ACME-1-p1", "main")
	if tag := w.h.Exec(`insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
		select repo, number, head_sha, event_at, '', true from pull_request_heads where repo = $1 and number = 2`, mergewindowtest.Repo); tag.RowsAffected() != 1 {
		t.Fatalf("setup: wrote %d claim rows for #2, want 1", tag.RowsAffected())
	}
	w.h.ReadGitHubSweep()
	w.h.Pass()
	w.requireHooked(t, "the first pass", 1)
	before := asked()
	if before != 1 {
		t.Fatalf("setup: the first pass read #1's results %d times; want 1", before)
	}
	w.h.Exec(`update merge_bot_pull_request_claims set body_issue_key = 'ACME-1' where repo = $1 and number = 2`, mergewindowtest.Repo)
	w.h.Pass()
	w.requireHooked(t, "the pass after #2's claim", 2)
	if got := asked(); got == before {
		t.Fatalf("#2's new claim of ACME-1 left #1's kept WouldTake answer standing: %d results reads of #1, want a new read", got)
	}
}

// A claim that goes stale at the same key changes the gate's placement too: #3's broad attribution
// names ACME-1 and its current claim names none, so the gate leaves #3 out of ACME-1's placement.
// A head write that carries no claim leaves the claim unread, and the gate then keeps #3 as a
// possible part, so the next pass reads #1's issue results again.
func TestTheBotsKeptAnswerMovesWhenAnotherClaimGoesStale(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	w, asked := claimTakesWindow(t)
	head3 := w.h.Commit(w.h.Origin.SHA("main"), "r edits r", map[string]string{"r.txt": "r\n"})
	w.h.Open(3, "ACME-1", head3, "legion/ACME-1-p1", "main")
	if tag := w.h.Exec(`insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
		select repo, number, head_sha, event_at, '', true from pull_request_heads where repo = $1 and number = 3`, mergewindowtest.Repo); tag.RowsAffected() != 1 {
		t.Fatalf("setup: wrote %d claim rows for #3, want 1", tag.RowsAffected())
	}
	w.h.ReadGitHubSweep()
	w.h.Pass()
	w.requireHooked(t, "the first pass", 1)
	before := asked()
	if before != 1 {
		t.Fatalf("setup: the first pass read #1's results %d times; want 1", before)
	}
	w.h.Exec(`update pull_request_heads set event_at = clock_timestamp() where repo = $1 and number = 3`, mergewindowtest.Repo)
	w.h.Pass()
	w.requireHooked(t, "the pass after #3's claim went stale", 2)
	if got := asked(); got == before {
		t.Fatalf("#3's stale claim left #1's kept WouldTake answer standing: %d results reads of #1, want a new read", got)
	}
}
