//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func searchDegradedCounts(t *testing.T, registry *metrics.Registry) map[string]int64 {
	t.Helper()
	counts := map[string]int64{}
	for _, line := range strings.Split(apitest.Scrape(t, registry), "\n") {
		if !strings.HasPrefix(line, search.SearchDegradedMetricForTest+"{") {
			continue
		}
		series, value, found := strings.Cut(line, " ")
		count, err := strconv.ParseInt(value, 10, 64)
		if !found || err != nil {
			t.Fatalf("read the degraded counter %q: %v", line, err)
		}
		counts[series] = count
	}
	return counts
}

func searchRecordThroughAPI(t *testing.T, handler http.Handler, id string) search.SearchRecordReadForTest {
	t.Helper()
	target := "/api/v2/search-records?" + url.Values{
		"from": {time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)},
		"to":   {time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)},
	}.Encode()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the search records: %d %s", response.Code, response.Body.String())
	}
	for _, record := range apitest.DecodeBody[struct {
		Items []search.SearchRecordReadForTest `json:"items"`
	}](t, response).Items {
		if record.ID == id {
			return record
		}
	}
	t.Fatalf("the search-records API returned no record of %s: %s", id, response.Body.String())
	return search.SearchRecordReadForTest{}
}

func requireSearchDegradedCountChange(t *testing.T, registry *metrics.Registry, before map[string]int64, reason, cause string, rise int64) {
	t.Helper()
	wanted := fmt.Sprintf(`%s{reason=%q,cause=%q}`, search.SearchDegradedMetricForTest, reason, cause)
	after := searchDegradedCounts(t, registry)
	for series, count := range after {
		want := int64(0)
		if series == wanted {
			want = rise
		}
		if got := count - before[series]; got != want {
			t.Errorf("the counter %s rose by %d, want %d", series, got, want)
		}
	}
	if rise != 0 {
		if _, found := after[wanted]; !found {
			t.Errorf("the degraded counter has no series %s", wanted)
		}
	}
}

func TestADegradedAnswerNamesTheFirstCauseOfItsReasonInOrder(t *testing.T) {
	t.Parallel()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	for _, row := range []struct {
		name, shape, fallback, answered, reason, cause string
		noted                                          [][2]string
		vectorArms, uncounted                          bool
		versions                                       *store.TextVersions
	}{
		{name: "an unmarked answer", shape: "meaning-every"},
		{name: "one missing graph", noted: [][2]string{{"meaning_partial", "graph_missing"}}, answered: "meaning_partial", reason: "meaning_partial", cause: "graph_missing"},
		{name: "a held graph, then a cold one", noted: [][2]string{{"meaning_partial", "graph_held"}, {"meaning_partial", "graph_cold"}}, answered: "meaning_partial", reason: "meaning_partial", cause: "graph_cold"},
		{name: "a cold graph of a search that asked for the vector arms", noted: [][2]string{{"meaning_partial", "graph_cold"}}, answered: "meaning_partial", reason: "meaning_partial", cause: "graph_cold", vectorArms: true, uncounted: true},
		{name: "a meaning timeout at a past time of a search that asked for the vector arms", answered: "meaning_timeout", reason: "meaning_timeout", vectorArms: true, versions: &store.TextVersions{}},
		{name: "a cold graph, then a held one", noted: [][2]string{{"meaning_partial", "graph_cold"}, {"meaning_partial", "graph_held"}}, answered: "meaning_partial", reason: "meaning_partial", cause: "graph_cold"},
		{name: "a short walk, a failed reach, then a missing graph", noted: [][2]string{{"meaning_partial", "filter_budget"}, {"meaning_partial", "reach_failed"}, {"meaning_partial", "graph_missing"}}, answered: "meaning_partial", reason: "meaning_partial", cause: "graph_missing"},
		{name: "a short walk alone", noted: [][2]string{{"meaning_partial", "filter_budget"}}, answered: "meaning_partial", reason: "meaning_partial", cause: "filter_budget"},
		{name: "a cold graph, then a meaning timeout", noted: [][2]string{{"meaning_partial", "graph_cold"}}, answered: "meaning_timeout", reason: "meaning_timeout"},
		{name: "a cold graph noted on an unmarked answer", noted: [][2]string{{"meaning_partial", "graph_cold"}}},
		{name: "every meaning slot held", shape: "keyword-busy", answered: "embedder_unavailable", reason: "embedder_unavailable", cause: "slots_busy"},
		{name: "no query embedding", shape: "keyword-degraded", fallback: "embed_failed", answered: "embedder_unavailable", reason: "embedder_unavailable", cause: "embed_failed"},
		{name: "no embedder", shape: "keyword-degraded", fallback: "no_embedder", answered: "embedder_unavailable", reason: "embedder_unavailable", cause: "no_embedder"},
		{name: "embedding timeout", shape: "keyword-degraded", fallback: "embed_timeout", answered: "embedder_unavailable", reason: "embedder_unavailable", cause: "embed_timeout"},
		{name: "a search index still building", answered: "indexes_building", reason: "indexes_building"},
	} {
		t.Run(row.name, func(t *testing.T) {
			registry := metrics.New()
			served.SearchDegraded = search.RegisterSearchDegradedForTest(registry)
			before := searchDegradedCounts(t, registry)
			trace := searchkit.NewSearchTrace()
			searchkit.SearchTraceTakeForTest(trace, directSearchOrigin(), searchkit.SearchParameters{Text: "lighthouse " + row.name, Limit: searchkit.SearchDefaultLimit, VectorArms: row.vectorArms, Versions: row.versions})
			searchkit.SearchTraceNoteShapeForTest(trace, row.shape)
			searchkit.SearchTraceNoteEmbeddingForTest(trace, 0, row.fallback)
			for _, noted := range row.noted {
				searchkit.SearchTraceNoteDegradedForTest(trace, noted[0], noted[1])
			}
			searchkit.SearchTraceSettleForTest(trace, t.Context(), displaymodel.SearchResponse{Degraded: row.answered}, nil)
			api.ServerStoreSearchRecordForTest(served, t.Context(), trace)
			api.ServerDetachedForTest(served).Wait()
			record := searchRecordThroughAPI(t, handler, searchkit.SearchTraceIdForTest(trace))
			if core.Deref(record.Degraded) != row.reason || core.Deref(record.DegradedCause) != row.cause {
				t.Errorf("the record of %q holds degraded %q and degraded_cause %q, want %q and %q", row.name,
					core.Deref(record.Degraded), core.Deref(record.DegradedCause), row.reason, row.cause)
			}
			rise := int64(0)
			if row.reason != "" && !row.uncounted {
				rise = 1
			}
			requireSearchDegradedCountChange(t, registry, before, row.reason, row.cause, rise)
		})
	}
}

// The counter counts answers: a search whose degraded page was lost to a later read keeps the
// mark on its record and adds nothing to the counter, and the same search adds one once it answers.
func TestADegradedPageLostToALaterReadIsNotCounted(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Metrics: registry})
	apitest.CreateInteractionIssue(t, handler, "UNCOUNTED", "Lighthouse keeper roster", "The keeper logs the tide.")
	before := searchDegradedCounts(t, registry)
	(*api.ServerBeforeSearchAskStatesForTest(served)) = func(context.Context) error { return errors.New("the page's items could not be read") }
	lost := apitest.SearchRequest(t, handler, "q=lighthouse")
	(*api.ServerBeforeSearchAskStatesForTest(served)) = nil
	if lost.Code != http.StatusInternalServerError {
		t.Fatalf("the search whose page's items could not be read answered %d %s, want 500", lost.Code, lost.Body.String())
	}
	api.ServerDetachedForTest(served).Wait()
	record := searchRecordThroughAPI(t, handler, oneSearchRecord(t, database, "words = $1", "lighthouse").ID)
	if record.Status != searchkit.SearchOutcomeFailedForTest || core.DerefForTest(record.Degraded) != "embedder_unavailable" || core.DerefForTest(record.DegradedCause) != "no_embedder" {
		t.Errorf("the lost search's record holds status %q, degraded %q and cause %q, want failed, embedder_unavailable and no_embedder",
			record.Status, core.DerefForTest(record.Degraded), core.DerefForTest(record.DegradedCause))
	}
	requireSearchDegradedCountChange(t, registry, before, "embedder_unavailable", "no_embedder", 0)
	if answered := apitest.SearchRequest(t, handler, "q=roster"); answered.Code != http.StatusOK {
		t.Fatalf("the search whose page's items were read answered %d %s, want 200", answered.Code, answered.Body.String())
	}
	api.ServerDetachedForTest(served).Wait()
	requireSearchDegradedCountChange(t, registry, before, "embedder_unavailable", "no_embedder", 1)
}

func TestEachDegradedReasonAndCauseIsOnTheRecordAndTheCounter(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, reason, cause string
	}{
		{"slots busy", "embedder_unavailable", "slots_busy"},
		{"embedding fails", "embedder_unavailable", "embed_failed"},
		{"embedding timeout", "embedder_unavailable", "embed_timeout"},
		{"no embedder", "embedder_unavailable", "no_embedder"},
		{"embedding canceled", "embedder_unavailable", "embed_cancelled"},
		{"meaning timeout", "meaning_timeout", ""},
		{"meaning timeout with the arms off", "meaning_timeout", ""},
		{"indexes building", "indexes_building", ""},
		{"missing document graph", "meaning_partial", "graph_missing"},
		{"cold document graph", "meaning_partial", "graph_cold"},
		{"cold issue share", "meaning_partial", "graph_cold"},
		{"reach fails", "meaning_partial", "reach_failed"},
		{"held comment graph", "meaning_partial", "graph_held"},
		{"filter budget", "meaning_partial", "filter_budget"},
		{"cold document and held comment", "meaning_partial", "graph_cold"},
		{"unmarked", "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			filled := walkTwinBaseFilled(t)
			if row.cause == searchkit.SearchCauseFilterBudget {
				filled = filteredBaseFilled(t)
			}
			database := storetest.OpenFilled(t, filled)
			markMeaningVectorGraphsResident(t, database)
			registry, fake := metrics.New(), clocktest.New(time.Now())
			options := walkTwinServerOptions(t, database, nil)
			options.Metrics, options.Clock = registry, fake
			entered := make(chan struct{}, 1)
			switch row.name {
			case "no embedder":
				options.Embedder = nil
			case "embedding fails":
				options.Embedder = &scriptedEmbedder{queries: map[string]func(context.Context) ([][]float32, error){"meridian": embeddingFails}}
			case "meaning timeout with the arms off":
				options.MeaningVectorArms = false
			case "embedding timeout", "embedding canceled":
				options.Embedder = &scriptedEmbedder{queries: map[string]func(context.Context) ([][]float32, error){"meridian": embeddingSignals(entered)}}
			}
			handler, _, _, served := testserver.NewRegisteredTestServer(t, options)
			served.MeaningArmsInline = true
			parameters := searchkit.SearchParameters{Text: "meridian", Limit: search.SearchMaxLimitForTest, Viewer: apitest.EveryProjectViewer, Clock: clocktest.Held()}
			ctx, cancel := context.WithCancel(core.WithHeldViewerForTest(t.Context(), parameters.Viewer))
			defer cancel()
			type result struct {
				answer displaymodel.SearchResponse
				err    error
			}
			answered := make(chan result, 1)
			started := func() {
				testwait.UntilBeforeAnswer(t, "the embedding to start", "the search", answered, func() (struct{}, bool) {
					select {
					case <-entered:
						return struct{}{}, true
					default:
						return struct{}{}, false
					}
				})
			}
			var drive, finish func()
			switch row.name {
			case "slots busy":
				holdEverySlot(t, served)
				(*api.ServerSlotWaitForTest(served)) = time.Millisecond
			case "embedding timeout":
				drive = func() {
					started()
					fake.Advance(searchkit.SearchEmbedTimeoutForTest)
				}
			case "embedding canceled":
				drive = func() {
					started()
					cancel()
				}
			case "meaning timeout":
				(*api.ServerSearchBoundForTest(served)) = armsBoundForTest
				(*api.ServerSearchFallbackBudgetForTest(served)) = apitest.PastTheRun
				served.BeforeMeaningItem = func(context.Context, core.MeaningItemSeenForTest) []string {
					return []string{`select pg_sleep(60)`}
				}
			case "meaning timeout with the arms off":
				(*api.ServerSearchBoundForTest(served)) = 2 * time.Second
				(*api.ServerSearchFallbackBudgetForTest(served)) = apitest.PastTheRun
				apitest.HoldMeaningStatements(t, database)
			case "indexes building":
				apitest.SeedExec(t, database, "drop a search index", `drop index public.search_items_kind_written_at`)
				served.SearchReadSettled.Store(nil)
			case "missing document graph":
				apitest.SeedExec(t, database, "drop HOME's document graph", `drop index public.`+store.MeaningGraphName("meaning_vectors_p_home", "document"))
			case "cold document graph", "cold document and held comment":
				apitest.SeedExec(t, database, "forget HOME's document graph", `delete from public.meaning_vectors_residency where graph_oid = to_regclass($1)`, "public."+store.MeaningGraphName("meaning_vectors_p_home", "document"))
			case "cold issue share":
				apitest.SeedExec(t, database, "forget HOME's issue graph", `delete from public.meaning_vectors_residency where graph_oid = to_regclass($1)`, "public."+store.MeaningGraphName("meaning_vectors_p_home", "issue"))
				served.MeaningColdBudget = -1
				served.BeforeMeaningItem = func(_ context.Context, item core.MeaningItemSeenForTest) []string {
					if core.MeaningItemSeenColdForTest(&item) {
						return []string{fmt.Sprintf("select pg_sleep(%.3f)", (core.MeaningItemSeenShareForTest(&item) + time.Second).Seconds())}
					}
					return nil
				}
			case "reach fails":
				apitest.SeedExec(t, database, "make the reach unavailable", `alter table public.meaning_vectors_residency rename to unavailable_residency`)
			case "filter budget":
				(*searchkit.SearchParametersTextForTest(&parameters)), (*searchkit.SearchParametersAuthorForTest(&parameters)) = filteredQuery, filteredAuthor
				served.MeaningGraphTuning = func(kind store.MeaningGraphKind) store.MeaningGraphKind {
					kind.L, kind.OneProjectDepth, kind.D = filteredDepth, filteredDepth, filteredMergeDepth
					return kind
				}
				served.MeaningFilteredTuning = func(graph string, budget core.MeaningFilteredBudgetForTest) core.MeaningFilteredBudgetForTest {
					(*core.MeaningFilteredBudgetAllowanceForTest(&budget)), (*core.MeaningFilteredBudgetPassRowsForTest(&budget)), (*core.MeaningFilteredBudgetExactWindowsForTest(&budget)) = searchkit.SearchStatementBoundForAPI, filteredAmpleRows, filteredAmpleRows
					if graph == "comment" {
						(*core.MeaningFilteredBudgetExactWindowsForTest(&budget)) = 1
					}
					return budget
				}
			}
			if strings.HasPrefix(row.cause, "embed_") || row.cause == "no_embedder" {
				served.MeaningArmsInline = false
			}
			if row.name == "held comment graph" || row.name == "cold document and held comment" {
				drive, finish = holdDegradedGraphSwap(t, served, database, "public."+store.MeaningGraphName("meaning_vectors_p_home", "comment"), answered)
			}
			before := searchDegradedCounts(t, registry)
			go func() {
				answer, err := api.ServerRunSearchForTest(served, ctx, directSearchOrigin(), parameters)
				answered <- result{answer, err}
			}()
			if drive != nil {
				drive()
			}
			got := testwait.Receive(t, "the search's return", answered)
			if finish != nil {
				finish()
			}
			api.ServerDetachedForTest(served).Wait()
			stored := oneSearchRecord(t, database, "words = $1", parameters.Text)
			record := searchRecordThroughAPI(t, handler, stored.ID)
			if row.name == "embedding canceled" {
				if got.err == nil || len(got.answer.Results) != 0 || got.answer.Total != 0 || got.answer.Degraded != "" {
					t.Errorf("the abandoned search returned %+v, %v, want no answer", got.answer, got.err)
				}
				if core.DerefForTest(record.FallbackReason) != "embed_cancelled" || record.Status != "canceled" || record.Total != nil || len(record.Results) != 0 {
					t.Errorf("the abandoned search's record is %+v, want embed_cancelled, canceled and no result", record)
				}
				if record.Degraded != nil || record.DegradedCause != nil {
					t.Errorf("the abandoned search recorded an answer's mark: %q/%q", core.DerefForTest(record.Degraded), core.DerefForTest(record.DegradedCause))
				}
				requireSearchDegradedCountChange(t, registry, before, row.reason, row.cause, 0)
				return
			}
			if got.err != nil || got.answer.Degraded != row.reason || len(got.answer.Results) == 0 {
				t.Fatalf("the search returned %d results marked %q, %v; want results marked %q", len(got.answer.Results), got.answer.Degraded, got.err, row.reason)
			}
			if core.DerefForTest(record.Degraded) != row.reason || core.DerefForTest(record.DegradedCause) != row.cause || record.Status != "ok" {
				t.Errorf("the record holds degraded %q, cause %q and status %q, want %q, %q and ok", core.DerefForTest(record.Degraded), core.DerefForTest(record.DegradedCause), record.Status, row.reason, row.cause)
			}
			rise := int64(1)
			if row.reason == "" {
				rise = 0
				if record.Degraded != nil || record.DegradedCause != nil {
					t.Errorf("the unmarked record retained a mark: %+v", record)
				}
			}
			requireSearchDegradedCountChange(t, registry, before, row.reason, row.cause, rise)
		})
	}
}

func holdDegradedGraphSwap[A any](t *testing.T, served *api.ServerForTest, database *store.Store, graph string, answered <-chan A) (drive, finish func()) {
	t.Helper()
	ctx := t.Context()
	var original uint32
	if err := database.Pool.QueryRow(ctx, `select to_regclass($1)::oid`, graph).Scan(&original); err != nil {
		t.Fatal(err)
	}
	older, err := ownConnection(t, database).BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = older.Rollback(context.Background()) })
	if _, err := older.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	rebuild := startRebuild(t, database, `reindex index concurrently `+graph)
	testwait.Until(t, "the rebuild to await the older snapshot", func() (string, bool) {
		var phase string
		if err := database.Pool.QueryRow(ctx, `select coalesce((select phase from pg_stat_progress_create_index where pid = $1), '')`, rebuild.pid).Scan(&phase); err != nil {
			t.Fatal(err)
		}
		return phase, phase == "waiting for old snapshots"
	})
	taken, proceed := make(chan struct{}), make(chan struct{})
	var once sync.Once
	release := sync.OnceFunc(func() { close(proceed) })
	testcleanup.Add(t, release)
	served.BeforeMeaningItem = func(context.Context, core.MeaningItemSeenForTest) []string {
		once.Do(func() { close(taken) })
		<-proceed
		return nil
	}
	return func() {
			testwait.UntilBeforeAnswer(t, "the search's first item", "the search", answered, func() (struct{}, bool) {
				select {
				case <-taken:
					return struct{}{}, true
				default:
					return struct{}{}, false
				}
			})
			if err := older.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			testwait.Until(t, "the rebuilt graph to replace the read graph", func() (uint32, bool) {
				var now uint32
				if err := database.Pool.QueryRow(ctx, `select to_regclass($1)::oid`, graph).Scan(&now); err != nil {
					t.Fatal(err)
				}
				return now, now != original
			})
			release()
		}, func() {
			if err := rebuild.wait(t, "the rebuild to finish after the search"); err != nil {
				t.Fatal(err)
			}
		}
}

func TestASearchRecordRefusesADegradedReasonOrCauseOutsideItsLists(t *testing.T) {
	t.Parallel()
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	for _, row := range []struct {
		name, reason, cause, refusedBy string
	}{
		{name: "a graph cause", reason: "meaning_partial", cause: "graph_cold"},
		{name: "no embedder", reason: "embedder_unavailable", cause: "no_embedder"},
		{name: "embedding timeout", reason: "embedder_unavailable", cause: "embed_timeout"},
		{name: "embedding canceled", reason: "embedder_unavailable", cause: "embed_cancelled"},
		{name: "a cause outside the list", reason: "meaning_partial", cause: "cold", refusedBy: "search_records_degraded_cause_check"},
		{name: "a reason outside the list", reason: "slow", refusedBy: "search_records_degraded_check"},
	} {
		t.Run(row.name, func(t *testing.T) {
			trace := searchkit.NewSearchTrace()
			searchkit.SearchTraceTakeForTest(trace, directSearchOrigin(), searchkit.SearchParameters{Text: "lighthouse " + row.name, Limit: searchkit.SearchDefaultLimit})
			searchkit.SearchTraceNoteDegradedForTest(trace, row.reason, row.cause)
			searchkit.SearchTraceSettleForTest(trace, t.Context(), displaymodel.SearchResponse{Degraded: row.reason}, nil)
			err := searchkit.ServerInsertSearchRecordForTest(served.Server, t.Context(), trace, "marks-test")
			refusal := store.ReadSQLState(err)
			switch {
			case row.refusedBy == "" && err != nil:
				t.Fatalf("the record of %s/%s was refused: %v", row.reason, row.cause, err)
			case row.refusedBy == "":
				oneSearchRecord(t, database, "id = $1::uuid", trace.RecordID())
			case !refusal.Is(pgerrcode.CheckViolation) || refusal.PgError().ConstraintName != row.refusedBy:
				t.Fatalf("the record of %s/%s answered %v, want SQLSTATE %s from %s", row.reason, row.cause, err, pgerrcode.CheckViolation, row.refusedBy)
			}
		})
	}
}
