package store

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestOnlyGraphBuildsGetSizedMemoryOrWorkers(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	base := withoutSearchIndexes(t)
	requireSuperuser(t, base)
	var database string
	if err := base.Pool.QueryRow(ctx, `select current_database()`).Scan(&database); err != nil {
		t.Fatal(err)
	}
	if _, err := base.Pool.Exec(ctx, fmt.Sprintf(`alter database %[1]s set maintenance_work_mem = '7MB';
		alter database %[1]s set max_parallel_maintenance_workers = 3`, pgx.Identifier{database}.Sanitize())); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, base.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store with the database's settings: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the reopened store's pool to come back", s.Pool.Close)
	})
	var memory, workers string
	if err := s.Pool.QueryRow(ctx, `select current_setting('maintenance_work_mem'), current_setting('max_parallel_maintenance_workers')`).Scan(&memory, &workers); err != nil || memory != "7MB" || workers != "3" {
		t.Fatalf("control: a session starts at maintenance_work_mem %q and %q workers (%v), want 7MB and 3", memory, workers, err)
	}
	execFixture(t, ctx, s, "refuse a build outside its settings or memory budget", `
		create table expected_graph_builds (index_name text primary key, memory bigint, workers integer);
		create table graph_build_budget (memory bigint);
		create function check_build_settings() returns event_trigger language plpgsql as $fn$
		declare
			expected expected_graph_builds%rowtype;
			in_flight bigint;
			budget bigint;
		begin
			select * into expected from expected_graph_builds
			where position(quote_ident(index_name) in current_query()) > 0;
			if not found then
				if exists (select from expected_graph_builds) then
					raise exception 'graph build has no expected settings';
				end if;
				if pg_size_bytes(current_setting('maintenance_work_mem')) < 1073741824 then
					raise exception 'search index build ran under maintenance_work_mem %', current_setting('maintenance_work_mem');
				end if;
				if current_setting('max_parallel_maintenance_workers')::integer <> 0 then
					raise exception 'search index build ran with % parallel maintenance workers', current_setting('max_parallel_maintenance_workers');
				end if;
				return;
			end if;
			if pg_size_bytes(current_setting('maintenance_work_mem')) <> expected.memory
				or current_setting('max_parallel_maintenance_workers')::integer <> expected.workers then
				raise exception 'graph build ran under maintenance_work_mem % and % workers, want % bytes and % workers',
					current_setting('maintenance_work_mem'), current_setting('max_parallel_maintenance_workers'), expected.memory, expected.workers;
			end if;
			select coalesce(sum(e.memory), 0) into in_flight
			from pg_stat_progress_create_index p join pg_stat_activity a on a.pid = p.pid
			join expected_graph_builds e on position(quote_ident(e.index_name) in a.query) > 0
			where p.datid = (select oid from pg_database where datname = current_database()) and p.pid <> pg_backend_pid();
			select memory into strict budget from graph_build_budget;
			if in_flight + expected.memory > budget then
				raise exception 'graph builds still in progress need % bytes with this build, past the budget of %', in_flight + expected.memory, budget;
			end if;
		end $fn$;
		create event trigger check_build_settings on ddl_command_start when tag in ('CREATE INDEX') execute function check_build_settings()`)
	if built, err := s.BuildSearchIndexes(ctx); err != nil || len(built) != len(searchIndexes) {
		t.Fatalf("BuildSearchIndexes built %v and answered %v, want all %d", built, err, len(searchIndexes))
	}

	execFixture(t, ctx, s, "make projects for overlapping graph builds", `insert into projects (key, name, default_assignee) values
		('GBSA', 'First graphs', 'alice@example.test'), ('GBSB', 'Second graphs', 'alice@example.test'),
		('GBSC', 'Third graphs', 'alice@example.test')`)
	if err := s.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	readyMeaningFill(t, ctx, s)
	builds, _, err := s.awaitedMeaningGraphs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	budget := GraphBuildBudget{MemoryBytes: 128 << 20, CPUs: 4, Workers: 1}
	graphs := planMeaningGraphs(builds, budget)
	partitions := make([]string, 0, 3)
	for _, graph := range graphs {
		settings := graph.settings(budget.Workers)
		execFixture(t, ctx, s, "store the settings returned for a graph", `insert into expected_graph_builds
			values ($1, pg_size_bytes($2), $3)`, graph.Index.Index, settings.MaintenanceWorkMem, settings.ParallelWorkers)
		if !slices.Contains(partitions, graph.Partition) {
			partitions = append(partitions, graph.Partition)
		}
	}
	if len(partitions) < 3 {
		t.Fatalf("control: the fixture has %d partitions awaiting graphs, want at least three", len(partitions))
	}
	execFixture(t, ctx, s, "set the graphs' shared memory budget", `insert into graph_build_budget values ($1)`, budget.MemoryBytes)

	// One build waits for an old snapshot while another keeps its CPU claim, so the next phase
	// timer confirms that the scheduler has reconsidered the first build without freeing its memory.
	snapshot, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer snapshot.Rollback(context.Background())
	if _, err := snapshot.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	writer, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(context.Background())
	if _, err := writer.Exec(ctx, `lock table `+pgx.Identifier{"public", partitions[1]}.Sanitize()+` in row exclusive mode`); err != nil {
		t.Fatal(err)
	}
	fake := FakeClockForTest(s)
	type result struct {
		built []string
		err   error
	}
	done := make(chan result, 1)
	go func() {
		built, err := s.BuildMeaningVectorIndexes(ctx, budget)
		done <- result{built, err}
	}()
	testwait.Until(t, "the first graph to wait for the snapshot and the second for the writer", func() (bool, bool) {
		select {
		case got := <-done:
			t.Fatalf("the graph pass ended before the held snapshot and writer were released: built %v, error %v", got.built, got.err)
		default:
		}
		var waiting bool
		if err := s.Pool.QueryRow(ctx, `select
			exists (select from pg_stat_progress_create_index where relid = $1::regclass and phase = 'waiting for old snapshots')
			and exists (select from pg_stat_progress_create_index where relid = $2::regclass and phase = 'waiting for writers before build')`,
			"public."+partitions[0], "public."+partitions[1]).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	phaseRead := fake.Now().Add(graphPhaseRead)
	fake.AwaitArmedAt(t, "the scheduler's first phase reading", phaseRead)
	fake.Set(phaseRead)
	fake.AwaitArmedAt(t, "the scheduler to finish its phase reading and reconsider pending graphs", phaseRead.Add(graphPhaseRead))
	// A launched build takes MeaningGraphBuildsKey before its goroutine sends CREATE INDEX. Leave
	// the snapshot held until each such goroutine has reached the trigger or ended.
	// The pass's coordinator shares the builds' application name but never takes that key.
	testwait.Until(t, "every launched graph build to enter its command or end", func() (bool, bool) {
		var entered bool
		if err := s.Pool.QueryRow(ctx, `select not exists (
			select from pg_locks l where l.locktype = 'advisory' and l.objsubid = 1
			and l.database = (select oid from pg_database where datname = current_database())
			and l.classid = (($1::bigint >> 32) & 4294967295)::oid and l.objid = ($1::bigint & 4294967295)::oid
			and not exists (select from pg_stat_progress_create_index p where p.pid = l.pid))`, MeaningGraphBuildsKey).Scan(&entered); err != nil {
			t.Fatal(err)
		}
		return entered, entered
	})
	if err := snapshot.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := writer.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "every graph build to finish", done)
	if got.err != nil || len(got.built) != len(builds) {
		t.Fatalf("the graph pass built %v and answered %v, want all %d graphs", got.built, got.err, len(builds))
	}
}
