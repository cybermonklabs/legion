package refs

import (
	"context"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

func TestWindowMembershipSeedResumesCommittedPagesAndLeavesBehindCursorWritesToOrdinaryWork(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		createReferenceProject(t, tx, "CORE")
		createReferenceIssue(t, tx, "CORE-1", "CORE")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	const first = "80000000-0000-4000-8000-000000000001"
	const second = "90000000-0000-4000-8000-000000000001"
	write := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	write(`insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1, 'CORE', 'one', 'One', 'doc', '{"kind":"user","id":"alice"}'),
		($2, 'CORE', 'two', 'Two', 'doc', '{"kind":"user","id":"alice"}'),
		('a0000000-0000-4000-8000-000000000001', 'CORE', 'no-version', 'No version', 'doc', '{"kind":"user","id":"alice"}')`, first, second)
	write(`insert into artifact_versions (artifact_id, number, markdown) values ($1, 1, 'One.'), ($2, 1, 'Two.')`, first, second)
	if _, err := SeedWindowMembershipBatch(ctx, database.Pool, 0); err == nil {
		t.Fatal("zero page size accepted")
	}
	if _, err := SeedWindowMembershipBatch(ctx, database.Pool, 1); err == nil {
		t.Fatal("seed ran before writer drain")
	}
	var barrier WindowMembershipBarrier
	var logs logtest.Buffer
	waits := func(when string, want int) {
		t.Helper()
		if got := strings.Count(logs.String(), "repair waits for the transactions"); got != want {
			t.Fatalf("%s: the wait is logged %d times, want %d: %s", when, got, want, logs.String())
		}
	}
	drain := func(when string, want bool) {
		t.Helper()
		drained, err := DrainWindowMembershipWriters(ctx, database.Pool, &barrier, slog.New(slog.NewTextHandler(&logs, nil)))
		var recorded bool
		if readErr := database.Pool.QueryRow(ctx, `select writers_drained_at is not null
			from embedding_window_membership_repair where id`).Scan(&recorded); readErr != nil {
			t.Fatal(readErr)
		}
		if err != nil || drained != want || recorded != want {
			t.Fatalf("%s: drained %t, recorded %t, %v; want %t", when, drained, recorded, err, want)
		}
	}
	drain("before search upkeep is active", false)
	write(`update search_upkeep_state set marking = true, activated_at = now(), ages_filled_at = now() where id`)
	writer, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx)
	if _, err := writer.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	build, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer build.Rollback(ctx)
	if _, err := build.Exec(ctx, `select set_config('application_name', $1, true), pg_advisory_xact_lock_shared($2)`,
		store.IndexBuildApplication, store.MeaningGraphBuildsKey); err != nil {
		t.Fatal(err)
	}
	drain("beside an earlier transaction", false)
	drain("once more beside the earlier transaction", false)
	waits("after two tries", 1)
	if !strings.Contains(logs.String(), " transactions=1") {
		t.Fatalf("the logged wait names another number of transactions than one: %s", logs.String())
	}
	barrier = WindowMembershipBarrier{}
	drain("after a restart beside the earlier transaction", false)
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	drain("after the earlier transaction, beside an open graph build", true)
	barrier = WindowMembershipBarrier{}
	drain("after a restart that follows the drain", true)
	waits("after one restart during the wait", 2)
	batch, err := SeedWindowMembershipBatch(ctx, database.Pool, 1)
	if err != nil || batch.Read != 1 || batch.Seeded {
		t.Fatalf("first page: %+v, %v", batch, err)
	}
	var after string
	if err := database.Pool.QueryRow(ctx, `select after_id::text from embedding_window_membership_repair where id`).Scan(&after); err != nil || after != first {
		t.Fatalf("committed cursor = %s, %v", after, err)
	}
	if done, err := CompleteWindowMembership(ctx, database.Pool); err != nil || done {
		t.Fatalf("partial seed completed: %t, %v", done, err)
	}
	write(`insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ('10000000-0000-4000-8000-000000000001', 'CORE', 'later-behind', 'Later', 'doc', '{"kind":"user","id":"alice"}')`)
	write(`insert into artifact_versions (artifact_id, number, markdown)
		values ('10000000-0000-4000-8000-000000000001', 1, 'Written behind the cursor.')`)
	for {
		batch, err := SeedWindowMembershipBatch(ctx, database.Pool, 1)
		if err != nil {
			t.Fatal(err)
		}
		if batch.Seeded {
			break
		}
	}
	ids, err := WindowMembershipOwners(ctx, database.Pool, "document", "", 10)
	if err != nil || !reflect.DeepEqual(ids, []string{first, second}) {
		t.Fatalf("resumed debt = %v, %v", ids, err)
	}
	var ordinarilyOwed bool
	if err := database.Pool.QueryRow(ctx, `select version is null and windows_owed_at is not null
		from document_block_versions where artifact_id = '10000000-0000-4000-8000-000000000001'`).Scan(&ordinarilyOwed); err != nil || !ordinarilyOwed {
		t.Fatalf("behind-cursor version lost ordinary work: %t, %v", ordinarilyOwed, err)
	}
	for _, id := range ids {
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if err := SettleWindowMembership(ctx, tx, "document", id); err != nil {
				return err
			}
			return context.Canceled
		}); err != context.Canceled {
			t.Fatal(err)
		}
	}
	if got, err := WindowMembershipOwners(ctx, database.Pool, "document", "", 10); err != nil || !reflect.DeepEqual(got, ids) {
		t.Fatalf("rollback lost debt: %v, %v", got, err)
	}
	if err := RefuseWindowMembership(ctx, database.Pool, "document", first, "it cannot be repaired"); err != nil {
		t.Fatal(err)
	}
	if got, err := WindowMembershipOwners(ctx, database.Pool, "document", "", 10); err != nil || !reflect.DeepEqual(got, []string{second}) {
		t.Fatalf("owners still to be tried = %v, %v, want the one without a reason", got, err)
	}
	if done, err := CompleteWindowMembership(ctx, database.Pool); err != nil || done {
		t.Fatalf("complete with an owner that has no reason: %t, %v", done, err)
	}
	if err := RefuseWindowMembership(ctx, database.Pool, "document", second, "it cannot be repaired"); err != nil {
		t.Fatal(err)
	}
	if done, err := CompleteWindowMembership(ctx, database.Pool); err != nil || !done {
		t.Fatalf("not complete with a reason for each owner: %t, %v", done, err)
	}
}
