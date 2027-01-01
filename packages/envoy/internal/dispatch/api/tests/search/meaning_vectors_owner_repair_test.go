//go:build testhooks

package search_test

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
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

	usecases.MaintenancePassForTest(ctx, database.Pool)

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
	usecases.MaintenancePassForTest(ctx, database.Pool)
	var pending int
	if err := database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs`).Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("after one pass: queued owners = %d, error %v; want 1", pending, err)
	}
	usecases.MaintenancePassForTest(ctx, database.Pool)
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
	usecases.RunMaintenancePassForTest(t.Context(), clock.Real(), database.Pool, usecases.MaintenanceSweepInterval,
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
	usecases.MaintenancePassForTest(ctx, database.Pool)
	if left := testserver.SearchRecordsLeft(t, database); len(left) != 0 {
		t.Fatalf("other maintenance after unavailable statistics: search records %v", left)
	}
	var pending int
	if err := database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs where kind='issue' and owner_id='missing'`).Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("unavailable statistics: queued owners = %d, error %v; want 1", pending, err)
	}
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestMaintenancePassTellsAFailedOwnerBesideUnavailableStatisticsAsAnError(t *testing.T) {
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	apitest.SeedExec(t, database, "a project with two issues", `insert into projects (key, name, default_assignee) values ('MVFROM', 'From', 'alice')`)
	apitest.SeedExec(t, database, "the issues", `insert into issues (key, project_key, number, title, status, created_by, rank)
		select 'MVFROM-' || n, 'MVFROM', n, 'Issue', 'todo', '{"kind":"user","id":"alice"}', 'U' || n from generate_series(1, 2) n`)
	apitest.SeedExec(t, database, "their embeddings", `update embeddings set embedding = array_fill(0.01::real, array[1536])::vector, model = 'test', embedded_at = now() where kind = 'issue'`)
	apitest.SeedExec(t, database, "copies that the repair has to write", `delete from meaning_vectors`)
	apitest.SeedExec(t, database, "the queue of both", `with gone as (delete from meaning_vectors_owner_repairs)
		insert into meaning_vectors_owner_repairs (kind, owner_id, seen_at) select 'issue', 'MVFROM-' || n, clock_timestamp() from generate_series(1, 2) n`)
	apitest.SeedExec(t, database, "a copy that fails", `create function public.refuse_the_copy() returns trigger language plpgsql as $$ begin
			raise exception 'this vector cannot be copied';
		end $$;
		create trigger refuse_the_copy before insert on public.meaning_vectors for each row execute function public.refuse_the_copy()`)
	refused := apitest.NewHeldStatement(t, "insert into public.meaning_vectors as v")
	refused.Armed.Store(true)
	pool := storetest.Traced(t, database.Pool, refused, nil)
	logs := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		usecases.MaintenancePassForTest(ctx, pool)
	}()
	testwait.Receive(t, "the first owner's copy to fail", refused.Reached)
	hidden, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hidden.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := hidden.Exec(ctx, `set local track_activities = off`); err != nil {
		t.Skipf("cannot disable tracking to make the statistics unavailable: %v", err)
	}
	if _, err := hidden.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	refused.Let()
	testwait.Receive(t, "the maintenance pass", ended)
	var told []string
	for line := range strings.Lines(logs.String()) {
		if strings.Contains(line, "meaning vector owner repair failed") {
			told = append(told, line)
		}
	}
	if len(told) != 1 || !strings.Contains(told[0], "level=ERROR") || !strings.Contains(told[0], "issue/MVFROM-1") || !strings.Contains(told[0], "statistics unavailable") {
		t.Errorf("the pass tells of its repair %q, want one error that names the failed owner and the statistics", told)
	}
}
