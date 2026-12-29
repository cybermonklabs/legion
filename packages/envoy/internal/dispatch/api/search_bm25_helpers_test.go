package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type kindHelpersWorld struct {
	handler                      http.Handler
	database                     *store.Store
	served                       *server
	trace                        *statementTrace
	issue, ask, comment, message string
}

func newKindHelpersWorld(t *testing.T) *kindHelpersWorld {
	t.Helper()
	trace := &statementTrace{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: trace})
	issue := createInteractionIssue(t, handler, "KHLP", "Sextant calibration", "The sextant drifts.")
	ask := createSearchAsk(t, handler, issue.Key, "Which sextant needs calibration?")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "The sextant needs calibration."}, "alice")
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "The sextant arrived."}, "alice")
	awaitBackgroundWrites(t, served)
	drainSearchItems(t, t.Context(), database)
	served.deps.SearchItemsWorkerRuns = true
	served.deps.KeywordHelperConnections = 2
	endSearchStatementsAt(t, served, time.Minute)
	warmKindHelpers(t, database)
	return &kindHelpersWorld{handler, database, served, trace, issue.Key, ask, comment.ID, message.ID}
}

const kindHelpersTarget = "/api/v1/search?q=sextant&keywords_only=true&limit=50"

func (w *kindHelpersWorld) search(t *testing.T, client string) displaymodel.SearchResponse {
	t.Helper()
	response := serveSearch(w.handler, searchAs(kindHelpersTarget, "alice", client))
	if response.Code != http.StatusOK {
		t.Fatalf("keyword search: %d %s", response.Code, response.Body)
	}
	return decodeBody[displaymodel.SearchResponse](t, response)
}

func (w *kindHelpersWorld) helperStep(t *testing.T, client string) searchStep {
	t.Helper()
	w.served.detached.Wait()
	record := oneSearchRecord(t, w.database, "client = $1", client)
	at := slices.IndexFunc(record.Steps, func(step searchStep) bool { return step.Name == "bm25_helpers" })
	if at < 0 || record.Steps[at].Helpers == nil {
		t.Fatalf("no keyword helper step in %+v", record.Steps)
	}
	return record.Steps[at]
}

func requireSameKindPage(t *testing.T, got, want displaymodel.SearchResponse) {
	t.Helper()
	if got.Total != want.Total || got.Reachable != want.Reachable || got.TotalCapped != want.TotalCapped || !reflect.DeepEqual(got.Results, want.Results) {
		t.Fatalf("split answer differs:\ngot %+v\nwant %+v", got, want)
	}
}

func TestKeywordHelpersBothOrNoneWithAFullPool(t *testing.T) {
	t.Parallel()
	for _, free := range []int{1, 2, 3} {
		t.Run(fmt.Sprintf("%d free connections", free), func(t *testing.T) {
			w := newKindHelpersWorld(t)
			w.served.deps.KeywordHelperConnections = 0
			ctx := withHeldViewer(withSearchTrace(t.Context(), newSearchTrace()), everyProjectViewer)
			parameters := searchParameters{text: "sextant", limit: searchMaxLimit, viewer: everyProjectViewer}
			want, err := w.served.runKeywordSearch(ctx, parameters, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			limited := storetest.Reopened(t, w.database, func(config *pgxpool.Config) {
				config.MaxConns, config.MinConns, config.MinIdleConns = 3, 0, 0
				config.ConnConfig.Tracer = w.trace
			})
			var warm []*pgxpool.Conn
			for range 3 {
				conn, err := limited.Pool.Acquire(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				warm = append(warm, conn)
			}
			for _, conn := range warm {
				conn.Release()
			}
			var held []*pgxpool.Conn
			for range 3 - free {
				conn, err := limited.Pool.Acquire(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				held = append(held, conn)
			}
			defer func() {
				for _, conn := range held {
					conn.Release()
				}
			}()
			w.served.deps.Store = limited
			w.served.deps.KeywordHelperConnections = 2
			mark := len(w.trace.recorded())
			got, err := w.served.runKeywordSearch(ctx, parameters, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			requireSameKindPage(t, got, want)
			whole, _ := (searchParameters{}).bm25Read(searchBM25Wide)
			ranWhole := slices.ContainsFunc(w.trace.recorded()[mark:], func(e statementTraceEvent) bool { return !e.ended && e.sql == whole })
			if ranWhole != (free < 3) {
				t.Fatalf("free=%d whole statement=%t", free, ranWhole)
			}
			if got := limited.Pool.Stat().AcquiredConns(); got != int32(len(held)) {
				t.Errorf("%d connections retained, want %d", got, len(held))
			}
			if w.served.keywordHelpersHeld.Load() != 0 {
				t.Fatal("helper brake was not released")
			}
		})
	}
}

func TestKeywordHelperBrakeAdmitsExactlyOnePair(t *testing.T) {
	t.Parallel()
	w := newKindHelpersWorld(t)
	parts := searchWideKindParts(searchParameters{})
	gate := w.trace.holdStart(t, parts[1].sql)
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- serveSearch(w.handler, searchAs(kindHelpersTarget, "alice", "held")) }()
	testwait.Receive(t, "the first search's helper", gate.reached())
	if held := w.served.keywordHelpersHeld.Load(); held != 2 {
		t.Fatalf("held=%d, want 2", held)
	}
	w.search(t, "braked")
	step := w.helperStep(t, "braked")
	if *step.Helpers != (searchHelpers{}) {
		t.Fatalf("braked search asked the pool: %+v", step)
	}
	gate.release()
	if response := testwait.Receive(t, "first split search", first); response.Code != http.StatusOK {
		t.Fatalf("%d %s", response.Code, response.Body)
	}
	w.search(t, "after-release")
	if step := w.helperStep(t, "after-release"); step.Helpers.Opened != 2 {
		t.Fatalf("brake kept a pair: %+v", step)
	}
}

func TestKeywordHelperImportFailureRunsTheWholeStatement(t *testing.T) {
	t.Parallel()
	w := newKindHelpersWorld(t)
	w.served.deps.KeywordHelperConnections = 0
	want := w.search(t, "before")
	w.served.deps.KeywordHelperConnections = 2
	w.served.beforeKeywordHelperOpen = func(open string) string {
		return armsSnapshotClause.ReplaceAllString(open, "set transaction snapshot 'missing-keyword-snapshot'; ")
	}
	mark := len(w.trace.recorded())
	requireSameKindPage(t, w.search(t, "bad-import"), want)
	for _, e := range w.trace.recorded()[mark:] {
		for _, part := range searchWideKindParts(searchParameters{}) {
			if !e.ended && e.sql == part.sql {
				t.Fatal("a part ran despite an import failure")
			}
		}
	}
	if step := w.helperStep(t, "bad-import"); step.Helpers.Asked != 2 || step.Helpers.Opened != 0 {
		t.Fatalf("import failure record: %+v", step)
	}
}

func TestKeywordHelpersKeepRowsRightsAndCountAtTheExportedSnapshot(t *testing.T) {
	t.Parallel()
	w := newKindHelpersWorld(t)
	w.served.deps.KeywordHelperConnections = 0
	want := w.search(t, "before")
	w.served.deps.KeywordHelperConnections = 2
	var once sync.Once
	w.served.beforeKeywordHelperOpen = func(open string) string {
		once.Do(func() {
			if _, err := w.database.Pool.Exec(t.Context(), `update comments set deleted_at = now() where id = $1::uuid`, w.comment); err != nil {
				t.Error(err)
			}
			if _, err := w.database.Pool.Exec(t.Context(), `delete from asks where id = $1::uuid`, w.ask); err != nil {
				t.Error(err)
			}
			accessWrite(t, w.database, "hide the project after export", func(tx pgx.Tx) error {
				if _, _, err := access.SetOwner(t.Context(), tx, w.served.deps.Events, "KHLP", "bob", model.BrowserActor("alice")); err != nil {
					return err
				}
				_, _, err := access.SetVisibility(t.Context(), tx, w.served.deps.Events, "KHLP", model.ProjectPrivate, model.BrowserActor("bob"))
				return err
			})
		})
		return open
	}
	requireSameKindPage(t, w.search(t, "after-export"), want)
	if step := w.helperStep(t, "after-export"); step.Helpers.Opened != 2 {
		t.Fatalf("no split: %+v", step)
	}
	w.served.beforeKeywordHelperOpen = nil
	w.served.deps.KeywordHelperConnections = 0
	if after := w.search(t, "fresh"); after.Total == want.Total {
		t.Fatal("fixture mutation did not change the fresh count")
	}
}

func kindHelperBackends(events []statementTraceEvent) []uint32 {
	var pids []uint32
	for _, e := range events {
		if !e.ended && strings.Contains(e.sql, "set transaction snapshot ") {
			pids = append(pids, e.pid)
		}
	}
	return pids
}

func TestKeywordHelperFailureAndCancellationGiveEveryConnectionBack(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"session ended", "statement timed out", "caller cancelled"} {
		t.Run(failure, func(t *testing.T) {
			w := newKindHelpersWorld(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			parts := searchWideKindParts(searchParameters{})
			if failure == "statement timed out" {
				w.trace.boundStart(parts[1].sql, time.Second)
			}
			release := holdLock(t, w.database, "lock table search_items in access exclusive mode")
			defer release()
			mark := len(w.trace.recorded())
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answered <- serveSearch(w.handler, searchAs(kindHelpersTarget, "alice", "failed-helper").WithContext(ctx))
			}()
			pids := testwait.Until(t, "two helpers waiting on the table", func() ([]uint32, bool) {
				var waiting []uint32
				for _, pid := range kindHelperBackends(w.trace.recorded()[mark:]) {
					if _, waits := searchBackendState(t, w.database, pid); waits {
						waiting = append(waiting, pid)
					}
				}
				return waiting, len(waiting) == 2
			})
			switch failure {
			case "session ended":
				var ended bool
				if err := w.database.Pool.QueryRow(t.Context(), "select pg_terminate_backend($1)", pids[0]).Scan(&ended); err != nil || !ended {
					t.Fatalf("end helper: %t %v", ended, err)
				}
			case "caller cancelled":
				cancel()
			}
			response := testwait.Receive(t, "failed search while the table is still locked", answered)
			if failure == "session ended" && response.Code != http.StatusInternalServerError {
				t.Errorf("ended helper: %d %s", response.Code, response.Body)
			}
			if failure == "statement timed out" && (response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "SEARCH_TIMEOUT")) {
				t.Errorf("timed out helper: %d %s", response.Code, response.Body)
			}
			if response.Code == http.StatusOK {
				t.Fatal("failed helper returned a partial successful list")
			}
			if held := w.served.keywordHelpersHeld.Load(); held != 0 {
				t.Errorf("helper brake retained %d connections", held)
			}
			testwait.Until(t, "all search connections returned", func() (int32, bool) { held := w.database.Pool.Stat().AcquiredConns(); return held, held == 1 })
			release()
			if step := w.helperStep(t, "failed-helper"); step.Helpers.Opened != 2 || step.Outcome == searchOutcomeOK {
				t.Errorf("failed helper record: %+v", step)
			}
		})
	}
}

func TestKeywordReadIdleLimitCoversTheHelpersBound(t *testing.T) {
	t.Parallel()
	w := newKindHelpersWorld(t)
	ctx := withHeldViewer(t.Context(), everyProjectViewer)
	parameters := searchParameters{text: "sextant", limit: searchMaxLimit, viewer: everyProjectViewer}
	helpers := w.served.prepareSearchKindRead(ctx, parameters, time.Now().Add(time.Minute))
	defer helpers.close()
	parameters.keywordHelpers = helpers
	tx, err := w.served.beginKeywordRead(ctx, parameters, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := readBM25(ctx, tx, parameters, time.Minute); err != nil {
		t.Fatal(err)
	}
	var idle string
	if err := tx.QueryRow(ctx, "show idle_in_transaction_session_timeout").Scan(&idle); err != nil {
		t.Fatal(err)
	}
	limit, err := time.ParseDuration(idle)
	if err != nil || limit < time.Minute || limit > time.Minute+store.IdleTransactionTimeout {
		t.Fatalf("idle allowance %q (%v), want the remaining bound plus %s", idle, err, store.IdleTransactionTimeout)
	}
	if helpers.opened != 2 {
		t.Fatalf("the idle check split no search: %d helpers", helpers.opened)
	}
}
