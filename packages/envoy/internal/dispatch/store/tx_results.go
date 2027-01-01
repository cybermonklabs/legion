package store

import (
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func (a *Attempt) rows(rows pgx.Rows) pgx.Rows {
	if rows == nil {
		return nil
	}
	return readRows{Rows: rows, attempt: a}
}

func (a *Attempt) row(row pgx.Row) pgx.Row { return readRow{row: row, attempt: a} }

func (a *Attempt) results(results pgx.BatchResults) pgx.BatchResults {
	return readResults{BatchResults: results, attempt: a}
}

func (a *Attempt) batch(batch *pgx.Batch) *pgx.Batch {
	items := make([]pgx.QueuedQuery, len(batch.QueuedQueries))
	over := &pgx.Batch{QueuedQueries: make([]*pgx.QueuedQuery, len(items))}
	for i, item := range batch.QueuedQueries {
		items[i] = pgx.QueuedQuery{SQL: item.SQL, Arguments: item.Arguments}
		if read := item.Fn; read != nil {
			items[i].Fn = func(results pgx.BatchResults) error { return read(a.results(results)) }
		}
		over.QueuedQueries[i] = &items[i]
	}
	return over
}

func (a *Attempt) scanned(dest []any) []any {
	if len(dest) == 1 {
		if scanner, ok := dest[0].(pgx.RowScanner); ok {
			return []any{readScanner{scanner: scanner, attempt: a}}
		}
	}
	return dest
}

type readScanner struct {
	scanner pgx.RowScanner
	attempt *Attempt
}

func (s readScanner) ScanRow(rows pgx.Rows) error { return s.scanner.ScanRow(s.attempt.rows(rows)) }

type readRows struct {
	pgx.Rows
	attempt *Attempt
}

func (readRows) Conn() *pgx.Conn { panic(&RefusedMethodError{Method: "Rows.Conn"}) }

func (r readRows) Close() {
	r.Rows.Close()
	r.attempt.refused(r.Rows.Err(), AtRowRead)
}

func (r readRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.attempt.refused(r.Rows.Err(), AtRowRead)
	return false
}

func (r readRows) Err() error {
	err := r.Rows.Err()
	r.attempt.refused(err, AtRowRead)
	return err
}

func (r readRows) Scan(dest ...any) error {
	err := r.Rows.Scan(r.attempt.scanned(dest)...)
	r.attempt.refused(err, AtRowRead)
	return err
}

func (r readRows) Values() ([]any, error) {
	values, err := r.Rows.Values()
	r.attempt.refused(err, AtRowRead)
	return values, err
}

type readRow struct {
	row     pgx.Row
	attempt *Attempt
}

func (r readRow) Scan(dest ...any) error {
	err := r.row.Scan(r.attempt.scanned(dest)...)
	r.attempt.refused(err, AtRowRead)
	return err
}

type readResults struct {
	pgx.BatchResults
	attempt *Attempt
}

func (b readResults) Exec() (pgconn.CommandTag, error) {
	tag, err := b.BatchResults.Exec()
	b.attempt.refused(err, AtBatchItem)
	return tag, err
}

func (b readResults) Query() (pgx.Rows, error) {
	rows, err := b.BatchResults.Query()
	b.attempt.refused(err, AtBatchItem)
	return b.attempt.rows(rows), err
}

func (b readResults) QueryRow() pgx.Row { return b.attempt.row(b.BatchResults.QueryRow()) }

func (b readResults) Close() error {
	err := b.BatchResults.Close()
	b.attempt.refused(err, AtBatchItem)
	return err
}
