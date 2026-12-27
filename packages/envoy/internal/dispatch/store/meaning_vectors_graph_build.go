package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/poolguard"
)

const meaningVectorsIndexLockKey int64 = 0x4d56454349445842

// MeaningGraphBuildsKey is "MGRAPHBD" as a 64-bit key: the connection of each meaning graph build
// holds it in shared mode, session-level, from before its statement is sent until the connection
// closes, also past the stop of the process that sent it (buildOutlivingContext), so a session
// that finds it held knows some process's graph builds still run. A graph pass finds it held at its
// start and builds nothing; BuildSearchIndexes and the index upkeep's rebuilds start nothing while
// it is held, since a concurrent build or a REINDEX CONCURRENTLY waits for a running partial graph
// build before it turns valid. The coordinator key cannot serve for this: its holder's exclusive
// hold would keep the builds' own sessions from taking it.
const MeaningGraphBuildsKey int64 = 0x4d47524150484244

func readyMeaningGraphBuildSession(ctx context.Context, conn LockWaiter) error {
	return ExecLockWait(ctx, conn, `select set_config('client_connection_check_interval', '0', false), set_config('application_name', $1, false), pg_advisory_lock_shared($2)`,
		MaintenanceIndexBuildApplication, MeaningGraphBuildsKey)
}

// ErrMeaningVectorIndexBuildHeld is what a graph pass answers, having built nothing, where another
// session holds meaningVectorsIndexLockKey, or another process's graph builds still hold
// MeaningGraphBuildsKey.
var ErrMeaningVectorIndexBuildHeld = errors.New("another process holds the meaning vector index build lock")

// GraphBuildBudget is what the meaning graph builds of one pass use together. Its zero value is
// the defaults, which build one graph at a time, serially, at no more than 1 GB.
type GraphBuildBudget struct {
	// MemoryBytes is the most maintenance_work_mem the builds hold together, and so the most one
	// build gets (DISPATCH_MEANING_GRAPH_BUILD_MEMORY); 0 is DefaultGraphBuildMemory.
	MemoryBytes int64
	// CPUs is the most CPUs the builds use together, each build counting 1 + Workers
	// (DISPATCH_MEANING_GRAPH_BUILD_CPUS); 0 is 1.
	CPUs int
	// Workers is each build's max_parallel_maintenance_workers (DISPATCH_MEANING_GRAPH_BUILD_WORKERS).
	Workers     int
	lockTimeout time.Duration
}

// DefaultGraphBuildMemory is the graph builds' memory budget where none is set: one build at a
// time at pgmigrate.IndexBuildMaintenanceWorkMem.
const DefaultGraphBuildMemory int64 = 1 << 30

// MinGraphBuildMemory is the least memory a graph build gets, PostgreSQL's default
// maintenance_work_mem, which also covers what a build allocates outside its graph; the memory
// budget is at least this.
const MinGraphBuildMemory int64 = 64 << 20

func (b GraphBuildBudget) resolved() GraphBuildBudget {
	b.MemoryBytes = cmp.Or(b.MemoryBytes, DefaultGraphBuildMemory)
	b.CPUs = cmp.Or(b.CPUs, 1)
	b.lockTimeout = cmp.Or(b.lockTimeout, meaningGraphLockTimeout)
	return b
}

const meaningGraphLockTimeout = 24 * time.Hour

const (
	meaningGraphMarginNumerator   = 5
	meaningGraphMarginDenominator = 4
)

func meaningGraphNeed(rows int64, bytesPerRow int) int64 {
	raw := (rows*int64(bytesPerRow)*meaningGraphMarginNumerator + meaningGraphMarginDenominator - 1) / meaningGraphMarginDenominator
	return max((raw+(1<<20)-1)>>20<<20, MinGraphBuildMemory)
}

type plannedGraph struct {
	MeaningGraphBuild
	need, memory int64
}

func (g plannedGraph) overCap() bool { return g.need > g.memory }

func (g plannedGraph) settings(workers int) pgmigrate.BuildSettings {
	memory := fmt.Sprintf("%dkB", g.memory>>10)
	if g.memory%(1<<20) == 0 {
		memory = fmt.Sprintf("%dMB", g.memory>>20)
	}
	return pgmigrate.BuildSettings{MaintenanceWorkMem: memory, ParallelWorkers: workers}
}

func planMeaningGraphs(builds []MeaningGraphBuild, budget GraphBuildBudget) []plannedGraph {
	budget = budget.resolved()
	graphs := make([]plannedGraph, 0, len(builds))
	for _, b := range builds {
		need := meaningGraphNeed(b.Rows, b.Kind.BytesPerRow)
		graphs = append(graphs, plannedGraph{MeaningGraphBuild: b, need: need, memory: min(need, budget.MemoryBytes)})
	}
	slices.SortStableFunc(graphs, func(a, b plannedGraph) int {
		if a.overCap() != b.overCap() {
			if a.overCap() {
				return 1
			}
			return -1
		}
		return cmp.Compare(b.need, a.need)
	})
	return graphs
}

type graphLauncher interface {
	launch(ctx context.Context, graph plannedGraph, done chan<- graphReturn) (graphLaunch, error)
	pastBuild(ctx context.Context, backends []uint32) ([]uint32, error)
}

type graphLaunch struct {
	started bool
	backend uint32
	stop    string
}

type graphReturn struct {
	backend uint32
	err     error
}

const graphPhaseRead = 10 * time.Second

type graphScheduler struct {
	budget   GraphBuildBudget
	launcher graphLauncher
	clock    clock.Clock
}

type runningGraph struct {
	graph plannedGraph
	cpu   bool
}

func (sc graphScheduler) run(ctx context.Context, graphs []plannedGraph) (built []string, err error) {
	pending := slices.Clone(graphs)
	inFlight := map[uint32]*runningGraph{}
	partitions := map[string]bool{}
	done := make(chan graphReturn)
	var memory int64
	var cpus int
	var stop string
	var errs []error
	var timer clock.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	stopped := ctx.Done()
	for {
		for stop == "" && len(errs) == 0 && ctx.Err() == nil {
			i := sc.next(pending, inFlight, partitions, memory, cpus)
			if i < 0 {
				break
			}
			graph := pending[i]
			launched, err := sc.launcher.launch(ctx, graph, done)
			if err != nil {
				errs = append(errs, err)
				break
			}
			if launched.stop != "" {
				stop = launched.stop
				slog.Info(meaningGraphPassStopsLine, "reason", stop, "in_flight", len(inFlight), "pending", len(pending))
				break
			}
			pending = slices.Delete(pending, i, i+1)
			if launched.started {
				inFlight[launched.backend] = &runningGraph{graph: graph, cpu: true}
				partitions[graph.Partition] = true
				memory += graph.memory
				cpus += 1 + sc.budget.Workers
			}
		}
		if len(inFlight) == 0 {
			break
		}
		var tick <-chan time.Time
		if ctx.Err() == nil && cpus > 0 {
			if timer == nil {
				timer = sc.clock.NewTimer(graphPhaseRead)
			}
			tick = timer.C()
		}
		select {
		case r := <-done:
			running := inFlight[r.backend]
			delete(inFlight, r.backend)
			delete(partitions, running.graph.Partition)
			memory -= running.graph.memory
			if running.cpu {
				cpus -= 1 + sc.budget.Workers
			}
			if r.err != nil {
				errs = append(errs, r.err)
			} else {
				built = append(built, running.graph.Index.Index)
			}
		case <-tick:
			timer = nil
			var claims []uint32
			for backend, r := range inFlight {
				if r.cpu {
					claims = append(claims, backend)
				}
			}
			past, err := sc.launcher.pastBuild(ctx, claims)
			if err != nil {
				slog.Warn(meaningGraphPhaseReadFailedLine, "error", err)
				continue
			}
			for _, backend := range past {
				if r, ok := inFlight[backend]; ok && r.cpu {
					r.cpu = false
					cpus -= 1 + sc.budget.Workers
				}
			}
		case <-stopped:
			stopped = nil
		}
	}
	if len(errs) == 0 && ctx.Err() != nil {
		return built, ctx.Err()
	}
	return built, errors.Join(errs...)
}

func (sc graphScheduler) next(pending []plannedGraph, inFlight map[uint32]*runningGraph, partitions map[string]bool, memory int64, cpus int) int {
	if len(inFlight) >= 2*sc.budget.CPUs || cpus+1+sc.budget.Workers > sc.budget.CPUs {
		return -1
	}
	for _, r := range inFlight {
		if r.graph.overCap() {
			return -1
		}
	}
	for i, g := range pending {
		if g.overCap() {
			if i == 0 && len(inFlight) == 0 {
				return i
			}
			return -1
		}
		if memory+g.memory <= sc.budget.MemoryBytes && !partitions[g.Partition] {
			return i
		}
	}
	return -1
}

const (
	meaningGraphPassStopsLine       = "dispatch: the meaning graph pass starts no more builds; it ends once its builds in flight return"
	meaningGraphPhaseReadFailedLine = "dispatch: reading the meaning graph builds' progress failed; their CPU claims stand until the next read"
	meaningGraphOverBudgetLine      = "dispatch: a meaning graph needs more memory than the graph builds' budget; it builds alone at the budget and outgrows into pgvector's slower build on disk"
	meaningGraphBuildingLine        = "dispatch: building a meaning graph"
	meaningGraphBuiltLine           = "dispatch: built a meaning graph"
)

const (
	graphStopFill        = "the meaning vector fill is not done or is paused"
	graphStopConnection  = "no connection of the shared pool came within the bound"
	graphStopSearchBuild = "the search index build holds its advisory lock (store.SearchIndexLockKey)"
	graphStopGiveWay     = "the index upkeep holds its maintenance key"
)

func (s *Store) runMeaningGraphBuilds(ctx context.Context, budget GraphBuildBudget, builds []MeaningGraphBuild) (built []string, err error) {
	if len(builds) == 0 {
		return nil, nil
	}
	budget = budget.resolved()
	pooled, err := s.acquireIndexBuildSession(ctx, meaningVectorsIndexLockKey, ErrMeaningVectorIndexBuildHeld)
	if err != nil {
		return nil, err
	}
	defer func() {
		err = s.finishIndexBuildSession(ctx, pooled, meaningVectorsIndexLockKey, "the meaning vector index build lock", err)
	}()
	conn := pooled.Conn()
	held, err := advisoryKeyHeld(ctx, conn, MeaningGraphBuildsKey)
	if err != nil {
		return nil, fmt.Errorf("read whether meaning graph builds run: %w", err)
	}
	if held {
		return nil, fmt.Errorf("another process's meaning graph builds still run (store.MeaningGraphBuildsKey): %w", ErrMeaningVectorIndexBuildHeld)
	}
	locking := s.IndexBuildLocking()
	locking.IndexBuildTimeout = budget.lockTimeout
	pass := &graphPass{s: s, coordinator: conn, locking: locking, workers: budget.Workers}
	return graphScheduler{budget: budget, launcher: pass, clock: s.clk()}.run(ctx, planMeaningGraphs(builds, budget))
}

type graphPass struct {
	s           *Store
	coordinator *pgx.Conn
	locking     pgmigrate.Locking
	workers     int
}

func (p *graphPass) launch(ctx context.Context, graph plannedGraph, done chan<- graphReturn) (graphLaunch, error) {
	var fillDone, paused bool
	if err := p.coordinator.QueryRow(ctx, `select done, paused from public.meaning_vectors_fill where singleton`).Scan(&fillDone, &paused); err != nil {
		return graphLaunch{}, fmt.Errorf("read meaning vector fill: %w", err)
	}
	if !fillDone || paused {
		return graphLaunch{stop: graphStopFill}, nil
	}
	build := graph.Index
	table := pgx.Identifier{cmp.Or(build.Schema, "public"), build.Table}.Sanitize()
	state, err := searchIndexStateOn(ctx, p.coordinator, table, build.Index)
	if err != nil {
		return graphLaunch{}, err
	}
	if state == searchIndexValid {
		return graphLaunch{}, nil
	}
	worker := poolguard.ForConcurrentWorker(ctx)
	waiting, cancel := p.s.clk().WithTimeout(worker, p.s.lockTimeout())
	pooled, err := p.s.Pool.Acquire(waiting)
	cancel()
	if err != nil {
		if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			return graphLaunch{stop: graphStopConnection}, nil
		}
		return graphLaunch{}, fmt.Errorf("take a connection for meaning graph %s: %w", build.Index, err)
	}
	conn := pooled.Conn()
	if err := p.s.locking.PinSession(ctx, conn); err != nil {
		return graphLaunch{}, errors.Join(err, p.s.endGraphBuildSession(ctx, pooled, nil))
	}
	if err := readyMeaningGraphBuildSession(ctx, conn); err != nil {
		return graphLaunch{}, errors.Join(fmt.Errorf("ready meaning graph %s's session: %w", build.Index, err), p.s.endGraphBuildSession(ctx, pooled, nil))
	}
	stop, err := p.othersRun(ctx)
	if err != nil || stop != "" {
		return graphLaunch{stop: stop}, errors.Join(err, p.s.endGraphBuildSession(ctx, pooled, nil))
	}
	settings := graph.settings(p.workers)
	build.Settings = &settings
	if graph.overCap() {
		slog.Warn(meaningGraphOverBudgetLine, "index", build.Index, "need", graph.need, "budget", graph.memory)
	}
	backend := conn.PgConn().PID()
	go func() {
		started := time.Now()
		slog.Info(meaningGraphBuildingLine, "index", build.Index, "maintenance_work_mem", build.Settings.MaintenanceWorkMem,
			"workers", build.Settings.ParallelWorkers, "leftover", state == searchIndexLeftover)
		var outlived bool
		err := p.locking.RetryMaintenanceDeadlocks(worker, build.Name, func(ctx context.Context) error {
			var err error
			outlived, err = p.s.buildOutlivingContext(ctx, pooled, build.Index, table, func(sent func()) error {
				return p.locking.ExecIndexBuildOutlivingCancel(ctx, conn, build, nil, sent)
			})
			return err
		})
		if !outlived {
			err = p.s.endGraphBuildSession(worker, pooled, err)
		}
		if err != nil {
			err = fmt.Errorf("build meaning graph %s: %w", build.Index, err)
		} else {
			slog.Info(meaningGraphBuiltLine, "index", build.Index, "took", time.Since(started).String())
		}
		done <- graphReturn{backend: backend, err: err}
	}()
	return graphLaunch{started: true, backend: backend}, nil
}

func (p *graphPass) othersRun(ctx context.Context) (string, error) {
	held, err := advisoryKeyHeld(ctx, p.coordinator, SearchIndexLockKey)
	if err != nil {
		return "", fmt.Errorf("read whether a search index build runs: %w", err)
	}
	if held {
		return graphStopSearchBuild, nil
	}
	if g := p.s.locking.GiveWay; g != nil {
		if err := p.coordinator.QueryRow(ctx, advisoryPairHeldSQL, g.Namespace, g.Key).Scan(&held); err != nil {
			return "", fmt.Errorf("read whether the index upkeep holds its key: %w", err)
		}
		if held {
			return graphStopGiveWay, nil
		}
	}
	return "", nil
}

func (p *graphPass) pastBuild(ctx context.Context, backends []uint32) ([]uint32, error) {
	rows, err := p.coordinator.Query(ctx, `select pid::bigint from pg_catalog.pg_stat_progress_create_index
		where pid = any($1::int[]) and phase in ('waiting for old snapshots', 'waiting for readers before marking dead', 'waiting for readers before dropping')`, backends)
	if err != nil {
		return nil, err
	}
	pids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, err
	}
	past := make([]uint32, 0, len(pids))
	for _, pid := range pids {
		past = append(past, uint32(pid))
	}
	return past, nil
}

func (s *Store) endGraphBuildSession(ctx context.Context, pooled *pgxpool.Conn, err error) error {
	conn := pooled.Conn()
	var keyErr error
	if !conn.IsClosed() {
		unlock, cancel := duty.LeaseCall()
		var freed bool
		if unlockErr := conn.QueryRow(unlock, `select pg_advisory_unlock_shared($1)`, pgx.QueryExecModeExec, MeaningGraphBuildsKey).Scan(&freed); unlockErr != nil {
			keyErr = fmt.Errorf("the meaning graph builds' key was not freed, so it is held until Postgres ends its closed connection's session: unlock: %w", unlockErr)
		}
		cancel()
	}
	closeAndDrop(ctx, pooled, s.lockTimeout())
	pgmigrate.DiagnoseLockTimeout(ctx, err)
	return errors.Join(err, keyErr)
}

const advisoryKeyHeldSQL = `select exists (select from pg_catalog.pg_locks
	where locktype = 'advisory' and granted and objsubid = 1
	  and database = (select oid from pg_catalog.pg_database where datname = pg_catalog.current_database())
	  and classid = (($1::bigint >> 32) & 4294967295)::oid and objid = ($1::bigint & 4294967295)::oid)`

const advisoryPairHeldSQL = `select exists (select from pg_catalog.pg_locks
	where locktype = 'advisory' and granted and objsubid = 2
	  and database = (select oid from pg_catalog.pg_database where datname = pg_catalog.current_database())
	  and classid = ($1::int4::bigint & 4294967295)::oid and objid = ($2::int4::bigint & 4294967295)::oid)`

func advisoryKeyHeld(ctx context.Context, q Queryer, key int64) (bool, error) {
	var held bool
	err := q.QueryRow(ctx, advisoryKeyHeldSQL, key).Scan(&held)
	return held, err
}

// MeaningGraphBuildsRun reads, on a pooled connection, whether a session holds
// MeaningGraphBuildsKey: whether some process's meaning graph builds run. The index upkeep starts no
// rebuild while they do.
func (s *Store) MeaningGraphBuildsRun(ctx context.Context) (bool, error) {
	held, err := advisoryKeyHeld(ctx, s.Pool, MeaningGraphBuildsKey)
	if err != nil {
		return false, fmt.Errorf("read whether meaning graph builds run: %w", err)
	}
	return held, nil
}
