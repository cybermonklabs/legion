package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// copySlowIndexWeight is how many times longer a byte of an hnsw or bm25 index takes to build than a
// byte of a btree, roughly, on a copy of ten times production's data.
const copySlowIndexWeight = 1

const copyWorkerCountEvery = 15 * time.Second

// weight orders the builds by the time they are expected to take, which their sizes alone do not: a
// btree twice as large as an hnsw index is built in a fraction of its time.
func (b copyIndexBuild) weight() int64 {
	if strings.Contains(b.definition, " USING hnsw ") || strings.Contains(b.definition, " USING bm25 ") {
		return copySlowIndexWeight * b.bytes
	}
	return b.bytes
}

// buildIndex builds one index in one recorded step, so a copy that ends inside it holds neither the
// index nor its record.
func (mp *copyMultiplier) buildIndex(ctx context.Context, logger *log.Logger, build copyIndexBuild, began time.Time, left int) (time.Duration, error) {
	if _, err := mp.runStep(ctx, copyStepBuildIndex+" "+build.name, "", 0, func(tx pgx.Tx) error {
		memory, workers, err := build.set.useLimits(ctx, tx)
		if err != nil {
			return err
		}
		logger.Printf("building the index %s of %s from %s with maintenance_work_mem %s and max_parallel_maintenance_workers %s; %d index builds left after it",
			build.name, build.set.table, began.UTC().Format(time.RFC3339), memory, workers, left)
		if build.set.sessions > 1 {
			defer mp.countIndexWorkers(ctx, logger, build, tx.Conn().PgConn().PID())()
		}
		_, err = tx.Exec(ctx, build.definition)
		return err
	}); err != nil {
		return 0, fmt.Errorf("build the index %s of %s: %w", build.name, build.set.table, err)
	}
	took := time.Since(began)
	logger.Printf("built the index %s of %s in %s, from %s", build.name, build.set.table, took.Round(time.Millisecond), began.UTC().Format(time.RFC3339))
	return took, nil
}

// countIndexWorkers logs, once the function it returns is called, the most parallel workers that the
// build on the session pid was seen with. A server that has fewer free than the build asks for starts
// fewer and says so nowhere, and pg_stat_activity shows only the ones that run at the time.
func (mp *copyMultiplier) countIndexWorkers(ctx context.Context, logger *log.Logger, build copyIndexBuild, pid uint32) (stop func()) {
	every := cmp.Or(build.set.countEvery, copyWorkerCountEvery)
	ctx, cancel := context.WithCancel(ctx)
	most := make(chan int)
	go func() {
		seen := -1
		defer func() { most <- seen }()
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(every):
			}
			var running int
			if err := mp.db.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity where leader_pid = $1`, int64(pid)).Scan(&running); err == nil {
				seen = max(seen, running)
			}
		}
	}()
	return func() {
		cancel()
		if seen := <-most; seen >= 0 {
			logger.Printf("the build of %s asked for up to %d parallel workers and was seen with %d at most, by a count every %s", build.name, build.set.workers, seen, every)
		}
	}
}

type copyIndexRun struct {
	build copyIndexBuild
	began time.Time
	took  time.Duration
	err   error
}

// buildIndexesAtOnce builds the indexes left on up to sessions sessions, the longest first, since a
// long build that begins last would run on alone. After a failed build or a stop it begins no further
// build and waits for the running ones: each that ends is recorded, and the next start builds only what
// is left. A failed build's error goes before a stop's, and into the log at once, since the running
// builds can take hours more.
func (mp *copyMultiplier) buildIndexesAtOnce(ctx context.Context, logger *log.Logger, endBy time.Time, left []copyIndexBuild, sessions int) error {
	slices.SortStableFunc(left, func(a, b copyIndexBuild) int { return cmp.Compare(b.weight(), a.weight()) })
	logger.Printf("building %d indexes on up to %d sessions, the longest first", len(left), sessions)
	ended := make(chan copyIndexRun)
	var done, running []copyIndexRun
	var failed, stopped error
	for {
		for failed == nil && stopped == nil && len(left) > 0 && len(running) < sessions {
			run := copyIndexRun{build: left[0], began: time.Now()}
			logIndexForecast(logger, done, running, left, sessions, run.began, endBy)
			if !endBy.IsZero() && len(done) > 0 && run.began.After(endBy) {
				stopped = errors.New("stopped after -end-by")
				break
			}
			left = left[1:]
			running = append(running, run)
			go func(after int) {
				run.took, run.err = mp.buildIndex(ctx, logger, run.build, run.began, after)
				ended <- run
			}(len(left))
		}
		if len(running) == 0 {
			return cmp.Or(failed, stopped)
		}
		run := <-ended
		running = slices.DeleteFunc(running, func(r copyIndexRun) bool { return r.build.name == run.build.name })
		if run.err != nil {
			logger.Printf("%v; no further index build begins, and %d run on", run.err, len(running))
			failed = cmp.Or(failed, run.err)
			continue
		}
		done = append(done, run)
		stopped = cmp.Or(stopped, mp.stopper.step())
	}
}

// logIndexForecast logs, for a copy with an -end-by, when the builds left and the running ones end where
// each build left goes to the session that is free first. It stops nothing: by then the replicas are
// written, and a stop would throw away hours of a good copy for a forecast that can be far too long.
// A build is forecast from its weight at the slowest pace so far, and at the longest build so far where
// that is less or the index has no recorded size: a small index can take long for its size. A running
// build counts with its time so far, so the forecast is too short until the longest one has ended.
func logIndexForecast(logger *log.Logger, done, running []copyIndexRun, left []copyIndexBuild, sessions int, now, endBy time.Time) {
	if endBy.IsZero() || len(done) == 0 {
		return
	}
	var longest time.Duration
	var pace float64
	add := func(build copyIndexBuild, took time.Duration) {
		longest = max(longest, took)
		if weight := build.weight(); weight > 0 {
			pace = max(pace, float64(took)/float64(weight))
		}
	}
	for _, run := range done {
		add(run.build, run.took)
	}
	for _, run := range running {
		add(run.build, now.Sub(run.began))
	}
	forecast := func(build copyIndexBuild) time.Duration {
		if weight := build.weight(); pace > 0 && weight > 0 {
			return time.Duration(min(float64(longest), pace*float64(weight)))
		}
		return longest
	}
	busy := make([]time.Duration, sessions)
	for i, run := range running {
		busy[i] = max(0, forecast(run.build)-now.Sub(run.began))
	}
	for _, build := range left {
		busy[0] += forecast(build)
	}
	need := slices.Max(busy)
	end, against := now.Add(need), "not after"
	if end.After(endBy) {
		against = "after"
	}
	logger.Printf("the %d index builds left and the %d running need about %s on %d sessions, so these indexes are built at about %s, %s -end-by %s; the longest build took %s so far",
		len(left), len(running), need.Round(time.Second), sessions, end.UTC().Format(time.RFC3339), against, endBy.UTC().Format(time.RFC3339), longest.Round(time.Second))
}

type copyIndexServer struct {
	sharedBuffers         int64
	workerProcesses, used int
}

// copyServerProcesses are the types of the server's processes that take none of its
// max_worker_processes. A process of any other type does, and so may one whose type the login may not
// read.
var copyServerProcesses = []string{
	"archiver", "autovacuum launcher", "autovacuum worker", "background writer", "checkpointer", "client backend", "dead-end client backend", "io worker",
	"logger", "slotsync worker", "standalone backend", "startup", "walreceiver", "walsender", "walsummarizer", "walwriter",
}

// requireIndexSessions refuses index builds at once that the server has no memory or no workers for,
// at the start: the first build comes hours into the copy, and a server that runs out of memory there
// ends every session of it.
func requireIndexSessions(ctx context.Context, pool *store.Pool, opts copyOptions) error {
	if opts.IndexBuilds < 2 {
		return nil
	}
	var server copyIndexServer
	if err := pool.QueryRow(ctx, `select pg_size_bytes(current_setting('shared_buffers')), current_setting('max_worker_processes')::int,
			(select count(*) from pg_stat_activity where coalesce(backend_type, '') <> all($1))`, copyServerProcesses).
		Scan(&server.sharedBuffers, &server.workerProcesses, &server.used); err != nil {
		return fmt.Errorf("read the server's memory and worker processes: %w", err)
	}
	return server.holds(opts)
}

func (s copyIndexServer) holds(opts copyOptions) error {
	tuples, vectors := copyIndexSets(opts)
	var memory, workers int
	for _, set := range []copyIndexSet{tuples, vectors, copyPartitionIndexSet(opts), copySearchIndexSet(opts)} {
		memory, workers = max(memory, set.memoryGiB), max(workers, set.workers)
	}
	const gib = 1 << 30
	instance, _ := tierMemoryMiB(opts.InstanceTier)
	var refusals []error
	if need := int64(opts.IndexBuilds*memory)*gib + s.sharedBuffers; need > instance<<20 {
		refusals = append(refusals, fmt.Errorf("-index-builds %d with up to %d GiB each and the server's shared_buffers of %.1f GiB need %.1f GiB, more than the %.1f GiB of -instance-tier %s",
			opts.IndexBuilds, memory, float64(s.sharedBuffers)/gib, float64(need)/gib, float64(instance)/1024, opts.InstanceTier))
	}
	if need := opts.IndexBuilds*workers + s.used; workers > 0 && need > s.workerProcesses {
		refusals = append(refusals, fmt.Errorf("-index-builds %d with up to %d parallel workers each (-tuple-index-workers) beside the %d background workers the server runs need the instance's flag max_worker_processes at %d or more, and it is %d",
			opts.IndexBuilds, workers, s.used, need, s.workerProcesses))
	}
	return errors.Join(refusals...)
}
