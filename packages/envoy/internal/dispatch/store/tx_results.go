package store

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

type guardedRows struct {
	pgx.Rows
	attempt     *Attempt
	release     func()
	observation *statementObservation
	endErr      error
}

func protectRows(rows pgx.Rows, attempt *Attempt, release func(), obs *statementObservation) pgx.Rows {
	if rows == nil {
		return nil
	}
	return &guardedRows{Rows: rows, attempt: attempt, release: release, observation: obs}
}

func (r *guardedRows) Conn() *pgx.Conn { panic(&RefusedMethodError{Method: "Rows.Conn"}) }

func (r *guardedRows) ended() {
	if r.observation != nil {
		r.endErr = r.observation.finish(r.Rows.CommandTag(), r.Rows.Err())
		r.observation = nil
	}
	if r.release != nil {
		r.release()
		r.release = nil
	}
}

func (r *guardedRows) Close() {
	r.Rows.Close()
	r.attempt.refused(r.Rows.Err(), AtRowRead)
	r.ended()
}

func (r *guardedRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.attempt.refused(r.Rows.Err(), AtRowRead)
	r.ended()
	return false
}

func (r *guardedRows) Err() error {
	if r.endErr != nil {
		r.attempt.refused(r.endErr, AtRowRead)
		return r.endErr
	}
	err := r.Rows.Err()
	r.attempt.refused(err, AtRowRead)
	return err
}

func (r *guardedRows) Scan(dest ...any) error {
	err := r.Rows.Scan(dest...)
	if err != nil {
		r.attempt.refused(err, AtRowRead)
		r.ended()
	}
	return err
}

func (r *guardedRows) Values() ([]any, error) {
	values, err := r.Rows.Values()
	if err != nil {
		r.attempt.refused(err, AtRowRead)
		r.ended()
	}
	return values, err
}

type guardedRow struct {
	pgx.Row
	attempt *Attempt
}

func protectRow(row pgx.Row, attempt *Attempt) pgx.Row {
	if attempt == nil {
		return row
	}
	return guardedRow{Row: row, attempt: attempt}
}

func (r guardedRow) Scan(dest ...any) error {
	err := r.Row.Scan(dest...)
	r.attempt.refused(err, AtRowRead)
	return err
}

type guardedBatch struct {
	pgx.BatchResults
	attempt *Attempt
}

func (b guardedBatch) Exec() (pgconn.CommandTag, error) {
	tag, err := b.BatchResults.Exec()
	b.attempt.refused(err, AtBatchItem)
	return tag, err
}

func (b guardedBatch) Query() (pgx.Rows, error) {
	rows, err := b.BatchResults.Query()
	b.attempt.refused(err, AtBatchItem)
	if rows == nil && err != nil {
		rows = failedRows(err)
	}
	return protectRows(rows, b.attempt, nil, nil), err
}

func (b guardedBatch) QueryRow() pgx.Row {
	return protectRow(b.BatchResults.QueryRow(), b.attempt)
}

func (b guardedBatch) Close() error {
	err := b.BatchResults.Close()
	b.attempt.refused(err, AtBatchItem)
	return err
}

func (b guardedBatch) Tx() pgx.Tx { return nil }

type scopedBatchResults struct {
	pgx.BatchResults
	release func()
}

func (b *scopedBatchResults) Close() error {
	err := b.BatchResults.Close()
	b.release()
	return err
}

func checkBatch(batch *pgx.Batch, snapshot bool) (bool, error) {
	var wrote bool
	for _, item := range batch.QueuedQueries {
		class, err := checkedClass(item.SQL, item.Arguments, snapshot)
		if err != nil {
			return false, err
		}
		wrote = wrote || writes(class)
	}
	return wrote, nil
}

func guardCallbacks(batch *pgx.Batch, attempt *Attempt) *pgx.Batch {
	cloned := &pgx.Batch{QueuedQueries: batch.QueuedQueries}
	copied := false
	for i, item := range batch.QueuedQueries {
		if fn := item.Fn; fn != nil {
			if !copied {
				cloned.QueuedQueries = slices.Clone(batch.QueuedQueries)
				copied = true
			}
			query := *item
			query.Fn = func(results pgx.BatchResults) error { return fn(guardedBatch{results, attempt}) }
			cloned.QueuedQueries[i] = &query
		}
	}
	return cloned
}

func replaceWithConflict(batch *pgx.Batch, index int, sqlstate string) {
	batch.QueuedQueries = slices.Clone(batch.QueuedQueries)
	batch.QueuedQueries[index] = &pgx.QueuedQuery{SQL: conflictSQL(sqlstate), Fn: batch.QueuedQueries[index].Fn}
}

func (t *classedTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	driverCtx, release, err := t.enter(ctx)
	if err != nil {
		return errBatchResults{err: err}
	}
	batch, plan, err := advisorystore.ExtractBatch(ctx, batch)
	if err != nil {
		release()
		return errBatchResults{err: err}
	}
	if err := t.scopedBatch(batch); err != nil {
		release()
		return errBatchResults{err: err}
	}
	wrote, err := checkBatch(batch, t.state.snapshot)
	if err != nil {
		release()
		return errBatchResults{err: err}
	}
	if plan != nil {
		if err := checkAdvisoryPlan(plan, t.state.snapshot, t.scopedSQL); err != nil {
			release()
			return errBatchResults{err: err}
		}
		if t.state.atCut {
			release()
			return errBatchResults{err: &RefusedAtCutError{Method: "registry batch", Cut: t.state.cut}}
		}
	}
	s := t.state
	done := func(results pgx.BatchResults) pgx.BatchResults {
		if s.scope != nil {
			results = &scopedBatchResults{BatchResults: results, release: release}
		} else {
			release()
		}
		return guardedBatch{results, s.attempt}
	}
	if batch.Len() != 0 {
		s.sent = true
	}
	batch = guardCallbacks(batch, s.attempt)
	if !s.atCut && s.observer == nil && writeOracle == nil && classCensus == nil && !s.attempt.hasFault() {
		if wrote {
			s.active.wrote = true
			if s.ordinal == 0 {
				s.ordinal = s.attempt.beginWrite()
			}
		}
		driverCtx, batch = installAdvisoryHook(driverCtx, batch, plan, s)
		return done(t.inner.SendBatch(driverCtx, batch))
	}
	var bound []cutStatement
	if s.atCut {
		var err error
		bound, err = bindBatch(batch, s.cut)
		if err != nil {
			release()
			return errBatchResults{err: err}
		}
	}
	if batch.Len() != 0 {
		s.record(RanStatement{Class: Batch})
	}
	for i, item := range batch.QueuedQueries {
		statement := RanStatement{SQL: item.SQL, Class: ClassOf(item.SQL)}
		if fault := t.fault(item.SQL, statement.Class); fault != "" {
			if bound != nil {
				bound[i].sql, bound[i].args = conflictSQL(fault), nil
			} else {
				replaceWithConflict(batch, i, fault)
			}
			break
		}
		s.record(statement)
		registryItemUnobserved(plan, statement)
		if bound != nil {
			bound[i].original = statement
		}
	}
	if bound != nil {
		return done(&cutBatchResults{ctx: driverCtx, tx: t.inner, statements: bound})
	}
	if plan == nil && observingCensus() {
		return done(sampleBatch(driverCtx, classCensus, batch, t.inner, nil))
	}
	driverCtx, batch = installAdvisoryHook(driverCtx, batch, plan, s)
	return done(t.inner.SendBatch(driverCtx, batch))
}
