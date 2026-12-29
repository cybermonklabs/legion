package cievents

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestABatchLocksTheMergeGroupsAndStagingsOfItsCIRowsBeforeItWritesThem: a commit that lands changes the group behind it and
// then the CI rows of that group. A batch that held such a row before it took the group would deadlock with that.
func TestABatchLocksTheMergeGroupsAndStagingsOfItsCIRowsBeforeItWritesThem(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	queued, staged := newTestRun(9801), newTestRun(9802)
	const unnamed = "unnamed"
	w.exec(`insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) select $1, sha, '', '' from unnest(array[$2, $3]) made(sha)`,
		testRepo, queued.sha, unnamed)
	w.exec(`insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, sha, ended_at)
		select $1, gen_random_uuid(), gen_random_uuid(), 'base', '[]', '[]', sha, now() from unnest(array[$2, $3]) made(sha)`,
		testRepo, staged.sha, unnamed)
	requireLocked := func(when string, want []string) {
		t.Helper()
		var locked []string
		if err := w.pool.QueryRow(t.Context(), `with free_groups as materialized (
				select head_sha from merge_window_merge_groups for update skip locked
			), free_stagings as materialized (
				select sha from merge_bot_stagings for update skip locked
			)
			select array(select head_sha from merge_window_merge_groups where head_sha not in (select head_sha from free_groups) order by 1)
				|| array(select sha from merge_bot_stagings where sha not in (select sha from free_stagings) order by 1)`).Scan(&locked); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(locked, want) {
			t.Errorf("%s the batch locks the groups and stagings of %v, want %v", when, locked, want)
		}
	}
	raws := []Raw{rawOf(t, delivery(t, recorded(t, "completed", queued, nil), 10)), rawOf(t, delivery(t, recorded(t, "completed", staged, nil), 11))}
	tx, err := w.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	requireLocked("before it begins", nil)
	if err := lockBatch(t.Context(), tx, Default(), []decoded{decodeRaw(raws[0]), decodeRaw(raws[1])}); err != nil {
		t.Fatalf("lock the batch: %v", err)
	}
	requireLocked("before its first CI row", []string{queued.sha, staged.sha})
	if _, err := ApplyBatch(t.Context(), tx, Default(), raws); err != nil {
		t.Fatalf("apply the batch: %v", err)
	}
	requireLocked("once its CI rows are written", []string{queued.sha, staged.sha})
}

// TestABatchLocksAMergeGroupBeforeTheOneThatStandsOnIt: a commit that lands changes the group behind it, then the group behind
// that. The last one was stored first and its commit sorts first, so a batch with CI rows of both that went by either would
// deadlock with that.
func TestABatchLocksAMergeGroupBeforeTheOneThatStandsOnIt(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	behind, front := newTestRun(9811), newTestRun(9812)
	w.exec(`insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha, received_at)
		values ($1, $2, '', 'landed', now()), ($1, $3, '', $2, now() - interval '1 minute')`, testRepo, front.sha, behind.sha)
	begin := func() (pgx.Tx, uint32) {
		t.Helper()
		tx, err := w.pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		var pid uint32
		if err := tx.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return tx, pid
	}
	landing, landingPID := begin()
	if _, err := landing.Exec(t.Context(), `select from merge_window_merge_groups where head_sha = $1 for update`, front.sha); err != nil {
		t.Fatal(err)
	}
	batch, batchPID := begin()
	locked := make(chan error, 1)
	rows := []decoded{decodeRaw(rawOf(t, delivery(t, recorded(t, "completed", behind, nil), 10))), decodeRaw(rawOf(t, delivery(t, recorded(t, "completed", front, nil), 11)))}
	go func() { locked <- lockBatch(testwait.Context(t), batch, Default(), rows) }()
	if err, ended := storetest.WaitForQueuedBehindBackend(t, &store.Store{Pool: w.pool}, landingPID, batchPID, locked); ended {
		t.Fatalf("the batch does not wait for the group that the landing holds: %v", err)
	}
	var free int
	if err := w.pool.QueryRow(t.Context(), `select count(*) from (select from merge_window_merge_groups where head_sha = $1 for update skip locked) held`, behind.sha).Scan(&free); err != nil {
		t.Fatal(err)
	}
	if free != 1 {
		t.Error("the batch holds the group behind while it waits for the one in front, which the landing takes in the other order")
	}
	if err := landing.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the batch's locks once the landing has ended", locked); err != nil {
		t.Fatal(err)
	}
}
