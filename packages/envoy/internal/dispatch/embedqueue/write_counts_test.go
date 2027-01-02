package embedqueue

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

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
	ctx := context.Background()
	got := map[string]map[string]int64{}
	got["insert"] = countsOf(t, database, func() {
		seedIssue(t, database, "WCNT", "WCNT-1", whitespaceOnly)
		seedIssue(t, database, "WCNT", "WCNT-2", "A real title")
	})
	got["same title"] = countsOf(t, database, func() {
		mustExec(t, database.Pool, `update issues set title = title where key = 'WCNT-2'`)
	})
	got["changed title"] = countsOf(t, database, func() {
		mustExec(t, database.Pool, `update issues set title = 'A changed title' where key = 'WCNT-2'`)
	})
	got["batch"] = countsOf(t, database, func() {
		succeeded, failed, blocked, throttled, err := testBatch(t, ctx, Deps{Store: database, Embedder: &fakeEmbedder{}})
		if err != nil || succeeded != 2 || failed != 0 || blocked || throttled {
			t.Fatalf("ProcessBatch = %d, %d, %v, %v, %v; want 2 done (one settled, one embedded)", succeeded, failed, blocked, throttled, err)
		}
	})
	requireSettledWithNoVector(t, database, "issue", "WCNT-1")
	return got
}

var wantQueueWrites = map[string]map[string]int64{
	"insert":        {"insert": 2},
	"same title":    {},
	"changed title": {"update_keep": 1},
	"batch":         {"update_keep": 1, "update_embed": 1},
}

// TestTheWriteCountsCountTheEnqueueAndTheQueueThroughTheirOwnCode makes each write of queueWrites:
// the enqueue's inserts count as inserts, its write of an unchanged text counts nothing, its
// update counts as one that keeps the vector, and the batch counts its settle as an update that
// keeps the vector and its commit of the row's first vector as update_embed.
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
