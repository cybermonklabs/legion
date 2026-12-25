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

// lockedRow is a module type that implements pgx.Row; its Scan refuses with the mapped sentinel.
// It has a tree of its own: a module Row type is reached only from the Scan of a row whose origin
// is that type, and tree rowdispatch shows the others reach no such Scan. The row's span is this
// Scan alone, so a 404 read into scanTitleFrom's Scan, whose row is a lockedRow, is outside it.
// corpus: mapping/row-parameter-module-row
func (r lockedRow) Scan(dest ...any) error {
	if r.key == "" {
		return errRowRetired
	}
	return nil
}

type lockedRow struct{ key string }

// scanTitleFrom reads a title from the row it is handed; its one call site hands it a lockedRow.
func scanTitleFrom(row pgx.Row) (string, error) {
	var title string
	err := row.Scan(&title)
	return title, err
}

func (s *server) handleLockedRow(w http.ResponseWriter, r *http.Request) {
	title, err := scanTitleFrom(lockedRow{key: r.Header.Get("Key")})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, title)
}

func (s *server) judgeLockedRow(input string) (*ruleAtCall, error) { return nil, nil }
