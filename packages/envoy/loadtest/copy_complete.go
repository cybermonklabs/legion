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

func checkCopyComplete(ctx context.Context, database *store.Store, copyID string, logger *log.Logger) error {
	copyID = strings.TrimSpace(copyID)
	if copyID == "" {
		return errors.New("-check-complete requires -copy-id")
	}

	var reg *string
	if err := database.Pool.QueryRow(ctx, `select to_regclass('public.loadtest_copy_progress')::text`).Scan(&reg); err != nil {
		return fmt.Errorf("look up public.loadtest_copy_progress: %w", err)
	}
	if reg == nil {
		return fmt.Errorf("copy %q is not complete: this database holds no public.loadtest_copy_progress table, so no copy has run on it", copyID)
	}

	meta, err := loadCopyTableMeta(ctx, database.Pool)
	if err != nil {
		return err
	}
	replicaTables, _ := copyReplicatedTables(meta)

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

	rec, err := (copyProgress{pool: database.Pool, copyID: copyID}).savedRecord(ctx)
	if err != nil {
		return err
	}
	multiple := 0
	if rec != nil {
		multiple = rec.Multiple
	}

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
	if missing == nil {
		if err := requireMultipleChosen(rec); err != nil {
			return err
		}
	}
	need(copyStepMaps, "", 0)
	need(copyStepDropIndex, "", 0)
	if multiple >= 2 {
		need(copyStepSeed, "", 0)
	}
	if rec.carriesKeys() {
		need(copyStepFillKeys, "", 0)
	}
	for r := 1; r < multiple; r++ {
		if rec.carriesKeys() {
			need(copyStepReplicate, "agent_sessions", r)
		}
		for _, table := range replicaTables {
			need(copyStepReplicate, table, r)
		}
		need(copyStepRooms, "", r)
	}
	need(copyStepBuildIndex, "", 0)
	need(copyStepNumbers, "", 0)
	need(copyStepRebuild, "", 0)
	if multiple >= 2 && (rec == nil || !rec.ImageMigrated || rec.WriteDisplayTrees) {
		need(copyStepTrees, "", 0)
	}
	if rec != nil && rec.ImageMigrated {
		need("search-fill", "", 0)
	} else {
		need(copyStepSearch, "", 0)
	}
	need(copyStepVacuum, "", 0)
	need(copyStepStatistics, "", 0)

	if missing != nil {
		return copyIncompleteError(copyID, *missing)
	}
	if err := checkCopyScratchGone(ctx, database.Pool); err != nil {
		return fmt.Errorf("copy %q is not complete: %w", copyID, err)
	}
	paused, err := autovacuumPaused(ctx, database.Pool, copyID)
	if err != nil {
		return err
	}
	if len(paused) > 0 {
		return fmt.Errorf("copy %q is not complete: autovacuum is off on %s, as the multiply turned it, so a run would not have production's", copyID, strings.Join(paused, ", "))
	}
	amiss, err := keyTriggersAmiss(ctx, database.Pool)
	if err != nil {
		return err
	}
	if amiss != "" {
		return fmt.Errorf("copy %q is not complete: its key triggers %s are off or in another mode than the normal one, so a server's writes would not cost what production's do", copyID, amiss)
	}
	if rec != nil {
		amiss, err := keyFillAmiss(ctx, database.Pool, rec.carriesKeys())
		if err != nil {
			return err
		}
		if amiss != "" {
			return fmt.Errorf("copy %q is not complete: %s", copyID, amiss)
		}
	}
	if rec != nil && rec.ImageMigrated {
		if err := checkCopyRequiredBehavior(ctx, database.Pool); err != nil {
			return fmt.Errorf("copy %q is not complete: %w", copyID, err)
		}
	}
	if rec != nil && rec.FileSearch == copyFileSearchAll {
		leftOut, err := copyFilesLeftOut(ctx, database.Pool, copyID)
		if err != nil {
			return err
		}
		files, err := copyTextFiles(ctx, database.Pool, leftOut)
		if err != nil {
			return err
		}
		if files.Unsearched > 0 {
			return fmt.Errorf("copy %q is not complete: %d of its %d text files have no row of search_items, its record's file_search says that each has one, and no step recorded that PostgreSQL refused them",
				copyID, files.Unsearched, files.Texts)
		}
		if logger != nil {
			logger.Printf("copy %s: each of its %d text files has a row of search_items, except %d that PostgreSQL refused; the texts of %d more files are still pending",
				copyID, files.Texts, files.LeftOut, files.Pending)
		}
	}
	if logger != nil {
		logger.Printf("copy %s is complete: every step of public.loadtest_copy_progress is recorded, and the schema %s is gone", copyID, copyScratchSchema)
	}
	return nil
}

type copyProgressStep struct {
	step    string
	table   string
	replica int
}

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
