package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// buildBackend is one backend as pg_stat_activity names it: its process and when it started, in
// microseconds since the epoch, so a process id the system gives another backend later is not
// taken for it.
type buildBackend struct {
	pid   uint32
	start int64
}

// backendStartMicros is backend_start as buildBackend holds it, read the same in each query, so no
// time zone a connection scans timestamps in sets two readings of one backend apart.
const backendStartMicros = `(extract(epoch from backend_start) * 1000000)::bigint`

// recordedGraphBuild is one CREATE INDEX as recordBuildSettings' trigger saw it.
type recordedGraphBuild struct {
	backend   buildBackend
	statement string
	memory    int64
	workers   int
}

// recordBuildSettings makes an event trigger on s's database that writes, as each CREATE INDEX
// starts, its backend, its statement, and its session's maintenance_work_mem in bytes and
// max_parallel_maintenance_workers into built_with, and then sleeps sleep, so that builds that
// overlap show to a sampler. It answers a read of every build the trigger wrote since the last
// read. Only a superuser creates an event trigger (requireSuperuser).
func recordBuildSettings(t *testing.T, ctx context.Context, s *Store, sleep time.Duration) func() []recordedGraphBuild {
	t.Helper()
	requireSuperuser(t, s)
	if _, err := s.Pool.Exec(ctx, fmt.Sprintf(`create table built_with (pid int, backend_start timestamptz, statement text, memory bigint, workers int);
		create function record_build_settings() returns event_trigger language plpgsql as $fn$
		begin
			insert into built_with select pg_backend_pid(), a.backend_start, current_query(),
				pg_size_bytes(current_setting('maintenance_work_mem')), current_setting('max_parallel_maintenance_workers')::int
			from pg_stat_activity a where a.pid = pg_backend_pid();
			perform pg_sleep(%f);
		end $fn$;
		create event trigger record_build_settings on ddl_command_start when tag in ('CREATE INDEX') execute function record_build_settings()`,
		sleep.Seconds())); err != nil {
		t.Fatalf("make the trigger that records each build's settings: %v", err)
	}
	return func() []recordedGraphBuild {
		t.Helper()
		rows, err := s.Pool.Query(ctx, `select pid, `+backendStartMicros+`, statement, memory, workers from built_with`)
		if err != nil {
			t.Fatalf("read the recorded builds: %v", err)
		}
		builds, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (recordedGraphBuild, error) {
			var b recordedGraphBuild
			return b, row.Scan(&b.backend.pid, &b.backend.start, &b.statement, &b.memory, &b.workers)
		})
		if err != nil {
			t.Fatalf("read the recorded builds: %v", err)
		}
		if _, err := s.Pool.Exec(ctx, `truncate built_with`); err != nil {
			t.Fatalf("empty the recorded builds: %v", err)
		}
		return builds
	}
}

// sampleBuilds reads, every 20 ms on a connection of its own until ctx ends, each backend of s's
// database whose statement is a concurrent index build, with its phase in
// pg_stat_progress_create_index ("" before it shows there), and answers the readings once ctx has
// ended.
func sampleBuilds(t *testing.T, ctx context.Context, s *Store) <-chan []map[buildBackend]string {
	t.Helper()
	conn, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	samples := make(chan []map[buildBackend]string, 1)
	go func() {
		defer conn.Close(context.Background())
		var taken []map[buildBackend]string
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			rows, err := conn.Query(ctx, `select a.pid, (extract(epoch from a.backend_start) * 1000000)::bigint, coalesce(p.phase, '') from pg_stat_activity a
				left join pg_stat_progress_create_index p on p.pid = a.pid
				where a.datname = current_database() and a.state = 'active' and a.query ilike 'create index concurrently%'`)
			if err == nil {
				sample := map[buildBackend]string{}
				for rows.Next() {
					var key buildBackend
					var phase string
					if rows.Scan(&key.pid, &key.start, &phase) == nil {
						sample[key] = phase
					}
				}
				rows.Close()
				taken = append(taken, sample)
			}
			select {
			case <-ctx.Done():
				samples <- taken
				return
			case <-ticker.C:
			}
		}
	}()
	return samples
}

// pastBuildPhase is whether a build in phase only waits: for old snapshots, or later.
func pastBuildPhase(phase string) bool {
	switch phase {
	case "waiting for old snapshots", "waiting for readers before marking dead", "waiting for readers before dropping":
		return true
	}
	return false
}

// TestMeaningGraphBuilderKeepsItsBudgets runs the graph builder over partitions sized by the test's
// bytes a row (testGraphKind) under an event trigger that records each build's backend, memory and
// workers and sleeps 0.3 s, so builds that overlap show, and a sampler that reads every 20 ms
// which builds run and their phase. In every reading the memory of the builds whose statement has
// not returned stays within the memory budget and 1 + workers of those before waiting for old
// snapshots within the CPU budget; at least two builds run at once; and each build ran at its
// sized memory and the budget's workers. One row is held by memory, one by CPUs, one by CPUs with
// a worker each.
func TestMeaningGraphBuilderKeepsItsBudgets(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		budget GraphBuildBudget
		needMB []int64
	}{
		{"memory binds", GraphBuildBudget{MemoryBytes: 195 << 20, CPUs: 2}, []int64{130, 95, 65, 65}},
		{"CPUs bind", GraphBuildBudget{MemoryBytes: 1 << 30, CPUs: 2}, []int64{65, 65, 65, 65, 65}},
		{"CPUs bind, a worker each", GraphBuildBudget{MemoryBytes: 1 << 30, CPUs: 4, Workers: 1}, []int64{65, 65, 65, 65}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			s := openTestStore(t)
			readyMeaningFill(t, ctx, s)
			var builds []MeaningGraphBuild
			want := map[string]int64{}
			for i, need := range row.needMB {
				b := graphTestBuild(t, ctx, s, fmt.Sprintf("gb_budget_%d", i), 300, need, "")
				builds = append(builds, b)
				want[b.Index.Index] = min(need<<20, row.budget.MemoryBytes)
			}
			recorded := recordBuildSettings(t, ctx, s, 300*time.Millisecond)
			sampling, stopSampling := context.WithCancel(ctx)
			sampled := sampleBuilds(t, sampling, s)
			builder := row.budget
			built, err := s.runMeaningGraphBuilds(ctx, builder, builds)
			stopSampling()
			samples := testwait.Receive(t, "the sampler's readings", sampled)
			if err != nil || len(built) != len(builds) {
				t.Fatalf("the builder built %v and answered %v, want all %d graphs", built, err, len(builds))
			}
			records := recorded()
			byBackend := map[buildBackend]recordedGraphBuild{}
			for _, b := range records {
				byBackend[b.backend] = b
			}
			most := 0
			for _, sample := range samples {
				var memory int64
				cpus := 0
				for backend, phase := range sample {
					b, ok := byBackend[backend]
					if !ok {
						t.Fatalf("a build ran on backend %d that the trigger never recorded", backend.pid)
					}
					memory += b.memory
					if !pastBuildPhase(phase) {
						cpus += 1 + b.workers
					}
				}
				if memory > row.budget.MemoryBytes {
					t.Errorf("builds whose statements had not returned held %d MB at once, past the budget of %d MB: %v", memory>>20, row.budget.MemoryBytes>>20, sample)
				}
				if cpus > row.budget.CPUs {
					t.Errorf("builds before waiting for old snapshots took %d CPUs at once, past the budget of %d: %v", cpus, row.budget.CPUs, sample)
				}
				most = max(most, len(sample))
			}
			if most < 2 {
				t.Errorf("at most %d builds ran at once in %d readings, want at least two", most, len(samples))
			}
			if len(records) != len(builds) {
				t.Errorf("the trigger recorded %d builds, want %d", len(records), len(builds))
			}
			for _, b := range records {
				name := ""
				for index := range want {
					if strings.Contains(b.statement, `"`+index+`"`) {
						name = index
					}
				}
				if name == "" || b.memory != want[name] || b.workers != row.budget.Workers {
					t.Errorf("a build ran at %d MB and %d workers (%s), want its graph's sized memory and %d workers", b.memory>>20, b.workers, b.statement, row.budget.Workers)
				}
			}
		})
	}
}

// TestOnlyGraphBuildsGetSizedMemoryOrWorkers: with the database's sessions at
// maintenance_work_mem 7MB and max_parallel_maintenance_workers 3, each build of BuildSearchIndexes
// runs at pgmigrate.IndexBuildMaintenanceWorkMem and no worker, by the trigger that records each
// CREATE INDEX, while a graph build at the same settings runs at exactly its sized memory and the
// budget's workers.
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
		t.Fatalf("open the store again, so its sessions start at the database's settings: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the reopened store's pool to come back", s.Pool.Close)
	})
	var memory, workers string
	if err := s.Pool.QueryRow(ctx, `select current_setting('maintenance_work_mem'), current_setting('max_parallel_maintenance_workers')`).Scan(&memory, &workers); err != nil || memory != "7MB" || workers != "3" {
		t.Fatalf("control: a session starts at maintenance_work_mem %q and %q workers (%v), want 7MB and 3", memory, workers, err)
	}
	recorded := recordBuildSettings(t, ctx, s, 0)
	built, err := s.BuildSearchIndexes(ctx)
	if err != nil || len(built) != len(searchIndexes) {
		t.Fatalf("BuildSearchIndexes built %v and answered %v, want all %d", built, err, len(searchIndexes))
	}
	serial, err := pgSizeBytes(ctx, s, pgmigrate.IndexBuildMaintenanceWorkMem)
	if err != nil {
		t.Fatal(err)
	}
	records := recorded()
	if len(records) != len(searchIndexes) {
		t.Errorf("the trigger recorded %d search index builds, want %d", len(records), len(searchIndexes))
	}
	for _, b := range records {
		if b.memory != serial || b.workers != 0 {
			t.Errorf("a search index build ran at %d MB and %d workers (%s), want %s and none", b.memory>>20, b.workers, b.statement, pgmigrate.IndexBuildMaintenanceWorkMem)
		}
	}

	readyMeaningFill(t, ctx, s)
	graph := graphTestBuild(t, ctx, s, "gb_sized", 300, 95, "")
	if built, err := s.runMeaningGraphBuilds(ctx, GraphBuildBudget{CPUs: 2, Workers: 1}, []MeaningGraphBuild{graph}); err != nil || len(built) != 1 {
		t.Fatalf("the graph build built %v and answered %v", built, err)
	}
	records = recorded()
	if len(records) != 1 {
		t.Fatalf("the trigger recorded %v, want the graph build alone", records)
	}
	for _, b := range records {
		if b.memory != 95<<20 || b.workers != 1 {
			t.Errorf("the graph build ran at %d MB and %d workers, want 95 MB and 1", b.memory>>20, b.workers)
		}
	}
}

// pgSizeBytes is pg_size_bytes of size on s.
func pgSizeBytes(ctx context.Context, s *Store, size string) (int64, error) {
	var bytes int64
	err := s.Pool.QueryRow(ctx, `select pg_size_bytes($1)`, size).Scan(&bytes)
	return bytes, err
}
