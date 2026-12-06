package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// checkCopyComplete is `loadgen copy -check-complete`: it refuses unless copyID names a copy that
// finished every step in public.loadtest_copy_progress. cluster.sh start --reuse-copy calls it in
// the run's runner after the target guard, so Dispatch starts only on a scratch copy that holds
// the named, finished copy (reuse_check_complete). It writes nothing: it reads the copy's progress
// rows in one read-only transaction and returns nil only when every step the copy records is done,
// naming in its refusal the first replica table the copy did not reach (or the first later step
// still pending), or that the copy id holds no rows at all.
//
// A copy's last recorded step is the rebuild: copyMultiplier.rebuild writes its row with
// copyProgress.mark(copyStepRebuild), the last progress write of multiplyCopy, so the copy already
// records that it finished every step and nothing new is needed.
// Every step gates on the prior step's row (copyProgress.done), so the pipeline is strictly
// sequential: every expected row being present up to and including the rebuild means the copy ran
// to the end. The walk below reports the earliest missing row so a stopped copy names where it
// stopped; the time-shift rows (one per time-column table) are left out of the walk because their
// table set belongs to shiftTimes alone, and any copy that reached a replica has already shifted.
func checkCopyComplete(ctx context.Context, database *store.Store, copyID string, logger *log.Logger) error {
	copyID = strings.TrimSpace(copyID)
	if copyID == "" {
		return errors.New("-check-complete requires -copy-id")
	}

	// A clone that was never copied holds no progress table at all.
	var reg *string
	if err := database.Pool.QueryRow(ctx, `select to_regclass('public.loadtest_copy_progress')::text`).Scan(&reg); err != nil {
		return fmt.Errorf("look up public.loadtest_copy_progress: %w", err)
	}
	if reg == nil {
		return fmt.Errorf("copy %q is not complete: this database holds no public.loadtest_copy_progress table, so no copy has run on it", copyID)
	}

	// The ordered replicate tables the copy writes, read from the catalog exactly as multiplyCopy
	// reads them, so the refusal names the first table and replica the copy did not reach, in the
	// order the copy writes them.
	meta, err := loadCopyTableMeta(ctx, database.Pool)
	if err != nil {
		return err
	}
	replicaTables, _ := copyReplicatedTables(meta)

	// Read every progress row of this copy in one read-only transaction; the check writes nothing.
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	rows, err := tx.Query(ctx, `select step, table_name, replica
		from public.loadtest_copy_progress where copy_id = $1`, copyID)
	if err != nil {
		return fmt.Errorf("read public.loadtest_copy_progress for %q: %w", copyID, err)
	}
	present := map[copyProgressStep]bool{}
	for rows.Next() {
		var k copyProgressStep
		if err := rows.Scan(&k.step, &k.table, &k.replica); err != nil {
			rows.Close()
			return err
		}
		present[k] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}

	if len(present) == 0 {
		return fmt.Errorf("copy %q is not complete: public.loadtest_copy_progress holds no row for it (a foreign or never-run copy id)", copyID)
	}

	// The census row carries the record the census wrote, whose multiple is m: the copy writes
	// replicas 1..m-1, so m sets how many replicate and rooms rows a finished copy holds. savedRecord
	// names a census record that does not decode, so a check never passes a copy whose census row is
	// unreadable by reading its multiple as zero.
	rec, err := (copyProgress{pool: database.Pool, copyID: copyID}).savedRecord(ctx)
	if err != nil {
		return err
	}
	multiple := 0
	if rec != nil {
		multiple = rec.Multiple
	}

	// Walk the copy's steps in the order it writes them; the first with no row is where the copy
	// stopped. census, the private-text scrub and the maps run once; every embeddings HNSW index
	// is dropped before the time shift; then, per replica, each replicate table and that replica's
	// rooms, as multiplyCopy writes them; then every recorded HNSW index is rebuilt and the project
	// numbers and the rebuild run once.
	var missing *copyProgressStep
	need := func(step, table string, replica int) {
		if missing != nil {
			return
		}
		if !present[copyProgressStep{step: step, table: table, replica: replica}] {
			k := copyProgressStep{step: step, table: table, replica: replica}
			missing = &k
		}
	}
	need(copyStepCensus, "", 0)
	need(copyStepScrub, "", 0)
	need(copyStepMaps, "", 0)
	need(copyStepDropIndex, "", 0)
	for r := 1; r < multiple; r++ {
		for _, table := range replicaTables {
			need(copyStepReplicate, table, r)
		}
		need(copyStepRooms, "", r)
	}
	need(copyStepBuildIndex, "", 0)
	need(copyStepNumbers, "", 0)
	need(copyStepRebuild, "", 0)

	if missing != nil {
		return copyIncompleteError(copyID, *missing)
	}
	if logger != nil {
		logger.Printf("copy %s is complete: every step of public.loadtest_copy_progress is recorded", copyID)
	}
	return nil
}

// copyProgressStep is one row's identity in public.loadtest_copy_progress.
type copyProgressStep struct {
	step    string
	table   string
	replica int
}

// copyIncompleteError refuses copyID, naming the first step it did not record.
func copyIncompleteError(copyID string, k copyProgressStep) error {
	switch k.step {
	case copyStepReplicate:
		return fmt.Errorf("copy %q is not complete: table %q replica %d is not copied in public.loadtest_copy_progress (the copy stopped before it)", copyID, k.table, k.replica)
	case copyStepRooms:
		return fmt.Errorf("copy %q is not complete: replica %d's rooms are not seeded in public.loadtest_copy_progress (the copy stopped before it)", copyID, k.replica)
	default:
		return fmt.Errorf("copy %q is not complete: step %q is not recorded in public.loadtest_copy_progress (the copy stopped before it)", copyID, k.step)
	}
}
