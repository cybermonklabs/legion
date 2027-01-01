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
	"testing/synctest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type armsWorld struct {
	*vectorArmWorld
	mu   sync.Mutex
	last string
}

const armsAcquireForTest = 10 * time.Second

func newArmsWorld(t *testing.T, project string, options testserver.TestServerOptions) *armsWorld {
	t.Helper()
	w := &armsWorld{vectorArmWorld: newVectorArmWorldWith(t, project, options)}
	w.served.MeaningArmsAcquire = armsAcquireForTest
	(*api.ServerSearchScannedForTest(w.served)) = func(response displaymodel.SearchResponse) {
		encoded, err := json.Marshal(response)
		if err != nil {
			encoded = []byte("unencodable: " + err.Error())
		}
		w.mu.Lock()
		w.last = string(encoded)
		w.mu.Unlock()
	}
	return w
}

func (w *armsWorld) search(t *testing.T, target string) string {
	t.Helper()
	api.ServerDetachedForTest(w.served).Wait()
	w.mu.Lock()
	w.last = ""
	w.mu.Unlock()
	response := apitest.ServeSearch(w.handler, apitest.SearchAs(target, "alice", ""))
	if response.Code != http.StatusOK {
		t.Fatalf("%s answered %d %s", target, response.Code, response.Body.String())
	}
	api.ServerDetachedForTest(w.served).Wait()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.last == "" {
		t.Fatalf("%s scanned no meaning answer", target)
	}
	return w.last
}

func (w *armsWorld) inline(t *testing.T, target string) string {
	t.Helper()
	w.served.MeaningArmsInline = true
	defer func() { w.served.MeaningArmsInline = false }()
	return w.search(t, target)
}

func (w *armsWorld) warmPool(t *testing.T) {
	t.Helper()
	pool := (*api.ServerDepsForTest(w.served)).Store.Pool
	for range 2 {
		open, err := pool.Snapshot(context.Background())
		if err != nil {
			t.Fatalf("open two connections of the server's pool: %v", err)
		}
		defer func() { _ = open.Rollback(context.Background()) }()
	}
}

func (w *armsWorld) beside(t *testing.T, target string) string {
	t.Helper()
	w.warmPool(t)
	w.served.MeaningConn0OffShared = true
	defer func() { w.served.MeaningConn0OffShared = false }()
	return w.search(t, target)
}

func (w *armsWorld) growProject(t *testing.T, project string, comments int) {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, w.handler, project, "Chart the reef", "The reef survey.")
	for n := range comments {
		id := apitest.DecodeBody[model.Comment](t, apitest.AsOfWrite(t, w.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
			map[string]any{"body": fmt.Sprintf("Sounding %d off the reef.", n)}, "alice")).ID
		apitest.EmbedWindowsAs(t, w.database, w.embedder, "comment_block", "comment/"+id, apitest.AngledVector(0.5+float64(n%40)/100, 6+n))
	}
	apitest.ProcessAllPending(t, w.database, w.embedder)
}

func armsTarget(route string, query url.Values) string {
	return route + "?" + query.Encode()
}

// A search whose helpers serve its meaning queue answers the rows conn 0 answers serving it alone,
// in the same order, for a spread of searches: a small project, read exactly; a large one, whose
// comments the arm walks through the partition's graph; one narrowed by an author (the joined
// form); both projects named (a search of several projects, every project there is); a search
// naming no project; and a search of documents alone and one of comments alone. Each runs twice, with two sets of words: once with conn 0 held off the
// shared queue, and once with conn 0 alone
// (server.meaningArmsInline), the reference; the two answers, as runMeaningSearch scanned them,
// must be equal. The world's comment and document share no word with the first words, so only the
// arms find them, and a search that reads the small project must answer the one its set ranks
// (finds).
//
// The control is the same comparison once the small project's comment has lost its copies: the
// answer with the helpers must now differ from the reference read before, so the comparison sees
// one row of the arms' answer.
func TestAQueueOnItsHelpersAnswersConn0sRows(t *testing.T) {
	t.Parallel()
	const small, large = "PSMA", "PLAR"
	w := newArmsWorld(t, small, testserver.TestServerOptions{MeaningVectorExactWindows: 20})
	w.growProject(t, large, 25)
	w.embedder.Vectors["reef sounding"] = apitest.AngledVector(0.7, 6)
	graphs(t, w.database)
	searchkit.NewMeaningVectorResidency().Prewarm(context.Background(), w.database, time.Minute)
	if resident := residentProjects(t, w.database); !slices.Contains(resident, large) {
		t.Fatalf("the prewarm records %v resident, want %s among them, so its comment arm walks", resident, large)
	}
	v1 := func(query url.Values) string { return armsTarget("/api/v1/search/results", query) }
	v2 := func(query url.Values) string { return armsTarget("/api/v2/search-results", query) }
	var reference string
	for _, words := range []string{searchAtCutQuery, "reef sounding"} {
		for _, row := range []struct {
			name, target string
			finds        string
		}{
			{"a small project, read exactly", v1(url.Values{"q": {words}, "project": {small}}), w.comment},
			{"a large project, walked", v1(url.Values{"q": {words}, "project": {large}}), ""},
			{"a large project narrowed by an author", v1(url.Values{"q": {words}, "project": {large}, "author": {"alice"}}), ""},
			{"every project, named", v2(url.Values{"q": {words}, "project": {small, large}}), w.comment},
			{"no project", v1(url.Values{"q": {words}}), w.comment},
			{"documents alone, a small project", v1(url.Values{"q": {words}, "project": {small}, "kind": {"document"}}), w.document},
			{"comments alone, a small project", v1(url.Values{"q": {words}, "project": {small}, "kind": {"comment"}}), w.comment},
		} {
			t.Run(words+": "+row.name, func(t *testing.T) {
				beside, inline := w.beside(t, row.target), w.inline(t, row.target)
				if beside != inline {
					t.Errorf("%s answered with its helpers:\n%s\nand with conn 0 alone:\n%s", row.target, beside, inline)
				}
				if row.finds != "" && words == searchAtCutQuery && !strings.Contains(inline, row.finds) {
					t.Errorf("%s answered %s, without %s, which only the arms find, so the comparison holds no arm's row", row.target, inline, row.finds)
				}
			})
		}
		if words == searchAtCutQuery {
			reference = w.inline(t, v1(url.Values{"q": {words}, "project": {small}}))
		}
	}
	t.Run("the control: the comment's copies deleted", func(t *testing.T) {
		apitest.SeedExec(t, w.database, "delete the comment's copies", `delete from meaning_vectors where owner_id = $1`, w.comment)
		target := v1(url.Values{"q": {searchAtCutQuery}, "project": {small}})
		if beside := w.beside(t, target); beside == reference {
			t.Errorf("with the comment's copies deleted %s answered with its helpers what it answered with them, so the comparison sees no arm's row:\n%s", target, beside)
		}
	})
}

// A hide committed after the search exported its snapshot and before a helper's transaction began
// changes no item: the helper imports the snapshot the keyword read and the page read, so the
// answer is the one the search answered just before the hide. The hide deletes the copies of the
// world's document, which only the arms find, and commits in the helper's goroutine once it holds
// its connection (beforeMeaningArmsOpen); conn 0 is held off the shared queue, so the helper runs
// the document's items. The one search run after the hide no longer answers the document, so the
// race was hit.
//
// The control is the same search with the helper importing a snapshot exported after the hide: it
// misses the document the page statement's snapshot still holds, and its answer differs from the
// answer before the hide.
func TestAHideBetweenTheExportAndAHelperChangesNoItem(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		imports bool
	}{
		{"the helper imports the snapshot", true},
		{"the control: the helper imports a snapshot exported after the hide", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newArmsWorld(t, "PRAC", testserver.TestServerOptions{})
			target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PRAC"}})
			before := w.inline(t, target)
			if !strings.Contains(before, w.document) {
				t.Fatalf("before the hide %s answered %s, without the document %s, so the hide changes nothing", target, before, w.document)
			}
			var hides int
			w.served.BeforeMeaningArmsOpen = func(snapshot, settings string) (string, string) {
				hides++
				if _, err := w.database.Pool.Exec(context.Background(),
					`delete from meaning_vectors where project_key = 'PRAC' and kind = 'document_block' and owner_id = $1`, w.document); err != nil {
					t.Errorf("hide the document's copies: %v", err)
				}
				if !row.imports {
					return exportedSnapshot(t, w.database), settings
				}
				return snapshot, settings
			}
			beside := w.beside(t, target)
			w.served.BeforeMeaningArmsOpen = nil
			if hides != 1 {
				t.Fatalf("the hide ran %d times, want once", hides)
			}
			if after := w.inline(t, target); after == before {
				t.Fatalf("after the hide conn 0 alone answered what it answered before it, so the hide did not change the answer:\n%s", after)
			}
			if row.imports && beside != before {
				t.Errorf("with the hide committed between the export and the helper the search answered:\n%s\nwhere conn 0 alone on the same data answered:\n%s", beside, before)
			}
			if !row.imports && beside == before {
				t.Errorf("control: with the helper on a snapshot from after the hide the search answered what conn 0 alone answered before the hide, so this test cannot see the race:\n%s", beside)
			}
		})
	}
}

func exportedSnapshot(t *testing.T, database *store.Store) (snapshot string) {
	t.Helper()
	exporter, err := database.Pool.Snapshot(context.Background())
	if err != nil {
		t.Errorf("open a transaction to export its snapshot: %v", err)
		return ""
	}
	testcleanup.Add(t, func() { _ = exporter.Rollback(context.Background()) })
	if err := exporter.QueryRow(context.Background(), searchkit.MeaningArmsExportSQLForTest).Scan(&snapshot); err != nil {
		t.Errorf("export a snapshot: %v", err)
	}
	return snapshot
}

func (w *armsWorld) holdPool(t *testing.T) func() {
	t.Helper()
	pool := (*api.ServerDepsForTest(w.served)).Store.Pool
	held := make([]*pgxpool.Conn, 0, pool.Config().MaxConns)
	release := func() {
		for _, conn := range held {
			conn.Release()
		}
		held = held[:0]
	}
	testcleanup.Add(t, release)
	for range pool.Config().MaxConns - 1 {
		conn, err := pool.Acquire(context.Background())
		if err != nil {
			t.Fatalf("hold a connection of the server's pool: %v", err)
		}
		held = append(held, conn)
	}
	return release
}

// A search whose helpers cannot have a connection, the server's pool held but for the one its
// meaning transaction takes, waits meaningArmsAcquireWait for each in the helper's goroutine and
// serves its queue on conn 0 alone: it answers 200 and the rows of conn 0 alone.
func TestASearchWithNoHelperConnectionServesItsQueueAlone(t *testing.T) {
	t.Parallel()
	w := newArmsWorld(t, "PNOC", testserver.TestServerOptions{})
	target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PNOC"}})
	reference := w.inline(t, target)
	release := w.holdPool(t)
	w.served.MeaningArmsAcquire = 0
	answer := w.search(t, target)
	w.served.MeaningArmsAcquire = armsAcquireForTest
	release()
	if answer != reference {
		t.Errorf("with no helper connection the search answered:\n%s\nwhere conn 0 alone answered:\n%s", answer, reference)
	}
}

// A search whose snapshot's export fails begins its meaning transaction again and serves its queue
// on conn 0 alone: it answers 200 and the rows of conn 0 alone. The failure is a call of a function
// that does not exist in place of pg_export_snapshot (server.meaningArmsExport). The control shows
// the failure is one a search must begin again after: the same statement in a transaction leaves it
// aborted, so the transaction's next statement fails with SQLSTATE 25P02.
func TestASearchWhoseExportFailsServesItsQueueAlone(t *testing.T) {
	t.Parallel()
	const failing = "select pg_export_snapshot_missing()"
	w := newArmsWorld(t, "PEXP", testserver.TestServerOptions{})
	target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PEXP"}})
	reference := w.inline(t, target)
	w.served.MeaningArmsExport = failing
	answer := w.search(t, target)
	w.served.MeaningArmsExport = ""
	if answer != reference {
		t.Errorf("with its export failing the search answered:\n%s\nwhere conn 0 alone answered:\n%s", answer, reference)
	}
	t.Run("the control: the failed export aborts its transaction", func(t *testing.T) {
		ctx := context.Background()
		tx, err := w.database.Pool.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, failing); err == nil {
			t.Fatalf("%s ran, so it fails nothing", failing)
		}
		if _, err := tx.Exec(ctx, "select 1"); !store.ReadSQLState(err).Is(pgerrcode.InFailedSQLTransaction) {
			t.Errorf("after the failed export the transaction's next statement answered %v, want SQLSTATE 25P02", err)
		}
	})
}

// stop cancels each helper still running and returns only once each has ended: no item of a
// search outlives it. The helper here is a goroutine the test starts by hand, which ends once its
// context is cancelled and the test lets it go. The control is the same check of a stop that cancels
// and does not wait, which returns before the helper ends.
func TestMeaningQueueStopWaitsForItsHelpers(t *testing.T) {
	t.Parallel()
	waits := func(stop func(*searchkit.MeaningQueueForTest)) (waited bool, err error) {
		synctest.Test(t, func(t *testing.T) {
			q := &searchkit.MeaningQueueForTest{}
			(*searchkit.MeaningQueueChangedForTest(q)) = sync.NewCond(searchkit.MeaningQueueMuForTest(q))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			(*searchkit.MeaningQueueCancelsForTest(q)) = []context.CancelFunc{cancel}
			done, returned := make(chan struct{}), make(chan struct{})
			searchkit.MeaningQueueWaitForTest(q).Go(func() {
				<-ctx.Done()
				<-done
			})
			go func() { stop(q); close(returned) }()
			synctest.Wait()
			if ctx.Err() == nil {
				close(done)
				err = errors.New("stop did not cancel the helper")
				return
			}
			select {
			case <-returned:
			default:
				waited = true
			}
			close(done)
			synctest.Wait()
			select {
			case <-returned:
			default:
				err = errors.New("stop did not return once the helper ended")
			}
		})
		return waited, err
	}
	if waited, err := waits(searchkit.MeaningQueueStopForTest); !waited || err != nil {
		t.Errorf("stop waited for the helper %t (%v), want it to return only once the helper ended", waited, err)
	}
	if waited, _ := waits(func(q *searchkit.MeaningQueueForTest) {
		for _, cancel := range *searchkit.MeaningQueueCancelsForTest(q) {
			cancel()
		}
	}); waited {
		t.Error("control: a stop that only cancels waited for the helper, so this check cannot see a stop that does not wait")
	}
}

type refusingMeaningTx struct {
	pgx.Tx
	err error
}

func (c refusingMeaningTx) Begin(context.Context) (pgx.Tx, error) { return nil, c.err }

func (c refusingMeaningTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, c.err
}

func (c refusingMeaningTx) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, c.err
}

func (c refusingMeaningTx) QueryRow(context.Context, string, ...any) pgx.Row {
	return apitest.ErrorRow{Err: c.err}
}

func (c refusingMeaningTx) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults {
	return apitest.ErrorBatch{Err: c.err}
}

func testColdBudgetDropRecordsTheFullCountAndABoundedSample(t *testing.T) {
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.SeedExec(t, database, "the dropped items' projects", `insert into projects (key, name, default_assignee)
		select 'DROP' || lpad(n::text, 6, '0'), 'Dropped ' || n, 'alice' from generate_series(0, 12) n`)
	fake := clocktest.New(time.Now())
	parameters := searchkit.SearchParameters{Text: "cold queue", Limit: searchkit.SearchDefaultLimit, Clock: fake, Viewer: apitest.EveryProjectViewer}
	q := searchkit.ServerNewMeaningQueueForTest(served.Server, parameters, []*searchkit.MeaningVectorArmKindForTest{searchkit.MeaningVectorIssueArmForTest, searchkit.MeaningVectorAskArmForTest, searchkit.MeaningVectorMessageArmForTest},
		nil, fake.Now().Add(time.Minute), "", nil)
	(*searchkit.MeaningQueueColdSpentForTest(q)) = searchkit.MeaningColdBudgetForTest
	refusing := refusingMeaningTx{err: errors.New("the item was sent, want it dropped")}
	var dropped [][2]string
	for index := range 13 {
		arm := searchkit.MeaningQueueArmsFieldForTest(q)[index%len(searchkit.MeaningQueueArmsFieldForTest(q))]
		project := fmt.Sprintf("DROP%06d", index)
		dropped = append(dropped, [2]string{searchkit.MeaningVectorArmKindKindForTest(arm), project})
		item := searchkit.NewMeaningItemForTest(searchkit.MeaningItemFieldsForTest{Kind: searchkit.MeaningWalkItemForTest, Arm: arm, Project: project, Cold: true})
		answer, err := searchkit.MeaningQueueRunItemForTest(q, t.Context(), refusing, searchkit.NewMeaningConnStateForTest(core.MeaningConnStateFieldsForTest{Role: searchkit.MeaningConn0ForTest}), item)
		(*searchkit.MeaningQueueRunningForTest(q))++
		if stop := searchkit.MeaningQueueSettleForTest(q, t.Context(), searchkit.MeaningConn0ForTest, item, answer, err); stop {
			t.Fatalf("dropping cold item %v ended the queue: %v", dropped[index], err)
		}
	}
	trace := searchkit.NewSearchTrace()
	searchkit.SearchTraceTakeForTest(trace, directSearchOrigin(), parameters)
	searchkit.MeaningQueueRecordColdDropsForTest(q, trace)
	searchkit.SearchTraceNoteDegradedForTest(trace, "meaning_partial", "graph_cold")
	searchkit.SearchTraceSettleForTest(trace, t.Context(), displaymodel.SearchResponse{Degraded: "meaning_partial"}, nil)
	api.ServerStoreSearchRecordForTest(served, t.Context(), trace)
	api.ServerDetachedForTest(served).Wait()
	record := searchRecordThroughAPI(t, handler, searchkit.SearchTraceIdForTest(trace))
	at := slices.IndexFunc(record.Steps, func(step searchkit.SearchStep) bool { return step.Name == searchkit.SearchStepColdDroppedForTest })
	if at < 0 || record.Steps[at].Dropped == nil {
		t.Fatalf("the record contains no cold-budget drops: %+v", record.Steps)
	}
	if outcome := record.Steps[at].Outcome; outcome != core.SearchOutcomeTimedOut {
		t.Errorf("the cold-budget drops have the outcome %q, want %s", outcome, core.SearchOutcomeTimedOut)
	}
	got := record.Steps[at].Dropped
	if got.Count != 13 || len(got.Sample) != 10 {
		t.Fatalf("the record counts %d dropped items and samples %d, want 13 and 10", got.Count, len(got.Sample))
	}
	seen := map[[2]string]bool{}
	for _, pair := range got.Sample {
		if !slices.Contains(dropped, pair) || seen[pair] {
			t.Errorf("the record samples %v, which was not dropped or repeats another sample", pair)
		}
		seen[pair] = true
	}
	stored := oneSearchRecord(t, database, "id = $1::uuid", searchkit.SearchTraceIdForTest(trace))
	if len(stored.ResultIDs) != 0 {
		t.Errorf("a queue of dropped slices recorded results %v, want none", stored.ResultIDs)
	}
}

const (
	armsFailOnOpen   = "; set local search_path = pg_catalog"
	armsSleepOnOpen  = "; select pg_sleep(60)"
	armsBoundForTest = 2 * time.Second
)

func armsDegraded(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	var answer struct {
		Degraded string `json:"degraded"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &answer)
	return answer.Degraded
}

// Items that fail on a helper for a reason other than the search's bound or a lock wait go to conn
// 0, which runs them again: the search answers the rows of conn 0 alone (armsFailOnOpen). The
// reference holds the comment and the document only the arms find, so a fallback that answered the
// page over arms with no rows would differ from it.
func TestItemsAHelperFailsRunOnConn0(t *testing.T) {
	t.Parallel()
	w := newArmsWorld(t, "PFAI", testserver.TestServerOptions{})
	target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PFAI"}})
	reference := w.inline(t, target)
	if !strings.Contains(reference, w.document) || !strings.Contains(reference, w.comment) {
		t.Fatalf("control: conn 0 alone answered %s, without the comment %s and the document %s only the arms find", reference, w.comment, w.document)
	}
	var opened atomic.Int64
	w.served.BeforeMeaningArmsOpen = func(snapshot, settings string) (string, string) {
		opened.Add(1)
		return snapshot, settings + armsFailOnOpen
	}
	w.warmPool(t)
	answer := w.search(t, target)
	w.served.BeforeMeaningArmsOpen = nil
	if opened.Load() == 0 {
		t.Error("the search opened no helper, so no item failed on one")
	}
	if answer != reference {
		t.Errorf("with its helper failing the search answered:\n%s\nwhere conn 0 alone answered:\n%s", answer, reference)
	}
}

// A search whose helper Postgres ends at the search's bound ends at that bound: its items end
// there too, since each runs under what is left of the one deadline, and its keyword fallback
// answers, marked meaning_timeout, or it answers 503 SEARCH_TIMEOUT where that finds nothing. The
// helper is held in its opening statement past the bound (armsSleepOnOpen), which ends search
// statements at armsBoundForTest, and conn 0 waits for it to open or stay out before it reads the
// reach.
func TestAHelperEndedAtTheBoundEndsTheSearchThere(t *testing.T) {
	t.Parallel()
	w := newArmsWorld(t, "PBND", testserver.TestServerOptions{})
	target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PBND"}})
	api.ServerDetachedForTest(w.served).Wait()
	testserver.EndSearchStatementsAt(t, w.served, armsBoundForTest)
	w.served.BeforeMeaningArmsOpen = func(snapshot, settings string) (string, string) { return snapshot, settings + armsSleepOnOpen }
	w.warmPool(t)
	started := time.Now()
	response := apitest.ServeSearch(w.handler, apitest.SearchAs(target, "alice", ""))
	took := time.Since(started)
	api.ServerDetachedForTest(w.served).Wait()
	timedOut := response.Code == http.StatusServiceUnavailable && apitest.GateRefusalOf(response).Code == apicode.SearchTimeout.V1Name()
	fellBack := response.Code == http.StatusOK && armsDegraded(t, response) == contracts.SearchDegradedMeaningTimeout
	if !timedOut && !fellBack {
		t.Errorf("with its helper ended at the bound the search answered %d %.200s, want the keyword fallback or 503 SEARCH_TIMEOUT",
			response.Code, response.Body.String())
	}
	if took >= 2*armsBoundForTest {
		t.Errorf("with its helper ended at the bound the search answered in %s, want within the bound %s and the keyword fallback, under twice the bound", took.Round(time.Millisecond), armsBoundForTest)
	}
}

// Each item ends at the search's bound even where time passed between a helper's opening settings
// and its statements: each batch sets its statement_timeout from what is left of the one deadline
// when it starts (meaningQueue.runItem), not from what was left when the opening's settings were
// written. Here the helper's opening ends with a pause of 1.8 s after its settings (pg_sleep,
// appended by beforeMeaningArmsOpen with its lock wait turned off), and its lock batch waits on
// embeddings, locked: it ends at the 2 s bound, and the search answers within the bound, the keyword
// fallback and a margin. Without the reset the batch ran a full bound after the pause and the search
// answered past the limit: that build, run as a mutant, is this test's control.
func TestAnItemEndsAtTheSearchsBoundAfterAPause(t *testing.T) {
	t.Parallel()
	const pause = "1.8"
	w := newArmsWorld(t, "PRBD", testserver.TestServerOptions{})
	target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PRBD"}})
	api.ServerDetachedForTest(w.served).Wait()
	testserver.EndSearchStatementsAt(t, w.served, armsBoundForTest)
	w.served.BeforeMeaningArmsOpen = func(snapshot, settings string) (string, string) {
		return snapshot, settings + "; set local lock_timeout = 0; select pg_sleep(" + pause + ")"
	}
	release := apitest.HoldMeaningStatements(t, w.database)
	defer release()
	w.warmPool(t)
	started := time.Now()
	response := apitest.ServeSearch(w.handler, apitest.SearchAs(target, "alice", ""))
	took := time.Since(started)
	release()
	api.ServerDetachedForTest(w.served).Wait()
	if limit := armsBoundForTest + searchkit.ServerSearchFallbackAllowanceForTest(w.served.Server) + armsBoundForTest/4; took >= limit {
		t.Errorf("the search answered %d in %s, want under %s: each item should end at the search's bound %s",
			response.Code, took.Round(time.Millisecond), limit, armsBoundForTest)
	}
}

// A search whose items read embeddings while a write holds it locked answers within its bound and
// the keyword fallback: its helper gives up its lock wait (meaningArmsLockWait), conn 0 waits to
// the bound, and the fallback answers, or the search answers 503 SEARCH_TIMEOUT. The same search
// with conn 0 alone, which waits out one bound, is the reference row: the limit holds for it too.
func TestASearchWhoseEmbeddingsAreLockedAnswersWithinItsBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		inline bool
	}{
		{"the helpers beside the keyword read", false},
		{"the reference: conn 0 alone", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newArmsWorld(t, "PLKD", testserver.TestServerOptions{})
			target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PLKD"}})
			api.ServerDetachedForTest(w.served).Wait()
			testserver.EndSearchStatementsAt(t, w.served, armsBoundForTest)
			w.served.MeaningArmsInline = row.inline
			release := apitest.HoldMeaningStatements(t, w.database)
			defer release()
			w.warmPool(t)
			started := time.Now()
			response := apitest.ServeSearch(w.handler, apitest.SearchAs(target, "alice", ""))
			took := time.Since(started)
			release()
			api.ServerDetachedForTest(w.served).Wait()
			if limit := armsBoundForTest + searchkit.ServerSearchFallbackAllowanceForTest(w.served.Server) + armsBoundForTest/4; took >= limit {
				t.Errorf("with embeddings locked the search answered %d in %s, want under %s: the bound %s, the keyword fallback and a margin",
					response.Code, took.Round(time.Millisecond), limit, armsBoundForTest)
			}
		})
	}
}

// The embedding failure must leave no helper connection held and must still answer its keywords.
func TestASearchWhoseEmbeddingFailsAnswersByKeywordWithItsHelpersStarted(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		fails bool
	}{
		{"the embedding fails", true},
		{"the control: the embedding answers", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newArmsWorld(t, "PEMB", testserver.TestServerOptions{})
			target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PEMB"}})
			if row.fails {
				w.embedder.Err = errors.New("the embedder is down")
			}
			api.ServerDetachedForTest(w.served).Wait()
			w.warmPool(t)
			w.served.MeaningConn0OffShared = true
			response := apitest.ServeSearch(w.handler, apitest.SearchAs(target, "alice", ""))
			api.ServerDetachedForTest(w.served).Wait()
			w.served.MeaningConn0OffShared = false
			if !row.fails {
				if response.Code != http.StatusOK || armsDegraded(t, response) != "" {
					t.Errorf("control: with the embedding answering the search answered %d %s, want 200 unmarked", response.Code, response.Body.String())
				}
				return
			}
			if response.Code != http.StatusOK || armsDegraded(t, response) != contracts.SearchDegradedEmbedderUnavailable {
				t.Fatalf("with the embedding failing the search answered %d %s, want 200 marked %s", response.Code, response.Body.String(), contracts.SearchDegradedEmbedderUnavailable)
			}
			if held := (*api.ServerDepsForTest(w.served)).Store.Pool.Stat().AcquiredConns(); held != 0 {
				t.Errorf("once the search returned, %d of the pool's connections are still held, want none", held)
			}
		})
	}
}

// Neither the session that a search reads on nor its helper's is ended while it waits for the
// other for longer than Postgres lets a session sit idle in a transaction, here shortIdleBound. The
// helper holds its first item until both have sat idle for three times that, or until one of them
// is gone.
func TestASearchAndItsHelperOutliveTheirWaitForEachOther(t *testing.T) {
	t.Parallel()
	w := newArmsWorld(t, "PIDL", testserver.TestServerOptions{})
	target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PIDL"}})
	reference := w.inline(t, target)
	(*api.ServerDepsForTest(w.served)).Store = apitest.WithShortIdleBound(t, w.database, nil)
	var held, ended atomic.Bool
	w.served.BeforeMeaningItem = func(_ context.Context, seen core.MeaningItemSeenForTest) []string {
		if core.MeaningItemSeenConnForTest(&seen) == 0 || held.Swap(true) {
			return nil
		}
		both := false
		testwait.Until(t, "the search's session and its helper's to sit idle past the bound", func() (int, bool) {
			var open, idle, past int
			if err := w.database.Pool.QueryRow(t.Context(), `select count(*), count(*) filter (where state = 'idle in transaction'),
					count(*) filter (where state = 'idle in transaction' and clock_timestamp() - state_change > $1)
				from pg_stat_activity where datname = current_database() and backend_type = 'client backend'
				  and xact_start is not null and pid <> pg_backend_pid()`, 3*apitest.ShortIdleBound).Scan(&open, &idle, &past); err != nil {
				t.Errorf("read the idle sessions: %v", err)
				return 0, true
			}
			if both && open < 2 {
				ended.Store(true)
			}
			both = both || idle >= 2
			return past, past >= 2 || ended.Load()
		})
		return nil
	}
	answer := w.beside(t, target)
	if !held.Load() {
		t.Fatal("no helper ran an item, so neither session waited")
	}
	if ended.Load() {
		t.Error("Postgres ended a session of the search for sitting idle, want both to outlive the wait")
	}
	if answer != reference {
		t.Errorf("after the wait the search answered:\n%s\nwhere conn 0 alone answered:\n%s", answer, reference)
	}
}

// A cancelled statement ends one item where the item's own share of the time ran out, and the whole search where
// the search's bound ran out or its caller left.
func TestACancelledItemStatementEndsTheSearchUnlessItsOwnShareRanOut(t *testing.T) {
	t.Parallel()
	ended, end := context.WithCancel(t.Context())
	end()
	for _, row := range []struct {
		name    string
		ctx     context.Context
		timeout time.Duration
		stops   bool
	}{
		{"the item's own share ran out", t.Context(), time.Second, false},
		{"the search's bound ran out", t.Context(), 10 * time.Second, true},
		{"the caller left", ended, time.Second, true},
	} {
		q := searchkit.ServerNewMeaningQueueForTest(&core.Server{}, searchkit.SearchParameters{}, nil, nil, time.Now().Add(time.Minute), "test", nil)
		(*searchkit.MeaningQueueRunningForTest(q)) = 1
		item := searchkit.NewMeaningItemForTest(searchkit.MeaningItemFieldsForTest{
			Kind: searchkit.MeaningWalkItemForTest, Arm: searchkit.MeaningVectorIssueArmForTest, Project: "SHARE", Cold: true})
		answer := searchkit.NewMeaningItemAnswerForTest(searchkit.MeaningItemAnswerFieldsForTest{Timeout: row.timeout, Left: 10 * time.Second, RolledBack: true})
		if stops := searchkit.MeaningQueueSettleForTest(q, row.ctx, searchkit.MeaningFirstHelperForTest, item, *answer,
			&pgconn.PgError{Code: pgerrcode.QueryCanceled}); stops != row.stops {
			t.Errorf("%s: a cancelled statement ends the search %t, want %t", row.name, stops, row.stops)
		}
	}
}
