package store

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestBM25TermsWriteCostAtTheCap measures what the count triggers add to a write at the 1 MiB cap:
// an update that changes the text of an item of 1 MiB of words, with the update trigger on and off,
// seven times each, alternating, each in a transaction rolled back so each starts from the same
// row. It logs the medians and holds them to nothing, since times move with the machine and its
// load; it runs only when DISPATCH_BM25_WRITE_MEASURE=1, and cmd/dispatch/README.md quotes it.
func TestBM25TermsWriteCostAtTheCap(t *testing.T) {
	// Not parallel: the load of other tests on the same server would move the times it logs.
	if os.Getenv("DISPATCH_BM25_WRITE_MEASURE") != "1" {
		t.Skip("set DISPATCH_BM25_WRITE_MEASURE=1 to measure the count triggers' write cost at the 1 MiB cap")
	}
	ctx := context.Background()
	db := openMigratedTestStore(t, latestVersion)
	var text strings.Builder
	for i := 0; text.Len() < 1<<20-16; i++ {
		fmt.Fprintf(&text, "word%d ", i%20000)
	}
	insertBM25Comment(t, db, "mib", text.String())
	var lexemes int
	if err := db.Pool.QueryRow(ctx, `select cardinality(lexemes) from search_items_bm25_terms where kind = 'comment' and id = 'mib'`).Scan(&lexemes); err != nil {
		t.Fatalf("the 1 MiB item has no counts: %v", err)
	}
	times := map[bool][]time.Duration{}
	for range 7 {
		for _, on := range []bool{true, false} {
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if !on {
				if _, err := tx.Exec(ctx, `alter table search_items disable trigger search_items_bm25_terms_update`); err != nil {
					t.Fatal(err)
				}
			}
			start := time.Now()
			if _, err := tx.Exec(ctx, `update search_items set text = text || ' x' where kind = 'comment' and id = 'mib'`); err != nil {
				t.Fatal(err)
			}
			times[on] = append(times[on], time.Since(start))
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	median := func(d []time.Duration) time.Duration { slices.Sort(d); return d[len(d)/2] }
	t.Logf("text_bytes=%d lexemes=%d median_update triggers_on=%s triggers_off=%s", text.Len(), lexemes, median(times[true]), median(times[false]))
}
