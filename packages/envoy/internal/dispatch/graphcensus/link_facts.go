package graphcensus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	linkFactBatchSeqs   = 10_000
	linkFactBatchTries  = 5
	linkFactLockTimeout = 2 * time.Second
)

// ErrKeyFillHoldsLinkFacts is a deletion that stops because the key fill of graph_tuples is under way.
var ErrKeyFillHoldsLinkFacts = errors.New("the key fill of graph_tuples has begun and not ended")

// LinkFactsReport is how far a run is through graph_tuples, and how many facts that repeat a link of a text it met there.
type LinkFactsReport struct {
	Batches int64
	Facts   int64
	At      int64
	Top     int64
}

// LinkFactsRun walks the facts of graph_tuples that repeat a link of a text, which text_links holds.
type LinkFactsRun struct {
	conn        *pgx.Conn
	clock       clock.Clock
	progress    func(LinkFactsReport)
	seqs        int64
	lockTimeout time.Duration
}

// NewLinkFactsRun is a run over conn that reports to progress after each batch.
func NewLinkFactsRun(conn *pgx.Conn, c clock.Clock, progress func(LinkFactsReport)) *LinkFactsRun {
	return &LinkFactsRun{conn: conn, clock: c, progress: progress, seqs: linkFactBatchSeqs, lockTimeout: linkFactLockTimeout}
}

const linkFactsOfBatch = ` from public.graph_tuples
	where seq > $1 and seq <= $2 and public.repeats_text_link(from_kind, from_id, kind, to_kind)`

// Count counts the facts that Delete would delete, and changes nothing.
func (r *LinkFactsRun) Count(ctx context.Context) (LinkFactsReport, error) {
	return r.walk(ctx, func(after, to int64) (facts int64, err error) {
		err = r.conn.QueryRow(ctx, `select count(*)`+linkFactsOfBatch, after, to).Scan(&facts)
		return facts, err
	})
}

// Delete deletes the facts in batches and then vacuums the table. The batches ascend, because a fact that takes a link
// back is younger than the fact it takes back: in the other order a link that has ended would hold again between two
// batches. A run that stopped is run again from the start, and finds nothing where it has been.
func (r *LinkFactsRun) Delete(ctx context.Context) (LinkFactsReport, error) {
	report, err := r.walk(ctx, func(after, to int64) (int64, error) {
		began := r.clock.Now()
		facts, err := r.deleteBatch(ctx, after, to)
		if err != nil {
			return 0, err
		}
		return facts, r.clock.Sleep(ctx, r.clock.Now().Sub(began))
	})
	if err != nil {
		return report, err
	}
	for _, statement := range []string{`set statement_timeout = 0`, `set lock_timeout = 0`, `vacuum public.graph_tuples`} {
		if _, err := r.conn.Exec(ctx, statement); err != nil {
			return report, fmt.Errorf("%s: %w", statement, err)
		}
	}
	return report, nil
}

func (r *LinkFactsRun) walk(ctx context.Context, batch func(after, to int64) (int64, error)) (report LinkFactsReport, err error) {
	if err := r.conn.QueryRow(ctx, `select coalesce(max(seq), 0) from public.graph_tuples`).Scan(&report.Top); err != nil {
		return report, fmt.Errorf("read the highest seq of graph_tuples: %w", err)
	}
	for report.At < report.Top {
		to := min(report.At+r.seqs, report.Top)
		facts, err := batch(report.At, to)
		if err != nil {
			return report, fmt.Errorf("facts of seq %d to %d: %w", report.At+1, to, err)
		}
		report.Batches++
		report.Facts += facts
		report.At = to
		r.progress(report)
	}
	return report, nil
}

func (r *LinkFactsRun) deleteBatch(ctx context.Context, after, to int64) (facts int64, err error) {
	for try := 1; ; try++ {
		err = pgx.BeginFunc(ctx, r.conn, func(tx pgx.Tx) error {
			facts, err = r.deleteBatchIn(ctx, tx, after, to)
			return err
		})
		if try == linkFactBatchTries || !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable, pgerrcode.DeadlockDetected) {
			return facts, err
		}
		if err := r.clock.Sleep(ctx, time.Duration(try)*time.Second); err != nil {
			return 0, err
		}
	}
}

func (r *LinkFactsRun) deleteBatchIn(ctx context.Context, tx pgx.Tx, after, to int64) (int64, error) {
	var filling bool
	if err := tx.QueryRow(ctx, `
		select exists (select from public.key_fills where table_name = 'graph_tuples' and started_at is not null and done_at is null)
		from set_config('lock_timeout', $1, true)
	`, fmt.Sprintf("%dms", r.lockTimeout.Milliseconds())).Scan(&filling); err != nil {
		return 0, fmt.Errorf("read how far the key fill of graph_tuples is: %w", err)
	}
	if filling {
		return 0, ErrKeyFillHoldsLinkFacts
	}
	deleted, err := tx.Exec(ctx, `delete`+linkFactsOfBatch, after, to)
	return deleted.RowsAffected(), err
}
