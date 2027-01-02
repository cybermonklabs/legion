//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type forcedWalkTracer struct {
	mu      sync.Mutex
	sent    []forcedWalkSent
	taken   int
	cutUndo atomic.Bool
}

type forcedWalkSent struct {
	pid   uint32
	sql   string
	args  []any
	state string
	ended time.Time
}

type forcedWalkKey struct{}

func (r *forcedWalkTracer) add(sent forcedWalkSent) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, sent)
	return r.taken + len(r.sent) - 1
}

func (r *forcedWalkTracer) end(at int, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	at -= r.taken
	if at < 0 {
		return
	}
	r.sent[at].ended = time.Now()
	if err != nil {
		r.sent[at].state = "error"
		if refused := store.ReadSQLState(err).PgError(); refused != nil {
			r.sent[at].state = refused.Code
		}
	}
}

func (r *forcedWalkTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if r.cutUndo.Load() && strings.HasPrefix(data.SQL, "rollback to savepoint ") {
		ended, end := context.WithCancel(ctx)
		end()
		ctx = ended
	}
	return context.WithValue(ctx, forcedWalkKey{}, r.add(forcedWalkSent{pid: conn.PgConn().PID(), sql: data.SQL, args: slices.Clone(data.Args)}))
}

func (r *forcedWalkTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if at, ok := ctx.Value(forcedWalkKey{}).(int); ok {
		r.end(at, data.Err)
	}
}

func (r *forcedWalkTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (r *forcedWalkTracer) TraceBatchQuery(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	r.end(r.add(forcedWalkSent{pid: conn.PgConn().PID(), sql: data.SQL, args: slices.Clone(data.Args)}), data.Err)
}

func (r *forcedWalkTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (r *forcedWalkTracer) take() []forcedWalkSent {
	r.mu.Lock()
	defer r.mu.Unlock()
	sent := r.sent
	r.sent, r.taken = nil, r.taken+len(sent)
	return sent
}

func forcedWalkArgs(arguments []any) []any {
	return slices.DeleteFunc(slices.Clone(arguments), func(argument any) bool {
		_, mode := argument.(pgx.QueryExecMode)
		return mode
	})
}

type forcedWalkWorld struct {
	database *store.Store
	handler  http.Handler
	served   *api.ServerForTest
	tracer   *forcedWalkTracer
}

func newForcedWalkWorld(t *testing.T) *forcedWalkWorld {
	t.Helper()
	database := storetest.OpenFilled(t, walkTwinBaseFilled(t))
	database.TextVersionsReachMargin = apitest.AsOfReachMargin
	markMeaningVectorGraphsResident(t, database)
	tracer := &forcedWalkTracer{}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, walkTwinServerOptions(t, database, tracer))
	return &forcedWalkWorld{database: database, handler: handler, served: served, tracer: tracer}
}

func forcedWalkTarget(project string) string {
	query := url.Values{"q": {walkTwinQuery}, "limit": {fmt.Sprint(search.SearchMaxLimitForTest)}}
	if project != "" {
		query.Set("project", project)
	}
	return "/api/v1/search/results?" + query.Encode()
}

func (w *forcedWalkWorld) search(t *testing.T, target string) (string, []forcedWalkSent) {
	t.Helper()
	api.ServerDetachedForTest(w.served).Wait()
	w.tracer.take()
	response := apitest.WantStatus(t, "GET "+target, apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, walkTwinReader), http.StatusOK)
	api.ServerDetachedForTest(w.served).Wait()
	return response.Body.String(), w.tracer.take()
}

func forcedWalkResults(t *testing.T, body string) string {
	t.Helper()
	var response struct {
		Total   int `json:"total"`
		Results []struct {
			Kind string  `json:"kind"`
			ID   string  `json:"id"`
			Rank float64 `json:"rank"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(body), &response); err != nil {
		t.Fatalf("decode the search's answer: %v", err)
	}
	ranked := []string{fmt.Sprintf("total=%d", response.Total)}
	for _, result := range response.Results {
		ranked = append(ranked, fmt.Sprintf("%s %s %.9f", result.Kind, result.ID, result.Rank))
	}
	return strings.Join(ranked, ", ")
}

func (w *forcedWalkWorld) cause(t *testing.T, body string) string {
	t.Helper()
	var response struct {
		SearchID string `json:"search_id"`
	}
	if err := json.Unmarshal([]byte(body), &response); err != nil {
		t.Fatalf("decode the search's answer: %v", err)
	}
	var cause *string
	if err := w.database.Pool.QueryRow(t.Context(), `select degraded_cause from search_records where id = $1::uuid`, response.SearchID).Scan(&cause); err != nil {
		t.Fatalf("read the record of search %s: %v", response.SearchID, err)
	}
	return core.Deref(cause)
}

func (w *forcedWalkWorld) cut(t *testing.T) asof.Cut {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, w.served)
	testserver.SafeHorizon(t, w.served)
	cut := apitest.DatabaseCut(t, w.database)
	apitest.FillTextVersionsPast(t, w.database, cut)
	return cut
}

func (w *forcedWalkWorld) related(t *testing.T) (*displaymodel.Suggestions, []forcedWalkSent) {
	t.Helper()
	api.ServerDetachedForTest(w.served).Wait()
	w.tracer.take()
	response := apitest.WantStatus(t, "the related-item check of HOME", apitest.DispatchRequest(t, w.handler, http.MethodPost, "/api/v1/projects/HOME/related",
		map[string]any{"title": walkTwinCheckTitle, "text": walkTwinCheckText}, walkTwinReader), http.StatusOK)
	api.ServerDetachedForTest(w.served).Wait()
	return apitest.DecodeBody[*displaymodel.Suggestions](t, response), w.tracer.take()
}

const forcedWalkAlterEmbeddings = `alter table public.embeddings add column if not exists kind text`

const forcedWalkAlterCopies = `alter table public.meaning_vectors add column if not exists kind text`

func (w *forcedWalkWorld) searchAheadOf(t *testing.T, target, statement string) *httptest.ResponseRecorder {
	t.Helper()
	locked, proceed := make(chan struct{}), make(chan struct{})
	var once sync.Once
	w.served.Hooks.AfterMeaningQueueLocks = func(context.Context) {
		once.Do(func() {
			close(locked)
			<-proceed
		})
	}
	w.served.Hooks.MeaningFirstHelperOffShared = true
	w.served.MeaningArmsAcquire = armsAcquireForTest
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, walkTwinReader)
	}()
	testwait.Receive(t, "the first helper's lock batch", locked)
	r := startRebuild(t, w.database, statement)
	testwait.Until(t, statement+" to queue behind the search", func() (bool, bool) {
		var waits bool
		if err := w.database.Pool.QueryRow(t.Context(), `select cardinality(pg_blocking_pids($1::int)) > 0`, r.pid).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits, waits
	})
	close(proceed)
	response := testwait.Receive(t, "the search's answer", answered)
	if err := r.wait(t, statement+" to end"); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	api.ServerDetachedForTest(w.served).Wait()
	return response
}

func TestATimedOutItemRunsOnTheFirstHelper(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, statement string }{
		{"a REINDEX that the item's plan waits for", `reindex index public.` + store.MeaningGraphName("meaning_vectors_p_home", "issue")},
		{"an ALTER TABLE that the item's parse waits for", forcedWalkAlterEmbeddings},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newForcedWalkWorld(t)
			target := forcedWalkTarget("")
			reference, _ := w.search(t, target)
			(*api.ServerDepsForTest(w.served)).Store.Pool.Reset()
			started := time.Now()
			response := w.searchAheadOf(t, target, row.statement)
			if took := time.Since(started); took >= searchkit.SearchStatementBoundForAPI {
				t.Errorf("the search answered in %s, past its bound %s", took.Round(time.Millisecond), searchkit.SearchStatementBoundForAPI)
			}
			answer := apitest.WantStatus(t, "the search ahead of "+row.statement, response, http.StatusOK).Body.String()
			if got, want := forcedWalkResults(t, answer), forcedWalkResults(t, reference); got != want {
				t.Errorf("with %s queued the search answered\n%s\nwhere with none it answered\n%s", row.statement, got, want)
			}
		})
	}
}

func TestASearchThatLosesItsTransactionToAnItemAnswersByKeywords(t *testing.T) {
	t.Parallel()
	w := newForcedWalkWorld(t)
	w.served.Hooks.MeaningArmsInline = true
	apitest.SeedExec(t, w.database, "a read that fails with the state it is given", `create function public.forced_walk_fail(state text) returns void
		language plpgsql as $$ begin raise exception using errcode = state; end $$`)
	w.tracer.cutUndo.Store(true)
	target := "/api/v1/search/results?" + url.Values{"q": {"meridian"}, "kind": {"issue"}}.Encode()
	for _, state := range []string{pgerrcode.LockNotAvailable, pgerrcode.DivisionByZero} {
		w.served.Hooks.BeforeMeaningItem = func(context.Context, core.MeaningItemSeen) []string {
			return []string{`select public.forced_walk_fail('` + state + `')`}
		}
		response := apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, walkTwinReader)
		api.ServerDetachedForTest(w.served).Wait()
		what := fmt.Sprintf("the search whose item failed with %s and could not roll back to its savepoint", state)
		apitest.WantStatus(t, what, response, http.StatusOK)
		if degraded := armsDegraded(t, response); degraded != contracts.SearchDegradedMeaningTimeout {
			t.Errorf("%s answered marked %q, want the keyword fallback's %s", what, degraded, contracts.SearchDegradedMeaningTimeout)
		}
		steps := oneSearchRecord(t, w.database, `id = $1::uuid`, apitest.SearchIDOf(t, what, response)).Steps
		at := slices.Index(searchStepNames(steps), searchkit.SearchStepStatementForTest)
		if at < 0 || steps[at].Outcome != core.SearchOutcomeFailed {
			t.Errorf("%s records the steps %+v, want its statement %s, since no bound ended it", what, steps, core.SearchOutcomeFailed)
		}
	}
}

// The keyword fallback answers a search that lost its transaction, as it does one that its bound ended.
// Where nothing answers it, it is a failure and no timeout: no bound ended it.
func TestALostTransactionIsAFailureThatKeywordsAnswer(t *testing.T) {
	t.Parallel()
	lost := fmt.Errorf("a meaning item: %w", searchkit.NewLostMeaningTransactionForTest(searchkit.LostMeaningTransactionFieldsForTest{Err: errors.New("the connection is closed")}))
	if !searchkit.AnswersByKeywordsForTest(t.Context(), lost) {
		t.Error("the keyword fallback does not answer a search that lost its transaction")
	}
	if outcome := searchkit.SearchOutcomeForTest(t.Context(), searchkit.SearchFailed(t.Context(), lost)); outcome != core.SearchOutcomeFailed {
		t.Errorf("a search that lost its transaction is recorded %s, want failed", outcome)
	}
}

func TestAColdGraphsWalkEndsAtItsShare(t *testing.T) {
	t.Parallel()
	t.Run("more than ten dropped meaning items", testColdBudgetDropRecordsTheFullCountAndABoundedSample)
	forget := func(t *testing.T, w *forcedWalkWorld, project string) {
		t.Helper()
		apitest.SeedExec(t, w.database, "forget "+project+"'s issue graph was read", `delete from public.meaning_vectors_residency
			where graph_oid = to_regclass('public.' || $1)`, store.MeaningGraphName("meaning_vectors_p_"+strings.ToLower(project), "issue"))
	}
	target := "/api/v1/search/results?" + url.Values{"q": {walkTwinQuery}, "kind": {"issue"}, "limit": {fmt.Sprint(search.SearchMaxLimitForTest)}}.Encode()
	marked := func(t *testing.T, w *forcedWalkWorld, answer string) (bool, string, string) {
		t.Helper()
		var response struct {
			Results []struct {
				ID string `json:"id"`
			} `json:"results"`
			Degraded string `json:"degraded"`
		}
		if err := json.Unmarshal([]byte(answer), &response); err != nil {
			t.Fatalf("decode the answer: %v", err)
		}
		home := slices.ContainsFunc(response.Results, func(result struct {
			ID string `json:"id"`
		}) bool {
			return strings.HasPrefix(result.ID, "HOME-")
		})
		return home, response.Degraded, w.cause(t, answer)
	}
	t.Run("its share, while Postgres parses its text", func(t *testing.T) {
		t.Parallel()
		w := newForcedWalkWorld(t)
		forget(t, w, "HOME")
		(*api.ServerDepsForTest(w.served)).Clock = clocktest.New(time.Now())
		w.served.Hooks.MeaningQueueHelpers = 1
		w.served.MeaningColdBudget = searchkit.MeaningArmsLockWaitForTest / 2
		answer := apitest.WantStatus(t, "the search whose cold walk waits in its parse",
			w.searchAheadOf(t, target, forcedWalkAlterCopies), http.StatusOK).Body.String()
		home, degraded, cause := marked(t, w, answer)
		if home || !strings.Contains(answer, `"SIDE-`) || degraded != contracts.SearchDegradedMeaningPartial || cause != searchkit.SearchCauseGraphCold {
			t.Errorf("the search whose cold walk ended in its parse answered HOME's issues %t and SIDE's %t, marked %q with cause %q, want SIDE's alone, meaning_partial and graph_cold",
				home, strings.Contains(answer, `"SIDE-`), degraded, cause)
		}
	})
	t.Run("its share, for the walk that runs again", func(t *testing.T) {
		t.Parallel()
		w := newForcedWalkWorld(t)
		forget(t, w, "HOME")
		apitest.SeedExec(t, w.database, "HOME's changed issues wait for their vectors", `insert into embedding_queue (kind, id, text_snapshot, content_hash, covers, project_key)
			select kind, id, 'A changed text', md5('another text'), covers, project_key from embeddings where kind = 'issue' and id like 'HOME-%'`)
		w.served.Hooks.MeaningArmsInline = true
		w.served.MeaningColdBudget = 3 * time.Second
		tuned := w.served.Hooks.MeaningGraphTuning
		w.served.Hooks.MeaningGraphTuning = func(kind store.MeaningGraphKind) store.MeaningGraphKind {
			if tuned != nil {
				kind = tuned(kind)
			}
			kind.L = 2
			return kind
		}
		var walks atomic.Int32
		w.served.Hooks.BeforeMeaningItem = func(_ context.Context, seen core.MeaningItemSeen) []string {
			if core.MeaningItemSeenKindForTest(&seen) == searchkit.MeaningWalkItemForTest && slices.Contains(core.MeaningItemSeenProjectsForTest(&seen), "HOME") && walks.Add(1) == 2 {
				return []string{"select pg_sleep(60)"}
			}
			return nil
		}
		answer, _ := w.search(t, target)
		home, degraded, cause := marked(t, w, answer)
		if walks.Load() != 2 || home || !strings.Contains(answer, `"SIDE-`) || degraded != contracts.SearchDegradedMeaningPartial || cause != searchkit.SearchCauseGraphCold {
			t.Errorf("the search whose cold walk ran %d times answered HOME's issues %t and SIDE's %t, marked %q with cause %q, want two walks, SIDE's alone, meaning_partial and graph_cold",
				walks.Load(), home, strings.Contains(answer, `"SIDE-`), degraded, cause)
		}
	})
	for _, row := range []struct {
		name    string
		control bool
	}{{"its share", false}, {"its share, the control: under the time left", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newForcedWalkWorld(t)
			forget(t, w, "HOME")
			w.served.Hooks.MeaningQueueHelpers = 1
			w.served.MeaningArmsAcquire = time.Minute
			w.served.MeaningColdBudget = -1
			w.served.Hooks.MeaningColdUnderTimeLeft = row.control
			var mu sync.Mutex
			coldConn, coldTaken, coldShare := -1, false, time.Duration(0)
			next := make(chan struct{})
			w.served.Hooks.BeforeMeaningItem = func(_ context.Context, seen core.MeaningItemSeen) []string {
				mu.Lock()
				defer mu.Unlock()
				if core.MeaningItemSeenColdForTest(&seen) {
					coldConn, coldShare = core.MeaningItemSeenConnForTest(&seen), core.MeaningItemSeenShareForTest(&seen)
					return []string{fmt.Sprintf("select pg_sleep(%.3f)", (core.MeaningItemSeenShareForTest(&seen) + time.Second).Seconds())}
				}
				if core.MeaningItemSeenConnForTest(&seen) == coldConn && !coldTaken {
					coldTaken = true
					close(next)
					return nil
				}
				if coldConn >= 0 && !coldTaken {
					wait := coldShare + 2*time.Second
					mu.Unlock()
					select {
					case <-next:
					case <-time.After(wait):
					}
					mu.Lock()
				}
				return nil
			}
			started := time.Now()
			answer, _ := w.search(t, forcedWalkTarget(""))
			took := time.Since(started)
			home, degraded, cause := marked(t, w, answer)
			check := func(tb testing.TB) {
				if home || degraded != contracts.SearchDegradedMeaningPartial || cause != searchkit.SearchCauseGraphCold {
					tb.Errorf("the search answered HOME's issues %t marked %q with cause %q, want none, meaning_partial and graph_cold", home, degraded, cause)
				}
				mu.Lock()
				went := coldTaken
				mu.Unlock()
				if !went {
					tb.Error("the cold walk's connection did not take another item")
				}
			}
			if row.control {
				if !home || degraded != "" {
					t.Errorf("control: under the time left the search answered HOME's issues %t marked %q, want them and no mark", home, degraded)
				}
				explaintest.RequireControlFails(t, "the search", "with the cold walk under the time left", "the share check", nil, check)
				return
			}
			check(t)
			if took >= searchkit.SearchStatementBoundForAPI {
				t.Errorf("the search answered in %s, past its bound %s", took.Round(time.Millisecond), searchkit.SearchStatementBoundForAPI)
			}
		})
	}
	for _, row := range []struct {
		name    string
		control bool
	}{{"a graph not built", false}, {"a graph not built, the control: left out", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newForcedWalkWorld(t)
			apitest.SeedExec(t, w.database, "drop HOME's issue graph", `drop index public.`+store.MeaningGraphName("meaning_vectors_p_home", "issue"))
			w.served.Hooks.MeaningMissingLeftOut = row.control
			answer, _ := w.search(t, target)
			home, degraded, _ := marked(t, w, answer)
			check := func(tb testing.TB) {
				if !home || degraded != "" {
					tb.Errorf("with HOME's issue graph not built the search answered HOME's issues %t and marked %q, want its issues and no mark", home, degraded)
				}
			}
			if row.control {
				explaintest.RequireControlFails(t, "the search", "with a missing graph's slice left out", "the exact-read check", nil, check)
				return
			}
			check(t)
		})
	}
	for _, row := range []struct {
		name    string
		control bool
	}{{"the cap", false}, {"the cap, the control: no cap", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newForcedWalkWorld(t)
			fake := clocktest.New(time.Now())
			(*api.ServerDepsForTest(w.served)).Clock = fake
			w.served.Hooks.MeaningArmsInline = true
			forget(t, w, "HOME")
			forget(t, w, "SIDE")
			if row.control {
				w.served.MeaningColdBudget = -1
			}
			var mu sync.Mutex
			var colds []string
			w.served.Hooks.BeforeMeaningItem = func(_ context.Context, seen core.MeaningItemSeen) []string {
				if !core.MeaningItemSeenColdForTest(&seen) {
					return nil
				}
				mu.Lock()
				colds = append(colds, core.MeaningItemSeenProjectsForTest(&seen)...)
				second := len(colds) == 2
				mu.Unlock()
				if second {
					fake.Advance(searchkit.MeaningColdBudgetForTest + time.Nanosecond)
				}
				return nil
			}
			answer, _ := w.search(t, target)
			_, degraded, cause := marked(t, w, answer)
			mu.Lock()
			if len(colds) != 2 {
				t.Fatalf("the queue took %d cold items, %v, want HOME's and SIDE's", len(colds), colds)
			}
			second := colds[1]
			mu.Unlock()
			check := func(tb testing.TB) {
				var response struct {
					SearchID string `json:"search_id"`
					Results  []struct {
						ID string `json:"id"`
					} `json:"results"`
				}
				if err := json.Unmarshal([]byte(answer), &response); err != nil {
					tb.Fatalf("decode the search: %v", err)
				}
				record := oneSearchRecord(t, w.database, "id = $1::uuid", response.SearchID)
				at := slices.IndexFunc(record.Steps, func(step searchkit.SearchStep) bool { return step.Name == searchkit.SearchStepColdDroppedForTest })
				var dropped *searchkit.SearchColdDropsForTest
				if at >= 0 {
					dropped = record.Steps[at].Dropped
				}
				if dropped == nil || dropped.Count != 1 || !slices.Equal(dropped.Sample, [][2]string{{"issue", second}}) ||
					degraded != contracts.SearchDegradedMeaningPartial || cause != searchkit.SearchCauseGraphCold {
					tb.Errorf("past the cold budget %s's record names drops %+v, marked %q with cause %q, want one issue/%s drop, meaning_partial and graph_cold", second, dropped, degraded, cause, second)
				}
				if slices.ContainsFunc(response.Results, func(result struct {
					ID string `json:"id"`
				}) bool {
					return strings.HasPrefix(result.ID, second+"-")
				}) {
					tb.Errorf("the search returned a row of dropped cold slice %s", second)
				}
			}
			if row.control {
				explaintest.RequireControlFails(t, "the search", "with no cap", "the cap check", nil, check)
				return
			}
			check(t)
		})
	}
}
