package api

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type helperAccountingKey struct{}

type helperWireCalls struct {
	mu           sync.Mutex
	armed        bool
	calls, opens int
}

func (c *helperWireCalls) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(helperAccountingKey{}) == nil || data.SQL == searchRecordInsert {
		return ctx
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.armed {
		c.calls++
		if strings.Contains(data.SQL, "set transaction snapshot ") {
			c.opens++
		}
	}
	return ctx
}
func (*helperWireCalls) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (c *helperWireCalls) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if ctx.Value(helperAccountingKey{}) == nil {
		return ctx
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.armed {
		c.calls += data.Batch.Len()
	}
	return ctx
}
func (*helperWireCalls) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (*helperWireCalls) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

func TestSearchHelperStatementsCountOnTheCallersAccessLine(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"keyword", "meaning"} {
		t.Run(kind, func(t *testing.T) {
			logged, logger := serverLog()
			counter := &helperWireCalls{}
			base := storetest.Open(t)
			timed, err := store.Open(t.Context(), base.Pool.Config().ConnConfig.ConnString())
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, timed.Pool.Close)
			database := storetest.Reopened(t, timed, func(config *pgxpool.Config) {
				config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, counter)
			})
			w := newArmsWorld(t, "HACC", testServerOptions{store: database, logger: logger, meaningQueueHelpers: 1})
			w.served.detached.Wait()
			w.served.deps.SearchItemsWorkerRuns = true
			if kind == "keyword" {
				w.served.deps.KeywordHelperConnections = 2
			}
			warmKindHelpers(t, w.database)
			for _, keywordsOnly := range []bool{false, true} {
				target := "/api/v1/search?q=" + searchAtCutQuery
				if keywordsOnly {
					target += "&keywords_only=true"
				}
				response := serveSearch(w.handler, searchAs(target, "alice", ""))
				if response.Code != http.StatusOK {
					t.Fatalf("warm search: %d %s", response.Code, response.Body)
				}
				w.served.detached.Wait()
			}
			target := "/api/v1/search?q=" + searchAtCutQuery
			if kind == "keyword" {
				target += "&keywords_only=true"
			}
			before := len(accessLines(t, logged))
			counter.mu.Lock()
			counter.armed, counter.calls, counter.opens = true, 0, 0
			counter.mu.Unlock()
			request := searchAs(target, "alice", "helper-accounting")
			response := serveSearch(w.handler, request.WithContext(context.WithValue(request.Context(), helperAccountingKey{}, true)))
			counter.mu.Lock()
			counter.armed = false
			calls, opens := counter.calls, counter.opens
			counter.mu.Unlock()
			if response.Code != http.StatusOK {
				t.Fatalf("search: %d %s", response.Code, response.Body)
			}
			if opens == 0 {
				t.Fatal("no helper opened, so the line counted no helper work")
			}
			line := oneAccessLogLine(t, logged, before)
			if got := accesslogtest.Timings(t, line)[1]; got != int64(calls) {
				t.Errorf("%s helper: access db_calls=%d, wire calls=%d (%d opens)", kind, got, calls, opens)
			}
			w.served.detached.Wait()
		})
	}
}

func TestKeywordHelpersRoundTrips(t *testing.T) {
	t.Parallel()
	counter := &roundTrips{}
	options, database := tracedIssueReadOptions(t, counter)
	options.searchItemsWorkerRuns = true
	handler, _, _, served := newRegisteredTestServer(t, options)
	served.meaningArmsAcquire = armsAcquireForTest
	createInteractionIssue(t, handler, "KTRIP", "Sextant calibration", "The sextant drifts.")
	awaitBackgroundWrites(t, served)
	drainSearchItems(t, t.Context(), database)
	warmKindHelpers(t, served.deps.Store)
	var single, split int
	for _, helpers := range []int{0, 2} {
		served.deps.KeywordHelperConnections = helpers
		for range 2 {
			counter.take()
			response := countedGet(t, handler, kindHelpersTarget)
			if response.Code != http.StatusOK {
				t.Fatalf("%d helpers: %d %s", helpers, response.Code, response.Body)
			}
			served.detached.Wait()
			trips := counter.take()
			if helpers == 0 {
				single = len(trips)
			} else {
				split = len(trips)
			}
		}
	}
	t.Logf("keyword search: single=%d split=%d round trips", single, split)
	if split-single != 8 {
		t.Errorf("single=%d, split=%d round trips, want 8 extra: export, own part+merge, two helpers each open/read/rollback, replacing the single read", single, split)
	}
}
