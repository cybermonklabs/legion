package api

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
)

// titleColumn is the column builtTitle's statement selects.
const titleColumn = "title"

// fromOneRow is the source of builtTitle's statement, which answers one row whatever rows holds.
func fromOneRow(param string) string {
	return " from (select 1) one left join rows on rows.key = " + param
}

// fromKey hands fromOneRow a parameter no call of the module gives a value, so it feeds builtTitle's
// text nothing, while the closure hashes fromKey as a caller of fromOneRow.
func fromKey(key string) string {
	return fromOneRow(key)
}

// builtTitle builds its statement from constants, a package constant and fromOneRow, so a
// built-statement stop pins the code that builds it.
func builtTitle(ctx context.Context, key string) error {
	var title *string
	return rowPool.QueryRow(ctx, "select "+titleColumn+fromOneRow("$1"), key).Scan(&title)
}

func (s *server) handleBuilt(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, builtTitle(r.Context(), r.Header.Get("Key")))
}

func (s *server) judgeBuilt(input string) (*ruleAtCall, error) { return nil, nil }

// limitClause takes its count from its caller.
func limitClause(count int) string {
	return fmt.Sprintf(" limit %d", count)
}

// builtLimited's limit comes from the request, which no hash of code holds: limit 0 answers no
// row with the same code.
func builtLimited(ctx context.Context, key string, count int) error {
	var title string
	return rowPool.QueryRow(ctx, "select title from rows where key = $1"+limitClause(count), key).Scan(&title)
}

func (s *server) handleLimited(w http.ResponseWriter, r *http.Request) {
	count, _ := strconv.Atoi(r.Header.Get("Limit"))
	s.writeHandlerError(w, r, builtLimited(r.Context(), r.Header.Get("Key"), count))
}

func (s *server) judgeLimited(input string) (*ruleAtCall, error) { return nil, nil }
