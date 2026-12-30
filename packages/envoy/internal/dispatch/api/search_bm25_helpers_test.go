package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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
	served.meaningArmsAcquire = armsAcquireForTest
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
		gotJSON, _ := json.Marshal(got)
		wantJSON, _ := json.Marshal(want)
		t.Fatalf("rows, order or totals differ: got=%s want=%s", gotJSON, wantJSON)
	}
}

func kindPageLine(answer displaymodel.SearchResponse) string {
	answer.TookMS, answer.SearchID = 0, ""
	line, _ := json.Marshal(answer)
	return string(line)
}

type kindAcquireTrace struct {
	*statementTrace
	mu    sync.Mutex
	armed bool
	waits []time.Duration
}

func (s *kindAcquireTrace) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.armed {
		return ctx
	}
	left := time.Hour
	if deadline, set := ctx.Deadline(); set {
		left = time.Until(deadline)
	}
	s.waits = append(s.waits, left)
	return ctx
}

func (*kindAcquireTrace) TraceAcquireEnd(context.Context, *pgxpool.Pool, pgxpool.TraceAcquireEndData) {
}

func TestKeywordHelpersBothOrNoneWithAFullPool(t *testing.T) {
	t.Parallel()
	for _, free := range []int{1, 2, 3} {
		t.Run(fmt.Sprintf("%d free connections", free), func(t *testing.T) {
			w := newKindHelpersWorld(t)
			if free < 3 {
				w.served.meaningArmsAcquire = 0
			}
			w.served.deps.KeywordHelperConnections = 0
			ctx := withHeldViewer(withSearchTrace(t.Context(), newSearchTrace()), everyProjectViewer)
			parameters := searchParameters{text: "sextant", limit: searchMaxLimit, viewer: everyProjectViewer}
			want, err := w.served.runKeywordSearch(ctx, parameters, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			acquires := &kindAcquireTrace{statementTrace: w.trace}
			limited := storetest.Reopened(t, w.database, func(config *pgxpool.Config) {
				config.MaxConns, config.MinConns, config.MinIdleConns = 3, 0, 0
				config.ConnConfig.Tracer = acquires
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
			acquires.mu.Lock()
			acquires.armed = true
			acquires.mu.Unlock()
			got, err := w.served.runKeywordSearch(ctx, parameters, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			requireSameKindPage(t, got, want)
			acquires.mu.Lock()
			acquires.armed = false
			waits := slices.Clone(acquires.waits)
			acquires.mu.Unlock()
			if len(waits) != 3 || free < 3 && (waits[1] > 10*time.Millisecond || waits[2] > 10*time.Millisecond) {
				t.Fatalf("pool acquire budgets %v, want the search's connection and, with a busy pool, two helper waits of at most 10ms", waits)
			}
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
	w.trace.mu.Lock()
	delete(w.trace.starts, parts[1].sql)
	w.trace.mu.Unlock()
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
	for _, failed := range []int{1, 2} {
		t.Run(fmt.Sprintf("%d failed imports", failed), func(t *testing.T) {
			var imports atomic.Int32
			w.served.beforeKeywordHelperOpen = func(open string) string {
				if imports.Add(1) <= int32(failed) {
					return armsSnapshotClause.ReplaceAllString(open, "set transaction snapshot 'missing-keyword-snapshot'; ")
				}
				return open
			}
			client := fmt.Sprintf("bad-import-%d", failed)
			mark := len(w.trace.recorded())
			requireSameKindPage(t, w.search(t, client), want)
			for _, e := range w.trace.recorded()[mark:] {
				for _, part := range searchWideKindParts(searchParameters{}) {
					if !e.ended && e.sql == part.sql {
						t.Fatal("a part ran despite an import failure")
					}
				}
			}
			if step := w.helperStep(t, client); step.Helpers.Asked != 2 || step.Helpers.Opened != 2-failed {
				t.Fatalf("import failure record: %+v", step)
			}
			if held := w.database.Pool.Stat().AcquiredConns(); held != 0 {
				t.Fatalf("%d connections retained after an import failure", held)
			}
		})
	}
	w.served.beforeKeywordHelperOpen = nil
}

func TestKeywordHelpersKeepRowsRightsAndCountAtTheExportedSnapshot(t *testing.T) {
	t.Parallel()
	w := newKindHelpersWorld(t)
	ctx := withSearchTrace(withRequestViewer(t.Context(), model.BrowserActor("alice")), newSearchTrace())
	p := searchParameters{text: "sextant", limit: searchMaxLimit, viewer: everyProjectViewer}
	w.served.deps.KeywordHelperConnections = 0
	want, err := w.served.runKeywordSearch(ctx, p, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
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
	trace := newSearchTrace()
	ctx = withSearchTrace(withRequestViewer(t.Context(), model.BrowserActor("alice")), trace)
	got, err := w.served.runKeywordSearch(ctx, p, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	if got.Total != want.Total || got.TotalCapped != want.TotalCapped || got.Reachable != want.Reachable {
		t.Fatalf("snapshot totals differ: got=%s want=%s", gotJSON, wantJSON)
	}
	for _, kind := range searchIndexedKinds {
		var gotKind, wantKind []displaymodel.SearchResult
		for _, result := range got.Results {
			if result.Kind == kind {
				result.Rank = 0
				gotKind = append(gotKind, result)
			}
		}
		for _, result := range want.Results {
			if result.Kind == kind {
				result.Rank = 0
				wantKind = append(wantKind, result)
			}
		}
		if !reflect.DeepEqual(gotKind, wantKind) {
			t.Fatalf("snapshot %s membership, rights or within-kind order differs: got=%s want=%s", kind, gotJSON, wantJSON)
		}
	}
	at := slices.IndexFunc(trace.steps, func(step searchStep) bool { return step.Name == "bm25_helpers" })
	if at < 0 || trace.steps[at].Helpers.Opened != 2 {
		t.Fatalf("no split: %+v", trace.steps)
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

type kindCancellationTrace struct {
	*statementTrace
	parts []searchKindPart
	calls chan context.Context
}

func (s *kindCancellationTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if slices.ContainsFunc(s.parts, func(part searchKindPart) bool { return part.sql == data.SQL }) {
		s.calls <- ctx
	}
	return s.statementTrace.TraceQueryStart(ctx, conn, data)
}

func TestKeywordHelperFailureAndCancellationGiveEveryConnectionBack(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"session ended", "statement timed out", "caller cancelled"} {
		t.Run(failure, func(t *testing.T) {
			w := newKindHelpersWorld(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			parts := searchWideKindParts(searchParameters{})
			queries := &kindCancellationTrace{statementTrace: w.trace, parts: parts, calls: make(chan context.Context, 3)}
			w.served.deps.Store = storetest.Reopened(t, w.database, func(config *pgxpool.Config) {
				config.ConnConfig.Tracer = queries
			})
			warmKindHelpers(t, w.served.deps.Store)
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
				for range 3 {
					query := testwait.Receive(t, "the context sent to a keyword part", queries.calls)
					if query.Err() != context.Canceled {
						t.Errorf("keyword part did not inherit caller cancellation: %v", query.Err())
						release()
					}
				}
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
			testwait.Until(t, "all search connections returned", func() (int32, bool) {
				held := w.served.deps.Store.Pool.Stat().AcquiredConns()
				return held, held == 0
			})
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

func TestKeywordHelpersKeepIdleConnectionsWhileAnotherPartRuns(t *testing.T) {
	t.Parallel()
	w := newKindHelpersWorld(t)
	w.served.deps.Store = withShortIdleBound(t, w.database, w.trace)
	warmKindHelpers(t, w.served.deps.Store)
	parts := searchWideKindParts(searchParameters{})
	gate := w.trace.holdStart(t, parts[1].sql)
	ctx := withHeldViewer(t.Context(), everyProjectViewer)
	answered := make(chan error, 1)
	mark := len(w.trace.recorded())
	go func() {
		_, err := w.served.runKeywordSearch(ctx, searchParameters{text: "sextant", limit: searchMaxLimit, viewer: everyProjectViewer}, time.Minute)
		answered <- err
	}()
	testwait.Receive(t, "the held helper's part", gate.reached())
	own := testwait.UntilBeforeAnswer(t, "the search's own part", "keyword search", answered, func() (uint32, bool) {
		for _, event := range w.trace.recorded()[mark:] {
			if !event.ended && event.sql == parts[0].sql {
				return event.pid, true
			}
		}
		return 0, false
	})
	for _, pid := range []uint32{own, gate.firstBackend()} {
		var survived bool
		testwait.UntilBeforeAnswer(t, "an idle session past its ordinary limit", "keyword search", answered, func() (bool, bool) {
			var there, longIdle bool
			err := w.database.Pool.QueryRow(t.Context(), `select exists(select from pg_stat_activity where pid = $1 and datname = current_database()),
				exists(select from pg_stat_activity where pid = $1 and datname = current_database() and state = 'idle in transaction'
				and clock_timestamp() - state_change > interval '1 second')`, int64(pid)).Scan(&there, &longIdle)
			if err != nil {
				t.Fatal(err)
			}
			survived = there
			return there, !there || longIdle
		})
		if !survived {
			t.Errorf("backend %d ended while another keyword part ran", pid)
		}
	}
	testwait.Until(t, "the finished helper's connection returned", func() (int32, bool) {
		held := w.served.deps.Store.Pool.Stat().AcquiredConns()
		return held, held == 2
	})
	gate.release()
	if err := testwait.Receive(t, "the idle-safe keyword search", answered); err != nil {
		t.Fatal(err)
	}
}
