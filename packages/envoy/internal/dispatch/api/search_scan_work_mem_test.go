package api

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A search of the present that names a project, or several, gives its transaction
// searchCountWorkMemSize of work_mem (searchParameters.readScan), so the capped count's bitmap of
// the GIN index stays exact, and nothing else the scans open does: read with `show` inside the
// keyword and the meaning read of such a search, and again after its bm25 read, which sets its own
// plan settings back (readBM25), since the statement that counts runs after it; and inside the
// same reads of a search of every project, of a search at a cut, and of the meaning scan a
// related-item check opens, which keep the pool's default. That default must differ from
// searchCountWorkMemSize, or the test reads nothing. The setting is written `set local`, so it ends
// with the transaction rather than following a pooled connection to the next request.
func TestOnlyAProjectScopedSearchOfThePresentGivesItsCountSixteenMegabytesOfWorkMem(t *testing.T) {
	t.Parallel()
	if !strings.HasPrefix(searchCountWorkMem, "set local ") {
		t.Fatalf("searchCountWorkMem = %q, want a `set local`, which ends with its transaction", searchCountWorkMem)
	}
	_, database, deps := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	served := directServer(deps)
	showWorkMem := func(t *testing.T, q queryer, where string) string {
		t.Helper()
		var memory string
		if err := q.QueryRow(ctx, `show work_mem`).Scan(&memory); err != nil {
			t.Fatalf("show work_mem %s: %v", where, err)
		}
		return memory
	}
	pooled := showWorkMem(t, database.Pool, "before any scan")
	if pooled == searchCountWorkMemSize {
		t.Fatalf("work_mem = %q on the pool before any scan, want a default other than a scoped search's, or this test reads nothing", pooled)
	}
	cut := databaseCut(t, database)
	atCut := asof.WithCut(ctx, cut)
	search := func(project string, projects ...string) searchParameters {
		return searchParameters{text: "orrery", project: project, projects: projects, limit: searchDefaultLimit,
			who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
	}
	oneProject, severalProjects, everyProject := search("ORRERY"), search("", "ORRERY", "ASTROLABE"), search("")
	cutOfOneProject := search("ORRERY")
	cutOfOneProject.versions = &store.TextVersions{Cut: cut.Time()}
	keywordRead, meaningRead := (*server).beginKeywordRead, (*server).beginMeaningRead
	relatedCheck := func(served *server, ctx context.Context, _ searchParameters, _ time.Duration, read searchRead) error {
		return served.beginMeaningScan(ctx, read)
	}
	for _, scan := range []struct {
		name       string
		ctx        context.Context
		parameters searchParameters
		begin      func(*server, context.Context, searchParameters, time.Duration, searchRead) error
		// bm25Read is whether the transaction runs a BM25 read before the statement that counts.
		bm25Read bool
		want     string
	}{
		{"keyword search of the present of one project", ctx, oneProject, keywordRead, true, searchCountWorkMemSize},
		{"meaning search of the present of one project", ctx, oneProject, meaningRead, true, searchCountWorkMemSize},
		{"keyword search of the present of several projects", ctx, severalProjects, keywordRead, true, searchCountWorkMemSize},
		{"meaning search of the present of several projects", ctx, severalProjects, meaningRead, true, searchCountWorkMemSize},
		{"keyword search of the present of every project", ctx, everyProject, keywordRead, true, pooled},
		{"meaning search of the present of every project", ctx, everyProject, meaningRead, true, pooled},
		{"keyword search at a cut", atCut, cutOfOneProject, keywordRead, false, pooled},
		{"meaning search at a cut", atCut, cutOfOneProject, meaningRead, false, pooled},
		{"related-item check", ctx, searchParameters{}, relatedCheck, false, pooled},
	} {
		t.Run(scan.name, func(t *testing.T) {
			if err := scan.begin(served, scan.ctx, scan.parameters, searchStatementBound, func(ctx context.Context, tx pgx.Tx, deadline time.Time) error {
				if memory := showWorkMem(t, tx, "inside the scan"); memory != scan.want {
					t.Errorf("work_mem = %q in the scan's transaction, want %s", memory, scan.want)
				}
				if scan.bm25Read {
					if _, err := readBM25(ctx, tx, scan.parameters, deadline); err != nil {
						return fmt.Errorf("run the bm25 read: %w", err)
					}
					if memory := showWorkMem(t, tx, "after the bm25 read"); memory != scan.want {
						t.Errorf("work_mem = %q in the scan's transaction after its bm25 read, want %s for the statement that counts", memory, scan.want)
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("run the scan: %v", err)
			}
		})
	}
}
