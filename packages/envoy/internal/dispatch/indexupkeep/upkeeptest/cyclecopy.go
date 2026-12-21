package upkeeptest

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CycleCopyOptions are cf-cycle-copy's: the copy, its writer, and the cycle's limit.
type CycleCopyOptions struct {
	Copy       CopyOptions
	Mix        string
	Scale      float64
	CycleLimit time.Duration
	// BuildWorkers and BuildMemory set the server's build setting; empty keeps its defaults, the
	// measured setting a production-sized run needs. A scratch server whose /dev/shm cannot hold the
	// default's segment runs with 0 workers.
	BuildWorkers, BuildMemory string
}

// WarmUp is how long the writer runs before the server starts and before a judged window, so every
// pending row's life, at most 65 s from its arrival to its settle, runs inside it at its steady rate.
const WarmUp = 2 * time.Minute

// CycleCopy runs cf-cycle-copy in the harness's migrated database. It builds the copy in its
// embeddings table (BuildCopy with Migrated), starts the writer and the sampler, then a server that
// names public.embeddings, whose option the copy leaves off, with the fixed gauge passing every
// guard, and judges the server's own cycle: each HNSW index the retired-index list does not name
// (copyWants, which refuses a copy that still holds one the list names) rebuilt and the cleanup
// completed within CycleLimit of the cycle's due time (cycle_within_limit), with the writer
// committing every row it offered over the run (writer_rates). Each rebuild's and the cleanup's
// line, the indexes judged, the smallest of them at the cycle's first statement (smallestWanted),
// the cycle's duration and whether its cleanup completed, the sizes before and after, and the
// database's and the write-ahead log's growth are recorded. A cleanup that has not completed when
// the wait gives up, CycleLimit and 30 minutes after the server starts, leaves the duration a lower
// bound, ending at that give-up. A server whose cycle starts with its cleanup, such as the wrong
// build cleanup-first, is judged and recorded the same way.
func (h Harness) CycleCopy(ctx context.Context, o CycleCopyOptions) (err error) {
	if !o.Copy.Migrated {
		return errors.New("cf-cycle-copy builds its copy in the migrated embeddings table")
	}
	if o.CycleLimit <= 0 {
		return errors.New("cf-cycle-copy needs a positive cycle limit")
	}
	if err = h.holdsBuildSegment(ctx, o.BuildWorkers, o.BuildMemory); err != nil {
		return err
	}
	summary, err := BuildCopy(ctx, o.Copy)
	if err != nil {
		return err
	}
	if err = h.record("copy-summary", json.RawMessage(summary)); err != nil {
		return err
	}
	hnsw, err := migratedHNSW(filepath.Join(o.Copy.Dir, "setup.json"))
	if err != nil {
		return err
	}
	want, err := copyWants(hnsw)
	if err != nil {
		return err
	}
	before, err := h.copyReading(ctx)
	if err != nil {
		return err
	}
	sampler, err := StartSampler(ctx, o.Copy, "sampler")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, sampler.Stop()) }()
	started := time.Now()
	writer, err := StartWriter(ctx, o.Copy, "writer", o.Mix, o.Scale)
	if err != nil {
		return err
	}
	writerStopped := false
	defer func() {
		if !writerStopped {
			err = errors.Join(err, writer.Stop())
		}
	}()
	if err = h.wait(ctx, "the writer's warm-up", func() (bool, error) {
		if exited, exit := writer.Exited(); exited {
			return false, fmt.Errorf("writer.py exited: %v", exit)
		}
		return time.Since(started) > WarmUp, nil
	}); err != nil {
		return err
	}
	if err = WriteGauge(h.GaugeFile, Passing()); err != nil {
		return err
	}
	env := map[string]string{"DISPATCH_INDEX_UPKEEP_BUILD_WORKERS": o.BuildWorkers, "DISPATCH_INDEX_UPKEEP_BUILD_MEMORY": o.BuildMemory}
	p, err := h.start("cycle-copy", "public.embeddings", env)
	if err != nil {
		return err
	}
	defer stopped(&err, p)
	cycleCtx, cancel := bounded(ctx, o.CycleLimit+30*time.Minute)
	defer cancel()
	// The record holds the cycle's due time from its first pass until its cleanup completes, which
	// clears it; it is read once the cycle's first statement, a rebuild or the cleanup, has started.
	// The sizes read then are the ones the server ordered the cycle by.
	var due time.Time
	var atFirst []Index
	if _, err = h.waitLine(cycleCtx, "the cycle's first statement", p, 0, indexupkeep.LineStarted, "public.embeddings", nil); err == nil {
		due, err = h.cycleDueAt(ctx, "public.embeddings")
	}
	if err == nil {
		atFirst, err = h.Indexes(ctx, "public.embeddings")
	}
	if err != nil {
		return failed("cycle_within_limit", "%v", err)
	}
	smallest := smallestWanted(want, atFirst)
	cleanup, waitErr := h.waitLine(cycleCtx, "the cycle's cleanup", p, 0, indexupkeep.LineCleanup, "public.embeddings",
		field("outcome", string(indexupkeep.OutcomeCompleted)))
	ended := time.Now()
	var rebuilt []string
	for _, l := range after(p, 0, indexupkeep.LineRebuild, "public.embeddings") {
		if l.Field("outcome") == string(indexupkeep.OutcomeCompleted) {
			rebuilt = append(rebuilt, unqualified(l.Field("index")))
		}
	}
	writerStopped = true
	stopErr := writer.Stop()
	rates, ratesErr := WriterRates(ctx, o.Copy, writer, o.Mix, o.Scale, time.Since(started)-WarmUp)
	afterCycle, readErr := h.copyReading(ctx)
	recordErr := h.record("cycle", map[string]any{
		"due": due, "cleanup_ended": ended, "cycle_seconds": ended.Sub(due).Seconds(), "cycle_limit": o.CycleLimit.String(),
		"cleanup_completed": cleanup.Field("outcome") == string(indexupkeep.OutcomeCompleted),
		"rebuilt":           rebuilt, "wanted": want, "smallest_wanted": smallest,
		"indexes_at_first_statement": atFirst, "cleanup": cleanup,
		"rebuild_lines": after(p, 0, indexupkeep.LineRebuild, "public.embeddings"),
		"refusals":      len(after(p, 0, indexupkeep.LineRefused, "public.embeddings")),
		"before":        before, "after": afterCycle, "writer_rates": json.RawMessage(rates)})
	if judged := judgeCycleWithinLimit(due, ended, o.CycleLimit, rebuilt, want, cleanup); judged != nil {
		return errors.Join(judged, waitErr)
	}
	return errors.Join(stopErr, ratesErr, readErr, recordErr)
}

// holdsBuildSegment refuses, before anything is built, a scratch server that cannot hold the
// shared-memory segment the build setting asks for: a parallel HNSW build takes one segment of its
// maintenance_work_mem whatever the index's size, and a server whose dynamic shared memory goes to a
// /dev/shm smaller than that refuses every build at once with SQLSTATE 53100. The copy would then
// report its cycle as never completed, which is the wrong build's behaviour, not the head's. workers
// and memory are the run's build setting as the server reads them, empty for the server's defaults
// (4 workers and 44 GB). A build with no workers takes no segment and is always held. A server
// whose segments go anywhere but /dev/shm (dynamic_shared_memory_type sysv or mmap) is admitted:
// the kernel's shared-memory limits bound it, which this read cannot see, and the builds Job's
// route for a production-sized setting is sysv with PostgreSQL memory for the segment
// (scripts/e2e/docs/index-upkeep-cycle-copy.md).
func (h Harness) holdsBuildSegment(ctx context.Context, workers, memory string) error {
	count := indexupkeep.DefaultBuildWorkers
	if workers != "" {
		parsed, err := strconv.Atoi(workers)
		if err != nil {
			return fmt.Errorf("the build workers %q: %w", workers, err)
		}
		count = parsed
	}
	if count <= 0 {
		return nil
	}
	bytes, err := indexupkeep.ParseMemory(cmp.Or(memory, indexupkeep.DefaultBuildMemory))
	if err != nil {
		return err
	}
	var dsm string
	if err = h.DB.Pool.QueryRow(ctx, `select current_setting('dynamic_shared_memory_type')`).Scan(&dsm); err != nil {
		return err
	}
	if dsm != "posix" {
		return nil
	}
	shm, err := h.serverShm(ctx)
	if err != nil {
		return err
	}
	if shm >= bytes {
		return nil
	}
	return fmt.Errorf("cf-cycle-copy's build setting, %d workers and %s, asks each build for a shared-memory segment of %d bytes, "+
		"and the scratch server keeps its dynamic shared memory in a /dev/shm of %d bytes (dynamic_shared_memory_type %q): "+
		"every rebuild would end at once with SQLSTATE 53100. Give the server dynamic_shared_memory_type sysv with memory for the "+
		"segment, or run with fewer build workers", count, cmp.Or(memory, indexupkeep.DefaultBuildMemory), bytes, shm, dsm)
}

// migratedHNSW is the HNSW index names setup.json recorded of the migrated table.
func migratedHNSW(setupJSON string) ([]string, error) {
	raw, err := os.ReadFile(setupJSON)
	if err != nil {
		return nil, err
	}
	var setup struct {
		Migrated [][4]any `json:"migrated_indexes"`
	}
	if err = json.Unmarshal(raw, &setup); err != nil {
		return nil, err
	}
	var names []string
	for _, x := range setup.Migrated {
		if name, ok := x[0].(string); ok && x[1] == "hnsw" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("%s records no HNSW index of the migrated table", setupJSON)
	}
	return names, nil
}

// cycleWants splits hnsw, the HNSW indexes setup.json recorded of the migrated table, into those the
// server's cycle must rebuild and those the retired-index list names (store.IndexRetired, asked of
// each as public.<name>), which the server never rebuilds (spec R7) and drops once it serves. Each
// keeps hnsw's order, and each is an empty list, not nil, where it holds no name, so the cycle's
// record writes [] for an empty wanted set.
func cycleWants(hnsw []string) (wanted, retired []string) {
	wanted, retired = []string{}, []string{}
	for _, name := range hnsw {
		if store.IndexRetired("public." + name) {
			retired = append(retired, name)
		} else {
			wanted = append(wanted, name)
		}
	}
	return wanted, retired
}

// copyWants is the HNSW indexes of the copy that the server's cycle must rebuild (cycleWants). It
// refuses a copy whose setup.json records an index the retired-index list names, naming each: the
// driver drops those after its migrations (store.RetireIndexes), as a server does once it serves,
// so the copy starts as production stands when a deployment names embeddings. One still standing
// means that step did not run, and the copy would start from another state, a graph the setup built
// that the server drops during the cycle and whose drop can cancel the cycle's cleanup.
func copyWants(hnsw []string) ([]string, error) {
	want, retired := cycleWants(hnsw)
	if len(retired) > 0 {
		return nil, fmt.Errorf("setup.json recorded the retired indexes %q of the migrated table: the driver did not retire them before the copy (store.RetireIndexes), so the copy does not start as production stands when a deployment names it", retired)
	}
	return want, nil
}

// smallestWanted is the index of want the cycle rebuilds first, the smallest of indexes (by name
// between equal sizes), as the server orders its cycle (indexupkeep.NextStatement): the index the
// wrong build cycle-skips-smallest leaves out. It is "" where indexes holds none of want.
func smallestWanted(want []string, indexes []Index) string {
	var smallest *Index
	for i := range indexes {
		index := &indexes[i]
		if !slices.Contains(want, index.Name) {
			continue
		}
		if smallest == nil || index.Bytes < smallest.Bytes || index.Bytes == smallest.Bytes && index.Name < smallest.Name {
			smallest = index
		}
	}
	if smallest == nil {
		return ""
	}
	return smallest.Name
}

// copyReading is what the run records of the copy at one moment: each index's size, the table's
// counters, the database's size and the write-ahead log's position.
func (h Harness) copyReading(ctx context.Context) (map[string]any, error) {
	indexes, err := h.Indexes(ctx, "public.embeddings")
	if err != nil {
		return nil, err
	}
	sizes := map[string]int64{}
	for _, x := range indexes {
		sizes[x.Name] = x.Bytes
	}
	counters, err := h.TableCounters(ctx, "public.embeddings")
	if err != nil {
		return nil, err
	}
	var database int64
	var lsn string
	if err = h.DB.Pool.QueryRow(ctx, `select pg_catalog.pg_database_size(pg_catalog.current_database()),
		pg_catalog.pg_current_wal_lsn()::text`).Scan(&database, &lsn); err != nil {
		return nil, err
	}
	return map[string]any{"at": time.Now().UTC(), "index_bytes": sizes, "counters": counters,
		"database_bytes": database, "wal_lsn": lsn}, nil
}
