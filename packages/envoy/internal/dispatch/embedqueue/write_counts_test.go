package embedqueue

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// The write counts of embeddings (store migration 20261224022140_embeddings_write_counts) count the
// writes that the content triggers' enqueue and this queue make, through their own code.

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

// countsOf runs act and answers the counts of the rows of embeddings_write_counts it added, summed
// by class.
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

// openWriteCountsStore is a migrated test database with the write counts' triggers installed, as
// the server's maintenance pass installs them (store.InstallEmbeddingsWriteCountsTriggers).
func openWriteCountsStore(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	if _, _, err := store.InstallEmbeddingsWriteCountsTriggers(context.Background(), database.Pool); err != nil {
		t.Fatalf("install the write counts' triggers: %v", err)
	}
	return database
}

// queueWrites makes, through the content trigger of issues and this queue's own batch, every write
// the two make of an issue's row, and answers what each added to the write counts: the insert of
// an issue whose title has nothing to embed and of one whose title has (the trigger's
// embeddings_enqueue inserts each row); a write of the second's title as it was (the enqueue's
// upsert writes nothing); a change of its title (the upsert updates the row and keeps its vector);
// and one batch (ProcessBatch), which settles the first row with no vector, claims the second and
// commits its vector.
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
		succeeded, failed, blocked, throttled, err := ProcessBatch(ctx, Deps{Store: database, Embedder: &fakeEmbedder{}})
		if err != nil || succeeded != 2 || failed != 0 || blocked || throttled {
			t.Fatalf("ProcessBatch = %d, %d, %v, %v, %v; want 2 done (one settled, one embedded)", succeeded, failed, blocked, throttled, err)
		}
	})
	requireSettledWithNoVector(t, database, "issue", "WCNT-1", (&fakeEmbedder{}).Identity())
	return got
}

// wantQueueWrites is what each step of queueWrites adds to the write counts.
var wantQueueWrites = map[string]map[string]int64{
	"insert":        {"insert": 2},
	"same title":    {},
	"changed title": {"update_keep": 1},
	"batch":         {"update_keep": 2, "update_embed": 1},
}

// TestTheWriteCountsCountTheEnqueueAndTheQueueThroughTheirOwnCode makes each write of queueWrites:
// the enqueue's inserts count as inserts, its write of an unchanged text counts nothing, its
// update counts as one that keeps the vector, and the batch counts its settle and its claim as
// updates that keep the vector and its commit of the row's first vector as update_embed.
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
// TestTheWriteCountsCountTheEnqueueAndTheQueueThroughTheirOwnCode: with a test of embedded_at put
// in the place of the trigger function's test of a changed vector and its TOAST-value test, as a
// wrong build of it would be, the batch's settle, which sets embedded_at and leaves the vector
// null, counts as an update that changes the vector, and the batch's counts differ from those the
// test wants.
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
	if want := map[string]int64{"update_keep": 1, "update_vector": 1, "update_embed": 1}; !maps.Equal(got["batch"], want) || maps.Equal(got["batch"], wantQueueWrites["batch"]) {
		t.Fatalf("under a count by embedded_at the batch added %v, want %v, which differs from the %v the test wants", got["batch"], want, wantQueueWrites["batch"])
	}
}
