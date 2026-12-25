package api

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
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

// keyPlaceholder is the placeholder of a statement's key.
func keyPlaceholder(index int) string {
	return "$" + strconv.Itoa(index)
}

// builtRow reads a row by a statement it builds at run time; the judge runs the same read first,
// so a same-read stop that names builtRow itself holds it.
func builtRow(ctx context.Context, key string) error {
	var title string
	return rowPool.QueryRow(ctx, "select title from rows where key = "+keyPlaceholder(1), key).Scan(&title)
}

func (s *server) handleBuiltRow(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, builtRow(r.Context(), r.Header.Get("Key")))
}

func (s *server) judgeBuiltRow(input string) (*ruleAtCall, error) {
	return nil, builtRow(context.Background(), input)
}

// builtOther reads by a statement it builds at run time; its same-read stop leans on
// earlierTitle, a read of another function whose statement no hash of builtOther's code matches,
// so the stop is a fault.
func builtOther(ctx context.Context, key string) error {
	var name string
	return rowPool.QueryRow(ctx, "select name from rows where key = "+keyPlaceholder(1), key).Scan(&name)
}

func (s *server) handleBuiltOther(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, builtOther(r.Context(), r.Header.Get("Key")))
}

func (s *server) judgeBuiltOther(input string) (*ruleAtCall, error) {
	return nil, earlierTitle(context.Background(), input)
}

// upsertTitle inserts one row or updates the row of its key, and returns it, by a statement whose
// conflict clause it builds from a slice: a site stop that pins its code holds its not-found.
func upsertTitle(ctx context.Context, key string, claimed bool) error {
	var sets []string
	if claimed {
		sets = append(sets, "claimed = true")
	}
	sets = append(sets, "title = excluded.title")
	var title string
	return rowPool.QueryRow(ctx, "insert into rows (key, title) values ($1, '') on conflict (key) do update set "+strings.Join(sets, ", ")+" returning title", key).Scan(&title)
}

func (s *server) handleUpsert(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, upsertTitle(r.Context(), r.Header.Get("Key"), r.Header.Get("Claimed") != ""))
}

func (s *server) judgeUpsert(input string) (*ruleAtCall, error) { return nil, nil }

// upsertStale's site stop pins its code as it stood before an edit: the stop is a fault.
func upsertStale(ctx context.Context, key string) error {
	sets := []string{"title = excluded.title"}
	var title string
	return rowPool.QueryRow(ctx, "insert into rows (key, title) values ($1, '') on conflict (key) do update set "+strings.Join(sets, ", ")+" returning title", key).Scan(&title)
}

func (s *server) handleUpsertStale(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, upsertStale(r.Context(), r.Header.Get("Key")))
}

func (s *server) judgeUpsertStale(input string) (*ruleAtCall, error) { return nil, nil }
