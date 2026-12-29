package store

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type attemptTx struct {
	pgx.Tx
	attempt *Attempt
	state   *transactionState
	ordinal int
}

func (a *Attempt) transaction(inner pgx.Tx, state *transactionState) pgx.Tx {
	if a == nil {
		return inner
	}
	return &attemptTx{Tx: inner, attempt: a, state: state}
}

func (t *attemptTx) firstWrite() (sqlstate string) {
	if t.ordinal != 0 || !t.state.holdsWrite() {
		return ""
	}
	t.ordinal = t.attempt.beginWrite()
	return t.attempt.strike(BeforeFirstWrite, t.ordinal, "")
}

func (t *attemptTx) statement(sql string, args []any) (string, []any) {
	if sqlstate := t.firstWrite(); sqlstate != "" {
		return raiseConflict(sqlstate), nil
	}
	return t.attempt.statement(sql, args)
}

func (a *Attempt) statement(sql string, args []any) (string, []any) {
	if sqlstate := a.strike(BeforeStatement, 0, sql); sqlstate != "" {
		return raiseConflict(sqlstate), nil
	}
	return sql, args
}

func (t *attemptTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	sql, args = t.statement(sql, args)
	tag, err := t.Tx.Exec(ctx, sql, args...)
	t.attempt.refused(err, AtStatement)
	return tag, err
}

func (t *attemptTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	sql, args = t.statement(sql, args)
	rows, err := t.Tx.Query(ctx, sql, args...)
	t.attempt.refused(err, AtStatement)
	return t.attempt.rows(rows), err
}

func (t *attemptTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	sql, args = t.statement(sql, args)
	return t.attempt.row(t.Tx.QueryRow(ctx, sql, args...))
}

func (t *attemptTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	first := slices.IndexFunc(batch.QueuedQueries, func(item *pgx.QueuedQuery) bool {
		return t.ordinal == 0 && writesRows(statementClasses.of(item.SQL).class)
	})
	if first >= 0 {
		if sqlstate := t.firstWrite(); sqlstate != "" {
			batch = conflictingBatch(batch, first, sqlstate)
		}
	}
	return t.attempt.results(t.Tx.SendBatch(ctx, t.attempt.batch(batch)))
}

func (t *attemptTx) CopyFrom(ctx context.Context, table pgx.Identifier, columns []string, source pgx.CopyFromSource) (int64, error) {
	if sqlstate := t.firstWrite(); sqlstate != "" {
		_, err := t.Tx.Exec(ctx, raiseConflict(sqlstate))
		t.attempt.refused(err, AtStatement)
		return 0, err
	}
	count, err := t.Tx.CopyFrom(ctx, table, columns, source)
	t.attempt.refused(err, AtStatement)
	return count, err
}

func (t *attemptTx) Commit(ctx context.Context) error {
	wrote := t.state.holdsWrite()
	if wrote {
		if sqlstate := t.attempt.strike(CommitConflict, t.ordinal, ""); sqlstate != "" {
			if err := refuseCommit(ctx, t.Tx, sqlstate); err != nil {
				_ = t.Tx.Rollback(ctx)
				return err
			}
		}
	}
	err := t.Tx.Commit(ctx)
	t.attempt.refused(err, AtCommit)
	switch {
	case err == nil && wrote:
		t.attempt.RecordDurable("a transaction that wrote committed")
	case CommitHadNoAnswer(err):
		t.attempt.RecordDurable("a COMMIT had no answer")
	}
	return err
}

func (a *Attempt) bareStatement(sql string, args []any) (string, []any) {
	if a == nil {
		return sql, args
	}
	if writesRows(statementClasses.of(sql).class) {
		a.RecordDurable("a statement on the pool itself wrote")
	}
	return a.statement(sql, args)
}

func (a *Attempt) bareBatch(batch *pgx.Batch) *pgx.Batch {
	if a == nil {
		return batch
	}
	if slices.ContainsFunc(batch.QueuedQueries, func(item *pgx.QueuedQuery) bool { return writesRows(statementClasses.of(item.SQL).class) }) {
		a.RecordDurable("a batch on the pool itself wrote")
	}
	return a.batch(batch)
}

func (a *Attempt) bareCopy() {
	if a != nil {
		a.RecordDurable("a copy on the pool itself wrote")
	}
}

func (a *Attempt) batch(batch *pgx.Batch) *pgx.Batch {
	if a.fault.Load() != nil {
		for i, item := range batch.QueuedQueries {
			if sqlstate := a.strike(BeforeStatement, 0, item.SQL); sqlstate != "" {
				batch = conflictingBatch(batch, i, sqlstate)
				break
			}
		}
	}
	return batchOver(batch, a.results)
}

func conflictingBatch(batch *pgx.Batch, at int, sqlstate string) *pgx.Batch {
	items := slices.Clone(batch.QueuedQueries)
	items[at] = &pgx.QueuedQuery{SQL: raiseConflict(sqlstate), Fn: items[at].Fn}
	return &pgx.Batch{QueuedQueries: items}
}

func (a *Attempt) rows(rows pgx.Rows) pgx.Rows {
	if a == nil || rows == nil {
		return rows
	}
	return attemptRows{Rows: rows, attempt: a}
}

func (a *Attempt) row(row pgx.Row) pgx.Row {
	if a == nil {
		return row
	}
	return attemptRow{row: row, attempt: a}
}

func (a *Attempt) results(results pgx.BatchResults) pgx.BatchResults {
	if a == nil {
		return results
	}
	return attemptResults{BatchResults: results, attempt: a}
}

type attemptRows struct {
	pgx.Rows
	attempt *Attempt
}

func (r attemptRows) Close() {
	r.Rows.Close()
	r.attempt.refused(r.Rows.Err(), AtRowRead)
}

func (r attemptRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.attempt.refused(r.Rows.Err(), AtRowRead)
	return false
}

func (r attemptRows) Err() error {
	err := r.Rows.Err()
	r.attempt.refused(err, AtRowRead)
	return err
}

func (r attemptRows) Scan(dest ...any) error {
	err := r.Rows.Scan(scanOver(dest, r.attempt.rows)...)
	r.attempt.refused(err, AtRowRead)
	return err
}

func (r attemptRows) Values() ([]any, error) {
	values, err := r.Rows.Values()
	r.attempt.refused(err, AtRowRead)
	return values, err
}

type attemptRow struct {
	row     pgx.Row
	attempt *Attempt
}

func (r attemptRow) Scan(dest ...any) error {
	err := r.row.Scan(scanOver(dest, r.attempt.rows)...)
	r.attempt.refused(err, AtRowRead)
	return err
}

type attemptResults struct {
	pgx.BatchResults
	attempt *Attempt
}

func (b attemptResults) Exec() (pgconn.CommandTag, error) {
	tag, err := b.BatchResults.Exec()
	b.attempt.refused(err, AtBatchItem)
	return tag, err
}

func (b attemptResults) Query() (pgx.Rows, error) {
	rows, err := b.BatchResults.Query()
	b.attempt.refused(err, AtBatchItem)
	return b.attempt.rows(rows), err
}

func (b attemptResults) QueryRow() pgx.Row { return b.attempt.row(b.BatchResults.QueryRow()) }

func (b attemptResults) Close() error {
	err := b.BatchResults.Close()
	b.attempt.refused(err, AtBatchItem)
	return err
}
