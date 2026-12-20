package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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

// armsTrace records each statement the server's pool starts and the backend it starts on, in
// order (testServerOptions.tracer), and hands each, before pgx sends it, to the function a test
// set (atStart).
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

// atStart sets the function each statement is handed before pgx sends it, on the goroutine that
// sends it.
func (r *armsTrace) atStart(start func(conn *pgx.Conn, sql string)) {
	r.mu.Lock()
	r.start = start
	r.mu.Unlock()
}

func (r *armsTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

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

// armsRun is how one search ran its meaning statement, read from the statements its server's pool
// started: the backends that ran a vector form's arms' statement (arms), its page statement (page)
// and the vector form whole (whole), and the exports it sent.
type armsRun struct {
	arms, page, whole []uint32
	exports           []string
}

// armsRunOf reads sent, the statements of one search of a set armsRunSets holds, as armsRun.
func armsRunOf(sent []armsTraced) armsRun {
	splits := map[string]searchMeaningSplit{}
	for _, kinds := range armsRunSets {
		maps.Copy(splits, kinds.statements().splits)
	}
	arms, pages := map[string]bool{}, map[string]bool{}
	for _, split := range splits {
		arms[split.arms], pages[split.page] = true, true
	}
	var run armsRun
	for _, statement := range sent {
		_, whole := splits[statement.sql]
		switch {
		case arms[statement.sql]:
			run.arms = append(run.arms, statement.pid)
		case pages[statement.sql]:
			run.page = append(run.page, statement.pid)
		case whole:
			run.whole = append(run.whole, statement.pid)
		case strings.Contains(statement.sql, "pg_export_snapshot"):
			run.exports = append(run.exports, statement.sql)
		}
	}
	return run
}

// armsRunSets is the sets of kinds whose statements armsRunOf recognises: every kind, documents
// alone and comments alone, the sets the parallel-arms tests search.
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

// beside is whether the search ran its arms on a connection of their own and then its page
// statement, and never the vector form whole.
func (r armsRun) beside() bool {
	return len(r.arms) == 1 && len(r.page) == 1 && len(r.whole) == 0 && r.arms[0] != r.page[0]
}

// inline is whether the search ran the vector form whole, and no arms' or page statement.
func (r armsRun) inline() bool {
	return len(r.arms) == 0 && len(r.page) == 0 && len(r.whole) == 1
}

func (r armsRun) String() string {
	return fmt.Sprintf("arms' statements on backends %v, page statements on %v, the whole vector form on %v, exports %q", r.arms, r.page, r.whole, r.exports)
}

// armsWorld is a vectorArmWorld whose server's pool an armsTrace traces, which keeps the last
// meaning answer its server scanned (server.searchScanned) as JSON.
type armsWorld struct {
	*vectorArmWorld
	trace *armsTrace
	mu    sync.Mutex
	last  string
}

// armsAcquireForTest is how long an arms world's server waits for the arms' connection
// (server.meaningArmsAcquire): the deployment's 5 ms sent a search's arms inline on a loaded
// machine (one subtest in six runs of the identical-rows test, at a load average of 1,200 on 288
// CPUs), and a test that reads the arms beside the keyword read must not depend on the machine.
// TestASearchWithNoSecondConnectionRunsTheOneStatement keeps the deployment's wait for its held
// pool.
const armsAcquireForTest = 10 * time.Second

// newArmsWorld is buildVectorArmWorld of project on a server of options with residency, nil for a
// server with the arms off, its pool traced, waiting armsAcquireForTest for the arms' connection.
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
// search ran its meaning statement. A search that does not answer 200 or scans no meaning answer
// fails t.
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

// inline is target's answer with the arms in the one statement (server.meaningArmsInline), as a
// search with no second connection runs them: the reference. A search that does not run the
// vector form whole fails t.
func (w *armsWorld) inline(t *testing.T, target string) string {
	t.Helper()
	w.served.meaningArmsInline = true
	defer func() { w.served.meaningArmsInline = false }()
	answer, run := w.search(t, target)
	if !run.inline() {
		t.Fatalf("%s with the arms inline ran %s, want the vector form whole", target, run)
	}
	return answer
}

// warmPool leaves two of the server's connections idle, so the next search finds its second
// connection without opening one: opening one can take longer than meaningArmsAcquireWait on a
// loaded machine, and a search that finds none runs its arms inline, as
// TestASearchWithNoSecondConnectionRunsTheOneStatement holds.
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

// beside is target's answer, which must have run its arms beside its keyword read.
func (w *armsWorld) beside(t *testing.T, target string) string {
	t.Helper()
	w.warmPool(t)
	answer, run := w.search(t, target)
	if !run.beside() {
		t.Fatalf("%s ran %s, want its arms on a connection of their own and then its page statement", target, run)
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

// A search whose vector arms run beside its keyword read answers the rows the one statement
// answers, in the same order, for a spread of searches: a small project, read exactly; a large one,
// whose comments the arm walks through the partition's graph; one narrowed by an author (the
// joined form); both projects named (a search of several projects, every project there is); a
// search naming no project, which also reads the comments of no project; and a search of documents
// alone and one of comments alone, each a set with one vector arm, whose page statement binds the
// other arm's reach unread. Each runs twice, with two sets of words: once as the server runs it,
// which must run the arms' statement on a backend of its own and the page statement on the
// search's (armsRun.beside), and once with the arms inline (server.meaningArmsInline), the
// reference; the two answers, as runMeaningSearch scanned them, must be equal. The world's comment
// and document share no word with the first words, so only the arms find them, and a search that
// reads the small project must answer the one its set ranks (finds).
//
// The control is the same comparison once the small project's comment has lost its copies: the
// answer beside the keyword read must now differ from the reference read before, so the comparison
// sees one row of the arms' answer.
func TestTheVectorArmsBesideTheKeywordReadAnswerTheOneStatementsRows(t *testing.T) {
	t.Parallel()
	const small, large = "PSMA", "PLAR"
	w := newArmsWorld(t, small, testServerOptions{meaningVectorExactBound: 20}, NewMeaningVectorResidency())
	w.growProject(t, large, 25)
	w.embedder.vectors["reef sounding"] = angledVector(0.7, 6)
	graphs(t, w.database)
	w.residency.Prewarm(context.Background(), w.database, time.Minute)
	if warm := w.residency.Warm(); !slices.Contains(warm, large) {
		t.Fatalf("the prewarm holds %v warm, want %s among them, so its comment arm walks", warm, large)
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
					t.Errorf("%s answered beside its keyword read:\n%s\nand with its arms inline:\n%s", row.target, beside, inline)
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
			t.Errorf("with the comment's copies deleted %s answered beside its keyword read what it answered with them, so the comparison sees no arm's row:\n%s", target, beside)
		}
	})
}

// armsSnapshotClause is the clause of the arms' opening statement that imports the meaning
// transaction's snapshot (runMeaningArms).
var armsSnapshotClause = regexp.MustCompile(`set transaction snapshot '[^']*'; `)

// A hide committed after the search exported its snapshot and before its arms' transaction began
// changes neither half of the search: the arms import the snapshot the keyword read and the page
// read, so the answer is the one the search answered just before the hide, the one statement's on
// the same data. The hide deletes the copies of the world's document, which only the arms find,
// and commits in the arms' goroutine once they hold their connection (beforeMeaningArmsOpen). The
// one statement run after the hide no longer answers the document, so the race was hit.
//
// The control is the same search with the arms' transaction taking a snapshot of its own (the
// import taken out of its opening statement): it misses the document the page statement's snapshot
// still holds, and its answer differs from the answer before the hide.
func TestAHideBetweenTheExportAndTheArmsChangesNeitherHalf(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		imports bool
	}{
		{"the arms import the snapshot", true},
		{"the control: the arms take a snapshot of their own", false},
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
				t.Fatalf("after the hide the one statement answered what it answered before it, so the hide did not change the answer:\n%s", after)
			}
			if row.imports && beside != before {
				t.Errorf("with the hide committed between the export and the arms the search answered:\n%s\nwhere the one statement on the same data answered:\n%s", beside, before)
			}
			if !row.imports && beside == before {
				t.Errorf("control: with the arms on a snapshot of their own the search answered what the one statement answered before the hide, so this test cannot see the race:\n%s", beside)
			}
		})
	}
}

// holdPool takes every connection of w's server's pool but one, held until t ends: a search that
// takes the last one for its meaning transaction finds no second connection.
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

// A search whose second connection cannot be had, the server's pool held but for the one its
// meaning transaction takes, waits meaningArmsAcquireWait for it in the arms' goroutine and runs
// the vector form whole after its keyword read: it answers 200 and the rows of the one statement,
// and runs no arms' statement. The held search keeps the deployment's wait (no
// server.meaningArmsAcquire). The control is the same search once the pool is let go: it runs its
// arms on a backend of their own, so the held pool is what kept them inline. The control runs
// again under the deployment's wait, which must find an idle connection and run the arms beside in
// at least one of armsDeploymentWaitTries searches, each after the pool was left with idle
// connections (warmPool): a wait too short for an idle connection, such as 0, which puddle refuses
// at once, never does.
func TestASearchWithNoSecondConnectionRunsTheOneStatement(t *testing.T) {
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
	if !run.inline() || len(run.exports) != 1 {
		t.Errorf("with no second connection the search ran %s, want one export and the vector form whole", run)
	}
	if answer != reference {
		t.Errorf("with no second connection the search answered:\n%s\nwhere the one statement answered:\n%s", answer, reference)
	}
	w.warmPool(t)
	if _, run := w.search(t, target); !run.beside() {
		t.Errorf("control: with the pool let go the search ran %s, want its arms on a backend of their own", run)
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
	t.Errorf("control: under the deployment's wait of %s, with idle connections, no search of %d ran its arms beside its keyword read: %v",
		meaningArmsAcquireWait, armsDeploymentWaitTries, runs)
}

// A search whose snapshot's export fails begins its meaning transaction again and runs the vector
// form whole: it answers 200 and the rows of the one statement, and runs no arms' statement. The
// failure is a call of a function that does not exist in place of pg_export_snapshot
// (server.meaningArmsExport). The control shows the failure is one a search must begin again
// after: the same statement in a transaction leaves it aborted, so the transaction's next statement
// fails with SQLSTATE 25P02.
func TestASearchWhoseExportFailsRunsTheOneStatement(t *testing.T) {
	t.Parallel()
	const failing = "select pg_export_snapshot_missing()"
	w := newArmsWorld(t, "PEXP", testServerOptions{}, NewMeaningVectorResidency())
	target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PEXP"}})
	reference := w.inline(t, target)
	w.served.meaningArmsExport = failing
	answer, run := w.search(t, target)
	w.served.meaningArmsExport = ""
	if !run.inline() || !slices.Equal(run.exports, []string{failing}) {
		t.Errorf("with its export failing the search ran %s, want the failing export and the vector form whole", run)
	}
	if answer != reference {
		t.Errorf("with its export failing the search answered:\n%s\nwhere the one statement answered:\n%s", answer, reference)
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

// armsHeldMarker names the statement the cancellation test holds its arms on.
const armsHeldMarker = "parallel arms held by the test"

// armsStopWithin is how soon a search whose meaning transaction ended must return, and how soon
// after its return the backend of its cancelled arms must have stopped: five times
// client_connection_check_interval, within which Postgres finds the connection pgx closed, and
// well inside the 15 s bound the arms' statement runs under, which a stop that never cancelled
// would wait out.
const armsStopWithin = 5 * searchClientConnectionCheckInterval

// A search that ends while its arms run cancels them, though its client is still there: it
// returns within armsStopWithin of the end, and within armsStopWithin of its return the backend
// that ran the arms' statement stops running it. The arms are held on pg_sleep in their opening
// statement (beforeMeaningArmsOpen), and the search's keyword read is held at its start
// (armsTrace.atStart) until the test reads the arms running in pg_stat_activity, in the test's own
// database and on the backend the trace saw open the arms' transaction; the test then terminates
// the meaning transaction's backend, so the keyword read fails and the search ends with an error
// while the request's context stands. pgx closes the arms' connection, and Postgres ends their
// statement once it finds it closed, within client_connection_check_interval. A stop that never
// cancelled the arms would wait for them through their bound, and the search would return late.
//
// The control is the same search on a server that leaves its arms running (server.keepMeaningArms):
// armsStopWithin after the search has returned, the arms' backend still runs their statement, so
// the probe can see a backend that was not stopped.
func TestASearchThatEndsCancelsItsArms(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		keep bool
	}{
		{"the arms are cancelled", false},
		{"the control: the arms are left running", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newArmsWorld(t, "PCAN", testServerOptions{}, NewMeaningVectorResidency())
			target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PCAN"}})
			running := func() (uint32, bool) {
				var pid uint32
				err := w.database.Pool.QueryRow(context.Background(), `select pid from pg_stat_activity
					where datname = current_database() and state = 'active' and pid <> pg_backend_pid()
					  and query like '%' || $1 || '%' limit 1`, armsHeldMarker).Scan(&pid)
				return pid, err == nil
			}
			held := make(chan struct{})
			var once sync.Once
			w.served.keepMeaningArms = row.keep
			w.served.beforeMeaningArmsOpen = func(open string) string {
				once.Do(func() { close(held) })
				return open + "; select pg_sleep(60) /* " + armsHeldMarker + " */"
			}
			// The keyword read waits at its start until the test, on its own goroutine, has read
			// the arms running and terminated the read's backend.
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
			testwait.Receive(t, "the arms to hold their connection", held)
			own := testwait.Receive(t, "the keyword read to start", readPID)
			arms := testwait.Until(t, "the arms' backend to run the held statement", running)
			seedExec(t, w.database, "terminate the meaning transaction's backend", `select pg_terminate_backend($1, 5000)`, own)
			terminatedAt := time.Now()
			release()
			response := testwait.Receive(t, "the search to answer", answered)
			answeredAt := time.Now()
			took := answeredAt.Sub(terminatedAt)
			opened := slices.IndexFunc(w.trace.since(mark), func(statement armsTraced) bool { return armsSnapshotClause.MatchString(statement.sql) })
			if opened < 0 || w.trace.since(mark)[opened].pid != arms {
				t.Fatalf("the backend running the held arms, %d, is not the one the trace saw open the arms' transaction", arms)
			}
			if response.Code == http.StatusOK {
				t.Fatalf("with its meaning transaction's backend terminated the search answered 200 %s", response.Body.String())
			}
			if took > armsStopWithin {
				t.Errorf("the search answered %d %s after its meaning transaction's backend was terminated, want within %s: its arms' bound is %s",
					response.Code, took.Round(time.Millisecond), armsStopWithin, searchStatementBound)
			}
			if row.keep {
				defer seedExec(t, w.database, "end the arms left running", `select pg_terminate_backend($1)`, arms)
				testwait.Span(t, armsStopWithin, "an absence: a backend left running shows nothing to wait on, and one the closed connection ends ends within client_connection_check_interval, so the control reads it past armsStopWithin")
				if still, holds := running(); !holds || still != arms {
					t.Errorf("control: %s after the search answered %d, with nothing to cancel its arms, backend %d runs them %t, want it still running them",
						armsStopWithin, response.Code, arms, holds)
				}
				return
			}
			testwait.Until(t, "the cancelled arms' backend to stop running their statement", func() (bool, bool) {
				_, holds := running()
				return true, !holds
			})
			if late := time.Since(answeredAt); late > armsStopWithin {
				t.Errorf("%s after the search answered %d, backend %d still ran the arms' statement it should have cancelled, want within %s",
					late.Round(time.Millisecond), response.Code, arms, armsStopWithin)
			}
		})
	}
}

// stop cancels arms that have not answered and returns only once they have: no arms' statement
// of a search outlives it. The arms here are built by hand, with a cancel that records it ran and
// a done channel the test sends on. A stop that does not cancel within armsStopWithin fails the
// test rather than hanging it. The control is the same check of a stop that cancels and does not
// wait, which returns before the arms answer.
func TestMeaningArmsStopWaitsForTheArms(t *testing.T) {
	t.Parallel()
	waits := func(stop func(*meaningArms)) (bool, error) {
		cancelled := make(chan struct{})
		arms := &meaningArms{cancel: func() { close(cancelled) }, done: make(chan meaningArmsAnswer, 1)}
		returned := make(chan struct{})
		go func() { stop(arms); close(returned) }()
		select {
		case <-cancelled:
		case <-time.After(armsStopWithin):
			arms.done <- meaningArmsAnswer{}
			return false, fmt.Errorf("stop did not cancel the arms within %s", armsStopWithin)
		}
		select {
		case <-returned:
			return false, nil
		case <-time.After(100 * time.Millisecond):
		}
		arms.done <- meaningArmsAnswer{}
		select {
		case <-returned:
			return true, nil
		case <-time.After(armsStopWithin):
			return true, errors.New("stop did not return once the arms answered")
		}
	}
	if waited, err := waits((*meaningArms).stop); !waited || err != nil {
		t.Errorf("stop waited for the arms %t (%v), want it to return only once they answered", waited, err)
	}
	if waited, _ := waits(func(a *meaningArms) { a.cancel() }); waited {
		t.Error("control: a stop that only cancels waited for the arms, so this check cannot see a stop that does not wait")
	}
}

// armsFailOnOpen is an addition to the arms' opening statement (beforeMeaningArmsOpen) that makes
// their statement fail, and a pause that holds them in it: a search_path of pg_catalog alone, in
// which the statement's unqualified meaning_vectors and embeddings name no relation, after the
// lock read, which names public.meaning_vectors; and a pg_sleep past any bound.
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

// Arms whose statement fails for a reason other than the search's bound leave the search to run
// the one statement after its keyword read: it runs the arms' statement, no page statement and the
// vector form whole, and answers the one statement's rows (armsFailOnOpen). The control is the
// reference itself: it holds the comment and the document only the arms find, so a fallback that
// answered the page over arms with no rows would differ from it.
func TestFailedArmsLeaveTheSearchToTheOneStatement(t *testing.T) {
	t.Parallel()
	w := newArmsWorld(t, "PFAI", testServerOptions{}, NewMeaningVectorResidency())
	target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PFAI"}})
	reference := w.inline(t, target)
	if !strings.Contains(reference, w.document) || !strings.Contains(reference, w.comment) {
		t.Fatalf("control: the one statement answered %s, without the comment %s and the document %s only the arms find", reference, w.comment, w.document)
	}
	w.served.beforeMeaningArmsOpen = func(open string) string { return open + armsFailOnOpen }
	w.warmPool(t)
	answer, run := w.search(t, target)
	w.served.beforeMeaningArmsOpen = nil
	if len(run.arms) != 1 || len(run.page) != 0 || len(run.whole) != 1 {
		t.Errorf("with its arms failing the search ran %s, want their statement, no page statement and the vector form whole", run)
	}
	if answer != reference {
		t.Errorf("with its arms failing the search answered:\n%s\nwhere the one statement answered:\n%s", answer, reference)
	}
}

// A search whose arms Postgres ends at the search's bound ends at that bound, as one whose one
// statement it ends does: it does not run the one statement, which would spend a second bound on
// the same arms, and its keyword fallback answers, marked meaning_timeout, or it answers 503
// SEARCH_TIMEOUT where that finds nothing. The arms are held in their opening statement past the
// bound (armsSleepOnOpen), which ends search statements at armsBoundForTest. The control is
// TestFailedArmsLeaveTheSearchToTheOneStatement, whose arms fail for another reason and whose run
// reads the vector form whole, so the count of whole forms read here can see one.
func TestArmsEndedAtTheBoundEndTheSearchThere(t *testing.T) {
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
	if len(run.whole) != 0 || len(run.page) != 0 || (!timedOut && !fellBack) {
		t.Errorf("with its arms ended at the bound the search answered %d %.200s and ran %s, want the keyword fallback or 503 SEARCH_TIMEOUT, and no meaning statement after the arms",
			response.Code, response.Body.String(), run)
	}
	if took >= 2*armsBoundForTest {
		t.Errorf("with its arms ended at the bound the search answered in %s, want within the bound %s and the keyword fallback, under twice the bound", took.Round(time.Millisecond), armsBoundForTest)
	}
}

// The arms' statement ends at the search's bound even where time passed between the arms' opening
// settings and their statement: runMeaningArms sets the statement's statement_timeout from what is
// left of the bound when it starts, after the opening and the wait for the query's vector, not from
// what was left when the opening's settings were written. Here the arms' opening ends with a pause
// of 1.8 s after its settings (pg_sleep, appended by beforeMeaningArmsOpen with their lock wait
// turned off), and the arms wait on embeddings, locked: their statement ends at the 2 s bound, and
// the search answers within the bound, the keyword fallback and a margin. Without that reset (the
// quality reviewer's mutant m5) the statement ran a full bound after the pause and the search
// answered past the limit: that build, run as a mutant, is this test's control. The quality
// reviewer's probe, its pause moved into the opening.
func TestTheArmsStatementEndsAtTheSearchsBoundAfterAPause(t *testing.T) {
	t.Parallel()
	// Nearly the whole 2 s bound, and under the opening's own statement_timeout: without the reset
	// the statement runs a full bound after the pause, so the search answers about 1.8 s past the
	// limit's bound, well past its margin.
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
	if run := armsRunOf(w.trace.since(mark)); len(run.arms) != 1 {
		t.Fatalf("the search ran %s, want its arms' statement sent, so the run can see where it ends", run)
	}
	if limit := armsBoundForTest + w.served.searchFallbackAllowance() + armsBoundForTest/4; took >= limit {
		t.Errorf("the search answered %d in %s, want under %s: the arms' statement should end at the search's bound %s",
			response.Code, took.Round(time.Millisecond), limit, armsBoundForTest)
	}
}

// A search whose arms and one statement read embeddings while a write holds it locked answers
// within its bound and the keyword fallback: its arms give up their lock wait
// (meaningArmsLockWait), its one statement waits to the bound, and the fallback answers, or the
// search answers 503 SEARCH_TIMEOUT. Either fix alone keeps it inside the limit: the lock wait
// moves the wait to the one statement, and without it the arms wait to the bound, where the
// search now ends (meaningArms.page, which TestArmsEndedAtTheBoundEndTheSearchThere holds alone).
// With neither, it answered after two bounds: 4.13 s at a bound of 2 s; that build, run as a
// mutant, is this test's control. The same search with the arms inline, which waits out one bound,
// is the reference row: the limit holds for it too.
func TestASearchWhoseEmbeddingsAreLockedAnswersWithinItsBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		inline bool
	}{
		{"the arms beside the keyword read", false},
		{"the reference: the arms inline", true},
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
			// search that found no idle second connection would run its arms inline, and this run
			// could not see the arms' bound followed by a second one.
			w.warmPool(t)
			mark := w.trace.mark()
			started := time.Now()
			response := serveSearch(w.handler, searchAs(target, "alice", ""))
			took := time.Since(started)
			release()
			w.served.detached.Wait()
			if run := armsRunOf(w.trace.since(mark)); !row.inline && len(run.arms) != 1 {
				t.Fatalf("with embeddings locked the search ran %s, want its arms' statement sent on their own connection, so the run can see them reach the bound", run)
			}
			if limit := armsBoundForTest + w.served.searchFallbackAllowance() + armsBoundForTest/4; took >= limit {
				t.Errorf("with embeddings locked the search answered %d in %s, want under %s: the bound %s, the keyword fallback and a margin",
					response.Code, took.Round(time.Millisecond), limit, armsBoundForTest)
			}
		})
	}
}

// An ACCESS EXCLUSIVE request on meaning_vectors that arrives after the search's meaning
// transaction locked a partition, and before its arms' transaction locks one, waits only briefly:
// the arms' lock queues behind the request, gives up after meaningArmsLockWait, and the search
// runs the one statement on its own connection, which already holds the lock, answers, and lets
// the request through. Without the lock wait the arms queued behind the request, which waited for
// the meaning transaction, which waited in Go for the arms, until the arms' bound: a cycle
// Postgres cannot see (4.146 s against 157 ms inline, at a bound of 4 s). The search answers the
// one statement's rows. The control is the same search with the arms' lock wait taken out of their
// opening statement: the request then waits for the bound.
func TestAnExclusiveRequestBetweenTheSearchsTwoLocksWaitsBriefly(t *testing.T) {
	t.Parallel()
	const bound = 4 * time.Second
	for _, row := range []struct {
		name     string
		lockWait bool
	}{
		{"the arms give up their lock wait", true},
		{"the control: the arms open with no lock wait", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newArmsWorld(t, "PXLK", testServerOptions{}, NewMeaningVectorResidency())
			target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PXLK"}})
			reference := w.inline(t, target)
			endSearchStatementsAt(t, w.served, bound)
			ctx := context.Background()
			config := w.database.Pool.Config().ConnConfig.Copy()
			config.Tracer = nil
			locker, err := pgx.ConnectConfig(ctx, config)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = locker.Close(ctx) }()
			watcher, err := pgx.ConnectConfig(ctx, config)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = watcher.Close(ctx) }()
			waiting := func() bool {
				var n int
				if err := watcher.QueryRow(ctx, `select count(*) from pg_locks l join pg_class c on c.oid = l.relation
					where l.database = (select oid from pg_database where datname = current_database())
					  and c.relname = 'meaning_vectors' and l.mode = 'AccessExclusiveLock' and not l.granted`).Scan(&n); err != nil {
					t.Errorf("read pg_locks: %v", err)
				}
				return n == 1
			}
			var requested, granted time.Time
			var lockErr error
			lockDone := make(chan struct{})
			// The arms wait at their opening until the test, on its own goroutine, has sent the
			// ACCESS EXCLUSIVE request and read it queued behind the meaning transaction's lock.
			opening := make(chan struct{})
			proceed := make(chan struct{})
			var released sync.Once
			release := func() { released.Do(func() { close(proceed) }) }
			defer release()
			var once sync.Once
			w.served.beforeMeaningArmsOpen = func(open string) string {
				once.Do(func() {
					close(opening)
					<-proceed
				})
				if !row.lockWait {
					return strings.Replace(open, "; "+meaningArmsLockTimeout, "", 1)
				}
				return open
			}
			w.warmPool(t)
			mark, answered := w.startSearch(target)
			testwait.Receive(t, "the arms to reach their opening", opening)
			go func() {
				defer close(lockDone)
				tx, err := locker.Begin(ctx)
				if err != nil {
					lockErr = err
					return
				}
				requested = time.Now()
				_, lockErr = tx.Exec(ctx, `lock table public.meaning_vectors in access exclusive mode`)
				granted = time.Now()
				_ = tx.Rollback(ctx)
			}()
			testwait.Eventually(t, "the ACCESS EXCLUSIVE request to queue behind the meaning transaction's lock", waiting)
			release()
			response := testwait.Receive(t, "the search to answer", answered)
			var answer string
			var run armsRun
			if row.lockWait {
				answer, run = w.searchResult(t, target, mark, response)
			}
			w.served.beforeMeaningArmsOpen = nil
			testwait.Receive(t, "the ACCESS EXCLUSIVE request's end", lockDone)
			waited := granted.Sub(requested)
			if lockErr != nil {
				t.Fatalf("the ACCESS EXCLUSIVE request answered %v", lockErr)
			}
			if !row.lockWait {
				if waited < bound/2 {
					t.Errorf("control: with the arms' lock wait taken out the request waited %s, want about the bound %s, so this test can see the cycle", waited.Round(time.Millisecond), bound)
				}
				return
			}
			if waited >= bound/2 {
				t.Errorf("the ACCESS EXCLUSIVE request waited %s, want far under the bound %s: the arms' lock should give up after %s", waited.Round(time.Millisecond), bound, meaningArmsLockWait)
			}
			if len(run.whole) != 1 || answer != reference {
				t.Errorf("with its arms' lock given up the search ran %s and answered:\n%s\nwant the vector form whole and the one statement's rows:\n%s", run, answer, reference)
			}
		})
	}
}

// A search of one project reads the fill flag (embeddingProjectKeysFilled) in a savepoint of its
// own, and exports its snapshot before that read: the export is the meaning transaction's first
// statement after BEGIN and its settings, so the snapshot it exports is the one every read of the
// transaction takes, the flag's included. Since the read ends its savepoint with a release
// (endEmbeddingProjectKeysFilledRead), an export after it would succeed too; what the order keeps
// is that the export takes the transaction's snapshot rather than follow a read that already took
// it. The control is the read itself: the search sends the flag's savepoint on the transaction that
// exported, so the order this test reads is there to read.
func TestAProjectSearchExportsItsSnapshotBeforeTheFillFlagsSavepoint(t *testing.T) {
	t.Parallel()
	w := newArmsWorld(t, "PSAV", testServerOptions{}, NewMeaningVectorResidency())
	target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PSAV"}})
	w.served.detached.Wait()
	w.warmPool(t)
	mark := w.trace.mark()
	if response := serveSearch(w.handler, searchAs(target, "alice", "")); response.Code != http.StatusOK {
		t.Fatalf("%s answered %d %s", target, response.Code, response.Body.String())
	}
	w.served.detached.Wait()
	sent := w.trace.since(mark)
	if run := armsRunOf(sent); !run.beside() || len(run.exports) != 1 {
		t.Errorf("a search of PSAV ran %s, want one export and its arms on a backend of their own", run)
	}
	exported := slices.IndexFunc(sent, func(statement armsTraced) bool { return statement.sql == meaningArmsExportSQL })
	savepoint := slices.IndexFunc(sent, func(statement armsTraced) bool { return statement.sql == embeddingProjectKeysFilledSavepoint })
	if exported < 0 || savepoint < 0 || sent[exported].pid != sent[savepoint].pid {
		t.Fatalf("control: the search sent its export as statement %d and the fill flag's savepoint as %d, want both, on one backend:\n%v", exported, savepoint, sent)
	}
	if exported > savepoint {
		t.Errorf("the search exported its snapshot as statement %d, after the fill flag's savepoint at %d; want the export first, the statement that takes the transaction's snapshot", exported, savepoint)
	}
}

// A search whose query embedding fails, its arms started beside its keyword read, answers 200 by
// its keyword statement, marked embedder_unavailable: the arms' goroutine opened its transaction
// (it imported the snapshot) and waited for the vector, which never came, and the search ran no
// arms' statement and no page statement and holds no connection once it has returned. The control
// is the same search with the embedder answering, whose arms run beside its keyword read.
func TestASearchWhoseEmbeddingFailsAnswersByKeywordWithItsArmsStarted(t *testing.T) {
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
			mark := w.trace.mark()
			response := serveSearch(w.handler, searchAs(target, "alice", ""))
			w.served.detached.Wait()
			sent := w.trace.since(mark)
			run := armsRunOf(sent)
			if !row.fails {
				if response.Code != http.StatusOK || !run.beside() {
					t.Errorf("control: with the embedding answering the search answered %d and ran %s, want 200 and its arms beside", response.Code, run)
				}
				return
			}
			var answer struct {
				Degraded string `json:"degraded"`
			}
			if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &answer) != nil || answer.Degraded != contracts.SearchDegradedEmbedderUnavailable {
				t.Fatalf("with the embedding failing the search answered %d %s, want 200 marked %s", response.Code, response.Body.String(), contracts.SearchDegradedEmbedderUnavailable)
			}
			opened := slices.ContainsFunc(sent, func(statement armsTraced) bool { return armsSnapshotClause.MatchString(statement.sql) })
			if !opened || len(run.exports) != 1 || len(run.arms)+len(run.page)+len(run.whole) != 0 {
				t.Errorf("with the embedding failing the search's arms opened their transaction %t and it ran %s; want them opened, one export and no meaning statement", opened, run)
			}
			if held := w.served.deps.Store.Pool.Stat().AcquiredConns(); held != 0 {
				t.Errorf("once the search returned, %d of the pool's connections are still held, want none: the arms' connection is back", held)
			}
		})
	}
}

// With the arms off (DISPATCH_MEANING_VECTOR_ARMS off: no residency) a search sends the set's own
// meaning form, exports no snapshot and runs every statement of its meaning transaction on one
// backend. The control is the same search with the arms on: inside its meaning transaction a
// statement runs on a second backend, the arms'.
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
			mark := w.trace.mark()
			if response := serveSearch(w.handler, searchAs(target, "alice", "")); response.Code != http.StatusOK {
				t.Fatalf("%s answered %d %s", target, response.Code, response.Body.String())
			}
			w.served.detached.Wait()
			sent := w.trace.since(mark)
			run, backends := armsRunOf(sent), meaningTransactionBackends(t, sent)
			if row.residency != nil {
				if !run.beside() || len(backends) != 2 {
					t.Errorf("control: with the arms on the search ran %s, on the backends %v in its meaning transaction, want its arms on a second", run, backends)
				}
				return
			}
			own := searchKinds(0).statements().meaningScoped
			sentOwn := slices.ContainsFunc(sent, func(statement armsTraced) bool { return statement.sql == own })
			if !sentOwn || len(run.arms)+len(run.page)+len(run.whole)+len(run.exports) != 0 || len(backends) != 1 {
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
