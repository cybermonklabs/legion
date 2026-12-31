package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// fillsControl says whether a red control is on: FILLS_CONTROL names one.
//
//	no-fill, no-restart, restart-each-run, no-indexes, leave-out-dropped: TestTheMultiplyStartsWithTheSourcesFills
//	no-guard, guard-after-multiply, guard-before-scrub: TestTheSecondPartRefusesADatabaseOnWhichAServerStarted
//	no-ranking, any-ranking: TestTheSecondPartKeepsTheRankingOfTheScrubbedCopy
func fillsControl(name string) bool { return name == "no-restart" || name == "no-guard" || name == "no-ranking" }

const copyStepVectorFill = "vector fill start"

// fillSource does, on the source's rows alone, the work that a server would do on every replica's: the fill of
// meaning_vectors and the builds of the indexes that a migration declares and leaves to a server. Each replica then
// takes its vectors over with its rows. The multiply builds again only the indexes that it found, so one that it
// drops is built here too. A copy that has its maps has listed the vectors that its replicas take, so a fill after
// that would write some replicas' vectors twice.
func (mp *copyMultiplier) fillSource(ctx context.Context, logger *log.Logger) error {
	mapped, err := mp.progress.done(ctx, copyStepMaps, "", 0)
	if err != nil || mapped {
		return err
	}
	if fillsControl("no-fill") {
	} else if err := mp.fillVectors(ctx, logger); err != nil {
		return fmt.Errorf("fill the source's meaning vectors: %w", err)
	}
	owed, err := mp.db.OwedIndexes(ctx)
	if err != nil || len(owed) == 0 || fillsControl("no-indexes") {
		return err
	}
	logger.Printf("building the %d indexes that the source's migrations declare and it lacks", len(owed))
	began := time.Now()
	built, err := mp.db.BuildOwedIndexes(ctx, func(name store.IndexName) bool {
		return fillsControl("leave-out-dropped") && strings.HasPrefix(name.Index, "graph_tuples_")
	}, nil)
	if err != nil {
		return fmt.Errorf("build the indexes that the source's migrations declare (%d of %d are built; the same command goes on from there): %w", len(built), len(owed), err)
	}
	logger.Printf("built the declared indexes %v in %s", built, time.Since(began).Round(time.Millisecond))
	return nil
}

// fillVectors ends the server's fill of meaning_vectors. It opens it as an operator does, whose backup is the dump
// that the copy was restored from, and starts it at its beginning: the scrub empties the queue of the owners whose
// vectors a server had yet to write again (meaning_vectors_owner_repairs), so a row that the fill has passed can
// lack its copy. The fill writes no row that is right already.
func (mp *copyMultiplier) fillVectors(ctx context.Context, logger *log.Logger) error {
	done, err := mp.db.MeaningVectorsFillDone(ctx)
	if err != nil || done {
		return err
	}
	if err := mp.db.EnsureMeaningVectorPartitions(ctx); err != nil {
		return err
	}
	var missing int
	if err := mp.db.Pool.QueryRow(ctx, `select count(*) from public.projects p where not `+store.HiddenProjectSQL+` and not exists (
		select from pg_inherits h join pg_class c on c.oid = h.inhrelid
		 where h.inhparent = 'public.meaning_vectors'::regclass and c.relname = public.meaning_vectors_partition_name(p.key))`).Scan(&missing); err != nil {
		return fmt.Errorf("read which projects have no partition: %w", err)
	}
	if missing > 0 {
		return fmt.Errorf("%d projects still have no partition after the server's pass over them, whose log lines say why; run the same command again", missing)
	}
	from, step := `kind = '', id = ''`, copyStepVectorFill
	if fillsControl("no-restart") {
		from = `kind = kind, id = id`
	}
	if fillsControl("restart-each-run") {
		step += time.Now().String()
	}
	if _, err := mp.runStep(ctx, step, "", 0, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update public.meaning_vectors_fill set `+from+`, paused = false, backup_ref = coalesce(backup_ref, $1)`,
			"the dump of "+mp.rec.Clone.RecoveryPoint.UTC().Format(time.RFC3339)+" that the copy was restored from")
		return err
	}); err != nil {
		return fmt.Errorf("open the fill: %w", err)
	}
	logger.Print("filling the source's meaning vectors")
	began, written := time.Now(), int64(0)
	for !done {
		batch, err := mp.db.FillMeaningVectorsBatch(ctx)
		if err != nil {
			return err
		}
		written, done = written+batch.Written, batch.Done
		if err := mp.stopper.step(); err != nil {
			return err
		}
	}
	logger.Printf("filled the source's meaning vectors: %d written in %s", written, time.Since(began).Round(time.Millisecond))
	return nil
}

// refuseServedSinceScrub refuses to multiply a database on which a server started after the scrub. Each server
// writes its build into text_tree_builds at its start, before it takes any work and whatever its role, no server
// takes a row away, and the scrub empties the table.
func (p copyProgress) refuseServedSinceScrub(ctx context.Context) error {
	scrubbed, err := p.done(ctx, copyStepScrub, "", 0)
	if err != nil || !scrubbed && !fillsControl("guard-before-scrub") || fillsControl("no-guard") {
		return err
	}
	multiplied, err := p.done(ctx, copyStepStatistics, "", 0)
	if err != nil || multiplied && !fillsControl("guard-after-multiply") {
		return err
	}
	var build string
	var at time.Time
	err = p.pool.QueryRow(ctx, `select build_commit, last_started from public.text_tree_builds order by last_started desc limit 1`).Scan(&build, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read whether a server started on the database after its scrub: %w", err)
	}
	return fmt.Errorf("a server of the build %q started on this database at %s, after the scrub of copy %q and before the end of its multiply: "+
		"the multiply puts the work queues back as they stood before the scrub, so the work that this server took would be lost. "+
		"Multiply a copy of the scrubbed disk on which no server has started, or restore the dump afresh and copy it under a new copy id; start a server once the multiply has ended",
		build, at.UTC().Format(time.RFC3339), p.copyID)
}
