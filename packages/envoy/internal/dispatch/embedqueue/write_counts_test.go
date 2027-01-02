package embedqueue

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type writeCountRow struct {
	at    time.Time
	class string
	n     int64
}

func readWriteCountRows(t *testing.T, database *store.Store) []writeCountRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select at, class, n from embeddings_write_counts order by at, class, n`)
	if err != nil {
		t.Fatalf("read the write counts: %v", err)
	}
	var counts []writeCountRow
	for rows.Next() {
		var row writeCountRow
		if err := rows.Scan(&row.at, &row.class, &row.n); err != nil {
			t.Fatalf("scan a write count: %v", err)
		}
		counts = append(counts, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the write counts: %v", err)
	}
	return counts
}

func countsOf(t *testing.T, database *store.Store, act func()) map[string]int64 {
	t.Helper()
	before := readWriteCountRows(t, database)
	act()
	added := readWriteCountRows(t, database)
	for _, row := range before {
		if i := slices.IndexFunc(added, func(r writeCountRow) bool { return r.at.Equal(row.at) && r.class == row.class && r.n == row.n }); i >= 0 {
			added = slices.Delete(added, i, i+1)
		}
	}
	counts := map[string]int64{}
	for _, row := range added {
		counts[row.class] += row.n
	}
	return counts
}

func openWriteCountsStore(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	if _, _, err := store.InstallEmbeddingsWriteCountsTriggers(context.Background(), database.Pool); err != nil {
		t.Fatalf("install the write counts' triggers: %v", err)
	}
	return database
}

func queueWrites(t *testing.T, database *store.Store) map[string]map[string]int64 {
	t.Helper()
	got := map[string]map[string]int64{}
	edit := func(step, key, title string) {
		t.Helper()
		got[step] = countsOf(t, database, func() {
			mustExec(t, database.Pool, `update issues set title = $2 where key = $1`, key, title)
		})
	}
	batch := func(step string, want int) {
		t.Helper()
		got[step] = countsOf(t, database, func() {
			succeeded, failed, blocked, throttled, err := testBatch(t, t.Context(), Deps{Store: database, Embedder: embed.NewDev()})
			if err != nil || succeeded != want || failed != 0 || blocked || throttled {
				t.Fatalf("%s: ProcessBatch = %d, %d, %v, %v, %v; want %d done", step, succeeded, failed, blocked, throttled, err, want)
			}
		})
	}
	got["new issues"] = countsOf(t, database, func() {
		seedIssue(t, database, "WCNT", "WCNT-1", whitespaceOnly)
		seedIssue(t, database, "WCNT", "WCNT-2", "A real title")
	})
	batch("first batch", 2)
	requireSettledWithNoVector(t, database, "issue", "WCNT-1", embed.NewDev().Identity())
	edit("blank title edited", "WCNT-1", whitespaceOnly+" ")
	edit("title edited", "WCNT-2", "A changed title")
	batch("batch of both edits", 2)
	edit("blank title filled in", "WCNT-1", "A first title")
	batch("batch of a first text", 1)
	return got
}

var wantQueueWrites = map[string]map[string]int64{
	"new issues":            {},
	"first batch":           {"insert": 2},
	"blank title edited":    {},
	"title edited":          {},
	"batch of both edits":   {"update_keep": 1, "update_vector": 1},
	"blank title filled in": {},
	"batch of a first text": {"update_embed": 1},
}

// TestTheWriteCountsCountTheEnqueueAndTheQueueThroughTheirOwnCode makes each write of queueWrites: a write of an issue
// writes no row of embeddings, so it counts nothing. The queue's first row of an item counts as an insert, its settle of a
// blank text over a row with no vector as an update that keeps the vector, a vector in the place of another as
// update_vector, and a row's first vector as update_embed.
func TestTheWriteCountsCountTheEnqueueAndTheQueueThroughTheirOwnCode(t *testing.T) {
	t.Parallel()
	database := openWriteCountsStore(t)
	got := queueWrites(t, database)
	for step, want := range wantQueueWrites {
		if !maps.Equal(got[step], want) {
			t.Errorf("%s added %v to the write counts, want %v", step, got[step], want)
		}
	}
}

// TestTheQueueWritesCatchACountByEmbeddedAt is the control of
// TestTheWriteCountsCountTheEnqueueAndTheQueueThroughTheirOwnCode: with a test of embedded_at put in the place of the
// trigger function's test of a changed vector and its TOAST-value test, as a wrong build of it would be, the settle of a
// blank text, which sets embedded_at and leaves the vector null, counts as an update that changes the vector, and the
// counts of its batch differ from those the test wants.
func TestTheQueueWritesCatchACountByEmbeddedAt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openWriteCountsStore(t)
	var definition string
	if err := database.Pool.QueryRow(ctx,
		`select pg_get_functiondef('public.embeddings_write_counts_append()'::regprocedure)`).Scan(&definition); err != nil {
		t.Fatalf("read the trigger function: %v", err)
	}
	const byVector = "when o.embedding is distinct from n.embedding then 'update_vector'"
	const toastLine = "when pg_catalog.pg_column_toast_chunk_id(o.embedding) = pg_catalog.pg_column_toast_chunk_id(n.embedding) then 'update_keep'"
	if strings.Count(definition, byVector) != 1 || strings.Count(definition, toastLine) != 1 {
		t.Fatalf("the trigger function does not hold its tests of the vector once each:\n%s", definition)
	}
	wrong := strings.Replace(definition, toastLine, "when false then 'update_keep'", 1)
	wrong = strings.Replace(wrong, byVector, "when o.embedded_at is distinct from n.embedded_at then 'update_vector'", 1)
	mustExec(t, database.Pool, wrong)
	got := queueWrites(t, database)
	const step = "batch of both edits"
	if want := map[string]int64{"update_vector": 2}; !maps.Equal(got[step], want) || maps.Equal(got[step], wantQueueWrites[step]) {
		t.Fatalf("under a count by embedded_at the %s added %v, want %v, which differs from the %v the test wants", step, got[step], want, wantQueueWrites[step])
	}
}
