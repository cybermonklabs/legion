package store

import "github.com/jackc/pgx/v5"

type classedRows struct{ pgx.Rows }

func refusingRows(rows pgx.Rows) pgx.Rows {
	if rows == nil {
		return nil
	}
	return classedRows{rows}
}

func (classedRows) Conn() *pgx.Conn { panic(&RefusedMethodError{Method: "Rows.Conn"}) }

func (r classedRows) Scan(dest ...any) error { return r.Rows.Scan(scanOver(dest, refusingRows)...) }

type classedRow struct{ row pgx.Row }

func (r classedRow) Scan(dest ...any) error { return r.row.Scan(scanOver(dest, refusingRows)...) }

type scannerOver struct {
	scanner pgx.RowScanner
	wrap    func(pgx.Rows) pgx.Rows
}

func (s scannerOver) ScanRow(rows pgx.Rows) error { return s.scanner.ScanRow(s.wrap(rows)) }

func scanOver(dest []any, wrap func(pgx.Rows) pgx.Rows) []any {
	if len(dest) == 1 {
		if scanner, ok := dest[0].(pgx.RowScanner); ok {
			return []any{scannerOver{scanner: scanner, wrap: wrap}}
		}
	}
	return dest
}

type classedResults struct{ pgx.BatchResults }

func refusingResults(results pgx.BatchResults) pgx.BatchResults { return classedResults{results} }

func (b classedResults) Query() (pgx.Rows, error) {
	rows, err := b.BatchResults.Query()
	return refusingRows(rows), err
}

func (b classedResults) QueryRow() pgx.Row { return classedRow{b.BatchResults.QueryRow()} }

// batchOver is a batch of its own with batch's statements and with each callback given its results
// through wrap: Close calls a callback with results of the sender's own, which a wrapper around what
// the sender returns never sees. A callback that the caller sets once the batch is sent is on an item
// that nobody sends, so it is never called.
func batchOver(batch *pgx.Batch, wrap func(pgx.BatchResults) pgx.BatchResults) *pgx.Batch {
	items := make([]pgx.QueuedQuery, len(batch.QueuedQueries))
	over := &pgx.Batch{QueuedQueries: make([]*pgx.QueuedQuery, len(items))}
	for i, item := range batch.QueuedQueries {
		items[i] = pgx.QueuedQuery{SQL: item.SQL, Arguments: item.Arguments}
		if read := item.Fn; read != nil {
			items[i].Fn = func(results pgx.BatchResults) error { return read(wrap(results)) }
		}
		over.QueuedQueries[i] = &items[i]
	}
	return over
}

func refuseBatchBegin(batch *pgx.Batch) error {
	if pgx.FailedBatchResults(batch, nil).Tx() == nil {
		return nil
	}
	return &RefusedMethodError{Method: "Batch.BeginTx"}
}
