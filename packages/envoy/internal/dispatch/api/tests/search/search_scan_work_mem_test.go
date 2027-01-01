//go:build testhooks

package search_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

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
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: &apitest.FakeEmbedder{}})
	apitest.CreateInteractionIssue(t, handler, "ORRERY", "Orrery calibration", "The orrery drifts by a degree.")
	apitest.CreateInteractionIssue(t, handler, "ASTROLABE", "Astrolabe beside the orrery", "The astrolabe sits by the orrery.")
	ctx := context.Background()
	apitest.DrainSearchItems(t, ctx, database)
	showWorkMem := func(t *testing.T, q core.QueryerForTest, where string) string {
		t.Helper()
		var memory string
		if err := q.QueryRow(ctx, `show work_mem`).Scan(&memory); err != nil {
			t.Fatalf("show work_mem %s: %v", where, err)
		}
		return memory
	}
	pooled := showWorkMem(t, database.Pool, "before any search")
	if pooled == searchkit.SearchCountWorkMemSizeForTest {
		t.Fatalf("work_mem = %q on the pool, want a default other than a scoped count's, or this test reads nothing", pooled)
	}
	served := testserver.DirectServer(deps)
	search := func(project string, projects ...string) searchkit.SearchParametersForTest {
		return *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "orrery", Project: project, Projects: projects, Limit: searchkit.SearchDefaultLimitForTest,
			Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer})
	}
	oneProject, severalProjects, everyProject := search("ORRERY"), search("", "ORRERY", "ASTROLABE"), search("")

	for _, row := range []struct {
		name       string
		parameters searchkit.SearchParametersForTest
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
			begin := api.ServerBeginKeywordReadFuncForTest(served)
			if row.meaning {
				begin = api.ServerBeginMeaningReadFuncForTest(served)
			}
			tx, err := begin(ctx, row.parameters, searchkit.SearchStatementBoundForTest)
			if err != nil {
				t.Fatalf("begin the search's transaction: %v", err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			if memory := showWorkMem(t, tx, "after the begin"); memory != pooled {
				t.Errorf("work_mem = %q after the transaction's begin, want the default %s", memory, pooled)
			}
			read, err := searchkit.ReadBM25ForTest(ctx, tx, row.parameters, searchkit.SearchStatementBoundForTest)
			if err != nil {
				t.Fatalf("run the bm25 read: %v", err)
			}
			if memory := showWorkMem(t, tx, "after the bm25 read"); memory != pooled {
				t.Errorf("work_mem = %q after the bm25 read, want the default %s", memory, pooled)
			}
			if read, err = searchkit.CountBM25ForTest(ctx, tx, row.parameters, read); err != nil {
				t.Fatalf("run the capped count: %v", err)
			}
			if (*searchkit.SearchBM25ReadMatchedForTest(&read)) == nil {
				t.Errorf("countBM25 ran no count statement for a search of the present with every index built")
			}
			if memory := showWorkMem(t, tx, "after the capped count"); memory != pooled {
				t.Errorf("work_mem = %q after the capped count, where the page statement runs, want the default %s", memory, pooled)
			}
		})
	}

	t.Run("related-item check", func(t *testing.T) {
		tx, err := api.ServerBeginMeaningScanForTest(served, ctx)
		if err != nil {
			t.Fatalf("begin the related-item check's transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if memory := showWorkMem(t, tx, "inside the related-item check"); memory != pooled {
			t.Errorf("work_mem = %q in the related-item check's transaction, want the default %s", memory, pooled)
		}
	})

	t.Run("control: 16 MB for the whole transaction", func(t *testing.T) {
		tx, err := api.ServerBeginSearchScanForTest(served, ctx, append(searchkit.SearchParametersReadScanForTest(oneProject, (*searchkit.SearchKeywordScanForTest)), searchkit.SearchCountWorkMemForTest), searchkit.SearchStatementBoundForTest)
		if err != nil {
			t.Fatalf("begin the transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if memory := showWorkMem(t, tx, "after the planted begin"); memory != searchkit.SearchCountWorkMemSizeForTest {
			t.Fatalf("work_mem = %q after the planted begin, want %s: the reading cannot see the old scope", memory, searchkit.SearchCountWorkMemSizeForTest)
		}
	})
}

type searchCacheTraceKey struct{}

type searchCacheStatement struct{ sql, cache string }

type searchCacheTrace struct{ sent []searchCacheStatement }

func (s *searchCacheTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if traced, _ := ctx.Value(searchCacheTraceKey{}).(bool); !traced {
		return ctx
	}
	s.sent = append(s.sent, searchCacheStatement{sql: data.SQL, cache: searchCacheNow(ctx, conn)})
	return ctx
}

func (s *searchCacheTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *searchCacheTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if traced, _ := ctx.Value(searchCacheTraceKey{}).(bool); !traced {
		return ctx
	}
	cache := searchCacheNow(ctx, conn)
	for _, queued := range data.Batch.QueuedQueries {
		s.sent = append(s.sent, searchCacheStatement{sql: queued.SQL, cache: cache})
		if strings.Contains(queued.SQL, "memtable_cache_enabled") {
			cache = "set in its own batch"
		}
	}
	return ctx
}

func (s *searchCacheTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (s *searchCacheTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func searchCacheNow(ctx context.Context, conn *pgx.Conn) string {
	untraced := context.WithValue(ctx, searchCacheTraceKey{}, false)
	var cache string
	if err := conn.QueryRow(untraced, `select current_setting('pg_textsearch.memtable_cache_enabled')`).Scan(&cache); err != nil {
		return err.Error()
	}
	return cache
}

// A search of the present turns pg_textsearch's shared cache of an index's new rows off for its
// whole transaction: a search that finds a row which the cache lacks waits there for every other
// search that reads the index. The connection then has the server's own value again. A search at a
// past time reads no bm25 index, so it leaves the setting out.
//
// It runs a search by keywords and a full search by meaning, of the present and at a past time, on
// one connection. As each statement or batch starts, the tracer asks the server for the value on
// that connection, so the page statement, which each search sends last, tells whether the setting
// outlives the bm25 read and its reset.
func TestASearchTurnsTheCacheOfNewRowsOffToItsLastStatement(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: &apitest.FakeEmbedder{}})
	apitest.CreateInteractionIssue(t, handler, "ORRERY", "Orrery calibration", "The orrery drifts by a degree.")
	ctx := context.Background()
	apitest.DrainSearchItems(t, ctx, database)
	trace := &searchCacheTrace{}
	deps.Store = storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.Tracer = trace
	})
	served := testserver.DirectServer(deps)
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "orrery", Limit: searchkit.SearchDefaultLimitForTest,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer})
	pooled := func(t *testing.T, where string) (backend int, cache string) {
		t.Helper()
		if err := deps.Store.Pool.QueryRow(ctx, `select pg_backend_pid(), current_setting('pg_textsearch.memtable_cache_enabled')`).Scan(&backend, &cache); err != nil {
			t.Fatalf("read the connection's own setting %s: %v", where, err)
		}
		return backend, cache
	}

	cut := apitest.DatabaseCut(t, database)
	atCut := parameters
	(*searchkit.SearchParametersVersionsForTest(&atCut)) = &store.TextVersions{Cut: cut.Time()}
	boundToCut := func(statement string) string {
		t.Helper()
		bound, err := asof.Bind(statement, cut)
		if err != nil {
			t.Fatalf("bind the page statement to the past time: %v", err)
		}
		return bound
	}
	meaningAtCut, _ := searchkit.MeaningStatementAtACutForTest(atCut)
	keywords := func(ctx context.Context, parameters searchkit.SearchParametersForTest) error {
		_, err := api.ServerRunKeywordSearchForTest(served, ctx, parameters, searchkit.SearchStatementBound)
		return err
	}
	meaning := func(ctx context.Context, parameters searchkit.SearchParametersForTest) error {
		_, err := api.ServerRunMeaningSearchForTest(served, ctx, parameters, searchkit.ReadyEmbeddingForTest(apitest.QueryVector()))
		return err
	}
	viewed := context.WithValue(core.WithHeldViewer(ctx, parameters.Viewer), searchCacheTraceKey{}, true)

	for _, row := range []struct {
		name, page string
		ctx        context.Context
		parameters searchkit.SearchParametersForTest
		search     func(context.Context, searchkit.SearchParametersForTest) error
		cache      string
	}{
		{"search by keywords", searchkit.SearchParametersKeywordStatementForTest(parameters), viewed, parameters, keywords, "off"},
		{"full search by meaning", searchkit.SearchStatementsMeaningEveryForTest(searchkit.SearchParametersStatementsForTest(parameters)), viewed, parameters, meaning, "off"},
		{"search by keywords at a past time", boundToCut(searchkit.SearchParametersKeywordStatementForTest(atCut)), asof.WithCut(viewed, cut), atCut, keywords, "on"},
		{"full search by meaning at a past time", boundToCut(meaningAtCut), asof.WithCut(viewed, cut), atCut, meaning, "on"},
	} {
		t.Run(row.name, func(t *testing.T) {
			backend, own := pooled(t, "before the search")
			if own != "on" {
				t.Fatalf("the server's own value is %q, want on, or this test reads nothing", own)
			}
			trace.sent = nil
			if err := row.search(row.ctx, row.parameters); err != nil {
				t.Fatalf("run the search: %v", err)
			}
			settings := slices.IndexFunc(trace.sent, func(sent searchCacheStatement) bool { return strings.HasPrefix(sent.sql, "set local ") })
			page := slices.IndexFunc(trace.sent, func(sent searchCacheStatement) bool { return sent.sql == row.page })
			if settings < 0 || page <= settings {
				t.Fatalf("the search sent %.200q, want its settings and later its page statement", trace.sent)
			}
			for at, sent := range trace.sent[settings+1:] {
				if sent.cache != row.cache {
					t.Errorf("statement %d after the settings ran with the cache %s, want %s: %.120q", at+1, sent.cache, row.cache, sent.sql)
				}
			}
			if ended, value := pooled(t, "after the search"); ended != backend || value != own {
				t.Errorf("after the search the cache is %s on backend %d, want the server's own value %s on backend %d", value, ended, own, backend)
			}
		})
	}
}
