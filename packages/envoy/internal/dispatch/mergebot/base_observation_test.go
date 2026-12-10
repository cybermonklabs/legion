package mergebot_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func TestMergeBotReadySurvivesMainMovingAfterThePullRequestPush(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	w := newBotWindow(t, mergebot.ModePrint)
	base := w.h.Origin.SHA("main")

	nextBase := w.h.Commit(base, "main adds an unrelated file", map[string]string{"base-advance.txt": "main\n"})
	w.h.PushMain(base, nextBase)
	w.h.Reconcile()
	w.h.Pass()
	w.bot.Step(t.Context())
	groups := w.groups(t)
	if len(groups) != 1 || !slices.Equal(botMembers(groups[0]), []int{1}) || groups[0].BaseSHA != nextBase || len(groups[0].LeftOut) != 0 {
		t.Fatalf("after main moved, groups = %+v; want ready #1 on current main, %s", groups, nextBase)
	}

	// The pushed head is judged independently after main moved.
	nextHead := w.h.Commit(w.head, "push another change to the pull request", map[string]string{"p.txt": "p2\n"})
	w.h.Push(1, nextHead)
	w.h.Approve(1, nextHead)
	w.h.Settle(1, nextHead)
	w.h.Reconcile()
	w.h.Pass()
	w.bot.Step(t.Context())
	groups = w.groups(t)
	if last := groups[len(groups)-1]; len(last.Members) != 1 || last.Members[0].Number != 1 || last.Members[0].Head != nextHead || len(last.LeftOut) != 0 {
		t.Fatalf("after the pull request was pushed, last group = %+v; want ready #1 at %s", last, nextHead)
	}
}

func TestMergeBotRequiresAMergeableReadSinceProcessStart(t *testing.T) {
	t.Parallel()
	w := newBotWindow(t, mergebot.ModePrint)
	var initialRead time.Time
	var pairHead, pairBase string
	if err := w.h.Store.Pool.QueryRow(t.Context(), `
		select mergeable_head, mergeable_base_ref, mergeable_read_at
		from pull_request_window_facts where repo = $1 and number = 1`, mergewindowtest.Repo).
		Scan(&pairHead, &pairBase, &initialRead); err != nil {
		t.Fatal(err)
	}
	if pairHead != w.head || pairBase != "main" || initialRead.IsZero() {
		t.Fatalf("new-binary control did not record H/R and its read time: %s/%s at %v", pairHead, pairBase, initialRead)
	}
	// The old statement knows only the conflicting pair. UNKNOWN preserves it and does not
	// mention either the affirmative pair or the new read-time column.
	w.h.Exec(`
		with stamp as materialized (select clock_timestamp() as at)
		update pull_request_window_facts
		set updated_at = stamp.at,
			approval_history_at = case when approval_history_at = updated_at then stamp.at else approval_history_at end,
			conflicting_head = case $2::text when 'CONFLICTING' then head_sha when 'MERGEABLE' then null else conflicting_head end,
			conflicting_base_ref = case $2::text when 'CONFLICTING' then stack_base when 'MERGEABLE' then null else conflicting_base_ref end
		from stamp where repo = $1 and number = 1`, mergewindowtest.Repo, "UNKNOWN")
	var started time.Time
	if err := w.h.Store.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&started); err != nil {
		t.Fatal(err)
	}
	attributor := delivery.NewAttributor(refs.Renames{}).WithMergeWindow([]string{mergewindowtest.Repo}).WithMergeableReadSince(started)
	w.h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		return attributor.LoadWindowSnapshot(ctx, w.h.Store.Pool, repo, now)
	}
	// This unrelated current-binary write carries existing approval evidence but reads no
	// mergeability. Its row-wide updated_at must not promote the stale affirmative pair.
	w.h.Exec(`
		with stamp as materialized (select clock_timestamp() as at)
		update pull_request_window_facts
		set cross_repository = false, updated_at = stamp.at,
			approval_history_at = case when approval_history_at = updated_at then stamp.at else approval_history_at end
		from stamp where repo = $1 and number = 1`, mergewindowtest.Repo)
	var updated, stillRead time.Time
	if err := w.h.Store.Pool.QueryRow(t.Context(), `
		select updated_at, mergeable_read_at, mergeable_head, mergeable_base_ref
		from pull_request_window_facts where repo = $1 and number = 1`, mergewindowtest.Repo).
		Scan(&updated, &stillRead, &pairHead, &pairBase); err != nil {
		t.Fatal(err)
	}
	if !initialRead.Before(started) || !updated.After(started) || !stillRead.Equal(initialRead) || pairHead != w.head || pairBase != "main" {
		t.Fatalf("rolling-write control failed: initial=%v start=%v row=%v read=%v pair=%s/%s",
			initialRead, started, updated, stillRead, pairHead, pairBase)
	}
	w.h.Pass()
	w.bot.Step(t.Context())
	groups := w.groups(t)
	if len(groups) != 1 || len(groups[0].Members) != 0 || len(groups[0].LeftOut) != 1 ||
		groups[0].LeftOut[0].Number != 1 || groups[0].LeftOut[0].Reason != mergebot.LeftOutNotMergeable {
		t.Fatalf("stale affirmative pair was admitted after an unrelated write: %+v", groups)
	}
	refresh := delivery.NewWindowReconcile(w.h.Store.Pool, w.h.GitHubClient(), w.h.CI, []string{mergewindowtest.Repo}, nil).
		WithMergeableReadSince(started)
	if err := refresh.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	w.h.Pass()
	w.bot.Step(t.Context())
	groups = w.groups(t)
	last := groups[len(groups)-1]
	if !slices.Equal(botMembers(last), []int{1}) || len(last.LeftOut) != 0 {
		t.Fatalf("fresh new-binary mergeability read did not restore H: %+v", last)
	}
}
