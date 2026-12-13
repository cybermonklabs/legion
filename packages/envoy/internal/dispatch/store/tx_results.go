package store

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// guardedRows keeps the connection private and records errors returned while consuming rows.
// A pool cursor additionally releases the caller's connection mark when its rows close.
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

// Tx never exposes a raw pgx transaction. The only explicit bare batch allowed
// already queues its matching COMMIT, so it has no transaction to hand out.
func (b guardedBatch) Tx() pgx.Tx { return nil }

// selfContainedBatch reports whether batch bounds a transaction of its own: it has at least two
// items, its first is begin and its last is commit, each compared without case or outer spaces.
func selfContainedBatch(batch *pgx.Batch) bool {
	n := batch.Len()
	return n >= 2 &&
		strings.EqualFold(strings.TrimSpace(batch.QueuedQueries[0].SQL), "begin") &&
		strings.EqualFold(strings.TrimSpace(batch.QueuedQueries[n-1].SQL), "commit")
}

// checkBatch classes each item of batch before any of it is sent, and reports whether an item
// writes (Write or Copy). An error refuses the whole batch, so none of its items runs.
//
// Every item is classed on its own (checkedClass), which refuses an item of transaction control,
// begin and commit included, and in a Snapshot (snapshot) what a Snapshot refuses. A bare batch,
// one sent on the pool outside a transaction (bare), may hold transaction control only as a
// self-contained batch (selfContainedBatch): begin first and commit last, each with no arguments,
// and only Read or Lock items between them. Such a batch with any other item between them is
// refused. Any other bare batch may hold writes, as a batch in a transaction may outside a
// Snapshot.
func checkBatch(batch *pgx.Batch, bare, snapshot bool) (bool, error) {
	n := batch.Len()
	selfContained := bare && selfContainedBatch(batch)
	var wrote bool
	for i, item := range batch.QueuedQueries {
		if selfContained && (i == 0 || i == n-1) && len(item.Arguments) == 0 {
			continue
		}
		class, err := checkedClass(item.SQL, item.Arguments, snapshot)
		if err != nil {
			return false, err
		}
		if selfContained && class != Read && class != Lock {
			return false, &RefusedMethodError{Method: "self-contained batch with a non-read or non-lock item"}
		}
		wrote = wrote || writes(class)
	}
	return wrote, nil
}

// guardCallbacks passes the same guarded results to a pgx callback as to a caller.
// A new Batch also strips pgx.Batch.BeginTx's private options, which could otherwise
// make the driver hand out a raw transaction even after all SQL passes preflight.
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

// SendBatch classifies each item separately and records Write and Copy at the active
// savepoint level.
func (t *classedTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	if t.closed {
		return errBatchResults{err: pgx.ErrTxClosed}
	}
	wrote, err := checkBatch(batch, false, t.state.snapshot)
	if err != nil {
		return errBatchResults{err: err}
	}
	s := t.state
	batch = guardCallbacks(batch, s.attempt)
	// Preflight already read every item. Without a test observer or fault, the
	// aggregate is all the record needs and we need not read those classes again.
	if !s.atCut && s.observer == nil && writeOracle == nil && classCensus == nil && !s.attempt.hasFault() {
		if s.snapshot && batch.Len() != 0 {
			s.snapshotRead = true
		}
		if wrote {
			s.active.wrote = true
			if s.ordinal == 0 {
				s.ordinal = s.attempt.beginWrite()
			}
		}
		return guardedBatch{t.inner.SendBatch(ctx, batch), s.attempt}
	}
	var bound []cutStatement
	if s.atCut {
		var err error
		bound, err = bindBatch(batch, s.cut)
		if err != nil {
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
			break // PostgreSQL cannot execute the statements after a refusal in this batch.
		}
		s.record(statement)
		if bound != nil {
			bound[i].original = statement
		}
	}
	if bound != nil {
		return guardedBatch{&cutBatchResults{ctx: ctx, tx: t.inner, statements: bound}, s.attempt}
	}
	if observingCensus() {
		return guardedBatch{sampleBatch(ctx, classCensus, batch, t.inner, false, nil), s.attempt}
	}
	return guardedBatch{t.inner.SendBatch(ctx, batch), s.attempt}
}
