package main

import (
	"context"
	"encoding/json"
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

	copyIndexWorkersKey = "loadtest.index_workers"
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
// that it runs on.
func noteIndexWorkers(config *pgx.ConnConfig) {
	onNotice := config.OnNotice
	config.OnNotice = func(conn *pgconn.PgConn, notice *pgconn.Notice) {
		if launched := copyWorkersLaunched.FindStringSubmatch(notice.Message); launched != nil {
			conn.CustomData()[copyIndexWorkersKey] = launched[1]
		}
		if onNotice != nil {
			onNotice(conn, notice)
		}
	}
}

// runIndexBuild runs the definition of one index, and records the parallel workers that a keyword
// index's build started.
func (mp *copyMultiplier) runIndexBuild(ctx context.Context, logger *log.Logger, tx pgx.Tx, build copyIndexBuild) error {
	said := tx.Conn().PgConn().CustomData()
	delete(said, copyIndexWorkersKey)
	if _, err := tx.Exec(ctx, build.definition); err != nil || !strings.Contains(build.definition, " USING bm25 ") {
		return err
	}
	record := copyIndexWorkers{Index: build.name, Workers: "none"}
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
