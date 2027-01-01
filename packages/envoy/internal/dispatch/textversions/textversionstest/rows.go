package textversionstest

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func RowsOf(t testing.TB, database *store.Store, ids ...int64) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from search_text_versions where event_id = any($1)`, ids).Scan(&count); err != nil {
		t.Fatalf("count the rows of events %v: %v", ids, err)
	}
	return count
}

func RowVectors(t testing.TB, database *store.Store) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select kind || '/' || id || '/' || event_seq, md5(search::text) from search_text_versions`)
	if err != nil {
		t.Fatalf("read the keyword table's vectors: %v", err)
	}
	vectors := map[string]string{}
	var key, vector string
	if _, err := pgx.ForEachRow(rows, []any{&key, &vector}, func() error {
		vectors[key] = vector
		return nil
	}); err != nil {
		t.Fatalf("read the keyword table's vectors: %v", err)
	}
	return vectors
}

func MarkedKeys(t testing.TB, database *store.Store, specVector string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select id || '/' || event_seq from search_text_versions_spec where spec_vector = $1 order by id, event_seq`, specVector)
	if err != nil {
		t.Fatalf("read the marks %q: %v", specVector, err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the marks %q: %v", specVector, err)
	}
	return keys
}

func RequireRowsOf(t testing.TB, database *store.Store, want []Written) {
	t.Helper()
	requireRows(t, database, want, false)
}

func RequireOnlyRowsOf(t testing.TB, database *store.Store, want []Written) {
	t.Helper()
	requireRows(t, database, want, true)
}

func requireRows(t testing.TB, database *store.Store, want []Written, only bool) {
	t.Helper()
	expected := make(map[int64]int, len(want))
	ids := make([]int64, 0, len(want))
	for _, w := range want {
		expected[w.ID] = w.Versions
		ids = append(ids, w.ID)
	}
	query, args := `select event_id, count(*) from search_text_versions where event_id = any($1) group by event_id`, []any{ids}
	if only {
		query, args = `select event_id, count(*) from search_text_versions group by event_id`, nil
	}
	rows, err := database.Pool.Query(t.Context(), query, args...)
	if err != nil {
		t.Fatalf("count the rows of each event: %v", err)
	}
	got := map[int64]int{}
	for rows.Next() {
		var id int64
		var count int
		if err := rows.Scan(&id, &count); err != nil {
			t.Fatalf("count the rows of each event: %v", err)
		}
		got[id] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("count the rows of each event: %v", err)
	}
	for id := range got {
		if _, ok := expected[id]; !ok {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	var wrong []string
	for _, id := range ids {
		if got[id] != expected[id] {
			wrong = append(wrong, fmt.Sprintf("event %d: %d rows, want %d", id, got[id], expected[id]))
		}
	}
	if len(wrong) > 0 {
		t.Fatalf("%d events have the wrong rows, the first: %v", len(wrong), wrong[:min(len(wrong), 10)])
	}
	if wrong := WrongEnds(t, database); wrong != 0 {
		t.Fatalf("%d versions have a wrong end", wrong)
	}
}

const wrongEnds = `
	select count(*) from search_text_versions v
	 where v.ended_at <> coalesce((
	         select min(l.started_at) from search_text_versions l
	          where l.kind = any(case when v.kind in ('comment', 'message') then '{comment,message}' else array[v.kind] end)
	            and l.id = v.id and l.event_seq > v.event_seq), 'infinity')`

// WrongEnds counts the versions whose ended_at is not the earliest start of the later versions of their item. A comment and
// the message with its id are one item.
func WrongEnds(t testing.TB, database *store.Store) int {
	t.Helper()
	return countWrongEnds(t, database, wrongEnds)
}

// WrongEndsOf counts them among the versions with one id.
func WrongEndsOf(t testing.TB, database *store.Store, id string) int {
	t.Helper()
	return countWrongEnds(t, database, wrongEnds+` and v.id = $1`, id)
}

func countWrongEnds(t testing.TB, database *store.Store, query string, args ...any) (wrong int) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), query, args...).Scan(&wrong); err != nil {
		t.Fatalf("count the versions with a wrong end: %v", err)
	}
	return wrong
}

func AwaitRowsUntil(t *testing.T, database *store.Store, ids []int64, each func()) {
	t.Helper()
	what, read := awaitRowsRead(t, database, ids, each)
	testwait.UntilPolling(t, 50*time.Millisecond, what, read)
}

func AwaitRows(t testing.TB, database *store.Store, ids []int64, each func()) {
	t.Helper()
	what, read := awaitRowsRead(t, database, ids, each)
	testwait.Until(t, what, read)
}

func awaitRowsRead(t testing.TB, database *store.Store, ids []int64, each func()) (string, func() (int, bool)) {
	return fmt.Sprintf("one row of each of the events %v, the rows counted", ids), func() (int, bool) {
		rows := RowsOf(t, database, ids...)
		if rows == len(ids) {
			return rows, true
		}
		if each != nil {
			each()
		}
		return rows, false
	}
}

func Cursor(t testing.TB, database *store.Store) int64 {
	t.Helper()
	cursor, err := ReadCursor(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	return cursor
}

// ReadCursor is Cursor for a reading inside a wait: it reads on ctx, the wait's reading context,
// and returns its error into the reading rather than failing the test.
func ReadCursor(ctx context.Context, database *store.Store) (int64, error) {
	var cursor int64
	if err := database.Pool.QueryRow(ctx,
		`select coalesce((select event_id from search_text_versions_fill where id = 1), 0)`).Scan(&cursor); err != nil {
		return 0, fmt.Errorf("read the keyword fill's cursor: %w", err)
	}
	return cursor, nil
}
