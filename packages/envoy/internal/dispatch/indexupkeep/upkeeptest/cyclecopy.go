package upkeeptest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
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
// guard, and judges the server's own cycle: each HNSW index rebuilt and the cleanup completed within
// CycleLimit of the cycle's due time (cycle_within_limit), with the writer committing every row it
// offered over the run (writer_rates). Each rebuild's and the cleanup's line, the sizes before and
// after, and the database's and the write-ahead log's growth are recorded.
func (h Harness) CycleCopy(ctx context.Context, o CycleCopyOptions) (err error) {
	if !o.Copy.Migrated {
		return errors.New("cf-cycle-copy builds its copy in the migrated embeddings table")
	}
	if o.CycleLimit <= 0 {
		return errors.New("cf-cycle-copy needs a positive cycle limit")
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
	// clears it; it is read once the first rebuild has started.
	var due time.Time
	if _, err = h.waitLine(cycleCtx, "the cycle's first rebuild", p, 0, indexupkeep.LineStarted, "public.embeddings",
		field("statement", string(indexupkeep.StatementRebuild))); err == nil {
		due, err = h.cycleDueAt(ctx, "public.embeddings")
	}
	if err != nil {
		return failed("cycle_within_limit", "%v", err)
	}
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
		"due": due, "cleanup_ended": ended, "cycle_limit": o.CycleLimit.String(), "rebuilt": rebuilt,
		"rebuild_lines": after(p, 0, indexupkeep.LineRebuild, "public.embeddings"), "cleanup": cleanup,
		"refusals": len(after(p, 0, indexupkeep.LineRefused, "public.embeddings")),
		"before":   before, "after": afterCycle, "writer_rates": json.RawMessage(rates)})
	if judged := judgeCycleWithinLimit(due, ended, o.CycleLimit, rebuilt, hnsw, cleanup); judged != nil {
		return errors.Join(judged, waitErr)
	}
	return errors.Join(stopErr, ratesErr, readErr, recordErr)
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
