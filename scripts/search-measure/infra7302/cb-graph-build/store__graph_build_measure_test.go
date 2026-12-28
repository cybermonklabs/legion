//go:build measure

package store

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// The settings of TestMeaningGraphBuildsKeepTheirBudgetsOnTheSeededDatabase, each set by the Job's
// driver: the restored seed, the budget's three settings as cmd/dispatch reads them
// (meaningGraphBuildBudget), and the backup reference the fill is unpaused under.
const (
	graphMeasureDatabaseEnv = "DISPATCH_BENCH_DATABASE_URL"
	graphMeasureTimingEnv   = "DISPATCH_BENCH_TIMING"
	graphMeasureMemoryEnv   = "DISPATCH_MEANING_GRAPH_BUILD_MEMORY"
	graphMeasureCPUsEnv     = "DISPATCH_MEANING_GRAPH_BUILD_CPUS"
	graphMeasureWorkersEnv  = "DISPATCH_MEANING_GRAPH_BUILD_WORKERS"
	graphMeasureBackupEnv   = "DISPATCH_GRAPH_MEASURE_BACKUP_REF"
)

const (
	// graphMeasureOverheadEvery is how often it reads the memory during the overhead build, which is
	// short.
	graphMeasureOverheadEvery = 200 * time.Millisecond
	// graphMeasureRestingReadings is how many readings the resting memory is the median of.
	graphMeasureRestingReadings = 10
	// graphMeasureSnapshotWait is the phase of a concurrent build after its build proper, from which
	// the build's CPU no longer counts against the budget.
	graphMeasureSnapshotWait = "waiting for old snapshots"
	// graphMeasureInitializing is the first phase of a concurrent build, before its index exists:
	// pg_stat_progress_create_index names no index yet (index_relid 0, which regclass prints as
	// "-"), so the build's claim is found by its relation and time (graphMeasureInitializingClaim).
	graphMeasureInitializing = "initializing"
)

// graphMeasureSmokeEnv names the switch that a seed Job's --smoke alone sets, under which the
// measurement runs every phase on a small database that cmd/dispatch-seed builds, in minutes: its
// graphs build in a fraction of a second, so the sampler reads more often and the overhead build
// takes any graph, and a bar that only the full seed's graphs can meet is printed, not judged.
const graphMeasureSmokeEnv = "DISPATCH_BENCH_SMOKE"

var graphMeasureSmoke = os.Getenv(graphMeasureSmokeEnv) == "1"

var (
	// graphMeasureEvery is how often the sampler reads the builds and the server's memory.
	graphMeasureEvery = time.Second
	// graphMeasureOverheadLeast is the fewest rows the overhead build's graph holds, so its build is
	// a build of a graph and not of an empty partition.
	graphMeasureOverheadLeast int64 = 100
)

func init() {
	if graphMeasureSmoke {
		graphMeasureEvery, graphMeasureOverheadLeast = 100*time.Millisecond, 1
	}
}

// The files the server's memory is read from, by the server itself (pg_read_file): its cgroup's
// memory.stat under cgroup v2, else under cgroup v1.
const (
	graphMeasureCgroupV2 = "/sys/fs/cgroup/memory.stat"
	graphMeasureCgroupV1 = "/sys/fs/cgroup/memory/memory.stat"
)

// TestMeaningGraphBuildsKeepTheirBudgetsOnTheSeededDatabase is part (4) of cb-graph-build of
// INFRA-7302's Verification v63, on the restored expert-press seed. It migrates the seed to this
// head, unpauses the meaning vector fill under graphMeasureBackupEnv's reference and runs it to its
// end, reads each partition of meaning_vectors once with pg_prewarm until shared_buffers is full,
// and reads the server's resting memory: the median of graphMeasureRestingReadings readings of
// anon plus shmem of the database server's cgroup's memory.stat, read by the server
// (pg_read_file), which leaves out the page cache and counts the shared memory segment a parallel
// HNSW build takes. Then this head's builder builds every graph (BuildMeaningVectorIndexes) at the
// budget the driver sets, while a sampler reads each second each build from
// pg_stat_progress_create_index (its relation, index and phase), its parallel workers from
// pg_stat_activity (leader_pid), and the server's memory. Each build's memory and workers are what
// the builder's line says it built at (meaningGraphBuildingLine). Last it drops the built graph of
// the fewest rows, at least graphMeasureOverheadLeast, and builds it again at maintenance_work_mem
// 1MB with no workers, and reads the rise of the memory over the resting memory before it: one
// build's own overhead.
//
// It prints GRAPH_MEASURE lines of JSON (the budget, each build, each reading, the overhead and the
// verdict) and fails where fewer than two builds ran at once, where the sum of 1 + workers of the
// builds before graphMeasureSnapshotWait passed the CPU budget at a reading, and where, at a reading
// while builds ran at once, the memory passed the resting memory plus the sum of the listed builds'
// memory plus the overhead for each build and each of its workers. Its readings are wall time, so it
// runs only where DISPATCH_BENCH_TIMING is set as well as DISPATCH_BENCH_DATABASE_URL, and CI sets
// neither.
func TestMeaningGraphBuildsKeepTheirBudgetsOnTheSeededDatabase(t *testing.T) {
	// Not parallel: it reads the database server's memory, which another test's work beside it would move.
	if os.Getenv(graphMeasureTimingEnv) == "" || os.Getenv(graphMeasureDatabaseEnv) == "" {
		t.Skipf("set %s and %s: the measurement reads a restored seed on a quiet server, never CI's", graphMeasureTimingEnv, graphMeasureDatabaseEnv)
	}
	ctx := context.Background()
	budget := graphMeasureBudget(t)
	lines := captureGraphMeasureLines(t)
	database, err := Open(ctx, os.Getenv(graphMeasureDatabaseEnv))
	if err != nil {
		t.Fatalf("open the seed: %v", err)
	}
	t.Cleanup(database.Pool.Close)
	sampler := openGraphMeasureConn(t, ctx)

	phase := graphMeasurePhase(t, "migrate")
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate the seed to this head: %v", err)
	}
	phase.end()
	phase = graphMeasurePhase(t, "fill")
	fillGraphMeasureVectors(t, ctx, database)
	phase.end()
	builds, _, err := database.awaitedMeaningGraphs(ctx)
	if err != nil {
		t.Fatalf("list the graphs to build: %v", err)
	}
	for _, graph := range planMeaningGraphs(builds, budget) {
		emitGraphMeasure(t, "planned", map[string]any{"index": graph.Index.Index, "partition": graph.Partition, "kind": graph.Kind.Key,
			"rows": graph.Rows, "need_bytes": graph.need, "memory_bytes": graph.memory, "over_cap": graph.overCap()})
	}
	phase = graphMeasurePhase(t, "prewarm")
	prewarmGraphMeasurePartitions(t, ctx, sampler)
	phase.end()
	resting, memoryFile := readGraphMeasureResting(t, ctx, sampler)
	emitGraphMeasure(t, "budget", map[string]any{"memory_bytes": budget.MemoryBytes, "cpus": budget.CPUs, "workers": budget.Workers,
		"resting_memory_bytes": resting, "memory_file": memoryFile, "graphs": len(builds)})

	samples := &graphMeasureSamples{}
	sampleCtx, stopSampling := context.WithCancel(ctx)
	sampled := samples.run(sampleCtx, t, sampler, graphMeasureEvery)
	phase = graphMeasurePhase(t, "builds")
	started := time.Now()
	built, err := database.BuildMeaningVectorIndexes(ctx, budget)
	took := time.Since(started)
	phase.end()
	stopSampling()
	<-sampled
	if err != nil {
		t.Fatalf("the builder failed after %v, having built %d graphs: %v", took.Round(time.Second), len(built), err)
	}
	emitGraphMeasure(t, "built", map[string]any{"graphs": len(built), "seconds": took.Seconds()})
	claims := lines.claims(t)
	for _, claim := range claims {
		emitGraphMeasure(t, "build", map[string]any{"index": claim.index, "maintenance_work_mem": claim.memoryText,
			"memory_bytes": claim.memory, "workers": claim.workers, "seconds": claim.took.Seconds()})
	}

	overhead := measureGraphMeasureOverhead(t, ctx, database, sampler, builds, built)
	judgeGraphMeasure(t, budget, resting, overhead, samples.taken(), claims)
}

// graphMeasureBudget reads the budget as cmd/dispatch does (meaningGraphBuildBudget): each setting
// is required here, since the measurement is of builds that run at once.
func graphMeasureBudget(t *testing.T) GraphBuildBudget {
	t.Helper()
	memory, err := parseGraphMeasureMemory(os.Getenv(graphMeasureMemoryEnv))
	if err != nil || memory < MinGraphBuildMemory {
		t.Fatalf("%s=%q: %v (at least %d bytes)", graphMeasureMemoryEnv, os.Getenv(graphMeasureMemoryEnv), err, MinGraphBuildMemory)
	}
	cpus, errCPUs := strconv.Atoi(os.Getenv(graphMeasureCPUsEnv))
	workers, errWorkers := strconv.Atoi(os.Getenv(graphMeasureWorkersEnv))
	if errCPUs != nil || errWorkers != nil || workers < 0 || cpus < 2*(1+workers) {
		t.Fatalf("%s=%q and %s=%q must let two builds run at once: CPUs of at least twice 1 + workers",
			graphMeasureCPUsEnv, os.Getenv(graphMeasureCPUsEnv), graphMeasureWorkersEnv, os.Getenv(graphMeasureWorkersEnv))
	}
	return GraphBuildBudget{MemoryBytes: memory, CPUs: cpus, Workers: workers}
}

// parseGraphMeasureMemory reads a size as indexupkeep.ParseMemory does, which this package cannot
// import: a whole number followed at once by kB, MB, GB or TB, 1024-based.
func parseGraphMeasureMemory(raw string) (int64, error) {
	for unit, shift := range map[string]uint{"kB": 10, "MB": 20, "GB": 30, "TB": 40} {
		if number, found := strings.CutSuffix(raw, unit); found {
			value, err := strconv.ParseInt(number, 10, 64)
			if err != nil || value < 0 || strings.ContainsAny(number, "+- ") {
				return 0, fmt.Errorf("%q is no PostgreSQL size", raw)
			}
			return value << shift, nil
		}
	}
	return 0, fmt.Errorf("%q is no PostgreSQL size: write a whole number and kB, MB, GB or TB", raw)
}

// openGraphMeasureConn is a connection of the sampler's own, outside the store's pool.
func openGraphMeasureConn(t *testing.T, ctx context.Context) *pgx.Conn {
	t.Helper()
	config, err := ConnConfig(os.Getenv(graphMeasureDatabaseEnv))
	if err != nil {
		t.Fatalf("read the seed's configuration: %v", err)
	}
	config.RuntimeParams["application_name"] = "graph-measure-sampler"
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect the sampler: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// fillGraphMeasureVectors unpauses the meaning vector fill under the driver's backup reference and
// runs it to its end, unpaced: a measurement of the builds, not of the fill.
func fillGraphMeasureVectors(t *testing.T, ctx context.Context, database *Store) {
	t.Helper()
	ref := os.Getenv(graphMeasureBackupEnv)
	if ref == "" {
		t.Fatalf("%s names no backup reference, which an unpause of the fill requires", graphMeasureBackupEnv)
	}
	if _, err := database.Pool.Exec(ctx, `update public.meaning_vectors_fill set paused = false, backup_ref = $1 where singleton and not done`, ref); err != nil {
		t.Fatalf("unpause the meaning vector fill: %v", err)
	}
	var written int64
	logged := time.Now()
	for {
		result, err := database.FillMeaningVectorsBatch(ctx)
		if err != nil {
			t.Fatalf("fill meaning vectors after %d rows: %v", written, err)
		}
		written += result.Written
		if result.Done {
			break
		}
		if time.Since(logged) > 30*time.Second {
			t.Logf("PROGRESS the fill wrote %d rows so far", written)
			logged = time.Now()
		}
	}
	emitGraphMeasure(t, "filled", map[string]any{"rows": written})
}

// prewarmGraphMeasurePartitions reads each partition of meaning_vectors once into shared_buffers
// (pg_prewarm), and prints how many buffers are still unused (pg_buffercache).
func prewarmGraphMeasurePartitions(t *testing.T, ctx context.Context, conn *pgx.Conn) {
	t.Helper()
	for _, statement := range []string{`create extension if not exists pg_prewarm`, `create extension if not exists pg_buffercache`} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var blocks int64
	if err := conn.QueryRow(ctx, `
		select coalesce(sum(pg_prewarm(c.oid, 'buffer')), 0)::bigint
		  from pg_inherits i join pg_class c on c.oid = i.inhrelid
		 where i.inhparent = 'public.meaning_vectors'::regclass`).Scan(&blocks); err != nil {
		t.Fatalf("read the partitions of meaning_vectors into shared_buffers: %v", err)
	}
	var unused, total int64
	if err := conn.QueryRow(ctx, `select count(*) filter (where relfilenode is null), count(*) from pg_buffercache`).Scan(&unused, &total); err != nil {
		t.Fatalf("read pg_buffercache: %v", err)
	}
	emitGraphMeasure(t, "prewarmed", map[string]any{"blocks_read": blocks, "buffers_unused": unused, "buffers": total})
	if unused > 0 {
		t.Logf("shared_buffers holds %d unused buffers of %d after the partitions were read: the partitions are smaller than shared_buffers", unused, total)
	}
}

// readGraphMeasureMemory is anon plus shmem of the server's cgroup, read by the server, and the
// file it read them from.
func readGraphMeasureMemory(ctx context.Context, conn *pgx.Conn) (int64, string, error) {
	for _, file := range []struct{ path, anon, shmem string }{
		{graphMeasureCgroupV2, "anon", "shmem"},
		{graphMeasureCgroupV1, "total_rss", "total_shmem"},
	} {
		var stat string
		if err := conn.QueryRow(ctx, `select pg_read_file($1)`, file.path).Scan(&stat); err != nil {
			continue
		}
		fields := map[string]int64{}
		for _, line := range strings.Split(stat, "\n") {
			name, value, found := strings.Cut(line, " ")
			if number, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64); found && err == nil {
				fields[name] = number
			}
		}
		anon, hasAnon := fields[file.anon]
		shmem, hasShmem := fields[file.shmem]
		if hasAnon && hasShmem {
			return anon + shmem, file.path, nil
		}
	}
	return 0, "", fmt.Errorf("neither %s nor %s holds anon and shmem the server can read", graphMeasureCgroupV2, graphMeasureCgroupV1)
}

// readGraphMeasureResting is the median of graphMeasureRestingReadings readings of the memory, a
// second apart.
func readGraphMeasureResting(t *testing.T, ctx context.Context, conn *pgx.Conn) (int64, string) {
	t.Helper()
	var readings []int64
	var file string
	for range graphMeasureRestingReadings {
		memory, path, err := readGraphMeasureMemory(ctx, conn)
		if err != nil {
			t.Fatalf("read the server's resting memory: %v", err)
		}
		readings, file = append(readings, memory), path
		time.Sleep(graphMeasureEvery)
	}
	slices.Sort(readings)
	return readings[len(readings)/2], file
}

// graphMeasureBuild is one build a reading found: its backend, its relation and index, its phase
// with its blocks and tuples done, and its parallel workers' backends.
type graphMeasureBuild struct {
	Backend    uint32   `json:"backend"`
	Relation   string   `json:"relation"`
	Index      string   `json:"index"`
	Phase      string   `json:"phase"`
	BlocksDone int64    `json:"blocks_done"`
	TuplesDone int64    `json:"tuples_done"`
	Workers    []uint32 `json:"workers"`
}

// graphMeasureSample is one reading: its time, the builds, and the server's memory.
type graphMeasureSample struct {
	At     time.Time `json:"at"`
	ended  time.Time
	Builds []graphMeasureBuild `json:"builds"`
	Memory int64               `json:"memory_bytes"`
	Error  string              `json:"error,omitempty"`
}

// graphMeasureSamples keeps the sampler's readings.
type graphMeasureSamples struct {
	mu      sync.Mutex
	samples []graphMeasureSample
}

func (s *graphMeasureSamples) taken() []graphMeasureSample {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.samples)
}

// run reads every every until ctx ends, and answers a channel closed once it has stopped. It prints
// a PROGRESS line, which a seed Job's step reads as the builds moving (seed/common.sh, step), where
// the builds' phases, blocks or tuples changed since the last it printed, at most once a minute.
func (s *graphMeasureSamples) run(ctx context.Context, t *testing.T, conn *pgx.Conn, every time.Duration) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		var printed string
		var at time.Time
		for {
			sample := readGraphMeasureSample(conn)
			s.mu.Lock()
			s.samples = append(s.samples, sample)
			s.mu.Unlock()
			if line := graphMeasureProgressOf(sample); line != printed && time.Since(at) >= time.Minute {
				t.Logf("PROGRESS %s", line)
				printed, at = line, time.Now()
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return done
}

// graphMeasureProgressOf is each build of sample with its phase, blocks and tuples done.
func graphMeasureProgressOf(sample graphMeasureSample) string {
	if len(sample.Builds) == 0 {
		return "no build runs"
	}
	builds := make([]string, 0, len(sample.Builds))
	for _, build := range sample.Builds {
		builds = append(builds, fmt.Sprintf("%s %s, %d blocks, %d tuples", build.Index, build.Phase, build.BlocksDone, build.TuplesDone))
	}
	return "builds: " + strings.Join(builds, "; ")
}

// readGraphMeasureSample reads one sample on conn, with a context of its own so that a reading in
// flight when the sampler stops still ends.
func readGraphMeasureSample(conn *pgx.Conn) graphMeasureSample {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sample := graphMeasureSample{At: time.Now()}
	rows, err := conn.Query(ctx, `
		select p.pid, p.relid::regclass::text, coalesce(p.index_relid::regclass::text, ''), p.phase, p.blocks_done, p.tuples_done,
		       coalesce((select array_agg(a.pid order by a.pid) from pg_stat_activity a where a.leader_pid = p.pid and a.pid <> p.pid), '{}')
		  from pg_stat_progress_create_index p order by p.pid`)
	if err == nil {
		sample.Builds, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (graphMeasureBuild, error) {
			var build graphMeasureBuild
			var workers []int32
			err := row.Scan(&build.Backend, &build.Relation, &build.Index, &build.Phase, &build.BlocksDone, &build.TuplesDone, &workers)
			for _, worker := range workers {
				build.Workers = append(build.Workers, uint32(worker))
			}
			return build, err
		})
	}
	if err == nil {
		sample.Memory, _, err = readGraphMeasureMemory(ctx, conn)
	}
	if err != nil {
		sample.Error = err.Error()
	}
	sample.ended = time.Now()
	return sample
}

// graphMeasureClaim is what the builder's line says one build was built at: its index, its
// maintenance_work_mem in PostgreSQL's units and in bytes, its workers, when the line came, and when
// its built line did (zero where none came) and how long that line says it took.
type graphMeasureClaim struct {
	index, memoryText string
	memory            int64
	workers           int
	began, built      time.Time
	took              time.Duration
}

// graphMeasureLines keeps the builder's lines of building and built graphs, from the default
// logger, which it hands every record on to.
type graphMeasureLines struct {
	next    slog.Handler
	mu      *sync.Mutex
	records *[]graphMeasureLine
}

type graphMeasureLine struct {
	at     time.Time
	fields map[string]string
}

func captureGraphMeasureLines(t *testing.T) *graphMeasureLines {
	t.Helper()
	previous, writer, flags := slog.Default(), log.Writer(), log.Flags()
	lines := &graphMeasureLines{next: previous.Handler(), mu: &sync.Mutex{}, records: &[]graphMeasureLine{}}
	slog.SetDefault(slog.New(lines))
	// SetDefault points package log at the new handler, and slog's own default handler, which the
	// new one hands records on to, writes through package log: package log keeps its writer, or
	// that handler would hand each record back and wait on the lock it already holds.
	log.SetOutput(writer)
	log.SetFlags(flags)
	t.Cleanup(func() {
		slog.SetDefault(previous)
		log.SetOutput(writer)
		log.SetFlags(flags)
	})
	return lines
}

func (h *graphMeasureLines) Enabled(ctx context.Context, level slog.Level) bool {
	return level >= slog.LevelInfo || h.next.Enabled(ctx, level)
}

func (h *graphMeasureLines) Handle(ctx context.Context, record slog.Record) error {
	if record.Message == meaningGraphBuildingLine || record.Message == meaningGraphBuiltLine || record.Message == meaningGraphOverBudgetLine {
		fields := map[string]string{"message": record.Message}
		record.Attrs(func(attr slog.Attr) bool {
			fields[attr.Key] = attr.Value.Resolve().String()
			return true
		})
		h.mu.Lock()
		*h.records = append(*h.records, graphMeasureLine{at: record.Time, fields: fields})
		h.mu.Unlock()
	}
	if !h.next.Enabled(ctx, record.Level) {
		return nil
	}
	return h.next.Handle(ctx, record)
}

func (h *graphMeasureLines) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &graphMeasureLines{next: h.next.WithAttrs(attrs), mu: h.mu, records: h.records}
}

func (h *graphMeasureLines) WithGroup(name string) slog.Handler {
	return &graphMeasureLines{next: h.next.WithGroup(name), mu: h.mu, records: h.records}
}

// claims is each build the builder's lines name, by index, with the memory and workers its building
// line says and the time its built line says.
func (h *graphMeasureLines) claims(t *testing.T) []graphMeasureClaim {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	byIndex := map[string]*graphMeasureClaim{}
	var order []string
	for _, line := range *h.records {
		fields, index := line.fields, line.fields["index"]
		switch fields["message"] {
		case meaningGraphBuildingLine:
			memory, err := parseGraphMeasureMemory(fields["maintenance_work_mem"])
			if err != nil {
				t.Fatalf("the builder's line for %s says maintenance_work_mem %q: %v", index, fields["maintenance_work_mem"], err)
			}
			workers, err := strconv.Atoi(fields["workers"])
			if err != nil {
				t.Fatalf("the builder's line for %s says workers %q: %v", index, fields["workers"], err)
			}
			if _, seen := byIndex[index]; !seen {
				order = append(order, index)
			}
			byIndex[index] = &graphMeasureClaim{index: index, memoryText: fields["maintenance_work_mem"], memory: memory, workers: workers, began: line.at}
		case meaningGraphBuiltLine:
			if claim, seen := byIndex[index]; seen {
				claim.built = line.at
				claim.took, _ = time.ParseDuration(fields["took"])
			}
		}
	}
	claims := make([]graphMeasureClaim, 0, len(order))
	for _, index := range order {
		claims = append(claims, *byIndex[index])
	}
	return claims
}

// measureGraphMeasureOverhead drops the built graph of the fewest rows, at least
// graphMeasureOverheadLeast, builds it again at maintenance_work_mem 1MB with no workers while the
// memory is read each graphMeasureOverheadEvery, and answers the rise of the memory over the median
// resting memory read just before it.
func measureGraphMeasureOverhead(t *testing.T, ctx context.Context, database *Store, sampler *pgx.Conn, builds []MeaningGraphBuild, built []string) int64 {
	t.Helper()
	candidates := slices.DeleteFunc(slices.Clone(builds), func(build MeaningGraphBuild) bool {
		return build.Rows < graphMeasureOverheadLeast || !slices.Contains(built, build.Index.Index)
	})
	if len(candidates) == 0 {
		t.Fatalf("no built graph holds %d rows or more, so no build's overhead can be read", graphMeasureOverheadLeast)
	}
	smallest := slices.MinFunc(candidates, func(a, b MeaningGraphBuild) int { return cmp.Compare(a.Rows, b.Rows) })
	index := pgx.Identifier{"public", smallest.Index.Index}.Sanitize()
	name := pgx.Identifier{smallest.Index.Index}.Sanitize()
	table := pgx.Identifier{"public", smallest.Partition}.Sanitize()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take a connection for the overhead build: %v", err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `drop index concurrently `+index); err != nil {
		t.Fatalf("drop %s for the overhead build: %v", index, err)
	}
	resting, _ := readGraphMeasureResting(t, ctx, sampler)
	samples := &graphMeasureSamples{}
	sampleCtx, stopSampling := context.WithCancel(ctx)
	sampled := samples.run(sampleCtx, t, sampler, graphMeasureOverheadEvery)
	started := time.Now()
	for _, statement := range []string{
		`set maintenance_work_mem = '1MB'`,
		`set max_parallel_maintenance_workers = 0`,
		`create index concurrently ` + name + ` on ` + table + ` ` + smallest.Index.Definition,
		`reset maintenance_work_mem`,
		`reset max_parallel_maintenance_workers`,
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			stopSampling()
			<-sampled
			t.Fatalf("the overhead build: %s: %v", statement, err)
		}
	}
	took := time.Since(started)
	time.Sleep(2 * graphMeasureOverheadEvery)
	stopSampling()
	<-sampled
	peak := resting
	for _, sample := range samples.taken() {
		peak = max(peak, sample.Memory)
	}
	rise := max(peak-resting, 0)
	emitGraphMeasure(t, "overhead", map[string]any{"index": smallest.Index.Index, "rows": smallest.Rows, "resting_memory_bytes": resting,
		"peak_memory_bytes": peak, "overhead_bytes": rise, "seconds": took.Seconds(), "readings": len(samples.taken())})
	return rise
}

// graphMeasureInitializingClaim is the least memory that the builder named for a build on relation
// between its building line and its built line at sample, and 0 where it named none.
func graphMeasureInitializingClaim(sample graphMeasureSample, relation string, claims []graphMeasureClaim) int64 {
	var least int64
	for _, claim := range claims {
		running := !claim.began.After(sample.ended) && (claim.built.IsZero() || !claim.built.Before(sample.At))
		if running && strings.HasPrefix(claim.index, strings.TrimPrefix(relation, "public.")+"_") && (least == 0 || claim.memory < least) {
			least = claim.memory
		}
	}
	return least
}

// judgeGraphMeasure prints each reading with its CPU sum and its memory bound, and the verdict, and
// fails t as TestMeaningGraphBuildsKeepTheirBudgetsOnTheSeededDatabase says.
func judgeGraphMeasure(t *testing.T, budget GraphBuildBudget, resting, overhead int64, samples []graphMeasureSample, claims []graphMeasureClaim) {
	t.Helper()
	memoryOf := map[string]int64{}
	for _, claim := range claims {
		memoryOf[claim.index] = claim.memory
	}
	most, largestCPUs := 0, 0
	var peakMemory, peakBound int64
	var failures, sized []string
	for _, sample := range samples {
		cpus, bound := 0, resting
		for _, build := range sample.Builds {
			if build.Phase != graphMeasureSnapshotWait {
				cpus += 1 + len(build.Workers)
			}
			memory, claimed := memoryOf[strings.TrimPrefix(build.Index, "public.")]
			if build.Phase == graphMeasureInitializing {
				memory = graphMeasureInitializingClaim(sample, build.Relation, claims)
				claimed = memory > 0
			}
			if !claimed {
				failures = append(failures, fmt.Sprintf("at %s a build of %s (%s) ran that the builder named no memory for", sample.At.Format(time.TimeOnly), build.Index, build.Relation))
			}
			bound += memory + overhead*int64(1+len(build.Workers))
		}
		emitGraphMeasure(t, "reading", map[string]any{"at": sample.At, "builds": sample.Builds, "memory_bytes": sample.Memory,
			"cpus": cpus, "bound_bytes": bound, "error": sample.Error})
		most = max(most, len(sample.Builds))
		largestCPUs = max(largestCPUs, cpus)
		if cpus > budget.CPUs {
			failures = append(failures, fmt.Sprintf("at %s the builds before %q held %d CPUs, past the budget of %d", sample.At.Format(time.TimeOnly), graphMeasureSnapshotWait, cpus, budget.CPUs))
		}
		if len(sample.Builds) >= 2 {
			if sample.Memory > peakMemory {
				peakMemory, peakBound = sample.Memory, bound
			}
			if sample.Memory > bound {
				sized = append(sized, fmt.Sprintf("at %s, with %d builds at once, the server held %d bytes, past its bound of %d", sample.At.Format(time.TimeOnly), len(sample.Builds), sample.Memory, bound))
			}
		}
	}
	if most < 2 {
		sized = append(sized, fmt.Sprintf("at most %d build ran at once, and the measurement needs two", most))
	}
	verdict, _ := json.Marshal(slices.Concat(failures, sized))
	emitGraphMeasure(t, "verdict", map[string]any{"most_builds_at_once": most, "largest_cpu_sum": largestCPUs, "cpu_budget": budget.CPUs,
		"resting_memory_bytes": resting, "overhead_bytes": overhead, "peak_memory_at_once_bytes": peakMemory, "bound_at_that_peak_bytes": peakBound,
		"readings": len(samples), "failures": json.RawMessage(verdict)})
	for _, failure := range failures {
		t.Error(failure)
	}
	for _, failure := range sized {
		if graphMeasureSmoke {
			t.Log("smoke, not judged at this size: " + failure)
		} else {
			t.Error(failure)
		}
	}
}

// emitGraphMeasure prints one GRAPH_MEASURE line: its kind and its fields as JSON.
func emitGraphMeasure(t *testing.T, kind string, fields map[string]any) {
	t.Helper()
	fields["kind"] = kind
	line, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode a %s line: %v", kind, err)
	}
	t.Logf("GRAPH_MEASURE %s", line)
}

// graphMeasurePhaseClock prints a phase's start, as the line a seed Job's step copies to the Job's
// log (seed/common.sh, step), and its time.
type graphMeasurePhaseClock struct {
	t       *testing.T
	name    string
	started time.Time
}

func graphMeasurePhase(t *testing.T, name string) graphMeasurePhaseClock {
	t.Logf("PHASE %s", name)
	return graphMeasurePhaseClock{t: t, name: name, started: time.Now()}
}

func (p graphMeasurePhaseClock) end() {
	p.t.Logf("phase %s took %v", p.name, time.Since(p.started).Round(time.Second))
}
