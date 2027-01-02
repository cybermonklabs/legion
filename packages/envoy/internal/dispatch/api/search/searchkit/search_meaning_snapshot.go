package searchkit

import (
	"cmp"
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const meaningArmsExportSQL = `select pg_export_snapshot()`

const meaningArmsExportFailedLine = "dispatch search: exporting the search transaction's snapshot failed, so the search began again and reads on its own connection"

const MeaningVectorsMovedFailedLine = "dispatch search: reading whether meaning vectors moved while the search ran failed, so its page is marked degraded"

func (s *Server) beginMeaningSearch(ctx context.Context, parameters SearchParameters, left func() time.Duration, beside bool) (pgx.Tx, string, error) {
	return s.beginToShare(ctx, parameters, beside, func() (pgx.Tx, error) { return s.BeginMeaningRead(ctx, parameters, left()) })
}

func (s *Server) beginKeywordSearch(ctx context.Context, parameters SearchParameters, bound time.Duration, beside bool) (pgx.Tx, string, error) {
	return s.beginToShare(ctx, parameters, beside, func() (pgx.Tx, error) {
		if beside {
			return s.BeginSearchScan(ctx, searchSharedKeywordScan(bound), bound)
		}
		return s.BeginKeywordRead(ctx, parameters, bound)
	})
}

func (s *Server) beginToShare(ctx context.Context, parameters SearchParameters, beside bool, begin func() (pgx.Tx, error)) (pgx.Tx, string, error) {
	tx, err := begin()
	if err != nil || !beside {
		return tx, "", err
	}
	var snapshot string
	if err = tx.QueryRow(ctx, cmp.Or(s.MeaningArmsExport, meaningArmsExportSQL)).Scan(&snapshot); err == nil {
		return tx, snapshot, nil
	}
	_ = tx.Rollback(context.WithoutCancel(ctx))
	if ctx.Err() == nil {
		slog.WarnContext(ctx, meaningArmsExportFailedLine, "error", err, "search_key", parameters.LogKey)
	}
	tx, err = begin()
	return tx, "", err
}

func (q *meaningQueue) importSnapshot(ctx context.Context, wait time.Duration, snapshot string, settings []string) (pgx.Tx, error) {
	snapshot, behind := q.beforeArmsOpen(snapshot, strings.Join(settings, "; "))
	return q.s.Deps.Store.Pool.ImportSnapshotWithin(ctx, wait, snapshot, behind)
}

func (q *meaningQueue) readerLost() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.reader != meaningFirstHelper {
		return false
	}
	for !q.readerReleased {
		q.changed.Wait()
	}
	return !q.readerKept
}

func (q *meaningQueue) markMoved(ctx context.Context, tx pgx.Tx) {
	if !q.readerLost() {
		return
	}
	var moved bool
	_, err := tx.Exec(ctx, store.StatementTimeoutSetting(q.timeLeft())+"; "+meaningArmsLockTimeout)
	if err == nil {
		batch := meaningQueueLocks(q.readProjects, nil)
		batch.Queue(store.MeaningVectorsMovedSQL, q.readProjects).QueryRow(func(row pgx.Row) error { return row.Scan(&moved) })
		err = tx.SendBatch(ctx, batch).Close()
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	switch {
	case err != nil:
		slog.WarnContext(ctx, MeaningVectorsMovedFailedLine, "error", err, "search_key", q.parameters.LogKey)
		q.causes = append(q.causes, SearchCauseReachFailed)
	case moved:
		q.causes = append(q.causes, SearchCauseGraphMissing)
	}
}
