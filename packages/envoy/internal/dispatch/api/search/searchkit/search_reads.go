package searchkit

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var ErrSearchDeadlinePassed = errors.New("the search's deadline passed before the read was sent")

const searchAfterPageBound = 5 * time.Second

type searchReads struct {
	pool     *store.Pool
	tx       pgx.Tx
	deadline time.Time
	clock    clock.Clock
}

func (s *Server) SearchReads(parameters SearchParameters) searchReads {
	return searchReads{pool: s.Deps.Store.Pool, deadline: parameters.Deadline, clock: parameters.boundClock()}
}

func (r searchReads) left() time.Duration {
	return r.deadline.Sub(r.clock.Now())
}

func (r searchReads) within(d time.Duration) searchReads {
	if limit := r.clock.Now().Add(d); limit.Before(r.deadline) {
		r.deadline = limit
	}
	return r
}

func (r searchReads) afterPage() searchReads {
	if own := r.clock.Now().Add(searchAfterPageBound); own.After(r.deadline) {
		r.deadline = own
	}
	return r
}

func (r searchReads) send(ctx context.Context, sql string, args []any) (pgx.BatchResults, error) {
	if r.tx == nil {
		left := r.left()
		if left < time.Millisecond {
			return nil, ErrSearchDeadlinePassed
		}
		return asof.SendBoundedRead(ctx, r.pool, left, sql, args...)
	}
	batch := &pgx.Batch{}
	if err := r.queueBound(batch); err != nil {
		return nil, err
	}
	batch.Queue(sql, args...)
	results := r.tx.SendBatch(ctx, batch)
	if _, err := results.Exec(); err != nil {
		_ = results.Close()
		return nil, err
	}
	return results, nil
}

func (r searchReads) queueBound(batch *pgx.Batch) error {
	left := r.left()
	if left < time.Millisecond {
		return ErrSearchDeadlinePassed
	}
	batch.Queue(`select set_config('statement_timeout', $1, true)`, strconv.FormatInt(store.StatementTimeout(left).Milliseconds(), 10))
	return nil
}

func (s *Server) openSnapshot(ctx context.Context, reads searchReads, scan ...string) (searchReads, model.Viewer, error) {
	left := reads.left()
	if left < time.Millisecond {
		return reads, model.Viewer{}, ErrSearchDeadlinePassed
	}
	tx, err := s.BeginSearchScan(ctx, scan, left)
	if err != nil {
		return reads, model.Viewer{}, err
	}
	reads.tx = tx
	_, viewer, err := core.SnapshotViewerOf(ctx, tx)
	if err != nil {
		reads.end(ctx)
		return reads, model.Viewer{}, err
	}
	return reads, viewer, nil
}

func (r searchReads) end(ctx context.Context) {
	if r.tx != nil {
		_ = r.tx.Rollback(context.WithoutCancel(ctx))
	}
}

func (r searchReads) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	results, err := r.send(ctx, sql, args)
	if err != nil {
		return nil, err
	}
	rows, err := results.Query()
	if err != nil {
		_ = results.Close()
		return nil, err
	}
	return &searchReadRows{Rows: rows, results: results}, nil
}

func (r searchReads) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	results, err := r.send(ctx, sql, args)
	if err != nil {
		return searchReadRow{err: err}
	}
	return searchReadRow{row: results.QueryRow(), results: results}
}

type searchReadRows struct {
	pgx.Rows
	results pgx.BatchResults
	after   func(pgx.BatchResults) error
	err     error
}

func (r *searchReadRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.Close()
	return false
}

func (r *searchReadRows) Scan(dest ...any) error {
	err := r.Rows.Scan(dest...)
	if err != nil {
		r.Close()
	}
	return err
}

func (r *searchReadRows) Close() {
	r.Rows.Close()
	if after := r.after; after != nil {
		r.after = nil
		if r.Rows.Err() == nil {
			r.err = after(r.results)
		}
	}
	_ = r.results.Close()
}

func (r *searchReadRows) Err() error {
	if err := r.Rows.Err(); err != nil {
		return err
	}
	return r.err
}

type searchReadRow struct {
	row     pgx.Row
	results pgx.BatchResults
	err     error
}

func (r searchReadRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	err := r.row.Scan(dest...)
	if closed := r.results.Close(); err == nil {
		err = closed
	}
	return err
}

func (s *Server) searchReadFailed(ctx context.Context, err error) error {
	if err == nil || errors.Is(err, ErrSearchTimedOut) || errors.Is(err, ErrSearchDeadlinePassed) || ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		return err
	}
	return SearchFailed(ctx, SearchEndedAt(err, s.SearchSpan(ctx)))
}
