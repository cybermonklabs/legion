package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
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

// armsRunOf reads sent, the statements of one search of the set of every kind, as armsRun.
func armsRunOf(sent []armsTraced) armsRun {
	splits := searchKinds(0).statements().splits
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

// newArmsWorld is buildVectorArmWorld of project on a server of options with residency, nil for a
// server with the arms off, its pool traced.
func newArmsWorld(t *testing.T, project string, options testServerOptions, residency *MeaningVectorResidency) *armsWorld {
	t.Helper()
	trace := &armsTrace{}
	options.tracer = trace
	w := &armsWorld{vectorArmWorld: buildVectorArmWorld(t, project, options, residency), trace: trace}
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
	w.served.detached.Wait()
	w.mu.Lock()
	w.last = ""
	w.mu.Unlock()
	mark := w.trace.mark()
	response := serveSearch(w.handler, searchAs(target, "alice", ""))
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
// joined form); both projects named (a search of several projects, every project there is); and a
// search naming no project, which also reads the comments of no project. Each runs twice, with two
// sets of words: once as the server runs it, which must run the arms' statement on a backend of its
// own and the page statement on the search's (armsRun.beside), and once with the arms inline
// (server.meaningArmsInline), the reference; the two answers, as runMeaningSearch scanned them,
// must be equal. The world's comment and document share no word with the first words, so only the
// arms find them, and a search that reads the small project must answer the comment.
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
			readsSmall   bool
		}{
			{"a small project, read exactly", v1(url.Values{"q": {words}, "project": {small}}), true},
			{"a large project, walked", v1(url.Values{"q": {words}, "project": {large}}), false},
			{"a large project narrowed by an author", v1(url.Values{"q": {words}, "project": {large}, "author": {"alice"}}), false},
			{"every project, named", v2(url.Values{"q": {words}, "project": {small, large}}), true},
			{"no project", v1(url.Values{"q": {words}}), true},
		} {
			t.Run(words+": "+row.name, func(t *testing.T) {
				beside, inline := w.beside(t, row.target), w.inline(t, row.target)
				if beside != inline {
					t.Errorf("%s answered beside its keyword read:\n%s\nand with its arms inline:\n%s", row.target, beside, inline)
				}
				if row.readsSmall && words == searchAtCutQuery && !strings.Contains(inline, w.comment) {
					t.Errorf("%s answered %s, without the comment %s, which only the arms find, so the comparison holds no arm's row", row.target, inline, w.comment)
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
	t.Cleanup(release)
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
// and runs no arms' statement. The control is the same search once the pool is let go: it runs its
// arms on a backend of their own, so the held pool is what kept them inline.
func TestASearchWithNoSecondConnectionRunsTheOneStatement(t *testing.T) {
	t.Parallel()
	w := newArmsWorld(t, "PNOC", testServerOptions{}, NewMeaningVectorResidency())
	target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PNOC"}})
	reference := w.inline(t, target)
	release := w.holdPool(t)
	answer, run := w.search(t, target)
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

// armsStopWithin is how soon after a search returns the backend of its cancelled arms must have
// stopped: five times client_connection_check_interval, within which Postgres finds the
// connection pgx closed, and well inside the 15 s the arms' statement_timeout would give them.
const armsStopWithin = 5 * searchClientConnectionCheckInterval

// A search that ends while its arms run cancels them, though its client is still there: within
// armsStopWithin of its return, the backend that ran the arms' statement stops running it. The
// arms are held on pg_sleep in their opening statement (beforeMeaningArmsOpen), and the search's
// keyword read is held at its start (armsTrace.atStart) until the test reads the arms running in
// pg_stat_activity, so the probe can see them; the test then terminates the meaning transaction's
// backend, so the keyword read fails and the search ends with an error while the request's context
// stands. pgx closes the arms' connection, and Postgres ends their statement once it finds it
// closed, within client_connection_check_interval.
//
// The control is the same search on a server that leaves its arms running (server.keepMeaningArms):
// armsStopWithin after the search has returned, the backend still runs the arms' statement, so a
// row that reads it stopped reads the cancel and not the bound the arms run under.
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
					where state = 'active' and pid <> pg_backend_pid() and query like '%' || $1 || '%' limit 1`, armsHeldMarker).Scan(&pid)
				return pid, err == nil
			}
			held := make(chan struct{})
			var once sync.Once
			w.served.keepMeaningArms = row.keep
			w.served.beforeMeaningArmsOpen = func(open string) string {
				once.Do(func() { close(held) })
				return open + "; select pg_sleep(60) /* " + armsHeldMarker + " */"
			}
			var arms uint32
			var terminated error
			var read sync.Once
			w.trace.atStart(func(conn *pgx.Conn, sql string) {
				if !strings.Contains(sql, "to_bm25query") {
					return
				}
				read.Do(func() {
					<-held
					for range 6000 {
						if pid, holds := running(); holds {
							arms = pid
							break
						}
						time.Sleep(10 * time.Millisecond)
					}
					_, terminated = w.database.Pool.Exec(context.Background(), `select pg_terminate_backend($1, 5000)`, conn.PgConn().PID())
				})
			})
			w.warmPool(t)
			response := serveSearch(w.handler, searchAs(target, "alice", ""))
			if arms == 0 || terminated != nil {
				t.Fatalf("the arms ran on backend %d before the keyword read, and terminating the meaning transaction's backend answered %v", arms, terminated)
			}
			if response.Code == http.StatusOK {
				t.Fatalf("with its meaning transaction's backend terminated the search answered 200 %s", response.Body.String())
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
			for stop := time.Now().Add(armsStopWithin); ; time.Sleep(10 * time.Millisecond) {
				still, holds := running()
				if !holds {
					break
				}
				if time.Now().After(stop) {
					t.Fatalf("%s after the search answered %d, backend %d still runs the arms' statement it should have cancelled", armsStopWithin, response.Code, still)
				}
			}
		})
	}
}

// A search of one project, whose fill flag's read (embeddingProjectKeysFilled) leaves its
// transaction inside that read's savepoint, exports its snapshot and runs its arms beside its
// keyword read: the export runs right after BEGIN and the settings, at the top level. The control
// is an export made after the flag's read on this code, in a transaction opened as the search's is:
// Postgres refuses it with SQLSTATE 25001, so an export placed after the flag would never succeed.
func TestAProjectSearchExportsItsSnapshotBeforeTheFillFlagsSavepoint(t *testing.T) {
	t.Parallel()
	w := newArmsWorld(t, "PSAV", testServerOptions{}, NewMeaningVectorResidency())
	target := armsTarget("/api/v1/search/results", url.Values{"q": {searchAtCutQuery}, "project": {"PSAV"}})
	w.warmPool(t)
	if _, run := w.search(t, target); !run.beside() || len(run.exports) != 1 {
		t.Errorf("a search of PSAV ran %s, want one export and its arms on a backend of their own", run)
	}
	ctx := context.Background()
	tx, err := w.database.Pool.BeginTx(ctx, presentSearchTx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if !w.served.embeddingProjectKeysFilled(ctx, tx) {
		t.Fatal("control: the fill flag reads not done, so the search reads no flag and holds no savepoint")
	}
	var snapshot string
	var pgErr *pgconn.PgError
	if err := tx.QueryRow(ctx, meaningArmsExportSQL).Scan(&snapshot); !errors.As(err, &pgErr) || pgErr.Code != "25001" {
		t.Errorf("control: an export after the fill flag's read answered %q and %v, want SQLSTATE 25001", snapshot, err)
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
