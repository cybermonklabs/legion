package store

import (
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type reader struct {
	attempt       *Attempt
	inTransaction bool
}

func (r reader) rows(rows pgx.Rows) pgx.Rows {
	if rows == nil || r == (reader{}) {
		return rows
	}
	return readRows{Rows: rows, by: r}
}

func (r reader) row(row pgx.Row) pgx.Row {
	if r == (reader{}) {
		return row
	}
	return readRow{row: row, by: r}
}

func (r reader) results(results pgx.BatchResults) pgx.BatchResults {
	if r == (reader{}) {
		return results
	}
	return readResults{BatchResults: results, by: r}
}

func (r reader) batch(batch *pgx.Batch) *pgx.Batch {
	items := make([]pgx.QueuedQuery, len(batch.QueuedQueries))
	over := &pgx.Batch{QueuedQueries: make([]*pgx.QueuedQuery, len(items))}
	for i, item := range batch.QueuedQueries {
		items[i] = pgx.QueuedQuery{SQL: item.SQL, Arguments: item.Arguments}
		if read := item.Fn; read != nil {
			items[i].Fn = func(results pgx.BatchResults) error { return read(r.results(results)) }
		}
		over.QueuedQueries[i] = &items[i]
	}
	return over
}

func (r reader) scanned(dest []any) []any {
	if len(dest) == 1 {
		if scanner, ok := dest[0].(pgx.RowScanner); ok {
			return []any{readScanner{scanner: scanner, by: r}}
		}
	}
	return dest
}

type readScanner struct {
	scanner pgx.RowScanner
	by      reader
}

func (s readScanner) ScanRow(rows pgx.Rows) error { return s.scanner.ScanRow(s.by.rows(rows)) }

type readRows struct {
	pgx.Rows
	by reader
}

func (r readRows) Conn() *pgx.Conn {
	if r.by.inTransaction {
		panic(&RefusedMethodError{Method: "Rows.Conn"})
	}
	return r.Rows.Conn()
}

func (r readRows) Close() {
	r.Rows.Close()
	r.by.attempt.refused(r.Rows.Err(), AtRowRead)
}

func (r readRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.by.attempt.refused(r.Rows.Err(), AtRowRead)
	return false
}

func (r readRows) Err() error {
	err := r.Rows.Err()
	r.by.attempt.refused(err, AtRowRead)
	return err
}

func (r readRows) Scan(dest ...any) error {
	err := r.Rows.Scan(r.by.scanned(dest)...)
	r.by.attempt.refused(err, AtRowRead)
	return err
}

func (r readRows) Values() ([]any, error) {
	values, err := r.Rows.Values()
	r.by.attempt.refused(err, AtRowRead)
	return values, err
}

type readRow struct {
	row pgx.Row
	by  reader
}

func (r readRow) Scan(dest ...any) error {
	err := r.row.Scan(r.by.scanned(dest)...)
	r.by.attempt.refused(err, AtRowRead)
	return err
}

type readResults struct {
	pgx.BatchResults
	by reader
}

func (b readResults) Exec() (pgconn.CommandTag, error) {
	tag, err := b.BatchResults.Exec()
	b.by.attempt.refused(err, AtBatchItem)
	return tag, err
}

func (b readResults) Query() (pgx.Rows, error) {
	rows, err := b.BatchResults.Query()
	b.by.attempt.refused(err, AtBatchItem)
	return b.by.rows(rows), err
}

func (b readResults) QueryRow() pgx.Row { return b.by.row(b.BatchResults.QueryRow()) }

func (b readResults) Close() error {
	err := b.BatchResults.Close()
	b.by.attempt.refused(err, AtBatchItem)
	return err
}
