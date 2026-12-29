package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type armsWorld struct {
	*vectorArmWorld
	mu   sync.Mutex
	last string
}

const armsAcquireForTest = 10 * time.Second

func newArmsWorld(t *testing.T, project string, options testServerOptions) *armsWorld {
	t.Helper()
	w := &armsWorld{vectorArmWorld: newVectorArmWorldWith(t, project, options)}
	w.served.meaningArmsAcquire = armsAcquireForTest
	w.served.searchScanned = func(response displaymodel.SearchResponse) {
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
	w.served.detached.Wait()
	w.mu.Lock()
	w.last = ""
	w.mu.Unlock()
	response := serveSearch(w.handler, searchAs(target, "alice", ""))
	if response.Code != http.StatusOK {
		t.Fatalf("%s answered %d %s", target, response.Code, response.Body.String())
	}
	w.served.detached.Wait()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.last == "" {
		t.Fatalf("%s scanned no meaning answer", target)
	}
	return w.last
}

func (w *armsWorld) inline(t *testing.T, target string) string {
	t.Helper()
	w.served.meaningArmsInline = true
	defer func() { w.served.meaningArmsInline = false }()
	return w.search(t, target)
}

func (w *armsWorld) warmPool(t *testing.T) {
	t.Helper()
	pool := w.served.deps.Store.Pool
	first, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("open a connection of the server's pool: %v", err)
	}
	defer first.Release()
	second, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("open a second connection of the server's pool: %v", err)
	}
	second.Release()
}

func (w *armsWorld) beside(t *testing.T, target string) string {
	t.Helper()
	w.warmPool(t)
	w.served.meaningConn0OffShared = true
	defer func() { w.served.meaningConn0OffShared = false }()
	return w.search(t, target)
}

func (w *armsWorld) growProject(t *testing.T, project string, comments int) {
	t.Helper()
	issue := createInteractionIssue(t, w.handler, project, "Chart the reef", "The reef survey.")
	for n := range comments {
		id := decodeBody[model.Comment](t, asOfWrite(t, w.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
			map[string]any{"body": fmt.Sprintf("Sounding %d off the reef.", n)}, "alice")).ID
		embedWindowsAs(t, w.database, w.embedder, "comment_block", "comment/"+id, angledVector(0.5+float64(n%40)/100, 6+n))
	}
	processAllPending(t, w.database, w.embedder)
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
	w := newArmsWorld(t, small, testServerOptions{meaningVectorExactWindows: 20})
	w.growProject(t, large, 25)
	w.embedder.vectors["reef sounding"] = angledVector(0.7, 6)
	graphs(t, w.database)
	NewMeaningVectorResidency().Prewarm(context.Background(), w.database, time.Minute)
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
		seedExec(t, w.database, "delete the comment's copies", `delete from meaning_vectors where owner_id = $1`, w.comment)
		target := v1(url.Values{"q": {searchAtCutQuery}, "project": {small}})
		if beside := w.beside(t, target); beside == reference {
			t.Errorf("with the comment's copies deleted %s answered with its helpers what it answered with them, so the comparison sees no arm's row:\n%s", target, beside)
		}
	})
}

var armsSnapshotClause = regexp.MustCompile(`set transaction snapshot '[^']*'; `)

// A hide committed after the search exported its snapshot and before a helper's transaction began
// changes no item: the helper imports the snapshot the keyword read and the page read, so the
// answer is the one the search answered just before the hide. The hide deletes the copies of the
// world's document, which only the arms find, and commits in the helper's goroutine once it holds
// its connection (beforeMeaningArmsOpen); conn 0 is held off the shared queue, so the helper runs
// the document's items. The one search run after the hide no longer answers the document, so the
// race was hit.
//
// The control is the same search with the helper's transaction taking a snapshot of its own (the
// import taken out of its opening statement): it misses the document the page statement's snapshot
// still holds, and its answer differs from the answer before the hide.
func TestAHideBetweenTheExportAndAHelperChangesNoItem(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		imports bool
	}{
		{"the helper imports the snapshot", true},
		{"the control: the helper takes a snapshot of its own", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newArmsWorld(t, "PRAC", testServerOptions{})
			target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PRAC"}})
			before := w.inline(t, target)
			if !strings.Contains(before, w.document) {
				t.Fatalf("before the hide %s answered %s, without the document %s, so the hide changes nothing", target, before, w.document)
			}
			var hides int
			w.served.beforeMeaningArmsOpen = func(open string) string {
				hides++
				if _, err := w.database.Pool.Exec(context.Background(),
					`delete from meaning_vectors where project_key = 'PRAC' and kind = 'document_block' and owner_id = $1`, w.document); err != nil {
					t.Errorf("hide the document's copies: %v", err)
				}
				if !row.imports {
					return armsSnapshotClause.ReplaceAllString(open, "")
				}
				return open
			}
			beside := w.beside(t, target)
			w.served.beforeMeaningArmsOpen = nil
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
				t.Errorf("control: with the helper on a snapshot of its own the search answered what conn 0 alone answered before the hide, so this test cannot see the race:\n%s", beside)
			}
		})
	}
}

func (w *armsWorld) holdPool(t *testing.T) func() {
	t.Helper()
	pool := w.served.deps.Store.Pool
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
	w := newArmsWorld(t, "PNOC", testServerOptions{})
	target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PNOC"}})
	reference := w.inline(t, target)
	release := w.holdPool(t)
	w.served.meaningArmsAcquire = 0
	answer := w.search(t, target)
	w.served.meaningArmsAcquire = armsAcquireForTest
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
	w := newArmsWorld(t, "PEXP", testServerOptions{})
	target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PEXP"}})
	reference := w.inline(t, target)
	w.served.meaningArmsExport = failing
	answer := w.search(t, target)
	w.served.meaningArmsExport = ""
	if answer != reference {
		t.Errorf("with its export failing the search answered:\n%s\nwhere conn 0 alone answered:\n%s", answer, reference)
	}
	t.Run("the control: the failed export aborts its transaction", func(t *testing.T) {
		ctx := context.Background()
		tx, err := w.database.Pool.BeginTx(ctx, presentSearchTx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, failing); err == nil {
			t.Fatalf("%s ran, so it fails nothing", failing)
		}
		var pgErr *pgconn.PgError
		if _, err := tx.Exec(ctx, "select 1"); !errors.As(err, &pgErr) || pgErr.Code != "25P02" {
			t.Errorf("after the failed export the transaction's next statement answered %v, want SQLSTATE 25P02", err)
		}
	})
}

const armsStopWithin = 5 * searchClientConnectionCheckInterval

// stop cancels each helper still running and returns only once each has ended: no item of a
// search outlives it. The helper here is a goroutine the test starts by hand, which ends once its
// context is cancelled and the test lets it go. A stop that does not cancel within armsStopWithin
// fails the test rather than hanging it. The control is the same check of a stop that cancels and
// does not wait, which returns before the helper ends.
func TestMeaningQueueStopWaitsForItsHelpers(t *testing.T) {
	t.Parallel()
	waits := func(stop func(*meaningQueue)) (bool, error) {
		q := &meaningQueue{}
		q.changed = sync.NewCond(&q.mu)
		ctx, cancel := context.WithCancel(context.Background())
		q.cancels = []context.CancelFunc{cancel}
		cancelled, done := make(chan struct{}), make(chan struct{})
		q.wait.Add(1)
		go func() {
			defer q.wait.Done()
			<-ctx.Done()
			close(cancelled)
			<-done
		}()
		returned := make(chan struct{})
		go func() { stop(q); close(returned) }()
		select {
		case <-cancelled:
		case <-time.After(armsStopWithin):
			cancel()
			close(done)
			return false, fmt.Errorf("stop did not cancel the helper within %s", armsStopWithin)
		}
		select {
		case <-returned:
			close(done)
			return false, nil
		case <-time.After(100 * time.Millisecond):
		}
		close(done)
		select {
		case <-returned:
			return true, nil
		case <-time.After(armsStopWithin):
			return true, errors.New("stop did not return once the helper ended")
		}
	}
	if waited, err := waits((*meaningQueue).stop); !waited || err != nil {
		t.Errorf("stop waited for the helper %t (%v), want it to return only once the helper ended", waited, err)
	}
	if waited, _ := waits(func(q *meaningQueue) {
		for _, cancel := range q.cancels {
			cancel()
		}
	}); waited {
		t.Error("control: a stop that only cancels waited for the helper, so this check cannot see a stop that does not wait")
	}
}

type refusingMeaningConn struct{ err error }

func (c refusingMeaningConn) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, c.err
}

func (c refusingMeaningConn) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, c.err
}

func (c refusingMeaningConn) QueryRow(context.Context, string, ...any) pgx.Row {
	return errorRow{c.err}
}

func (c refusingMeaningConn) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults {
	return errorBatch{c.err}
}

func testColdBudgetDropRecordsTheFullCountAndABoundedSample(t *testing.T) {
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	seedExec(t, database, "the dropped items' projects", `insert into projects (key, name, default_assignee)
		select 'DROP' || lpad(n::text, 6, '0'), 'Dropped ' || n, 'alice' from generate_series(0, 12) n`)
	fake := clocktest.New(time.Now())
	parameters := searchParameters{text: "cold queue", limit: searchDefaultLimit, clock: fake, viewer: everyProjectViewer}
	q := served.newMeaningQueue(parameters, []*meaningVectorArmKind{meaningVectorIssueArm, meaningVectorAskArm, meaningVectorMessageArm},
		nil, fake.Now().Add(time.Minute), "", nil)
	q.started = fake.Now()
	fake.Advance(time.Second + time.Nanosecond)
	refusing := refusingMeaningConn{errors.New("the item was sent, want it dropped")}
	var dropped [][2]string
	for index := range 13 {
		arm := q.arms[index%len(q.arms)]
		project := fmt.Sprintf("DROP%06d", index)
		dropped = append(dropped, [2]string{arm.kind, project})
		item := &meaningItem{kind: meaningWalkItem, arm: arm, project: project, cold: true}
		answer, err := q.runItem(t.Context(), refusing, &meaningConnState{role: meaningConn0}, item)
		q.running++
		if stop := q.settle(t.Context(), meaningConn0, item, answer, err); stop {
			t.Fatalf("dropping cold item %v ended the queue: %v", dropped[index], err)
		}
	}
	trace := newSearchTrace()
	trace.take(directSearchOrigin(), parameters)
	q.recordColdDrops(trace)
	trace.noteDegraded("meaning_partial", "graph_cold")
	trace.settle(t.Context(), displaymodel.SearchResponse{Degraded: "meaning_partial"}, nil)
	served.storeSearchRecord(t.Context(), trace)
	served.detached.Wait()
	record := searchRecordThroughAPI(t, handler, trace.id)
	at := slices.IndexFunc(record.Steps, func(step searchStep) bool { return step.Name == searchStepColdDropped })
	if at < 0 || record.Steps[at].Dropped == nil {
		t.Fatalf("the record contains no cold-budget drops: %+v", record.Steps)
	}
	if outcome := record.Steps[at].Outcome; outcome != searchOutcomeTimedOut {
		t.Errorf("the cold-budget drops have the outcome %q, want %s", outcome, searchOutcomeTimedOut)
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
	stored := oneSearchRecord(t, database, "id = $1::uuid", trace.id)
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
	w := newArmsWorld(t, "PFAI", testServerOptions{})
	target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PFAI"}})
	reference := w.inline(t, target)
	if !strings.Contains(reference, w.document) || !strings.Contains(reference, w.comment) {
		t.Fatalf("control: conn 0 alone answered %s, without the comment %s and the document %s only the arms find", reference, w.comment, w.document)
	}
	w.served.beforeMeaningArmsOpen = func(open string) string { return open + armsFailOnOpen }
	w.warmPool(t)
	answer := w.search(t, target)
	w.served.beforeMeaningArmsOpen = nil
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
	w := newArmsWorld(t, "PBND", testServerOptions{})
	target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PBND"}})
	w.served.detached.Wait()
	endSearchStatementsAt(t, w.served, armsBoundForTest)
	w.served.beforeMeaningArmsOpen = func(open string) string { return open + armsSleepOnOpen }
	w.warmPool(t)
	started := time.Now()
	response := serveSearch(w.handler, searchAs(target, "alice", ""))
	took := time.Since(started)
	w.served.detached.Wait()
	timedOut := response.Code == http.StatusServiceUnavailable && strings.Contains(response.Body.String(), "SEARCH_TIMEOUT")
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
	w := newArmsWorld(t, "PRBD", testServerOptions{})
	target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PRBD"}})
	w.served.detached.Wait()
	endSearchStatementsAt(t, w.served, armsBoundForTest)
	w.served.beforeMeaningArmsOpen = func(open string) string {
		return open + "; set local lock_timeout = 0; select pg_sleep(" + pause + ")"
	}
	release := holdMeaningStatements(t, w.database)
	defer release()
	w.warmPool(t)
	started := time.Now()
	response := serveSearch(w.handler, searchAs(target, "alice", ""))
	took := time.Since(started)
	release()
	w.served.detached.Wait()
	if limit := armsBoundForTest + w.served.searchFallbackAllowance() + armsBoundForTest/4; took >= limit {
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
			w := newArmsWorld(t, "PLKD", testServerOptions{})
			target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PLKD"}})
			w.served.detached.Wait()
			endSearchStatementsAt(t, w.served, armsBoundForTest)
			w.served.meaningArmsInline = row.inline
			release := holdMeaningStatements(t, w.database)
			defer release()
			w.warmPool(t)
			started := time.Now()
			response := serveSearch(w.handler, searchAs(target, "alice", ""))
			took := time.Since(started)
			release()
			w.served.detached.Wait()
			if limit := armsBoundForTest + w.served.searchFallbackAllowance() + armsBoundForTest/4; took >= limit {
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
			w := newArmsWorld(t, "PEMB", testServerOptions{})
			target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PEMB"}})
			if row.fails {
				w.embedder.err = errors.New("the embedder is down")
			}
			w.served.detached.Wait()
			w.warmPool(t)
			w.served.meaningConn0OffShared = true
			response := serveSearch(w.handler, searchAs(target, "alice", ""))
			w.served.detached.Wait()
			w.served.meaningConn0OffShared = false
			if !row.fails {
				if response.Code != http.StatusOK || armsDegraded(t, response) != "" {
					t.Errorf("control: with the embedding answering the search answered %d %s, want 200 unmarked", response.Code, response.Body.String())
				}
				return
			}
			if response.Code != http.StatusOK || armsDegraded(t, response) != contracts.SearchDegradedEmbedderUnavailable {
				t.Fatalf("with the embedding failing the search answered %d %s, want 200 marked %s", response.Code, response.Body.String(), contracts.SearchDegradedEmbedderUnavailable)
			}
			if held := w.served.deps.Store.Pool.Stat().AcquiredConns(); held != 0 {
				t.Errorf("once the search returned, %d of the pool's connections are still held, want none", held)
			}
		})
	}
}

type idleEnds struct{ sessions atomic.Int64 }

func (e *idleEnds) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (e *idleEnds) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if store.ReadSQLState(data.Err).Is(pgerrcode.IdleInTransactionSessionTimeout) {
		e.sessions.Add(1)
	}
}

// Neither the session that a search reads on nor its helper's is ended while it waits for the
// other for longer than Postgres lets a session sit idle in a transaction, here shortIdleBound. The
// helper holds its first item until both have sat idle for three times that, or until one of them
// is gone.
func TestASearchAndItsHelperOutliveTheirWaitForEachOther(t *testing.T) {
	t.Parallel()
	w := newArmsWorld(t, "PIDL", testServerOptions{})
	target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PIDL"}})
	reference := w.inline(t, target)
	ended := &idleEnds{}
	w.served.deps.Store = withShortIdleBound(t, w.database, ended)
	var held atomic.Bool
	w.served.beforeMeaningItem = func(_ context.Context, seen meaningItemSeen) []string {
		if seen.conn == 0 || held.Swap(true) {
			return nil
		}
		both := false
		testwait.Until(t, "the search's session and its helper's to sit idle past the bound", func() (int, bool) {
			var idle, past int
			if err := w.database.Pool.QueryRow(t.Context(), `select count(*), count(*) filter (where clock_timestamp() - state_change > $1)
				from pg_stat_activity where datname = current_database() and state = 'idle in transaction'`, 3*shortIdleBound).Scan(&idle, &past); err != nil {
				t.Errorf("read the idle sessions: %v", err)
				return 0, true
			}
			gone := both && idle < 2
			both = both || idle >= 2
			return past, past >= 2 || gone
		})
		return nil
	}
	answer := w.beside(t, target)
	if !held.Load() {
		t.Fatal("no helper ran an item, so neither session waited")
	}
	if n := ended.sessions.Load(); n != 0 {
		t.Errorf("Postgres ended %d of the search's sessions for sitting idle, want none", n)
	}
	if answer != reference {
		t.Errorf("after the wait the search answered:\n%s\nwhere conn 0 alone answered:\n%s", answer, reference)
	}
}
