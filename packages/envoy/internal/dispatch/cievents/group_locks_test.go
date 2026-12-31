package cievents

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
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

// TestABatchLocksMergeGroupsInTheOrderOfTheirWriters holds one group as a writer does, and has a batch with CI rows of that
// one and of another wait for it. The writer takes the other group next, so the batch may not hold that one while it waits.
func TestABatchLocksMergeGroupsInTheOrderOfTheirWriters(t *testing.T) {
	t.Parallel()
	first, next, failed := newTestRun(9812), newTestRun(9811), newTestRun(9813)
	for _, row := range []struct {
		name, groups string
	}{
		{"a commit lands, which changes the group behind it and then the one behind that", `
			($1, $2, '', 'landed', now()), ($1, $3, '', $2, now() - interval '1 minute')`},
		{"a pull request with a group in the old queue and one in the queue formed after a failure", `
			($1, $4, '', 'landed', now() - interval '3 minutes'), ($1, $2, '', $4, now() - interval '2 minutes'), ($1, $3, '', 'landed', now())`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.exec(`with named as (select $4::text) insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha, received_at) values `+row.groups,
				testRepo, first.sha, next.sha, failed.sha)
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
			writer, writerPID := begin()
			if _, err := writer.Exec(t.Context(), `select from merge_window_merge_groups where head_sha = $1 for update`, first.sha); err != nil {
				t.Fatal(err)
			}
			batch, batchPID := begin()
			locked := make(chan error, 1)
			rows := []decoded{decodeRaw(rawOf(t, delivery(t, recorded(t, "completed", next, nil), 10))), decodeRaw(rawOf(t, delivery(t, recorded(t, "completed", first, nil), 11)))}
			go func() { locked <- lockBatch(testwait.Context(t), batch, Default(), rows) }()
			if err, ended := storetest.WaitForQueuedBehindBackend(t, &store.Store{Pool: w.pool}, writerPID, batchPID, locked); ended {
				t.Fatalf("the batch does not wait for the group that the writer holds: %v", err)
			}
			var free int
			if err := w.pool.QueryRow(t.Context(), `select count(*) from (select from merge_window_merge_groups where head_sha = $1 for update skip locked) held`, next.sha).Scan(&free); err != nil {
				t.Fatal(err)
			}
			if free != 1 {
				t.Error("the batch holds the group that the writer takes next while it waits for the one that the writer holds")
			}
			if err := writer.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the batch's locks once the writer has ended", locked); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestABatchTakesTheRowsOfEachKindInTheStoresOrder: a stamp takes the rows of several CI tables in the order of their
// LockOrder, so a batch that locks them has to take them in that one too.
func TestABatchTakesTheRowsOfEachKindInTheStoresOrder(t *testing.T) {
	t.Parallel()
	byKind := map[string][]Message{"another kind": nil}
	for kind, table := range lockedTables {
		if store.RowSecurityClasses[table].LockOrder == 0 {
			t.Errorf("%s has no place in the store's lock order", table)
		}
		byKind[kind] = nil
	}
	want := []string{contracts.GithubWorkflowRun, contracts.GithubCheckRun, contracts.GithubCheckSuite, contracts.GithubStatusKind, contracts.GithubWorkflowJob, "another kind"}
	if kinds := batchLockKinds(byKind); !slices.Equal(kinds, want) {
		t.Errorf("a batch locks %q, want %q", kinds, want)
	}
}
