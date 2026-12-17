package api

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A search of the present gives its transaction 16 MB of work_mem (searchCountWorkMem), so the
// capped count's bitmap of the GIN index stays exact, and nothing else the scans open does: read
// with `show` inside the keyword and the meaning scan of a search of the present, and again after
// its bm25 read, which sets its own plan settings back (readBM25), since the statement that counts
// runs after it; and inside the keyword and the meaning scan at a cut and the meaning scan a
// related-item check opens, which hold no count and keep the pool's default. That default must
// differ from 16 MB, or the test reads nothing, and holds on the pool after every scan too: the
// setting is local to the transaction.
func TestOnlyASearchOfThePresentGivesItsCountSixteenMegabytesOfWorkMem(t *testing.T) {
	t.Parallel()
	_, database, deps := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	server := directServer(deps)
	showWorkMem := func(t *testing.T, q queryer, where string) string {
		t.Helper()
		var memory string
		if err := q.QueryRow(ctx, `show work_mem`).Scan(&memory); err != nil {
			t.Fatalf("show work_mem %s: %v", where, err)
		}
		return memory
	}
	pooled := showWorkMem(t, database.Pool, "before any scan")
	if pooled == "16MB" {
		t.Fatalf("work_mem = %q on the pool before any scan, want a default other than a search of the present's, or this test reads nothing", pooled)
	}
	atCut := asof.WithCut(ctx, databaseCut(t, database))
	parameters := searchParameters{text: "orrery", limit: searchDefaultLimit, who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
	for _, scan := range []struct {
		name    string
		begin   func() (pgx.Tx, error)
		present bool
		want    string
	}{
		{"keyword search of the present", func() (pgx.Tx, error) {
			return server.beginSearchRead(ctx, searchKeywordScan, searchStatementBound, true)
		}, true, "16MB"},
		{"meaning search of the present", func() (pgx.Tx, error) { return server.beginMeaningScan(ctx, true) }, true, "16MB"},
		{"keyword search at a cut", func() (pgx.Tx, error) {
			return server.beginSearchRead(atCut, searchKeywordScan, searchStatementBound, false)
		}, false, pooled},
		{"meaning search at a cut", func() (pgx.Tx, error) { return server.beginMeaningScan(atCut, false) }, false, pooled},
		{"related-item check", func() (pgx.Tx, error) { return server.beginMeaningScan(ctx, false) }, false, pooled},
	} {
		t.Run(scan.name, func(t *testing.T) {
			tx, err := scan.begin()
			if err != nil {
				t.Fatalf("begin the scan: %v", err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			if memory := showWorkMem(t, tx, "inside the scan"); memory != scan.want {
				t.Errorf("work_mem = %q in the scan's transaction, want %s", memory, scan.want)
			}
			if scan.present {
				if _, err := readBM25(ctx, tx, parameters, searchStatementBound); err != nil {
					t.Fatalf("run the bm25 read: %v", err)
				}
				if memory := showWorkMem(t, tx, "after the bm25 read"); memory != scan.want {
					t.Errorf("work_mem = %q in the scan's transaction after its bm25 read, want %s for the statement that counts", memory, scan.want)
				}
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatalf("roll the scan back: %v", err)
			}
			if memory := showWorkMem(t, database.Pool, "after the scan"); memory != pooled {
				t.Errorf("work_mem = %q on the pool after the scan, want its default %q: `set local` must not follow a pooled connection to the next request", memory, pooled)
			}
		})
	}
}
