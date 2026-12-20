package api

import (
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var rowPool *pgxpool.Pool

// errRowRetired is a mapped sentinel: writeHandlerError answers it 409.
var errRowRetired = errors.New("the row is retired")

// retiredRow is a module type that implements pgx.Row and pgx.CollectableRow, and refuses with
// the mapped sentinel, but no route hands one to a Scan: a Scan on a row of another origin does
// not reach it.
// corpus: mapping/admitted-module-row-no-origin
func (r retiredRow) Scan(dest ...any) error {
	if r.key == "" {
		return errRowRetired
	}
	return nil
}

type retiredRow struct{ key string }

// scanTitleOf reads a title from the row it is handed; its one call site hands it a QueryRow row.
// corpus+: mapping/admitted-row-parameter-database-row
func scanTitleOf(row pgx.Row) (string, error) {
	var title string
	err := row.Scan(&title)
	return title, err
}

// The caller tests the read's not-found and drops it, so the rest is the database's own error.
// corpus: mapping/admitted-row-parameter-database-row
func (s *server) handleDatabaseRow(w http.ResponseWriter, r *http.Request) {
	title, err := scanTitleOf(rowPool.QueryRow(r.Context(), "select title from rows where key = $1", r.Header.Get("Key")))
	if errors.Is(err, pgx.ErrNoRows) {
		title = ""
	} else if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, title)
}

func (s *server) judgeDatabaseRow(input string) (*ruleAtCall, error) { return nil, nil }

// scanTitle reads a row's title from the rows CollectRows hands it, which are pgx's own.
// corpus+: mapping/admitted-collect-rows-pgx-rows
func scanTitle(row pgx.CollectableRow) (string, error) {
	var title string
	err := row.Scan(&title)
	return title, err
}

// corpus: mapping/admitted-collect-rows-pgx-rows
func (s *server) handleCollectedTitles(w http.ResponseWriter, r *http.Request) {
	rows, err := rowPool.Query(r.Context(), "select title from rows")
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	titles, err := pgx.CollectRows(rows, scanTitle)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, titles)
}

func (s *server) judgeCollectedTitles(input string) (*ruleAtCall, error) { return nil, nil }
