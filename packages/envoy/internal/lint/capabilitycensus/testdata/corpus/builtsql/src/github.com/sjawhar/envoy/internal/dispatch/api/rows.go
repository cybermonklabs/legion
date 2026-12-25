package api

import (
	"context"
	"fmt"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5/pgxpool"
)

var rowPool *pgxpool.Pool

// Statements built at run time: a built-statement stop pins a hash of every declaration the
// statement's text is built from, so an edit of any of them fails the stop until it is read again,
// and text that data gives cannot be pinned at all.

const oneRowSelect = "select x from (select 1 as x) as one "

// pinnedLimit is the builder of readBuiltPinned's statement.
func pinnedLimit() string { return "limit 1" }

// corpus: builtsql/admitted-built-stop-pinned
func readBuiltPinned(ctx context.Context) (int, error) {
	var x int
	err := rowPool.QueryRow(ctx, oneRowSelect+pinnedLimit()).Scan(&x)
	return x, err
}

func (s *server) handleBuiltPinned(w http.ResponseWriter, r *http.Request) {
	x, err := readBuiltPinned(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, x)
}

func (s *server) judgeBuiltPinned(input string) (*ruleAtCall, error) { return nil, nil }

// editedLimit is the builder of readBuiltEdited's statement; its stop pins the code as it was
// before this edit.
// corpus+: builtsql/built-stop-builder-edited
func editedLimit() string { return "limit 0" }

// corpus: builtsql/built-stop-builder-edited
func readBuiltEdited(ctx context.Context) (int, error) {
	var x int
	err := rowPool.QueryRow(ctx, oneRowSelect+editedLimit()).Scan(&x)
	return x, err
}

func (s *server) handleBuiltEdited(w http.ResponseWriter, r *http.Request) {
	x, err := readBuiltEdited(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, x)
}

func (s *server) judgeBuiltEdited(input string) (*ruleAtCall, error) { return nil, nil }

// constLimit is the package-level constant readBuiltConst's text is built from at run time; its
// stop pins the declaration as it was before this edit.
const constLimit = "limit 0"

// corpus: builtsql/built-stop-const-edited
func readBuiltConst(ctx context.Context) (int, error) {
	var x int
	err := rowPool.QueryRow(ctx, fmt.Sprintf("%s%s", oneRowSelect, constLimit)).Scan(&x)
	return x, err
}

func (s *server) handleBuiltConst(w http.ResponseWriter, r *http.Request) {
	x, err := readBuiltConst(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, x)
}

func (s *server) judgeBuiltConst(input string) (*ruleAtCall, error) { return nil, nil }

// A filter parameter appended to the text: the request gives it, so no hash of code holds it.
// corpus: builtsql/built-stop-filter-from-request
func readFilterRequest(ctx context.Context, filter string) (int, error) {
	var count int
	err := rowPool.QueryRow(ctx, "select count(*) from rows"+filter).Scan(&count)
	return count, err
}

// corpus+: builtsql/built-stop-filter-from-request
func (s *server) handleFilterRequest(w http.ResponseWriter, r *http.Request) {
	count, err := readFilterRequest(r.Context(), r.Header.Get("Filter"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, count)
}

func (s *server) judgeFilterRequest(input string) (*ruleAtCall, error) { return nil, nil }

// The same filter parameter, which every caller hands a constant: the callers are hashed, so the
// stop pins it.
// corpus: builtsql/admitted-built-stop-filter-from-callers
func readFilterCallers(ctx context.Context, filter string) (int, error) {
	var count int
	err := rowPool.QueryRow(ctx, "select count(*) from rows"+filter).Scan(&count)
	return count, err
}

// corpus+: builtsql/admitted-built-stop-filter-from-callers
func (s *server) handleFilterCallers(w http.ResponseWriter, r *http.Request) {
	filter := " where true"
	if r.Header.Get("Open") != "" {
		filter = " where state = 'open'"
	}
	count, err := readFilterCallers(r.Context(), filter)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, count)
}

func (s *server) judgeFilterCallers(input string) (*ruleAtCall, error) { return nil, nil }

// limitClause builds a limit from a count; the request gives the count.
// corpus+: builtsql/built-stop-limit-from-request
func limitClause(count int) string { return fmt.Sprintf("limit %d", count) }

// corpus: builtsql/built-stop-limit-from-request
func readLimitRequest(ctx context.Context, count int) (int, error) {
	var x int
	err := rowPool.QueryRow(ctx, oneRowSelect+limitClause(count)).Scan(&x)
	return x, err
}

// corpus+: builtsql/built-stop-limit-from-request
func (s *server) handleLimitRequest(w http.ResponseWriter, r *http.Request) {
	count, _ := strconv.Atoi(r.Header.Get("Limit"))
	x, err := readLimitRequest(r.Context(), count)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, x)
}

func (s *server) judgeLimitRequest(input string) (*ruleAtCall, error) { return nil, nil }
