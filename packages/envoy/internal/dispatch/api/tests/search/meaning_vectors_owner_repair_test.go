//go:build testhooks

package search_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMaintenancePassRepairsMeaningVectorOwner(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	apitest.SeedExec(t, database, "source and destination projects", `insert into projects (key, name, default_assignee) values ('MVFROM', 'From', 'alice'), ('MVTO', 'To', 'alice')`)
	apitest.SeedExec(t, database, "source issue", `insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('MVFROM-1', 'MVFROM', 1, 'Issue', 'todo', '{"kind":"user","id":"alice"}', 'U')`)
	apitest.SeedExec(t, database, "issue embedding", `insert into embeddings (kind, id, text_snapshot, content_hash, embedding, model, embedded_at)
		values ('issue', 'MVFROM-1', 'test', 'v1', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now())
		on conflict (kind,id) do update set embedding=excluded.embedding, model=excluded.model, embedded_at=excluded.embedded_at`)
	apitest.SeedExec(t, database, "clear creation repair", `delete from meaning_vectors_owner_repairs`)
	apitest.SeedExec(t, database, "turn off the key-prefix guard, which refuses the move of an issue's project under its old key", `alter table issues disable trigger issues_key_has_project_prefix`)
	apitest.SeedExec(t, database, "move issue", `update issues set project_key='MVTO' where key='MVFROM-1'`)
	var oldRows, pending int
	if err := database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where project_key='MVFROM' and kind='issue' and id='MVFROM-1'`).Scan(&oldRows); err != nil || oldRows != 1 {
		t.Fatalf("control: stale vectors = %d, error %v; want 1", oldRows, err)
	}
	if err := database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs where kind='issue' and owner_id='MVFROM-1'`).Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("control: queued owners = %d, error %v; want 1", pending, err)
	}

	api.MaintenancePassForTest(ctx, database.Pool)

	var newRows int
	if err := database.Pool.QueryRow(ctx, `select count(*) filter (where project_key='MVFROM'), count(*) filter (where project_key='MVTO') from meaning_vectors where kind='issue' and id='MVFROM-1'`).Scan(&oldRows, &newRows); err != nil || oldRows != 0 || newRows != 1 {
		t.Fatalf("after maintenance: old vectors = %d, new vectors = %d, error %v; want 0, 1", oldRows, newRows, err)
	}
	if err := database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs where kind='issue' and owner_id='MVFROM-1'`).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("after maintenance: queued owners = %d, error %v; want 0", pending, err)
	}
}

func TestMaintenancePassBoundsMeaningVectorOwnerRepair(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	apitest.SeedExec(t, database, "101 queued owners", `insert into meaning_vectors_owner_repairs (kind, owner_id)
		select 'issue', 'missing-' || n from generate_series(1, 101) n`)
	api.MaintenancePassForTest(ctx, database.Pool)
	var pending int
	if err := database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs`).Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("after one pass: queued owners = %d, error %v; want 1", pending, err)
	}
	api.MaintenancePassForTest(ctx, database.Pool)
	if err := database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs`).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("after two passes: queued owners = %d, error %v; want 0", pending, err)
	}
}

func TestMaintenancePassContinuesAfterMeaningVectorRepairFailure(t *testing.T) {
	t.Parallel()
	_, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	records := apitest.SeedSearchRecords(t, database, apitest.SeededSearchRecord{CallerID: "alice"})
	apitest.AgeSearchRecord(t, database, records[0], "90 days 1 second")
	apitest.SeedExec(t, database, "make repair queue unavailable", `alter table meaning_vectors_owner_repairs rename to meaning_vectors_owner_repairs_unavailable`)
	checkedMembership := false
	api.RunMaintenancePassForTest(t.Context(), clock.Real(), database.Pool, api.MaintenanceSweepInterval,
		func(context.Context) { checkedMembership = true })
	if left := testserver.SearchRecordsLeft(t, database); len(left) != 0 {
		t.Fatalf("search sweep did not run after repair failed: %v", left)
	}
	if !checkedMembership {
		t.Fatal("membership checks did not run after repair failed")
	}
}

func TestMaintenancePassWarnsWhenRepairStatisticsAreUnavailable(t *testing.T) {
	t.Parallel()
	_, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	ctx := context.Background()
	apitest.SeedExec(t, database, "queued owner", `insert into meaning_vectors_owner_repairs(kind, owner_id, seen_at) values ('issue', 'missing', clock_timestamp()-interval '1 minute')`)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local track_activities = off`); err != nil {
		t.Skipf("cannot disable tracking for control: %v", err)
	}
	if _, err := tx.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	records := apitest.SeedSearchRecords(t, database, apitest.SeededSearchRecord{CallerID: "alice"})
	apitest.AgeSearchRecord(t, database, records[0], "90 days 1 second")
	api.MaintenancePassForTest(ctx, database.Pool)
	if left := testserver.SearchRecordsLeft(t, database); len(left) != 0 {
		t.Fatalf("other maintenance after unavailable statistics: search records %v", left)
	}
	var pending int
	if err := database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs where kind='issue' and owner_id='missing'`).Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("unavailable statistics: queued owners = %d, error %v; want 1", pending, err)
	}
}
