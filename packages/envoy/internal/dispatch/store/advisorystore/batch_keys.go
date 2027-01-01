package advisorystore

import (
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func (p *sentPart) callback(fn func(pgx.BatchResults) error) func(pgx.BatchResults) error {
	return func(results pgx.BatchResults) error {
		p.called()
		if p.failed != nil {
			_, err := results.Exec()
			return err
		}
		p.opened = openedRows{BatchResults: results}
		err := fn(&p.opened)
		p.fail(err)
		p.closeOpened(err, p.opened.rows)
		p.opened = openedRows{}
		return nil
	}
}

func (p *sentPart) closeOpened(err error, rows pgx.Rows) {
	if rows != nil {
		rows.Close()
		if err == nil {
			err = rows.Err()
		}
	}
	if p != nil && err != nil {
		p.seen = true
	}
}

type openedRows struct {
	pgx.BatchResults
	rows pgx.Rows
}

func (r *openedRows) Query() (pgx.Rows, error) {
	rows, err := r.BatchResults.Query()
	r.rows = rows
	return rows, err
}

func (r *openedRows) QueryRow() pgx.Row {
	rows, _ := r.Query()
	return takeRow{rows}
}

func (p *sentPart) fail(err error) {
	if p.failed == nil {
		p.failed = err
	}
}

func (p *sentPart) failing() bool { return p != nil && p.failed != nil }

func (p *sentPart) called() {
	if p != nil {
		p.calls++
	}
}

func (p *sentPart) read(a *attempt, err error) error {
	if p == nil {
		return err
	}
	p.fail(err)
	if a == p.last {
		return p.failed
	}
	return nil
}

func (p *sentPart) heldNothing(conn *pgx.Conn, err error) bool {
	if p == nil || err == nil {
		return false
	}
	var server *pgconn.PgError
	return !errors.As(err, &server) || connectionFatal(server) || conn.IsClosed()
}

func connectionFatal(err *pgconn.PgError) bool {
	severity := err.SeverityUnlocalized
	if severity == "" {
		severity = err.Severity
	}
	return severity == "FATAL" || severity == "PANIC"
}

type partResults struct {
	pgx.BatchResults
	part *sentPart
}

var errKeysReadByClose = errors.New("advisorystore: the results of a part that holds a statement over keys are read only by Close")

func (r *partResults) handRead() error {
	if len(r.part.answers) > 0 {
		return errKeysReadByClose
	}
	if r.part.t0Read || !r.part.timed {
		return nil
	}
	return r.part.readT0(r.BatchResults)
}

func (r *partResults) Exec() (pgconn.CommandTag, error) {
	if err := r.handRead(); err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.BatchResults.Exec()
}

func (r *partResults) Query() (pgx.Rows, error) {
	if err := r.handRead(); err != nil {
		return failedRows{err}, err
	}
	return r.BatchResults.Query()
}

func (r *partResults) QueryRow() pgx.Row {
	if err := r.handRead(); err != nil {
		return failedRows{err}
	}
	return r.BatchResults.QueryRow()
}

func (r *partResults) Close() error {
	err := r.BatchResults.Close()
	for _, k := range r.part.answers {
		if k.outcome == keyUnanswered {
			k.unrun(err)
		}
		k.attempt.abandon()
	}
	if r.part.failed != nil {
		err = r.part.failed
	}
	r.part.releaseClock()
	for _, a := range r.part.attempts {
		a.abandon()
	}
	return err
}
