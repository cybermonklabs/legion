package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	copyStepIndexWorkers = "index workers"

	copyNoWorkerStarted = "parallel index build: could not launch any workers"
	copyWorkerStarts    = 5
	copyWorkerPause     = time.Minute

	copyPhaseWriting = "building index: writing index"
	copyPhasePoll    = 30 * time.Second

	copyIndexWorkersKey = "loadtest.index_workers"
	copyIndexNameKey    = "loadtest.index_name"
)

// copyIndexWorkers says with how many parallel workers a keyword index was built. Workers is what the
// server told the build, as "5 of 5" started of the ones it asked for, or "none" where it planned none.
type copyIndexWorkers struct {
	Index          string `json:"index"`
	Workers        string `json:"workers"`
	FailedStarts   int    `json:"failed_starts,omitempty"`
	WithoutWorkers bool   `json:"without_workers,omitempty"`
}

var copyWorkersLaunched = regexp.MustCompile(`^parallel index build: launched (\d+ of \d+) requested workers$`)

// noteIndexWorkers keeps what a keyword index's build says of its parallel workers with the connection
// that it runs on, and logs it at once: the build says it when it starts, hours before it ends.
func noteIndexWorkers(config *pgx.ConnConfig) {
	onNotice := config.OnNotice
	config.OnNotice = func(conn *pgconn.PgConn, notice *pgconn.Notice) {
		if launched := copyWorkersLaunched.FindStringSubmatch(notice.Message); launched != nil {
			conn.CustomData()[copyIndexWorkersKey] = launched[1]
			newLogger("copy").Printf("parallel workers that began the index %v, started of those it asked for: %s", conn.CustomData()[copyIndexNameKey], launched[1])
		}
		if onNotice != nil {
			onNotice(conn, notice)
		}
	}
}

// runIndexBuild runs the definition of one index. The build of a keyword index fails where the server
// planned parallel workers for it and can start none of them, as beside a server that builds its
// meaning graphs: that one failure is tried again, and after copyWorkerStarts of them the build runs without
// any worker, since a slower build is better than a copy that ends after many hours.
func (mp *copyMultiplier) runIndexBuild(ctx context.Context, logger *log.Logger, tx pgx.Tx, build copyIndexBuild) error {
	if !strings.Contains(build.definition, " USING bm25 ") {
		_, err := tx.Exec(ctx, build.definition)
		return err
	}
	said := tx.Conn().PgConn().CustomData()
	said[copyIndexNameKey] = build.name
	record := copyIndexWorkers{Index: build.name, Workers: "none"}
	for {
		delete(said, copyIndexWorkersKey)
		watch, stop := context.WithCancel(ctx)
		watched := make(chan struct{})
		go func() {
			defer close(watched)
			mp.sayTuplesLoaded(watch, logger, build, tx.Conn().PgConn().PID())
		}()
		err := pgx.BeginFunc(ctx, tx, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, build.definition)
			return err
		})
		stop()
		<-watched
		if err == nil {
			break
		}
		var pgErr *pgconn.PgError
		if record.WithoutWorkers || !errors.As(err, &pgErr) || pgErr.Message != copyNoWorkerStarted {
			return err
		}
		record.FailedStarts++
		if record.FailedStarts == copyWorkerStarts {
			if _, err := tx.Exec(ctx, `set local max_parallel_maintenance_workers = 0`); err != nil {
				return fmt.Errorf("have the build run without parallel workers: %w", err)
			}
			record.WithoutWorkers = true
			logger.Printf("the server started no parallel worker for the index %s at %d starts, so its build runs without any, which takes longer", build.name, record.FailedStarts)
			continue
		}
		pause := cmp.Or(build.set.workerPause, copyWorkerPause)
		logger.Printf("the server started no parallel worker for the index %s, start %d of %d; the next is in %s", build.name, record.FailedStarts, copyWorkerStarts, pause)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
	}
	if launched, ok := said[copyIndexWorkersKey].(string); ok {
		record.Workers = launched
	}
	logger.Printf("parallel workers that built the index %s: %s", build.name, record.Workers)
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return mp.progress.markRaw(ctx, tx, copyStepIndexWorkers, build.name, 0, raw)
}

// sayTuplesLoaded logs when a keyword index's build in the session pid ends its phase "loading tuples". In that phase the
// workers read the rows and split them into words, and the free processors decide how long it takes; then one process
// writes the index. The build's own session is busy until the index stands, so another one looks, and by the
// session, since the server names no index for a build that is not concurrent.
func (mp *copyMultiplier) sayTuplesLoaded(ctx context.Context, logger *log.Logger, build copyIndexBuild, pid uint32) {
	began := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(cmp.Or(build.set.phasePoll, copyPhasePoll)):
		}
		var writes bool
		err := mp.db.Pool.QueryRow(ctx, `select exists (select from pg_stat_progress_create_index where pid = $1 and phase = $2)`, pid, copyPhaseWriting).Scan(&writes)
		if err != nil && ctx.Err() == nil {
			logger.Printf("reading the phase of the index %s's build failed: %v", build.name, err)
		}
		if writes {
			logger.Printf("the build of the index %s ended \"loading tuples\" at %s, after %s", build.name, time.Now().UTC().Format(time.RFC3339), time.Since(began).Round(time.Second))
			return
		}
	}
}

func (p copyProgress) indexWorkers(ctx context.Context) ([]copyIndexWorkers, error) {
	rows, err := p.pool.Query(ctx, `select record from public.loadtest_copy_progress where copy_id = $1 and step = $2 order by table_name`, p.copyID, copyStepIndexWorkers)
	if err != nil {
		return nil, fmt.Errorf("read the parallel workers of the index builds: %w", err)
	}
	built, err := pgx.CollectRows(rows, pgx.RowTo[copyIndexWorkers])
	if err != nil {
		return nil, fmt.Errorf("read the parallel workers of the index builds: %w", err)
	}
	return built, nil
}
