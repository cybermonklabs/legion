package api

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The name a trace's faults give the capped count of a search's transaction.
const searchCountName = "the capped count"

// A search of the present runs every statement of its transaction but its capped count, the bm25
// read and the page statement among them, at the server's default work_mem; the transaction is
// back at the default after the count. A related-item check keeps the default throughout.
//
// It reads `show work_mem` inside each transaction of the present a search opens, after its begin,
// after its bm25 read and after its count (countBM25), which is where its page statement runs. The
// control plants #10155's scope, 16 MB for the whole transaction, and the reading must see it.
func TestOnlyTheCappedCountOfAScopedSearchReadsAtSixteenMegabytesOfWorkMem(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{embedder: &fakeEmbedder{}})
	createInteractionIssue(t, handler, "ORRERY", "Orrery calibration", "The orrery drifts by a degree.")
	createInteractionIssue(t, handler, "ASTROLABE", "Astrolabe beside the orrery", "The astrolabe sits by the orrery.")
	ctx := context.Background()
	drainSearchItems(t, ctx, database)
	showWorkMem := func(t *testing.T, q queryer, where string) string {
		t.Helper()
		var memory string
		if err := q.QueryRow(ctx, `show work_mem`).Scan(&memory); err != nil {
			t.Fatalf("show work_mem %s: %v", where, err)
		}
		return memory
	}
	pooled := showWorkMem(t, database.Pool, "before any search")
	if pooled == searchCountWorkMemSize {
		t.Fatalf("work_mem = %q on the pool, want a default other than a scoped count's, or this test reads nothing", pooled)
	}
	served := directServer(deps)
	search := func(project string, projects ...string) searchParameters {
		return searchParameters{text: "orrery", project: project, projects: projects, limit: searchDefaultLimit,
			who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
	}
	oneProject, severalProjects, everyProject := search("ORRERY"), search("", "ORRERY", "ASTROLABE"), search("")

	for _, row := range []struct {
		name       string
		parameters searchParameters
		meaning    bool
	}{
		{"keyword search of the present of one project", oneProject, false},
		{"meaning search of the present of one project", oneProject, true},
		{"keyword search of the present of several projects", severalProjects, false},
		{"meaning search of the present of several projects", severalProjects, true},
		{"keyword search of the present of every project", everyProject, false},
		{"meaning search of the present of every project", everyProject, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			begin := served.beginKeywordRead
			if row.meaning {
				begin = served.beginMeaningRead
			}
			tx, err := begin(ctx, row.parameters, searchStatementBound)
			if err != nil {
				t.Fatalf("begin the search's transaction: %v", err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			if memory := showWorkMem(t, tx, "after the begin"); memory != pooled {
				t.Errorf("work_mem = %q after the transaction's begin, want the default %s", memory, pooled)
			}
			read, err := readBM25(ctx, tx, row.parameters, searchStatementBound)
			if err != nil {
				t.Fatalf("run the bm25 read: %v", err)
			}
			if memory := showWorkMem(t, tx, "after the bm25 read"); memory != pooled {
				t.Errorf("work_mem = %q after the bm25 read, want the default %s", memory, pooled)
			}
			if read, err = countBM25(ctx, tx, row.parameters, read); err != nil {
				t.Fatalf("run the capped count: %v", err)
			}
			if read.matched == nil {
				t.Errorf("countBM25 ran no count statement for a search of the present with every index built")
			}
			if memory := showWorkMem(t, tx, "after the capped count"); memory != pooled {
				t.Errorf("work_mem = %q after the capped count, where the page statement runs, want the default %s", memory, pooled)
			}
		})
	}

	t.Run("related-item check", func(t *testing.T) {
		tx, err := served.beginMeaningScan(ctx)
		if err != nil {
			t.Fatalf("begin the related-item check's transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if memory := showWorkMem(t, tx, "inside the related-item check"); memory != pooled {
			t.Errorf("work_mem = %q in the related-item check's transaction, want the default %s", memory, pooled)
		}
	})

	// The control: #10155's scope, the 16 MB set with the transaction's settings, as the keyword
	// search of one project ran it. The reading must see the transaction at 16 MB.
	t.Run("control: 16 MB for the whole transaction", func(t *testing.T) {
		tx, err := served.beginSearchScan(ctx, append(oneProject.readScan(searchKeywordScan), searchCountWorkMem), searchStatementBound)
		if err != nil {
			t.Fatalf("begin the transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if memory := showWorkMem(t, tx, "after the planted begin"); memory != searchCountWorkMemSize {
			t.Fatalf("work_mem = %q after the planted begin, want %s: the reading cannot see the old scope", memory, searchCountWorkMemSize)
		}
	})
}
