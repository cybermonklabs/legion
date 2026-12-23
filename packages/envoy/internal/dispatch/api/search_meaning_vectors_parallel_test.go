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
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// armsTrace records each statement the server's pool starts, a batch's statements among them, and
// the backend it starts on, in order (testServerOptions.tracer), and hands each statement sent
// alone, before pgx sends it, to the function a test set (atStart).
type armsTrace struct {
	mu    sync.Mutex
	sent  []armsTraced
	start func(conn *pgx.Conn, sql string)
}

// armsTraced is one statement armsTrace recorded.
type armsTraced struct {
	pid uint32
	sql string
}

func (r *armsTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	r.sent = append(r.sent, armsTraced{pid: conn.PgConn().PID(), sql: data.SQL})
	start := r.start
	r.mu.Unlock()
	if start != nil {
		start(conn, data.SQL)
	}
	return ctx
}

func (r *armsTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *armsTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (r *armsTrace) TraceBatchQuery(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, armsTraced{pid: conn.PgConn().PID(), sql: data.SQL})
}

func (r *armsTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// atStart sets the function each statement sent alone is handed before pgx sends it, on the
// goroutine that sends it.
func (r *armsTrace) atStart(start func(conn *pgx.Conn, sql string)) {
	r.mu.Lock()
	r.start = start
	r.mu.Unlock()
}

// mark is how many statements r has recorded.
func (r *armsTrace) mark() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.sent)
}

// since is each statement r recorded from mark on.
func (r *armsTrace) since(mark int) []armsTraced {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.sent[mark:])
}

// armsRun is how one search ran its meaning queue, read from the statements its server's pool
// started: the backends that ran an item of the queue (items, one entry per item), that ran a page
// statement binding the queue's rows (page) and that opened a helper's transaction (opened), and
// the exports it sent.
type armsRun struct {
	items, page, opened []uint32
	exports             []string
}

// armsRunOf reads sent, the statements of one search of a set armsRunSets holds, as armsRun.
func armsRunOf(sent []armsTraced) armsRun {
	var run armsRun
	for _, statement := range sent {
		switch {
		case strings.HasPrefix(statement.sql, "/* meaning "):
			run.items = append(run.items, statement.pid)
		case armsRunPages[statement.sql]:
			run.page = append(run.page, statement.pid)
		case armsSnapshotClause.MatchString(statement.sql):
			run.opened = append(run.opened, statement.pid)
		case strings.Contains(statement.sql, "pg_export_snapshot"):
			run.exports = append(run.exports, statement.sql)
		}
	}
	return run
}

// armsRunSets is the sets of kinds whose statements armsRunOf recognises: every kind, documents
// alone and comments alone, the sets the queue tests search; armsRunPages is every page statement
// of theirs that binds a queue's rows.
var armsRunSets = func() []searchKinds {
	sets := []searchKinds{0}
	for _, kind := range []string{"document", "comment"} {
		kinds, ok := parseSearchKinds([]string{kind})
		if !ok {
			panic("parseSearchKinds refused " + kind)
		}
		sets = append(sets, kinds)
	}
	return sets
}()

var armsRunPages = func() map[string]bool {
	pages := map[string]bool{}
	for _, kinds := range armsRunSets {
		statements := kinds.statements()
		for _, forms := range []*searchMeaningForms{statements.vectors, statements.bound} {
			for _, form := range forms.forms() {
				pages[*form.text] = true
			}
		}
	}
	return pages
}()

// beside is whether the search ran its page once and an item of its queue on a backend other than
// the page's: a helper served the queue.
func (r armsRun) beside() bool {
	return len(r.page) == 1 && slices.ContainsFunc(r.items, func(pid uint32) bool { return pid != r.page[0] })
}

// inline is whether the search ran its page once and every item of its queue, one at least, on the
// page's backend: conn 0 served the queue alone.
func (r armsRun) inline() bool {
	return len(r.page) == 1 && len(r.items) > 0 && !slices.ContainsFunc(r.items, func(pid uint32) bool { return pid != r.page[0] })
}

func (r armsRun) String() string {
	return fmt.Sprintf("items on backends %v, page statements on %v, helpers opened on %v, exports %q", r.items, r.page, r.opened, r.exports)
}

// armsWorld is a vectorArmWorld whose server's pool an armsTrace traces, which keeps the last
// meaning answer its server scanned (server.searchScanned) as JSON.
type armsWorld struct {
	*vectorArmWorld
	trace *armsTrace
	mu    sync.Mutex
	last  string
}

// armsAcquireForTest is how long an arms world's server's helpers wait for their connections
// (server.meaningArmsAcquire): the deployment's 5 ms kept #9339's arms off their connection on a
// loaded machine (one subtest in six runs of the identical-rows test, at a load average of 1,200 on
// 288 CPUs), and a test that reads the helpers serving must not depend on the machine.
// TestASearchWithNoHelperConnectionServesItsQueueAlone keeps the deployment's wait for its held
// pool.
const armsAcquireForTest = 10 * time.Second

// newArmsWorld is buildVectorArmWorld of project on a server of options with residency, nil for a
// server with the arms off, its pool traced, its helpers waiting armsAcquireForTest for their
// connections.
func newArmsWorld(t *testing.T, project string, options testServerOptions, residency *MeaningVectorResidency) *armsWorld {
	t.Helper()
	trace := &armsTrace{}
	options.tracer = trace
	w := &armsWorld{vectorArmWorld: buildVectorArmWorld(t, project, options, residency), trace: trace}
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

// search answers target's meaning answer as runMeaningSearch scanned it, as JSON, and how the
// search ran its meaning queue. A search that does not answer 200 or scans no meaning answer fails
// t.
func (w *armsWorld) search(t *testing.T, target string) (string, armsRun) {
	t.Helper()
	mark, answered := w.startSearch(target)
	return w.searchResult(t, target, mark, <-answered)
}

// startSearch starts target's search on a goroutine of its own, once the server's detached work
// from an earlier search is done, and answers the trace's mark before it and the channel its
// response comes on: a test whose search waits in a hook the test itself releases runs the search
// so, and reads it with searchResult.
func (w *armsWorld) startSearch(target string) (int, <-chan *httptest.ResponseRecorder) {
	w.served.detached.Wait()
	w.mu.Lock()
	w.last = ""
	w.mu.Unlock()
	mark := w.trace.mark()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- serveSearch(w.handler, searchAs(target, "alice", "")) }()
	return mark, answered
}

// searchResult is search's answer for target's response, its statements read from mark on.
func (w *armsWorld) searchResult(t *testing.T, target string, mark int, response *httptest.ResponseRecorder) (string, armsRun) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s answered %d %s", target, response.Code, response.Body.String())
	}
	w.served.detached.Wait()
	run := armsRunOf(w.trace.since(mark))
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.last == "" {
		t.Fatalf("%s scanned no meaning answer", target)
	}
	return w.last, run
}

// inline is target's answer with conn 0 serving the queue alone (server.meaningArmsInline), as a
// search whose helpers have no connection serves it: the reference. A search that does not run
// every item on conn 0 fails t.
func (w *armsWorld) inline(t *testing.T, target string) string {
	t.Helper()
	w.served.meaningArmsInline = true
	defer func() { w.served.meaningArmsInline = false }()
	answer, run := w.search(t, target)
	if !run.inline() {
		t.Fatalf("%s with conn 0 alone ran %s, want every item on the page's backend", target, run)
	}
	return answer
}

// warmPool leaves two of the server's connections idle, so the next search's helper finds its
// connection without opening one: opening one can take longer than meaningArmsAcquireWait on a
// loaded machine, and a search whose helpers find none serves its queue on conn 0 alone, as
// TestASearchWithNoHelperConnectionServesItsQueueAlone holds.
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

// beside is target's answer with conn 0 held off the shared queue while a helper holds a
// connection (server.meaningConn0OffShared), so the helpers serve every item they can: the search
// must have run an item on a helper.
func (w *armsWorld) beside(t *testing.T, target string) string {
	t.Helper()
	w.warmPool(t)
	w.served.meaningConn0OffShared = true
	defer func() { w.served.meaningConn0OffShared = false }()
	answer, run := w.search(t, target)
	if !run.beside() {
		t.Fatalf("%s ran %s, want an item on a helper and then its page statement", target, run)
	}
	return answer
}

// growProject writes, in project, an issue and comments of it, each embedded near the query at an
// angle of its own, so the project's partition holds comments copies of the comment kind.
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

// armsTarget is target with query's words and values.
func armsTarget(route string, query url.Values) string {
	return route + "?" + query.Encode()
}

// A search whose helpers serve its meaning queue answers the rows conn 0 answers serving it alone,
// in the same order, for a spread of searches: a small project, read exactly; a large one, whose
// comments the arm walks through the partition's graph; one narrowed by an author (the joined
// form); both projects named (a search of several projects, every project there is); a search
// naming no project, which also reads the comments of no project; and a search of documents alone
// and one of comments alone. Each runs twice, with two sets of words: once with conn 0 held off the
// shared queue, which must run an item on a helper (armsRun.beside), and once with conn 0 alone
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
	w := newArmsWorld(t, small, testServerOptions{meaningVectorExactWindows: 20}, NewMeaningVectorResidency())
	w.growProject(t, large, 25)
	w.embedder.vectors["reef sounding"] = angledVector(0.7, 6)
	graphs(t, w.database)
	w.residency.Prewarm(context.Background(), w.database, time.Minute)
	if resident := residentProjects(t, w.database); !slices.Contains(resident, large) {
		t.Fatalf("the prewarm records %v resident, want %s among them, so its comment arm walks", resident, large)
	}
	v1 := func(query url.Values) string { return armsTarget("/api/v1/search/results", query) }
	v2 := func(query url.Values) string { return armsTarget("/api/v2/search-results", query) }
	var reference string
	for _, words := range []string{searchAtCutQuery, "reef sounding"} {
		for _, row := range []struct {
			name, target string
			// finds is the item only the arms find that the search with the first words must
			// answer, or "" for a search that does not read the small project.
			finds string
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

// armsSnapshotClause is the clause of a helper's opening statement that imports the meaning
// transaction's snapshot (meaningQueue.openHelper).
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
			w := newArmsWorld(t, "PRAC", testServerOptions{}, NewMeaningVectorResidency())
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

// holdPool takes every connection of w's server's pool but one, held until t ends: a search that
// takes the last one for its meaning transaction finds no connection for a helper.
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
// serves its queue on conn 0 alone: it answers 200 and the rows of conn 0 alone, and runs no item
// on another backend. The held search keeps the deployment's wait (no server.meaningArmsAcquire).
// The control is the same search once the pool is let go: an item runs on a helper, so the held
// pool is what kept the queue on conn 0. The control runs again under the deployment's wait, which
// must find an idle connection and run an item on a helper in at least one of
// armsDeploymentWaitTries searches, each after the pool was left with idle connections (warmPool):
// a wait too short for an idle connection, such as 0, which puddle refuses at once, never does.
func TestASearchWithNoHelperConnectionServesItsQueueAlone(t *testing.T) {
	t.Parallel()
	const armsDeploymentWaitTries = 5
	w := newArmsWorld(t, "PNOC", testServerOptions{}, NewMeaningVectorResidency())
	target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PNOC"}})
	reference := w.inline(t, target)
	release := w.holdPool(t)
	w.served.meaningArmsAcquire = 0
	answer, run := w.search(t, target)
	w.served.meaningArmsAcquire = armsAcquireForTest
	release()
	if !run.inline() || len(run.exports) != 1 || len(run.opened) != 0 {
		t.Errorf("with no helper connection the search ran %s, want one export, no helper and every item on conn 0", run)
	}
	if answer != reference {
		t.Errorf("with no helper connection the search answered:\n%s\nwhere conn 0 alone answered:\n%s", answer, reference)
	}
	w.served.meaningConn0OffShared = true
	defer func() { w.served.meaningConn0OffShared = false }()
	w.warmPool(t)
	if _, run := w.search(t, target); !run.beside() {
		t.Errorf("control: with the pool let go the search ran %s, want an item on a helper", run)
	}
	w.served.meaningArmsAcquire = 0
	defer func() { w.served.meaningArmsAcquire = armsAcquireForTest }()
	var runs []string
	for range armsDeploymentWaitTries {
		w.warmPool(t)
		_, run := w.search(t, target)
		if run.beside() {
			return
		}
		runs = append(runs, run.String())
	}
	t.Errorf("control: under the deployment's wait of %s, with idle connections, no search of %d ran an item on a helper: %v",
		meaningArmsAcquireWait, armsDeploymentWaitTries, runs)
}

// A search whose snapshot's export fails begins its meaning transaction again and serves its queue
// on conn 0 alone: it answers 200 and the rows of conn 0 alone, and opens no helper. The failure is
// a call of a function that does not exist in place of pg_export_snapshot
// (server.meaningArmsExport). The control shows the failure is one a search must begin again after:
// the same statement in a transaction leaves it aborted, so the transaction's next statement fails
// with SQLSTATE 25P02.
func TestASearchWhoseExportFailsServesItsQueueAlone(t *testing.T) {
	t.Parallel()
	const failing = "select pg_export_snapshot_missing()"
	w := newArmsWorld(t, "PEXP", testServerOptions{}, NewMeaningVectorResidency())
	target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PEXP"}})
	reference := w.inline(t, target)
	w.served.meaningArmsExport = failing
	answer, run := w.search(t, target)
	w.served.meaningArmsExport = ""
	if !run.inline() || !slices.Equal(run.exports, []string{failing}) || len(run.opened) != 0 {
		t.Errorf("with its export failing the search ran %s, want the failing export, no helper and every item on conn 0", run)
	}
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

// armsHeldMarker names the statement the cancellation test holds a helper on.
const armsHeldMarker = "meaning helper held by the test"

// armsStopWithin is how soon a search whose meaning transaction ended must return, and how soon
// after its return the backend of its cancelled helper must have stopped: five times
// client_connection_check_interval, within which Postgres finds the connection pgx closed, and
// well inside the 15 s bound the helper runs under, which a stop that never cancelled would wait
// out.
const armsStopWithin = 5 * searchClientConnectionCheckInterval

// A search that ends while a helper runs cancels it, though its client is still there: it returns
// within armsStopWithin of the end, and within armsStopWithin of its return the helper's backend
// stops running. The helper is held on pg_sleep in its opening statement (beforeMeaningArmsOpen),
// and the search's keyword read is held at its start (armsTrace.atStart) until the test reads the
// helper running in pg_stat_activity, in the test's own database and on the backend the trace saw
// open the helper's transaction; the test then terminates the meaning transaction's backend, so the
// keyword read fails and the search ends with an error while the request's context stands
// (meaningQueue.stop). pgx closes the helper's connection, and Postgres ends its statement once it
// finds it closed, within client_connection_check_interval.
//
// The control is the same held statement on a backend of the test's own that nothing cancels:
// armsStopWithin after it began, the probe still reads it running, so the probe can see a backend
// that was not stopped.
func TestASearchThatEndsCancelsItsHelpers(t *testing.T) {
	t.Parallel()
	w := newArmsWorld(t, "PCAN", testServerOptions{}, NewMeaningVectorResidency())
	target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PCAN"}})
	held := "select pg_sleep(60) /* " + armsHeldMarker + " */"
	running := func(not uint32) (uint32, bool) {
		var pid uint32
		err := w.database.Pool.QueryRow(context.Background(), `select pid from pg_stat_activity
			where datname = current_database() and state = 'active' and pid <> pg_backend_pid() and pid <> $2
			  and query like '%' || $1 || '%' limit 1`, armsHeldMarker, not).Scan(&pid)
		return pid, err == nil
	}
	t.Run("the control: a held statement nothing cancels", func(t *testing.T) {
		own := ownConnection(t, w.database)
		var pid uint32
		if err := own.QueryRow(context.Background(), `select pg_backend_pid()`).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			_, _ = own.Exec(ctx, held)
		}()
		defer func() {
			cancel()
			<-ended
		}()
		testwait.Until(t, "the held statement to run", func() (uint32, bool) { return running(0) })
		testwait.Span(t, armsStopWithin, "an absence: a backend nothing cancels shows nothing to wait on, so the control reads it past armsStopWithin")
		if still, holds := running(0); !holds || still != pid {
			t.Errorf("control: %s after it began, with nothing to cancel it, backend %d runs the held statement %t, want it still running", armsStopWithin, pid, holds)
		}
	})
	opening := make(chan struct{})
	var once sync.Once
	w.served.beforeMeaningArmsOpen = func(open string) string {
		once.Do(func() { close(opening) })
		return open + "; " + held
	}
	// The keyword read waits at its start until the test, on its own goroutine, has read the helper
	// running and terminated the read's backend.
	readPID := make(chan uint32, 1)
	proceed := make(chan struct{})
	var released sync.Once
	release := func() { released.Do(func() { close(proceed) }) }
	defer release()
	var read sync.Once
	w.trace.atStart(func(conn *pgx.Conn, sql string) {
		if !strings.Contains(sql, "to_bm25query") {
			return
		}
		read.Do(func() {
			readPID <- conn.PgConn().PID()
			<-proceed
		})
	})
	w.warmPool(t)
	mark, answered := w.startSearch(target)
	testwait.Receive(t, "the helper to hold its connection", opening)
	own := testwait.Receive(t, "the keyword read to start", readPID)
	helper := testwait.Until(t, "the helper's backend to run the held statement", func() (uint32, bool) { return running(own) })
	seedExec(t, w.database, "terminate the meaning transaction's backend", `select pg_terminate_backend($1, 5000)`, own)
	terminatedAt := time.Now()
	release()
	response := testwait.Receive(t, "the search to answer", answered)
	answeredAt := time.Now()
	if run := armsRunOf(w.trace.since(mark)); !slices.Contains(run.opened, helper) {
		t.Fatalf("the backend running the held helper, %d, is not one the trace saw open a helper's transaction: %s", helper, run)
	}
	if response.Code == http.StatusOK {
		t.Fatalf("with its meaning transaction's backend terminated the search answered 200 %s", response.Body.String())
	}
	if took := answeredAt.Sub(terminatedAt); took > armsStopWithin {
		t.Errorf("the search answered %d %s after its meaning transaction's backend was terminated, want within %s: its helper's bound is %s",
			response.Code, took.Round(time.Millisecond), armsStopWithin, searchStatementBound)
	}
	testwait.Until(t, "the cancelled helper's backend to stop running its statement", func() (bool, bool) {
		_, holds := running(own)
		return true, !holds
	})
	if late := time.Since(answeredAt); late > armsStopWithin {
		t.Errorf("%s after the search answered %d, backend %d still ran the helper's statement it should have cancelled, want within %s",
			late.Round(time.Millisecond), response.Code, helper, armsStopWithin)
	}
}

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

// armsFailOnOpen is an addition to a helper's opening statement (beforeMeaningArmsOpen) that makes
// every item it runs fail, and a pause that holds it in its opening: a search_path of pg_catalog
// alone, in which an item's unqualified meaning_vectors and embeddings name no relation; and a
// pg_sleep past any bound.
const (
	armsFailOnOpen   = "; set local search_path = pg_catalog"
	armsSleepOnOpen  = "; select pg_sleep(60)"
	armsBoundForTest = 2 * time.Second
)

// armsDegraded is the degraded mark of a search's answer, or "" for an answer that carries none or
// is no answer.
func armsDegraded(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	var answer struct {
		Degraded string `json:"degraded"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &answer)
	return answer.Degraded
}

// Items that fail on a helper for a reason other than the search's bound or a lock wait go to conn
// 0, which runs them again: the search answers the rows of conn 0 alone, and every item it kept ran
// on conn 0's backend after the helper's failed (armsFailOnOpen). The control is the reference
// itself: it holds the comment and the document only the arms find, so a fallback that answered the
// page over arms with no rows would differ from it.
func TestItemsAHelperFailsRunOnConn0(t *testing.T) {
	t.Parallel()
	w := newArmsWorld(t, "PFAI", testServerOptions{}, NewMeaningVectorResidency())
	target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PFAI"}})
	reference := w.inline(t, target)
	if !strings.Contains(reference, w.document) || !strings.Contains(reference, w.comment) {
		t.Fatalf("control: conn 0 alone answered %s, without the comment %s and the document %s only the arms find", reference, w.comment, w.document)
	}
	w.served.beforeMeaningArmsOpen = func(open string) string { return open + armsFailOnOpen }
	w.warmPool(t)
	answer, run := w.search(t, target)
	w.served.beforeMeaningArmsOpen = nil
	if len(run.opened) == 0 || len(run.page) != 1 || !slices.Contains(run.items, run.page[0]) {
		t.Errorf("with its helper failing the search ran %s, want a helper opened and the items run again on conn 0", run)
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
// reach. The control is TestItemsAHelperFailsRunOnConn0, whose helper fails for another reason and
// whose search reads its page, so the count of pages read here can see one.
func TestAHelperEndedAtTheBoundEndsTheSearchThere(t *testing.T) {
	t.Parallel()
	w := newArmsWorld(t, "PBND", testServerOptions{}, NewMeaningVectorResidency())
	target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PBND"}})
	w.served.detached.Wait()
	endSearchStatementsAt(t, w.served, armsBoundForTest)
	w.served.beforeMeaningArmsOpen = func(open string) string { return open + armsSleepOnOpen }
	w.warmPool(t)
	mark := w.trace.mark()
	started := time.Now()
	response := serveSearch(w.handler, searchAs(target, "alice", ""))
	took := time.Since(started)
	w.served.detached.Wait()
	run := armsRunOf(w.trace.since(mark))
	timedOut := response.Code == http.StatusServiceUnavailable && strings.Contains(response.Body.String(), "SEARCH_TIMEOUT")
	fellBack := response.Code == http.StatusOK && armsDegraded(t, response) == contracts.SearchDegradedMeaningTimeout
	if len(run.page) != 0 || (!timedOut && !fellBack) {
		t.Errorf("with its helper ended at the bound the search answered %d %.200s and ran %s, want the keyword fallback or 503 SEARCH_TIMEOUT, and no page",
			response.Code, response.Body.String(), run)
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
	w := newArmsWorld(t, "PRBD", testServerOptions{}, NewMeaningVectorResidency())
	target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PRBD"}})
	w.served.detached.Wait()
	endSearchStatementsAt(t, w.served, armsBoundForTest)
	w.served.beforeMeaningArmsOpen = func(open string) string {
		return open + "; set local lock_timeout = 0; select pg_sleep(" + pause + ")"
	}
	release := holdMeaningStatements(t, w.database)
	defer release()
	// The hold takes a connection of the server's pool, so the pool is warmed after it.
	w.warmPool(t)
	mark := w.trace.mark()
	started := time.Now()
	response := serveSearch(w.handler, searchAs(target, "alice", ""))
	took := time.Since(started)
	release()
	w.served.detached.Wait()
	if run := armsRunOf(w.trace.since(mark)); len(run.opened) == 0 {
		t.Fatalf("the search ran %s, want a helper opened, so the run can see where its batch ends", run)
	}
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
			w := newArmsWorld(t, "PLKD", testServerOptions{}, NewMeaningVectorResidency())
			target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PLKD"}})
			w.served.detached.Wait()
			endSearchStatementsAt(t, w.served, armsBoundForTest)
			w.served.meaningArmsInline = row.inline
			release := holdMeaningStatements(t, w.database)
			defer release()
			// The hold takes a connection of the server's pool, so the pool is warmed after it: a
			// search whose helper found no idle connection would serve its queue on conn 0 alone.
			w.warmPool(t)
			mark := w.trace.mark()
			started := time.Now()
			response := serveSearch(w.handler, searchAs(target, "alice", ""))
			took := time.Since(started)
			release()
			w.served.detached.Wait()
			if run := armsRunOf(w.trace.since(mark)); !row.inline && len(run.opened) == 0 {
				t.Fatalf("with embeddings locked the search ran %s, want a helper opened, so the run can see it reach the lock", run)
			}
			if limit := armsBoundForTest + w.served.searchFallbackAllowance() + armsBoundForTest/4; took >= limit {
				t.Errorf("with embeddings locked the search answered %d in %s, want under %s: the bound %s, the keyword fallback and a margin",
					response.Code, took.Round(time.Millisecond), limit, armsBoundForTest)
			}
		})
	}
}

// A search of one project reads the fill flag (embeddingProjectKeysFilled) in a savepoint of its
// own, and exports its snapshot before that read: the export is the meaning transaction's first
// statement after BEGIN and its settings, where a failed export begins the transaction again
// before any read, and before any savepoint a failed read can leave open, where an export is
// refused (25001). The control is the read itself: the search sends the flag's savepoint on the
// transaction that exported, so the order this test reads is there to read.
func TestAProjectSearchExportsItsSnapshotBeforeTheFillFlagsSavepoint(t *testing.T) {
	t.Parallel()
	w := newArmsWorld(t, "PSAV", testServerOptions{}, NewMeaningVectorResidency())
	target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PSAV"}})
	w.served.detached.Wait()
	w.warmPool(t)
	w.served.meaningConn0OffShared = true
	mark := w.trace.mark()
	if response := serveSearch(w.handler, searchAs(target, "alice", "")); response.Code != http.StatusOK {
		t.Fatalf("%s answered %d %s", target, response.Code, response.Body.String())
	}
	w.served.detached.Wait()
	w.served.meaningConn0OffShared = false
	sent := w.trace.since(mark)
	if run := armsRunOf(sent); !run.beside() || len(run.exports) != 1 {
		t.Errorf("a search of PSAV ran %s, want one export and an item on a helper", run)
	}
	exported := slices.IndexFunc(sent, func(statement armsTraced) bool { return statement.sql == meaningArmsExportSQL })
	savepoint := slices.IndexFunc(sent, func(statement armsTraced) bool { return statement.sql == embeddingProjectKeysFilledSavepoint })
	if exported < 0 || savepoint < 0 || sent[exported].pid != sent[savepoint].pid {
		t.Fatalf("control: the search sent its export as statement %d and the fill flag's savepoint as %d, want both, on one backend:\n%v", exported, savepoint, sent)
	}
	if exported > savepoint {
		t.Errorf("the search exported its snapshot as statement %d, after the fill flag's savepoint at %d; want the export first, before any read", exported, savepoint)
	}
}

// A search whose query embedding fails, its helpers started beside its keyword read, answers 200
// by its keyword statement, marked embedder_unavailable: each helper waited for the vector, which
// never came, and opened no transaction (meaningQueue.claim), the search ran no item and no page
// statement, and it holds no connection once it has returned. The control is the same search with
// the embedder answering, whose helper runs an item.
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
			w := newArmsWorld(t, "PEMB", testServerOptions{}, NewMeaningVectorResidency())
			target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PEMB"}})
			if row.fails {
				w.embedder.err = errors.New("the embedder is down")
			}
			w.served.detached.Wait()
			w.warmPool(t)
			w.served.meaningConn0OffShared = true
			mark := w.trace.mark()
			response := serveSearch(w.handler, searchAs(target, "alice", ""))
			w.served.detached.Wait()
			w.served.meaningConn0OffShared = false
			run := armsRunOf(w.trace.since(mark))
			if !row.fails {
				if response.Code != http.StatusOK || !run.beside() {
					t.Errorf("control: with the embedding answering the search answered %d and ran %s, want 200 and an item on a helper", response.Code, run)
				}
				return
			}
			if response.Code != http.StatusOK || armsDegraded(t, response) != contracts.SearchDegradedEmbedderUnavailable {
				t.Fatalf("with the embedding failing the search answered %d %s, want 200 marked %s", response.Code, response.Body.String(), contracts.SearchDegradedEmbedderUnavailable)
			}
			if len(run.opened) != 0 || len(run.exports) != 1 || len(run.items)+len(run.page) != 0 {
				t.Errorf("with the embedding failing the search ran %s; want one export, no helper opened and no item or page", run)
			}
			if held := w.served.deps.Store.Pool.Stat().AcquiredConns(); held != 0 {
				t.Errorf("once the search returned, %d of the pool's connections are still held, want none", held)
			}
		})
	}
}

// With the arms off (DISPATCH_MEANING_VECTOR_ARMS off: no residency) a search sends the set's own
// meaning form, exports no snapshot, runs no item and runs every statement of its meaning
// transaction on one backend. The control is the same search with the arms on: inside its meaning
// transaction a statement runs on a second backend, a helper's.
func TestTheArmsOffSearchHoldsOneConnection(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		residency *MeaningVectorResidency
	}{
		{"the arms off", nil},
		{"the control: the arms on", NewMeaningVectorResidency()},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newArmsWorld(t, "POFF", testServerOptions{}, row.residency)
			target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"POFF"}})
			w.served.detached.Wait()
			w.warmPool(t)
			w.served.meaningConn0OffShared = true
			mark := w.trace.mark()
			if response := serveSearch(w.handler, searchAs(target, "alice", "")); response.Code != http.StatusOK {
				t.Fatalf("%s answered %d %s", target, response.Code, response.Body.String())
			}
			w.served.detached.Wait()
			w.served.meaningConn0OffShared = false
			sent := w.trace.since(mark)
			run, backends := armsRunOf(sent), meaningTransactionBackends(t, sent)
			if row.residency != nil {
				if !run.beside() || len(backends) != 2 {
					t.Errorf("control: with the arms on the search ran %s, on the backends %v in its meaning transaction, want an item on a second", run, backends)
				}
				return
			}
			own := searchKinds(0).statements().meaningScoped
			sentOwn := slices.ContainsFunc(sent, func(statement armsTraced) bool { return statement.sql == own })
			if !sentOwn || len(run.items)+len(run.page)+len(run.opened)+len(run.exports) != 0 || len(backends) != 1 {
				t.Errorf("with the arms off the search sent its own meaning form %t, ran %s, on the backends %v in its meaning transaction; want the form, nothing else and one backend",
					sentOwn, run, backends)
			}
		})
	}
}

// meaningTransactionBackends is every backend a statement of sent ran on between the BEGIN and the
// ROLLBACK of the meaning transaction: the transaction's own backend, which ran the BM25 read, and
// any other.
func meaningTransactionBackends(t *testing.T, sent []armsTraced) []uint32 {
	t.Helper()
	read := slices.IndexFunc(sent, func(statement armsTraced) bool { return strings.Contains(statement.sql, "to_bm25query") })
	if read < 0 {
		t.Fatalf("the search sent no BM25 read: %d statements", len(sent))
	}
	own := sent[read].pid
	begin, end := -1, -1
	for at := read; at >= 0; at-- {
		if sent[at].pid == own && strings.HasPrefix(sent[at].sql, "begin isolation level repeatable read read only") {
			begin = at
			break
		}
	}
	for at := read; at < len(sent); at++ {
		if sent[at].pid == own && sent[at].sql == "rollback" {
			end = at
			break
		}
	}
	if begin < 0 || end < 0 {
		t.Fatalf("the meaning transaction's BEGIN (%d) or ROLLBACK (%d) is not among the %d statements sent", begin, end, len(sent))
	}
	var backends []uint32
	for _, statement := range sent[begin : end+1] {
		if !slices.Contains(backends, statement.pid) {
			backends = append(backends, statement.pid)
		}
	}
	return backends
}
