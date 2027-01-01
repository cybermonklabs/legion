package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	copyStepVectorFill     = "vector fill start"
	copyStepKeyFill        = "key fill start"
	copyStepFillChecks     = "checks set aside for the fill"
	copyStepScrubServer    = "scrub server"
	copyStepSourceSessions = "source sessions"
	copyStepFillLaterKeys  = "key fill of later steps"
)

// fillScrubbed ends the source's two long fills after the scrub, so that a dump of the scrubbed copy carries the
// vectors and the stored keys, and no copy restored from it writes them again.
func (mp *copyMultiplier) fillScrubbed(ctx context.Context, logger *log.Logger, opts copyOptions) error {
	left, err := mp.fillsLeft(ctx)
	if err != nil || len(left) == 0 {
		return err
	}
	// The fills write to tables whose statistics the scrub's end renewed, so the run renews them again.
	if _, err := mp.db.Pool.Exec(ctx, `delete from public.loadtest_copy_progress where copy_id = $1 and step = $2`, mp.progress.copyID, copyStepScrubStatistics); err != nil {
		return fmt.Errorf("forget the statistics from before the source's fills: %w", err)
	}
	if err := mp.setFillChecksAside(ctx); err != nil {
		return err
	}
	if err := mp.fillVectors(ctx, logger); err != nil {
		return fmt.Errorf("fill the source's meaning vectors: %w", err)
	}
	if mp.rec.carriesKeys() {
		filled, err := mp.progress.done(ctx, copyStepFillKeys, "", 0)
		if err != nil {
			return err
		}
		if !filled {
			if err := mp.setFillIndexesAside(ctx, opts); err != nil {
				return err
			}
		}
		if _, err := mp.runStep(ctx, copyStepKeyFill, "", 0, func(pgx.Tx) error { return nil }); err != nil {
			return fmt.Errorf("begin the fill of the stored keys: %w", err)
		}
		if err := mp.writeStoredKeys(ctx, logger, copyStepFillKeys); err != nil {
			return err
		}
		if err := mp.putFillIndexesBack(ctx, logger, opts); err != nil {
			return err
		}
	}
	return mp.putFillChecksBack(ctx)
}

// setFillChecksAside drops each check that a stored row may break, since Postgres tests such a row again when the
// fill updates it. The record of how to add them back stands exactly as long as they are away, in a dump too.
func (mp *copyMultiplier) setFillChecksAside(ctx context.Context) error {
	if _, err := mp.runRecordedStep(ctx, copyStepFillChecks, "", 0, func(tx pgx.Tx) ([]byte, error) {
		var removals, definitions []string
		if err := tx.QueryRow(ctx, `select coalesce(array_agg(removal order by removal), '{}'), coalesce(array_agg(definition order by definition), '{}')
			from (`+copyConstraintsAside+` and contype = 'c') c`).Scan(&removals, &definitions); err != nil {
			return nil, err
		}
		if err := runStatements(ctx, tx, removals); err != nil {
			return nil, err
		}
		return json.Marshal(definitions)
	}); err != nil {
		return fmt.Errorf("set aside the checks that a stored row may break: %w", err)
	}
	return nil
}

func (mp *copyMultiplier) putFillChecksBack(ctx context.Context) error {
	if err := pgx.BeginFunc(ctx, mp.db.Pool, func(tx pgx.Tx) error {
		var definitions []string
		err := tx.QueryRow(ctx, `delete from public.loadtest_copy_progress where copy_id = $1 and step = $2 returning record`, mp.progress.copyID, copyStepFillChecks).Scan(&definitions)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return runStatements(ctx, tx, definitions)
	}); err != nil {
		return fmt.Errorf("add back the checks that the fill set aside: %w", err)
	}
	return nil
}

// fillsLeft names what -fill-source has not ended on the source.
func (mp *copyMultiplier) fillsLeft(ctx context.Context) ([]string, error) {
	var left []string
	aside, err := mp.progress.done(ctx, copyStepFillChecks, "", 0)
	if err != nil {
		return nil, err
	}
	if aside {
		left = append(left, "the checks that the fill set aside")
	}
	if aside, err = mp.progress.done(ctx, copyStepFillIndexes, "", 0); err != nil {
		return nil, err
	}
	if aside {
		left = append(left, "the indexes that the fill set aside")
	}
	done, err := mp.db.MeaningVectorsFillDone(ctx)
	if err != nil {
		return nil, err
	}
	if !done {
		left = append(left, "the fill of meaning_vectors")
	}
	if !mp.rec.carriesKeys() {
		return left, nil
	}
	if done, err = mp.progress.done(ctx, copyStepFillKeys, "", 0); err != nil || done {
		return left, err
	}
	var ended int
	var steps []string
	if err := mp.db.Pool.QueryRow(ctx, `select count(*) filter (where done_at is not null), coalesce(array_agg(table_name order by table_name) filter (where done_at is null), '{}')
		from public.key_fills`).Scan(&ended, &steps); err != nil {
		return nil, fmt.Errorf("read which steps of the key fill have ended: %w", err)
	}
	keys := "the fill of the stored keys"
	if ended > 0 || len(steps) > 0 {
		keys += fmt.Sprintf(" (%d steps have ended; begun and not ended: %s)", ended, cmp.Or(strings.Join(steps, ", "), "none"))
	}
	return append(left, keys), nil
}

// copyServerSQL names the server and the database in it. A copy of the disk keeps both names, and a database
// restored from a dump has another.
const copyServerSQL = `select jsonb_build_object('system', system_identifier::text, 'database', (select oid::bigint from pg_database where datname = current_database())) from pg_control_system()`

// recordScrubServer keeps where the scrub ended, for refuseUnfilledRestore. A dump carries the record with it.
func (p copyProgress) recordScrubServer(ctx context.Context) error {
	if _, err := p.pool.Exec(ctx, `insert into public.loadtest_copy_progress (copy_id, step, table_name, replica, record) values ($1, $2, '', 0, (`+copyServerSQL+`)) on conflict do nothing`,
		p.copyID, copyStepScrubServer); err != nil {
		return fmt.Errorf("record the server of the scrub: %w", err)
	}
	return nil
}

// refuseUnfilledRestore refuses to multiply a restore of a scrubbed copy's dump that lacks a fill of the
// source: every copy of that dump would do the fill again. The database that the scrub ended on, and a copy of
// its disk, do the fill here once.
func (mp *copyMultiplier) refuseUnfilledRestore(ctx context.Context) error {
	mapped, err := mp.progress.done(ctx, copyStepMaps, "", 0)
	if err != nil || mapped {
		return err
	}
	var moved bool
	if err := mp.db.Pool.QueryRow(ctx, `select exists (select from public.loadtest_copy_progress where copy_id = $1 and step = $2 and record <> (`+copyServerSQL+`))`,
		mp.progress.copyID, copyStepScrubServer).Scan(&moved); err != nil {
		return fmt.Errorf("read whether the scrub ended on this database: %w", err)
	}
	if !moved {
		return nil
	}
	left, err := mp.fillsLeft(ctx)
	if err != nil || len(left) == 0 {
		return err
	}
	return fmt.Errorf("copy %q was restored from the dump of a scrubbed copy, and its source lacks %s: each copy of that dump would do this again. "+
		"Restore a dump that was taken after -scrub-only -fill-source had ended, or run the copy with -scrub-only -fill-source here first", mp.progress.copyID, strings.Join(left, " and "))
}

// fillSource does, on the source's rows alone, the work that a server would do on every replica's: the fill of
// meaning_vectors and the builds of the indexes that a migration declares and leaves to a server. Each replica then
// takes its vectors over with its rows. The multiply builds again only the indexes that it found, so one that it
// drops is built here too. A copy that has its maps has listed the vectors that its replicas take, so a fill after
// that would write some replicas' vectors twice. What fillScrubbed began ends here too: its record of each
// step of the stored keys stands in the schema that the maps drop, and the multiply records the checks and the
// indexes that it finds.
func (mp *copyMultiplier) fillSource(ctx context.Context, logger *log.Logger, opts copyOptions) error {
	mapped, err := mp.progress.done(ctx, copyStepMaps, "", 0)
	if err != nil || mapped {
		return err
	}
	if err := mp.fillVectors(ctx, logger); err != nil {
		return fmt.Errorf("fill the source's meaning vectors: %w", err)
	}
	begun, err := mp.progress.done(ctx, copyStepKeyFill, "", 0)
	if err != nil {
		return err
	}
	if begun {
		if err := mp.writeStoredKeys(ctx, logger, copyStepFillKeys); err != nil {
			return err
		}
	}
	if err := mp.putFillIndexesBack(ctx, logger, opts); err != nil {
		return err
	}
	if err := mp.putFillChecksBack(ctx); err != nil {
		return err
	}
	owed, err := mp.db.OwedIndexes(ctx)
	if err != nil || len(owed) == 0 {
		return err
	}
	logger.Printf("building the %d indexes that the source's migrations declare and it lacks", len(owed))
	began := time.Now()
	built, err := mp.db.BuildOwedIndexes(ctx, nil, nil)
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
	if _, err := mp.runStep(ctx, copyStepVectorFill, "", 0, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update public.meaning_vectors_fill set kind = '', id = '', paused = false, backup_ref = coalesce(backup_ref, $1)`,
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
	if err != nil || !scrubbed {
		return err
	}
	multiplied, err := p.done(ctx, copyStepStatistics, "", 0)
	if err != nil || multiplied {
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
