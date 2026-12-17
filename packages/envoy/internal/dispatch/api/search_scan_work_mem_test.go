package api

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A search of the present that names a project, or several, gives its transaction 16 MB of
// work_mem (searchCountWorkMem, searchParameters.countScan), so the capped count's bitmap of the
// GIN index stays exact, and nothing else the scans open does: read with `show` inside the
// keyword and the meaning read of such a search, and again after its bm25 read, which sets its own
// plan settings back (readBM25), since the statement that counts runs after it; and inside the
// same reads of a search of every project, whose count keeps most rows it fetches and whose
// meaning arms' HNSW walks a larger work_mem would lengthen, of a search at a cut, and of the
// meaning scan a related-item check opens, which keep the pool's default. That default must differ
// from 16 MB, or the test reads nothing. The setting is written `set local`, so it ends with the
// transaction rather than following a pooled connection to the next request.
func TestOnlyAProjectScopedSearchOfThePresentGivesItsCountSixteenMegabytesOfWorkMem(t *testing.T) {
	t.Parallel()
	if !strings.HasPrefix(searchCountWorkMem, "set local ") {
		t.Fatalf("searchCountWorkMem = %q, want a `set local`, which ends with its transaction", searchCountWorkMem)
	}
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
	for _, scan := range []struct {
		name       string
		ctx        context.Context
		parameters searchParameters
		begin      func(context.Context, searchParameters) (pgx.Tx, error)
		want       string
	}{
		{"keyword search of the present of one project", ctx, oneProject, keywordRead(server), "16MB"},
		{"meaning search of the present of one project", ctx, oneProject, meaningRead(server), "16MB"},
		{"keyword search of the present of several projects", ctx, severalProjects, keywordRead(server), "16MB"},
		{"meaning search of the present of several projects", ctx, severalProjects, meaningRead(server), "16MB"},
		{"keyword search of the present of every project", ctx, everyProject, keywordRead(server), pooled},
		{"meaning search of the present of every project", ctx, everyProject, meaningRead(server), pooled},
		{"keyword search at a cut", atCut, cutOfOneProject, keywordRead(server), pooled},
		{"meaning search at a cut", atCut, cutOfOneProject, meaningRead(server), pooled},
		{"related-item check", ctx, oneProject, func(ctx context.Context, _ searchParameters) (pgx.Tx, error) {
			return server.beginMeaningScan(ctx, false)
		}, pooled},
	} {
		t.Run(scan.name, func(t *testing.T) {
			tx, err := scan.begin(scan.ctx, scan.parameters)
			if err != nil {
				t.Fatalf("begin the scan: %v", err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			if memory := showWorkMem(t, tx, "inside the scan"); memory != scan.want {
				t.Errorf("work_mem = %q in the scan's transaction, want %s", memory, scan.want)
			}
			if scan.parameters.versions == nil && scan.name != "related-item check" {
				if _, err := readBM25(ctx, tx, scan.parameters, searchStatementBound); err != nil {
					t.Fatalf("run the bm25 read: %v", err)
				}
				if memory := showWorkMem(t, tx, "after the bm25 read"); memory != scan.want {
					t.Errorf("work_mem = %q in the scan's transaction after its bm25 read, want %s for the statement that counts", memory, scan.want)
				}
			}
		})
	}
}

// keywordRead and meaningRead open a search's keyword and meaning reads as runKeywordSearch and
// runMeaningSearch do.
func keywordRead(server *server) func(context.Context, searchParameters) (pgx.Tx, error) {
	return func(ctx context.Context, parameters searchParameters) (pgx.Tx, error) {
		return server.beginKeywordRead(ctx, parameters, searchStatementBound)
	}
}

func meaningRead(server *server) func(context.Context, searchParameters) (pgx.Tx, error) {
	return func(ctx context.Context, parameters searchParameters) (pgx.Tx, error) {
		return server.beginMeaningRead(ctx, parameters, searchStatementBound)
	}
}
