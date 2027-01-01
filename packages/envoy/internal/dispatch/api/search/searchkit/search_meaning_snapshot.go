package searchkit

import (
	"cmp"
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const meaningArmsExportSQL = `select pg_export_snapshot()`

const meaningArmsExportFailedLine = "dispatch search: exporting the meaning transaction's snapshot failed, so the search began again and reads on its own connection"

const MeaningVectorsMovedFailedLine = "dispatch search: reading whether meaning vectors moved while the search ran failed, so its page is marked degraded"

func (s *Server) beginMeaningSearch(ctx context.Context, parameters SearchParameters, left func() time.Duration, beside bool) (pgx.Tx, string, error) {
	tx, err := s.BeginMeaningRead(ctx, parameters, left())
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
	tx, err = s.BeginMeaningRead(ctx, parameters, left())
	return tx, "", err
}

func (q *meaningQueue) importSnapshot(ctx context.Context, wait time.Duration, snapshot string, settings []string) (pgx.Tx, error) {
	pool := q.s.Deps.Store.Pool
	if _, atCut := asof.CutFrom(ctx); atCut {
		return asof.BeginImport(ctx, pool, wait, snapshot, settings...)
	}
	behind := strings.Join(settings, "; ")
	if q.s.BeforeMeaningArmsOpen != nil {
		snapshot, behind = q.s.BeforeMeaningArmsOpen(snapshot, behind)
	}
	return pool.ImportSnapshotWithin(ctx, wait, snapshot, behind)
}

func (q *meaningQueue) readerLost() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.cutItems != nil || q.reader != meaningFirstHelper {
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
