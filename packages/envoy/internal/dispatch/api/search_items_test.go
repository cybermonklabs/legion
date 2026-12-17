package api

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/searchtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// searchItemsAuthor writes every item below and is the person a visibility row reserves an item's
// node for; searchItemsReader is anybody else.
var (
	searchItemsAuthor = model.Actor{Kind: "user", ID: "alice"}
	searchItemsReader = model.Actor{Kind: "user", ID: "bob"}
)

// searchItemsAuthorJSON is searchItemsAuthor as an item's author column holds it.
const searchItemsAuthorJSON = `{"kind":"user","id":"alice"}`

// searchItemsStatement is one statement of a write, run in the write's transaction.
type searchItemsStatement struct {
	sql  string
	args []any
}

func searchItemsSQL(sql string, args ...any) searchItemsStatement {
	return searchItemsStatement{sql: sql, args: args}
}

// searchItemsRun runs statements, in order, in tx.
func searchItemsRun(ctx context.Context, tx pgx.Tx, statements []searchItemsStatement) error {
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement.sql, statement.args...); err != nil {
			return fmt.Errorf("%s: %w", strings.Join(strings.Fields(statement.sql), " "), err)
		}
	}
	return nil
}

// searchItemsCommit runs statements as one transaction of their own, as a person's write is.
func searchItemsCommit(t *testing.T, database *store.Store, what string, statements []searchItemsStatement) {
	t.Helper()
	if err := pgx.BeginFunc(context.Background(), database.Pool, func(tx pgx.Tx) error {
		return searchItemsRun(context.Background(), tx, statements)
	}); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// seedSearchItemsParent stores the project every item below belongs to and SRCH-1, the issue the
// comments, asks and messages are written on. Neither is an item a row below writes.
func seedSearchItemsParent(t *testing.T, database *store.Store) {
	t.Helper()
	searchItemsCommit(t, database, "seed the project and the posts' issue", []searchItemsStatement{
		searchItemsSQL(`insert into projects (key, name, default_assignee) values ('SRCH', 'Search', 'alice@d.example')`),
		insertSearchIssue("SRCH-1", 1, "The posts' issue"),
	})
}

// The writes of each kind, each the statements an item's write sends.

func insertSearchIssue(key string, number int, title string) searchItemsStatement {
	return searchItemsSQL(`
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, 'SRCH', $2, $3, $4, $5)`, key, number, title, searchItemsAuthorJSON, fmt.Sprintf("%08d", number))
}

// insertSearchDocument stores a document of the project with one version holding markdown: the
// issue's primary document where issueKey is not empty, a project document otherwise.
func insertSearchDocument(id, issueKey, slug, name, markdown string) []searchItemsStatement {
	var issue *string
	if issueKey != "" {
		issue = &issueKey
	}
	return []searchItemsStatement{
		searchItemsSQL(`
			insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ($1, $2, 'SRCH', $3, $4, 'doc', $2::text is not null, $5)`, id, issue, slug, name, searchItemsAuthorJSON),
		insertSearchVersion(id, 1, markdown),
	}
}

func insertSearchVersion(artifact string, number int, markdown string) searchItemsStatement {
	return searchItemsSQL(`insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, $3, '[]')`,
		artifact, number, markdown)
}

// deleteSearchDocument removes a document as the removal route does (api/artifact_removal.go): its
// versions and its document_search row, then the artifact.
func deleteSearchDocument(id string) []searchItemsStatement {
	return []searchItemsStatement{
		searchItemsSQL(`delete from artifact_versions where artifact_id = $1`, id),
		searchItemsSQL(`delete from document_search where artifact_id = $1`, id),
		searchItemsSQL(`delete from artifacts where id = $1`, id),
	}
}

func insertSearchComment(id, body string) searchItemsStatement {
	return searchItemsSQL(`insert into comments (id, issue_key, author, body) values ($1, 'SRCH-1', $2, $3)`,
		id, searchItemsAuthorJSON, body)
}

func insertSearchAsk(id, question string) searchItemsStatement {
	return searchItemsSQL(`insert into asks (id, issue_key, author, question) values ($1, 'SRCH-1', $2, $3)`,
		id, searchItemsAuthorJSON, question)
}

// settleSearchAsk answers the ask through the one row write asks.Settle sends, which names state,
// answer and resolution.
func settleSearchAsk(id, text string) searchItemsStatement {
	return searchItemsSQL(`update asks set state = 'answered', answer = $2::jsonb, resolution = null where id = $1::uuid`,
		id, fmt.Sprintf(`{"user":"alice","selected":[],"text":%q,"at":"2026-12-01T00:00:00Z"}`, text))
}

func insertSearchMessage(id, body string) searchItemsStatement {
	return searchItemsSQL(`insert into messages (id, issue_key, author, body) values ($1, 'SRCH-1', $2, $3)`,
		id, searchItemsAuthorJSON, body)
}

// searchItemState is the columns of an item's row a reader of the table compares: the node it
// names, its name, its text and its vector.
type searchItemState struct {
	nodeKind, nodeID, name, text, search string
}

// searchItemKey is an item as search_items keys it.
type searchItemKey struct{ kind, id string }

// expectedSearchItems is the row every searchable item should have, by its key, its name made as
// the design makes it: read from the live tables apart from the store's own read
// (searchtest.ExpectedItemsQuery).
func expectedSearchItems(t *testing.T, database *store.Store, where string, args ...any) map[searchItemKey]searchItemState {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select kind, id, node_kind, node_id, first, second, text, search from (`+searchtest.ExpectedItemsQuery+`) e `+where, args...)
	if err != nil {
		t.Fatalf("read the items the design expects: %v", err)
	}
	defer rows.Close()
	expected := map[searchItemKey]searchItemState{}
	for rows.Next() {
		var key searchItemKey
		var first, second string
		var state searchItemState
		if err := rows.Scan(&key.kind, &key.id, &state.nodeKind, &state.nodeID, &first, &second, &state.text, &state.search); err != nil {
			t.Fatalf("read an item the design expects: %v", err)
		}
		switch key.kind {
		case "issue":
			state.name = store.SearchNameOfIssue(first, second)
		case "document":
			state.name = store.SearchNameOfDocument(first, second)
		}
		expected[key] = state
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the items the design expects: %v", err)
	}
	return expected
}

// storedSearchItems is every row search_items holds, by its key, that where admits.
func storedSearchItems(t *testing.T, database *store.Store, where string, args ...any) map[searchItemKey]searchItemState {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select kind, id, node_kind, node_id, name, text, search::text from search_items `+where, args...)
	if err != nil {
		t.Fatalf("read search_items: %v", err)
	}
	defer rows.Close()
	stored := map[searchItemKey]searchItemState{}
	for rows.Next() {
		var key searchItemKey
		var state searchItemState
		if err := rows.Scan(&key.kind, &key.id, &state.nodeKind, &state.nodeID, &state.name, &state.text, &state.search); err != nil {
			t.Fatalf("read a row of search_items: %v", err)
		}
		stored[key] = state
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read search_items: %v", err)
	}
	return stored
}

// awaitSearchItem waits until the table's row of the item, or its having none, is what the live
// tables give it, and answers that row.
func awaitSearchItem(t *testing.T, database *store.Store, key searchItemKey) (searchItemState, bool) {
	t.Helper()
	const where = `where kind = $1 and id = $2`
	type reading struct {
		stored, live searchItemState
		held, wanted bool
	}
	read := testwait.Until(t, fmt.Sprintf("search_items' row of %s %s, or its having none, to be what the live tables give it", key.kind, key.id),
		func() (reading, bool) {
			live, wanted := expectedSearchItems(t, database, where, key.kind, key.id)[key]
			stored, held := storedSearchItems(t, database, where, key.kind, key.id)[key]
			return reading{stored: stored, live: live, held: held, wanted: wanted}, wanted == held && stored == live
		})
	return read.stored, read.held
}

// searchItemVisibleTo answers whether a read that joins the item's row to the node it names, as
// today's arm joins its item's node (refs.VisibleEnd), answers the row to who.
func searchItemVisibleTo(t *testing.T, database *store.Store, key searchItemKey, who model.Actor) bool {
	t.Helper()
	var visible bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from search_items s where s.kind = $1 and s.id = $2 and `+
		refs.VisibleEnd(searchRowKinds, "s.node_kind", "s.node_id", true, "$3")+`)`,
		key.kind, key.id, refs.VisibilityArg(who)).Scan(&visible); err != nil {
		t.Fatalf("read %s %s through its node as %s: %v", key.kind, key.id, who.ID, err)
	}
	return visible
}

// reserveSearchItemNode seeds the node of kind and id reserved for searchItemsAuthor straight into
// the store, as the rows a write that asked for `author` would store
// (graphseedtest.SeedAuthorOnly), since the store's writers take no node reserved for its author
// of the kinds a search row names (graphstore.ErrVisibilityNotAdmitted), as
// refs/author_private_reads_test.go's reserveForAuthor does.
func reserveSearchItemNode(ctx context.Context, tx pgx.Tx, kind, id string) error {
	return graphseedtest.SeedAuthorOnly(ctx, tx, graphstore.Node{
		Kind: kind, ID: id, Supertag: kind, State: graphstore.StateLive,
		MadeAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), MadeBy: searchItemsAuthor, SourceEvent: graphstore.NoEvent,
	})
}

// writeBesideALockedTable makes a write while another transaction holds search_items in access
// exclusive mode, which every statement that touches the table waits behind, and the writer gives
// up a wait on any lock after 2 s: so a write returns only if nothing in it, no trigger included,
// touches the table. It answers how many queue rows the write left for key, counted while the lock
// still holds: a worker batch that took them waits on the table too, so it has committed nothing.
func writeBesideALockedTable(t *testing.T, database *store.Store, key searchItemKey, write func(context.Context, pgx.Tx) error) int64 {
	t.Helper()
	ctx := context.Background()
	var before int64
	if err := database.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from search_items_queue`).Scan(&before); err != nil {
		t.Fatalf("read the queue's last row: %v", err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds search_items: %v", err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `lock table search_items in access exclusive mode`); err != nil {
		t.Fatalf("lock search_items: %v", err)
	}
	writeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := pgx.BeginFunc(writeCtx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(writeCtx, `set local lock_timeout = '2s'`); err != nil {
			return err
		}
		return write(writeCtx, tx)
	}); err != nil {
		t.Fatalf("the write of %s %s failed while another transaction held search_items, so it waits on the table "+
			"inside the person's transaction: %v", key.kind, key.id, err)
	}
	var queued int64
	if err := database.Pool.QueryRow(ctx,
		`select count(*) from search_items_queue where id > $1 and kind = $2 and item_id = $3`,
		before, key.kind, key.id).Scan(&queued); err != nil {
		t.Fatalf("count the queue rows of %s %s: %v", key.kind, key.id, err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let search_items go: %v", err)
	}
	return queued
}

// startSearchItemsWorker runs the worker loop as the boot runs it, until the test ends.
func startSearchItemsWorker(t *testing.T, database *store.Store) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		RunSearchItemsWorker(ctx, database)
	}()
	testcleanup.Add(t, func() {
		stop()
		<-stopped
	})
}

// wokenLoopWait is one report of a woken loop's Waiting (duty.WokenLoop.Waiting): the moment its
// one timer is armed for, with ok true, or ok false for a rest, in which it holds no timer and
// waits for a wake alone; and how many passes the loop had run before it.
type wokenLoopWait struct {
	at     time.Time
	ok     bool
	passes int64
}

// wokenLoopRun is a run of a woken loop that counts its passes and reports each wait it is about
// to make on waits, where the loop stays until the test lets it go on (release, next): so the test
// reads what the loop did after each pass, and the loop does nothing while the test reads.
type wokenLoopRun struct {
	waits  chan wokenLoopWait
	resume chan struct{}
	held   bool
	passes atomic.Int64
}

// runWokenLoop runs the loop build makes, of the run's own context, as duty.RunWoken runs every
// loop, with its passes counted and each wait reported (wokenLoopRun), until the test ends, and
// waits for it to return before the test's own cleanups go on.
func runWokenLoop(t *testing.T, build func(ctx context.Context) duty.WokenLoop) *wokenLoopRun {
	t.Helper()
	run := &wokenLoopRun{waits: make(chan wokenLoopWait), resume: make(chan struct{})}
	ctx, stop := context.WithCancel(context.Background())
	loop := build(ctx)
	pass := loop.Pass
	loop.Pass = func(ctx context.Context) time.Time {
		run.passes.Add(1)
		return pass(ctx)
	}
	loop.Waiting = func(at time.Time, ok bool) {
		select {
		case run.waits <- wokenLoopWait{at: at, ok: ok, passes: run.passes.Load()}:
		case <-ctx.Done():
			return
		}
		select {
		case <-run.resume:
		case <-ctx.Done():
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		duty.RunWoken(poolguard.WithTransactionTracking(ctx), loop)
	}()
	testcleanup.Add(t, func() {
		stop()
		testwait.Receive(t, "the loop to return", done)
	})
	return run
}

// release lets the loop go on from the wait the test took last, if the loop is held there.
func (r *wokenLoopRun) release(t *testing.T) {
	t.Helper()
	if r.held {
		testwait.Returns(t, "the loop to go on from its last wait", func() { r.resume <- struct{}{} })
		r.held = false
	}
}

// next lets the loop go on from the wait the test took last, and is its next report: the loop
// stays at that wait until the test's next call, or the test's end.
func (r *wokenLoopRun) next(t *testing.T, what string) wokenLoopWait {
	t.Helper()
	r.release(t)
	r.held = true
	return testwait.Receive(t, what, r.waits)
}

// restAfter lets the loop go on until the wait it reports after its passes-th pass, and fails
// unless that wait is a rest, which holds no timer: no pass the loop makes later may come of
// anything but a wake.
func (r *wokenLoopRun) restAfter(t *testing.T, passes int64, what string) {
	t.Helper()
	for {
		wait := r.next(t, what)
		if wait.passes < passes {
			continue
		}
		if wait.ok {
			t.Fatalf("%s: after %d passes the worker arms a timer for %v, want a rest", what, wait.passes, wait.at)
		}
		return
	}
}

// A write of a searched item reaches search_items through the dispatch_events notification its
// queue row's statement sends (EventsChannel), and through no timer of the worker's. The worker's
// loop runs as RunSearchItemsWorker runs it, on the wake it takes of the database's listener hub
// (searchItemsWake), with its gap and its retries on the real clock. Its boot pass, and the one
// pass the hub's LISTEN gives its wake (pglisten.Hub.Wake), each end, the second in a rest, a wait
// that holds no timer. A comment written on SRCH-1, which appends no event, then wakes it: the
// pass after it ends in a rest, and the comment's row is in search_items as the live tables give
// it, which only that pass can have written.
//
// Negative controls: with the queue's trigger notifying another channel than dispatch_events, or
// with the worker woken on another channel than the one the trigger notifies (searchItemsWake), no
// pass comes after the comment; and a worker that drains every second arms a timer after its
// second pass.
func TestAWriteReachesSearchItemsOnItsNotify(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	run := runWokenLoop(t, func(context.Context) duty.WokenLoop {
		return searchItemsWorker(database, searchItemsWake(database), clock.Real())
	})
	run.restAfter(t, 2, "the worker's wait after its boot pass and the pass the hub's LISTEN owes it")

	comment := searchItemKey{"comment", uuid.NewString()}
	searchItemsCommit(t, database, "write a comment on SRCH-1", []searchItemsStatement{insertSearchComment(comment.id, "A comment about the quokka.")})
	run.restAfter(t, 3, "the worker's wait after the comment's notification")
	const where = `where kind = $1 and id = $2`
	live, wanted := expectedSearchItems(t, database, where, comment.kind, comment.id)[comment]
	stored, held := storedSearchItems(t, database, where, comment.kind, comment.id)[comment]
	if !wanted || !held || stored != live {
		t.Fatalf("search_items holds %+v (a row: %v) for the comment after the pass its notification woke, want %+v (a row: %v)", stored, held, live, wanted)
	}
}

// A write that queues a searched item and appends no event wakes the worker in its own commit,
// through the dispatch_events notification its queue row's statement sends: the decided-wording
// restore's update of an ask's wording (docs.Service.RestoreDecidedWordings), sent here as its
// update statement sends it, and a batch of the document_search fill (store.FillDocumentSearch),
// run as the boot runs it. The worker's loop runs as RunSearchItemsWorker runs it, on the wake it
// takes of the database's listener hub (searchItemsWake), with its gap and its retries on the real
// clock, and rests after its boot pass and the pass the hub's LISTEN owes it. Each write is then
// followed by one pass that ends in a rest, after which the written item's row in search_items is
// what the live tables give it, which only that pass can have written: before it the ask's row
// held its other wording and the document, whose document_search row the fill had not written,
// had none.
//
// Negative control: a queue trigger that notifies nothing, so that only a commit that appends an
// event sends dispatch_events, leaves the worker at rest after the restore's commit.
func TestAQueueWriteWithNoEventWakesTheWorker(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	ask := searchItemKey{"ask", uuid.NewString()}
	document := searchItemKey{"document", uuid.NewString()}
	seed := []searchItemsStatement{insertSearchAsk(ask.id, "Which index holds the tapir?")}
	seed = append(seed, insertSearchDocument(document.id, "", "fill-notes-md", "fill-notes.md", "Notes on the pelican.")...)
	seed = append(seed,
		searchItemsSQL(`delete from document_search where artifact_id = $1`, document.id),
		searchItemsSQL(`update document_search_backfill set artifact_id = '00000000-0000-0000-0000-000000000000', done = false`))
	searchItemsCommit(t, database, "seed an ask, and a document whose document_search row the fill has still to write", seed)
	run := runWokenLoop(t, func(context.Context) duty.WokenLoop {
		return searchItemsWorker(database, searchItemsWake(database), clock.Real())
	})
	run.restAfter(t, 2, "the worker's wait after its boot pass and the pass the hub's LISTEN owes it")
	const where = `where kind = $1 and id = $2`
	if stored, held := storedSearchItems(t, database, where, ask.kind, ask.id)[ask]; !held || strings.Contains(stored.text, "capybara") {
		t.Fatalf("before the restore search_items holds %+v (a row: %v) for the ask, want its row with the wording it was seeded with", stored, held)
	}
	if stored, held := storedSearchItems(t, database, where, document.kind, document.id)[document]; held {
		t.Fatalf("before the fill search_items holds %+v for the document, whose document_search row is gone, want no row", stored)
	}

	searchItemsCommit(t, database, "restore the ask's decided wording", []searchItemsStatement{searchItemsSQL(`
		update asks set (question, options, multiple, urgency) = ('Which index holds the capybara?', options, multiple, urgency)
		 where id = $1::uuid`, ask.id)})
	run.restAfter(t, 3, "the worker's wait after the restore's commit")
	live, wanted := expectedSearchItems(t, database, where, ask.kind, ask.id)[ask]
	stored, held := storedSearchItems(t, database, where, ask.kind, ask.id)[ask]
	if !wanted || !held || stored != live || !strings.Contains(stored.text, "capybara") {
		t.Fatalf("search_items holds %+v (a row: %v) for the ask after the pass the restore's commit woke, want %+v (a row: %v)", stored, held, live, wanted)
	}

	if written, err := database.FillDocumentSearch(testwait.Context(t)); err != nil || written == 0 {
		t.Fatalf("the document_search fill wrote %d rows (%v), want the document's row among them", written, err)
	}
	run.restAfter(t, 4, "the worker's wait after the fill's commit")
	live, wanted = expectedSearchItems(t, database, where, document.kind, document.id)[document]
	stored, held = storedSearchItems(t, database, where, document.kind, document.id)[document]
	if !wanted || !held || stored != live {
		t.Fatalf("search_items holds %+v (a row: %v) for the document after the pass the fill's commit woke, want %+v (a row: %v)", stored, held, live, wanted)
	}
}

// An idle worker sends no statement, and a pass that finds the queue empty sends one, a read that
// takes no lock. The loop runs as RunSearchItemsWorker runs it, on a store whose pool counts every
// statement it sends and gives up a wait on a lock after 2 s, on a wake the test signals as the
// listener hub does, and on a fake clock. Its boot pass finds the queue empty, sends one statement
// and ends in a rest, holding no timer. An hour on its clock then sends nothing. Another
// transaction then takes the lock every batch takes first (store's lockSearchItemsQuery), and a
// wake runs one pass, which sends one statement and ends in a rest: a pass that waited on the lock
// would fail at the lock_timeout and arm the worker's retry.
//
// Negative controls: a worker that drains every second arms a timer after its boot pass; and a
// worker whose pass drains the empty queue sends a batch's statements in its boot pass and, behind
// the held lock, arms its retry.
func TestAnIdleWorkerSendsNoStatement(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	counter := &storetest.StatementCounter{}
	counted := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, map[string]string{"lock_timeout": "2s"})}
	fake := clocktest.New(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC))
	wake := make(chan struct{}, 1)
	run := runWokenLoop(t, func(context.Context) duty.WokenLoop { return searchItemsWorker(counted, wake, fake) })
	run.next(t, "the worker's wait before its boot pass")
	if rest := run.next(t, "the worker's wait after its boot pass"); rest.ok || rest.passes != 1 {
		t.Fatalf("after its boot pass found the queue empty the worker waits %+v, want a rest after one pass", rest)
	}
	if sent := counter.Count(); sent != 1 {
		t.Errorf("the boot pass over an empty queue sent %d statements, want 1: the read of whether the queue holds a row", sent)
	}
	run.release(t)
	fake.Advance(time.Hour)

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the batches' lock: %v", err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)`); err != nil {
		t.Fatalf("take the batches' lock: %v", err)
	}
	wake <- struct{}{}
	run.next(t, "the worker's wait for the pass the wake owes")
	if rest := run.next(t, "the worker's wait after the woken pass"); rest.ok || rest.passes != 2 {
		t.Fatalf("after an hour on its clock and one wake, with the batches' lock held elsewhere, the worker waits %+v, want a rest after two passes: "+
			"its boot pass and the wake's, none for the hour, and no retry of a pass that waited on the lock", rest)
	}
	if sent := counter.Count(); sent != 2 {
		t.Errorf("the boot pass, the hour and the woken pass over an empty queue sent %d statements, want 2: one read of the queue in each pass", sent)
	}
}

// A statement that queues a row of search_items_queue notifies dispatch_events (EventsChannel),
// and one that queues no row notifies nothing. The wakes are the database's listener hub's; a
// notification on a marker channel sent after the insert of no row, which the hub's one
// connection delivers in commit order, says that the insert's commit sent nothing.
//
// Negative controls: a statement trigger that notifies without reading its transition table fails
// the insert of no row, and a trigger that notifies another channel fails the insert of one.
func TestOnlyAQueueInsertThatQueuedARowNotifies(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	queued := database.Pool.Wake(EventsChannel)
	marker := database.Pool.Wake("search_items_queue_test_marker")
	testwait.Receive(t, "the queue's wake once its LISTEN stands", queued)
	testwait.Receive(t, "the marker's wake once its LISTEN stands", marker)
	ctx := testwait.Context(t)
	if _, err := database.Pool.Exec(ctx, `insert into search_items_queue (kind, item_id) select 'issue', 'SRCH-404' where false`); err != nil {
		t.Fatalf("insert no row into search_items_queue: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `select pg_notify('search_items_queue_test_marker', '')`); err != nil {
		t.Fatalf("notify the marker: %v", err)
	}
	testwait.Receive(t, "the marker after the insert of no row", marker)
	select {
	case <-queued:
		t.Fatal("an insert that queued no row signalled the wake on dispatch_events, want no notification")
	default:
	}
	if _, err := database.Pool.Exec(ctx, `insert into search_items_queue (kind, item_id) values ('issue', 'SRCH-404')`); err != nil {
		t.Fatalf("queue a row: %v", err)
	}
	testwait.Receive(t, "the wake on dispatch_events after an insert that queued a row", queued)
}

// Every write of a searched item stays off search_items, and the worker brings the table to it:
// for each of the five kinds, an insert, a change of its text or name, a deletion, and a change of
// who may see it.
//
// Each write runs while another transaction holds the table in access exclusive mode, under a
// 2 s lock_timeout, so a write that touched the table would fail rather than return; each but the
// visibility write leaves a queue row for its item, and the visibility write leaves none. Then,
// with the real worker loop running, each insert, change and deletion reaches the table as the
// design gives the row, read from the live tables apart from the store's own read
// (searchtest.ExpectedItemsQuery). The writes are raw SQL that appends no event, as a maintenance
// writer or an older build writes them, so the worker reaches each through the dispatch_events
// notification its queue row's statement sends. After the change of who may see an item its row
// is as it was, it names the item's node, and a read that joins it to that node through
// refs.VisibleEnd answers it to its author alone.
//
// Negative controls: a kind's trigger dropped (comments_search_items_queue) fails that kind's
// rows, with no queue row and a row that never comes; a trigger function that also inserts into
// search_items fails its kind's first write on the lock; a queue trigger that notifies nothing,
// so that only a commit that appends an event sends dispatch_events, fails the first row; and a
// node the row does not name (a document row naming its uuid) fails the visibility row.
//
// The latency the worker is held to is TestTheSearchWorkerBringsEachWriteToTheTableWithinItsLatency's.
func TestSearchTableFollowsWritesOffTheWritePath(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	startSearchItemsWorker(t, database)

	issue := searchItemKey{"issue", "SRCH-2"}
	spec := uuid.NewString()
	document := searchItemKey{"document", uuid.NewString()}
	comment := searchItemKey{"comment", uuid.NewString()}
	ask := searchItemKey{"ask", uuid.NewString()}
	message := searchItemKey{"message", uuid.NewString()}
	statements := func(statements ...searchItemsStatement) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error { return searchItemsRun(ctx, tx, statements) }
	}

	// Each item's writes in the order they are made, a kind's rows one after another. A row with
	// no write is the change of who may see the item; holds is a word its text holds after the
	// write, and name its name where the write changed it.
	rows := []struct {
		key          searchItemKey
		write, holds string
		name         string
		apply        func(context.Context, pgx.Tx) error
	}{
		{key: issue, write: "insert", holds: "zephyr",
			apply: statements(append([]searchItemsStatement{insertSearchIssue(issue.id, 2, "Issue zephyr")},
				insertSearchDocument(spec, issue.id, "spec", "spec.md", "The first spec.")...)...)},
		{key: issue, write: "title", holds: "quokka", name: "srch 2 issue quokka",
			apply: statements(searchItemsSQL(`update issues set title = 'Issue quokka' where key = $1`, issue.id))},
		{key: issue, write: "spec version", holds: "narwhal",
			apply: statements(insertSearchVersion(spec, 2, "The spec now names the narwhal."))},
		{key: issue, write: "visibility"},
		{key: issue, write: "delete",
			apply: statements(append(deleteSearchDocument(spec), searchItemsSQL(`delete from issues where key = $1`, issue.id))...)},

		{key: document, write: "insert", holds: "walrus",
			apply: statements(insertSearchDocument(document.id, "", "design-notes-md", "design-notes.md", "Notes on the walrus.")...)},
		{key: document, write: "rename", holds: "Infra_Controller", name: "infra controller",
			apply: statements(searchItemsSQL(`update artifacts set name = 'Infra_Controller.md', slug = 'infra-controller-md' where id = $1`, document.id))},
		{key: document, write: "version", holds: "axolotl",
			apply: statements(insertSearchVersion(document.id, 2, "The second version names the axolotl."))},
		{key: document, write: "visibility"},
		{key: document, write: "delete", apply: statements(deleteSearchDocument(document.id)...)},

		{key: comment, write: "insert", holds: "pangolin",
			apply: statements(insertSearchComment(comment.id, "A comment about the pangolin."))},
		{key: comment, write: "body", holds: "okapi",
			apply: statements(searchItemsSQL(`update comments set body = 'The okapi, edited.', edited_at = now() where id = $1`, comment.id))},
		{key: comment, write: "visibility"},
		{key: comment, write: "delete", apply: statements(searchItemsSQL(`delete from comments where id = $1`, comment.id))},

		{key: ask, write: "insert", holds: "tapir",
			apply: statements(insertSearchAsk(ask.id, "Which index holds the tapir?"))},
		{key: ask, write: "answer", holds: "capybara",
			apply: statements(settleSearchAsk(ask.id, "The capybara's index."))},
		{key: ask, write: "visibility"},
		{key: ask, write: "delete", apply: statements(searchItemsSQL(`delete from asks where id = $1`, ask.id))},

		{key: message, write: "insert", holds: "wombat",
			apply: statements(insertSearchMessage(message.id, "A message about the wombat."))},
		{key: message, write: "body", holds: "gecko",
			apply: statements(searchItemsSQL(`update messages set body = 'The gecko, edited.', edited_at = now() where id = $1`, message.id))},
		{key: message, write: "visibility"},
		{key: message, write: "delete", apply: statements(searchItemsSQL(`delete from messages where id = $1`, message.id))},
	}
	failed := map[string]bool{}
	for _, row := range rows {
		if failed[row.key.kind] {
			continue
		}
		passed := t.Run(row.key.kind+" "+row.write, func(t *testing.T) {
			if row.apply == nil {
				followVisibilityOffTheTable(t, database, row.key)
				return
			}
			if queued := writeBesideALockedTable(t, database, row.key, row.apply); queued == 0 {
				t.Errorf("the write queued no row for %s %s, so no worker batch would write it", row.key.kind, row.key.id)
			}
			state, held := awaitSearchItem(t, database, row.key)
			switch {
			case row.write == "delete":
				if held {
					t.Errorf("search_items still holds %s %s after its deletion", row.key.kind, row.key.id)
				}
			case !held:
				t.Errorf("search_items holds no row for %s %s after its %s", row.key.kind, row.key.id, row.write)
			case !strings.Contains(state.text, row.holds):
				t.Errorf("%s %s's text after its %s is %q, which does not hold %q", row.key.kind, row.key.id, row.write, state.text, row.holds)
			case row.name != "" && state.name != row.name:
				t.Errorf("%s %s's name after its %s is %q, want %q", row.key.kind, row.key.id, row.write, state.name, row.name)
			}
		})
		if !passed {
			failed[row.key.kind] = true
		}
	}
}

// The latency the search items worker is held to: with the real worker loop running, 210 writes
// one after another, cycling through the five kinds and through an insert, a change of text and a
// deletion of each item, each timed from its commit to the moment a read of the table every 10 ms
// shows it (followWritesWithinTheLatency). The 95th percentile, nearest rank, is at most 2 s.
//
// Negative control: a worker that drains only every 5 s, woken by nothing else, fails the
// latency, its p95 near 5 s.
func TestTheSearchWorkerBringsEachWriteToTheTableWithinItsLatency(t *testing.T) {
	// Not parallel: the latency is the two seconds at p95 the worker is held to, and a parallel
	// test's load would be in it.
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	startSearchItemsWorker(t, database)
	followWritesWithinTheLatency(t, database)
}

// followVisibilityOffTheTable reserves the item's node for its author and holds the table to
// it: the write queues nothing, the row is as it was, and the read through the node it names
// answers the row to the author alone.
func followVisibilityOffTheTable(t *testing.T, database *store.Store, key searchItemKey) {
	t.Helper()
	before, held := awaitSearchItem(t, database, key)
	if !held {
		t.Fatalf("search_items holds no row for %s %s to read through its node", key.kind, key.id)
	}
	if !searchItemVisibleTo(t, database, key, searchItemsReader) {
		t.Fatalf("%s %s's row is hidden from %s before its node is reserved, so the reads below prove nothing", key.kind, key.id, searchItemsReader.ID)
	}
	if queued := writeBesideALockedTable(t, database, key, func(ctx context.Context, tx pgx.Tx) error {
		return reserveSearchItemNode(ctx, tx, before.nodeKind, before.nodeID)
	}); queued != 0 {
		t.Errorf("reserving %s %s's node for its author queued %d rows; a change of who may see an item writes nothing to the table", key.kind, key.id, queued)
	}
	// One batch of the worker's own: it takes the lock every batch takes, so it returns only once
	// any batch in flight has committed, and it would take and write a row the write had queued.
	if _, err := database.DrainSearchItemsQueue(context.Background()); err != nil {
		t.Fatalf("drain the search items queue after reserving %s %s's node: %v", key.kind, key.id, err)
	}
	after, held := storedSearchItems(t, database, `where kind = $1 and id = $2`, key.kind, key.id)[key]
	if !held || after != before {
		t.Errorf("%s %s's row after its node was reserved is %v (a row: %v), want it as it was: %v", key.kind, key.id, after, held, before)
	}
	if !searchItemVisibleTo(t, database, key, searchItemsAuthor) {
		t.Errorf("a read through %s %s's node does not answer its row to its author", key.kind, key.id)
	}
	if searchItemVisibleTo(t, database, key, searchItemsReader) {
		t.Errorf("a read through %s %s's node answers its row to %s, whom the node is reserved from: the row names %s %s",
			key.kind, key.id, searchItemsReader.ID, after.nodeKind, after.nodeID)
	}
}

// searchItemsLatencyItem is one item of the latency run: the kind and id it is keyed by, and
// the statements of its insert, its change of text and its deletion, the first two each leaving a
// word of its own in its text.
type searchItemsLatencyItem struct {
	key                      searchItemKey
	inserted, changed        string
	insert, change, deletion []searchItemsStatement
}

// searchItemsLatencyItems is n items, the five kinds in turn.
func searchItemsLatencyItems(n int) []searchItemsLatencyItem {
	items := make([]searchItemsLatencyItem, 0, n)
	for i := range n {
		item := searchItemsLatencyItem{inserted: fmt.Sprintf("inserted%03d", i), changed: fmt.Sprintf("changed%03d", i)}
		switch i % 5 {
		case 0:
			number := 100 + i
			item.key = searchItemKey{"issue", fmt.Sprintf("SRCH-%d", number)}
			item.insert = []searchItemsStatement{insertSearchIssue(item.key.id, number, "Issue "+item.inserted)}
			item.change = []searchItemsStatement{searchItemsSQL(`update issues set title = $2 where key = $1`, item.key.id, "Issue "+item.changed)}
			item.deletion = []searchItemsStatement{searchItemsSQL(`delete from issues where key = $1`, item.key.id)}
		case 1:
			item.key = searchItemKey{"document", uuid.NewString()}
			slug := fmt.Sprintf("latency-%03d", i)
			item.insert = insertSearchDocument(item.key.id, "", slug, slug+".md", "Notes, "+item.inserted+".")
			item.change = []searchItemsStatement{insertSearchVersion(item.key.id, 2, "Notes, "+item.changed+".")}
			item.deletion = deleteSearchDocument(item.key.id)
		case 2:
			item.key = searchItemKey{"comment", uuid.NewString()}
			item.insert = []searchItemsStatement{insertSearchComment(item.key.id, "A comment, "+item.inserted+".")}
			item.change = []searchItemsStatement{searchItemsSQL(`update comments set body = $2, edited_at = now() where id = $1`, item.key.id, "A comment, "+item.changed+".")}
			item.deletion = []searchItemsStatement{searchItemsSQL(`delete from comments where id = $1`, item.key.id)}
		case 3:
			item.key = searchItemKey{"ask", uuid.NewString()}
			item.insert = []searchItemsStatement{insertSearchAsk(item.key.id, "An ask, "+item.inserted+"?")}
			item.change = []searchItemsStatement{settleSearchAsk(item.key.id, "An answer, "+item.changed+".")}
			item.deletion = []searchItemsStatement{searchItemsSQL(`delete from asks where id = $1`, item.key.id)}
		case 4:
			item.key = searchItemKey{"message", uuid.NewString()}
			item.insert = []searchItemsStatement{insertSearchMessage(item.key.id, "A message, "+item.inserted+".")}
			item.change = []searchItemsStatement{searchItemsSQL(`update messages set body = $2, edited_at = now() where id = $1`, item.key.id, "A message, "+item.changed+".")}
			item.deletion = []searchItemsStatement{searchItemsSQL(`delete from messages where id = $1`, item.key.id)}
		}
		items = append(items, item)
	}
	return items
}

// followWritesWithinTheLatency makes the latency run: every item's insert, then every item's
// change, then every item's deletion, one write after another with a read of the table every
// 10 ms between them, so a write of an item comes only once the table shows its write before.
// Each write is timed from its commit to the first read that shows it. The reads are the
// measurement, so they keep their own pace, and the loop has no bound of its own: a write the
// table has not shown once the moment every testwait wait gives up has passed (testwait.GiveUpAt)
// fails the test, and a write that is only slow is timed as it is.
func followWritesWithinTheLatency(t *testing.T, database *store.Store) {
	t.Helper()
	const items, poll = 70, 10 * time.Millisecond
	giveUpAt, bounded := testwait.GiveUpAt(t)
	run := searchItemsLatencyItems(items)
	ids := make([]string, 0, len(run))
	for _, item := range run {
		ids = append(ids, item.key.id)
	}
	type pending struct {
		item      searchItemsLatencyItem
		committed time.Time
	}
	var latencies []time.Duration
	for _, stage := range []struct {
		name  string
		write func(searchItemsLatencyItem) []searchItemsStatement
		shows func(item searchItemsLatencyItem, state searchItemState, held bool) bool
	}{
		{"insert", func(item searchItemsLatencyItem) []searchItemsStatement { return item.insert },
			func(item searchItemsLatencyItem, state searchItemState, held bool) bool {
				return held && strings.Contains(state.text, item.inserted)
			}},
		{"change", func(item searchItemsLatencyItem) []searchItemsStatement { return item.change },
			func(item searchItemsLatencyItem, state searchItemState, held bool) bool {
				return held && strings.Contains(state.text, item.changed)
			}},
		{"deletion", func(item searchItemsLatencyItem) []searchItemsStatement { return item.deletion },
			func(_ searchItemsLatencyItem, _ searchItemState, held bool) bool { return !held }},
	} {
		var waiting []pending
		for next := 0; next < len(run) || len(waiting) > 0; {
			if next < len(run) {
				item := run[next]
				next++
				searchItemsCommit(t, database, fmt.Sprintf("the %s of %s %s", stage.name, item.key.kind, item.key.id), stage.write(item))
				waiting = append(waiting, pending{item: item, committed: time.Now()})
			}
			time.Sleep(poll)
			stored := storedSearchItems(t, database, `where id = any($1)`, ids)
			read := time.Now()
			kept := waiting[:0]
			for _, write := range waiting {
				state, held := stored[write.item.key]
				switch {
				case stage.shows(write.item, state, held):
					latencies = append(latencies, read.Sub(write.committed))
				case bounded && read.After(giveUpAt):
					t.Fatalf("the %s of %s %s is not in search_items %v after its commit, and the test binary's deadline is near",
						stage.name, write.item.key.kind, write.item.key.id, read.Sub(write.committed).Round(time.Millisecond))
				default:
					kept = append(kept, write)
				}
			}
			waiting = kept
		}
	}
	if len(latencies) != 3*items {
		t.Fatalf("timed %d writes, want %d", len(latencies), 3*items)
	}
	slices.Sort(latencies)
	rank := func(p float64) time.Duration { return latencies[int(math.Ceil(p*float64(len(latencies))))-1] }
	p50, p95, worst := rank(0.50), rank(0.95), latencies[len(latencies)-1]
	t.Logf("%d writes from commit to search_items, the worker's passes %v apart at least: p50 %v, p95 %v, max %v",
		len(latencies), searchItemsWorkerGap, p50, p95, worst)
	if p95 > 2*time.Second {
		t.Errorf("the 95th percentile of a write's way to search_items is %v, past the bound of 2 s", p95)
	}
}

// The fill is one pass over every searchable item, and the two processes of a roll must not both
// make it: it holds a connection of the lease pool for the whole of it, and the second would walk
// the same keyset behind the first. So this is two server processes on one database, each with a
// lease pool of its own. With items of every kind stored and the fill's record not done, the other
// process takes the lease search-items-fill, as the server takes it, and stands inside its pass.
// While it stands there this process writes no row of search_items and leaves the cursor where it
// was, however many times it tries. Once the holder lets go, this process takes the lease at its
// next try, writes the row of every item as the design gives it, records the fill done, and the
// fill returns. It runs on a clock the test moves try by try, so twenty tries cost no wall clock.
//
// Negative control: a fill that took no lease (database.FillSearchItems called without
// duty.Exclusive) fills under the held lease and fails the first check; seen failing so.
func TestSearchTableFillHoldsItsLease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	spec := uuid.NewString()
	searchItemsCommit(t, database, "seed an issue with its spec", append([]searchItemsStatement{insertSearchIssue("SRCH-2", 2, "A leased fill")},
		insertSearchDocument(spec, "SRCH-2", "spec", "spec.md", "The spec of the fill.")...))
	searchItemsCommit(t, database, "seed a project document",
		insertSearchDocument(uuid.NewString(), "", "notes-md", "notes.md", "Notes to fill."))
	searchItemsCommit(t, database, "seed a comment, an ask and a message", []searchItemsStatement{
		insertSearchComment(uuid.NewString(), "A comment to fill."),
		insertSearchAsk(uuid.NewString(), "An ask to fill?"),
		insertSearchMessage(uuid.NewString(), "A message to fill."),
	})
	// The items were stored before the triggers, as far as the fill can tell: no worker runs here,
	// the queue the triggers filled is emptied, and the record says no batch has moved.
	searchItemsCommit(t, database, "set the fill back to a pass not begun", []searchItemsStatement{
		searchItemsSQL(`delete from search_items`),
		searchItemsSQL(`delete from search_items_queue`),
		searchItemsSQL(`update search_items_fill set kind = '', id = '', done = false, completed_at = null`),
	})
	want := expectedSearchItems(t, database, "")
	kinds := map[string]bool{}
	for key := range want {
		kinds[key.kind] = true
	}
	if held := slices.Sorted(maps.Keys(kinds)); !slices.Equal(held, []string{"ask", "comment", "document", "issue", "message"}) {
		t.Fatalf("the fixture holds items of the kinds %v, want all five", held)
	}
	fake := clocktest.New(fillClockStart)

	// The other process, with a pool of its own on the same database, takes the lease through the
	// machinery the server takes it through and stands inside its pass.
	other := storetest.SecondProcess(t, database)
	otherCallers, err := other.Pool.Leases()
	if err != nil {
		t.Fatalf("open the other process's lease pool: %v", err)
	}
	otherLeases, err := otherCallers.For("search items fill test hold")
	if err != nil {
		t.Fatalf("reserve a caller of the other process's lease pool: %v", err)
	}
	taken, release := make(chan struct{}), make(chan struct{})
	// A failure above the release calls it too, so the holder's goroutine does not outlive the test.
	releaseHolder := sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, releaseHolder)
	held := make(chan bool, 1)
	go func() {
		held <- duty.Exclusive(ctx, nil, otherLeases, searchItemsFillLease, time.Time{}, 0, func(context.Context) {
			close(taken)
			<-release
		})
	}()
	testwait.Receive(t, "the other process's take of the search-items-fill lease", taken)

	// This process, as the boot starts it, on a clock the test moves try by try.
	leases := sweepLeases(t, database)
	fillCtx, stopFill := context.WithCancel(ctx)
	defer stopFill()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		runSearchItemsFillOn(fillCtx, fake, database, leases)
	}()

	// Its first try is made as the loop starts, with no move of the clock. A try that finds the
	// lease held arms its wait for the next; a fill that took the lease it should not have returns
	// there instead, arming nothing, and the test goes straight to the checks below, which read
	// the rows it wrote, since a wait for its next try would wait for an arm that never comes.
	firstTryReturned := testwait.Until(t, "the fill's first try to arm its wait before the next, or to return (whether it returned)", func() (bool, bool) {
		select {
		case <-returned:
			return true, true
		default:
			return false, len(fake.Armed()) > 0
		}
	})

	// Twenty of its retries pass while the lease is held elsewhere, and it writes nothing in any
	// of them. Each move is made once the try before it has armed its wait, so that try found the
	// lease held. The last move starts a twenty-first try, and the absence below is read only once
	// that try has armed its own wait in turn (afterTheLastSkip): every try the loop made by then
	// found the lease held and is over, and the next one waits for the test to move the clock.
	// That try has to find the lease held before the holder lets go, too: let go while that try
	// was still on its way to the lease, the holder would hand the lease to it rather than to the
	// next one, the fill would finish and return there, and no wait would ever be armed again for
	// the move after the release to find.
	var afterTheLastSkip []time.Time
	if !firstTryReturned {
		for range 20 {
			anotherFillTry(t, fake)
		}
		afterTheLastSkip = fake.AwaitArmed(t, "the fill's wait after the last try the held lease turned away", 1)
	}
	if written := countRows(t, database, `select count(*) from search_items`); written != 0 {
		t.Errorf("the fill wrote %d rows of search_items under a lease held elsewhere; want none", written)
	}
	var kind, id string
	var done bool
	if err := database.Pool.QueryRow(ctx, `select kind, id, done from search_items_fill`).Scan(&kind, &id, &done); err != nil {
		t.Fatalf("read the fill's record: %v", err)
	}
	if kind != "" || id != "" || done {
		t.Errorf("the skipped fill left the cursor at (%q, %q) done=%v; want it where it was and the pass not done", kind, id, done)
	}
	select {
	case <-returned:
		t.Fatal("the fill gave up while another process held the lease")
	default:
	}

	releaseHolder()
	if !testwait.Receive(t, "the other process's pass to return once the test released it", held) {
		t.Fatal("the other process never held the lease, so the tries above were free to fill and this test proves nothing")
	}

	// Its next try takes the lease the other process let go.
	fake.Set(afterTheLastSkip[0])
	testwait.Receive(t, "the fill to take the lease the other process let go, fill every item and return", returned)
	got := storedSearchItems(t, database, "")
	for key, wanted := range want {
		if row, filled := got[key]; !filled {
			t.Errorf("the fill wrote no row for %s %s", key.kind, key.id)
		} else if row != wanted {
			t.Errorf("the fill wrote %s %s as %v, want %v", key.kind, key.id, row, wanted)
		}
	}
	for key := range got {
		if _, wanted := want[key]; !wanted {
			t.Errorf("the fill wrote a row for %s %s, which no arm searches", key.kind, key.id)
		}
	}
	if err := database.Pool.QueryRow(ctx, `select done from search_items_fill`).Scan(&done); err != nil {
		t.Fatalf("read the fill's record: %v", err)
	}
	if !done {
		t.Error("the fill that took the lease did not record itself done, so every process would keep trying for the lease")
	}
}

// A completed original fill does not skip the count fill. Its existing cursor
// survives a skipped lease attempt and the next holder resumes it.
func TestBM25CountFillSharesLeaseAndResumes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	searchItemsCommit(t, database, "second issue", []searchItemsStatement{insertSearchIssue("SRCH-2", 2, "A second orchard"+strings.Repeat(" filler", 700))})
	drainSearchItems(t, ctx, database)
	searchItemsCommit(t, database, "resume count fill", []searchItemsStatement{
		searchItemsSQL(`delete from search_items_bm25_counts where kind = 'issue' and id = 'SRCH-2'`),
		searchItemsSQL(`update search_items_bm25_fill set kind = 'issue', id = 'SRCH-1', done = false`),
	})
	fake := clocktest.New(fillClockStart)
	leases := sweepLeases(t, database)
	runSearchItemsFillOn(ctx, fake, database, leases)

	holder, releaseHolder := holdSearchItemsFillLease(t, database, "BM25 counts lease test")
	fillCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		runBM25CountsFillOn(fillCtx, fake, database, leases, nil)
	}()
	armed := fake.AwaitArmed(t, "count fill retry after held lease", 1)
	missing := func() bool {
		t.Helper()
		var none bool
		if err := database.Pool.QueryRow(ctx, `select not exists (select from search_items_bm25_counts where kind = 'issue' and id = 'SRCH-2')`).Scan(&none); err != nil {
			t.Fatal(err)
		}
		return none
	}
	if !missing() {
		t.Fatal("count fill ran under another holder")
	}
	releaseHolder()
	if !testwait.Receive(t, "other holder releases lease", holder) {
		t.Fatal("negative control: the other process never held the lease")
	}
	t.Logf("control: another lease holder prevented the count fill from writing")
	fake.Set(armed[0])
	testwait.Receive(t, "count fill resumes after lease release", returned)
	var done bool
	if err := database.Pool.QueryRow(ctx, `select done from search_items_bm25_fill`).Scan(&done); err != nil || !done {
		t.Fatalf("count fill completion = %v, %v", done, err)
	}
	if missing() {
		t.Fatal("count fill did not resume: SRCH-2 has no counts")
	}
}

// A finished count fill takes no lease: the loop reads the record done and returns before it
// tries, so a lease another process holds neither turns it away nor arms a wait for another try.
// Negative control: the same loop with the record reopened tries the held lease and arms its wait.
func TestBM25CountFillDoneTakesNoLease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	searchItemsCommit(t, database, "a finished count fill", []searchItemsStatement{
		searchItemsSQL(`update search_items_bm25_fill set kind = '', id = '', done = true, completed_at = now()`),
	})
	leases := sweepLeases(t, database)
	holder, releaseHolder := holdSearchItemsFillLease(t, database, "BM25 counts done test")
	fake := clocktest.New(fillClockStart)
	fillCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		runBM25CountsFillOn(fillCtx, fake, database, leases, nil)
	}()
	testwait.Receive(t, "the finished count fill to return without trying for the lease", returned)
	if armed := fake.Armed(); len(armed) != 0 {
		t.Fatalf("the finished count fill armed %v, a wait for another try at the lease", armed)
	}
	searchItemsCommit(t, database, "reopen the count fill", []searchItemsStatement{
		searchItemsSQL(`update search_items_bm25_fill set done = false, completed_at = null`),
	})
	reopened := make(chan struct{})
	go func() {
		defer close(reopened)
		runBM25CountsFillOn(fillCtx, fake, database, leases, nil)
	}()
	fake.AwaitArmed(t, "control: the reopened count fill's wait after the held lease turned it away", 1)
	cancel()
	testwait.Receive(t, "the reopened count fill to stop with its context", reopened)
	releaseHolder()
	if !testwait.Receive(t, "other holder releases lease", holder) {
		t.Fatal("negative control: the other process never held the lease")
	}
	t.Log("control: the reopened count fill tried the held lease and armed its wait")
}

// holdSearchItemsFillLease takes searchItemsFillLease from a second process of database and holds
// it until release is called (or the test ends), answering a channel that receives whether that
// process held it once it lets go.
func holdSearchItemsFillLease(t *testing.T, database *store.Store, caller string) (<-chan bool, func()) {
	t.Helper()
	ctx := context.Background()
	other := storetest.SecondProcess(t, database)
	callers, err := other.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	holder, err := callers.For(caller)
	if err != nil {
		t.Fatal(err)
	}
	taken, release := make(chan struct{}), make(chan struct{})
	releaseHolder := sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, releaseHolder)
	held := make(chan bool, 1)
	go func() {
		held <- duty.Exclusive(ctx, nil, holder, searchItemsFillLease, time.Time{}, 0, func(context.Context) {
			close(taken)
			<-release
		})
	}()
	testwait.Receive(t, "other holder takes search items lease", taken)
	return held, releaseHolder
}

// The fill's loop stops on the one row that says the fill is over (store.SearchItemsFillDone),
// and a database without that row answers neither the pass nor the loop's own check: nothing in
// this release deletes it - 20261201082431 creates the table and inserts the row - so such a
// database was repaired by hand or restored from a dump taken before that migration, and the loop
// says so once and stops, as the embeddings fill's does
// (TestTheEmbeddingProjectKeyFillStopsWhenItsProgressRowIsGone).
//
// Negative control: a loop that does not read store.ErrSearchItemsFillGone as the record gone
// (runSearchItemsFillOn's gone set to nil) arms its wait for another try; seen failing so.
func TestSearchTableFillStopsWhenItsRecordRowIsGone(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault, searchItemsFillStopsWhenItsRecordIsGone).
	searchItemsFillStopsWhenItsRecordIsGone(t, "delete from search_items_fill")
}

// The same stop for the same reason, the table gone rather than the row in it: Postgres answers
// the whole statement 42P01 there where it answers no row here, and the store names both with one
// sentinel (store.ErrSearchItemsFillGone).
//
// Negative control: as the row's above; seen failing so.
func TestSearchTableFillStopsWhenItsRecordTableIsGone(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault, searchItemsFillStopsWhenItsRecordIsGone).
	searchItemsFillStopsWhenItsRecordIsGone(t, "drop table search_items_fill")
}

// searchItemsFillStopsWhenItsRecordIsGone runs the fill's loop on a database the statement gone
// has taken the fill's record from, and holds it to the two properties above: it returns, and it
// writes one error line. Its wait between tries runs on a fake clock the test never moves, so the
// loop either returns or arms that wait to try again, and the test waits for whichever comes
// first: an armed wait is the fact that it went on. Once it has returned it writes nothing more,
// so the lines it wrote by then are every line it writes.
func searchItemsFillStopsWhenItsRecordIsGone(t *testing.T, gone string) {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, gone); err != nil {
		t.Fatalf("take the fill's record away with %q: %v", gone, err)
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)

	leases := sweepLeases(t, database)
	fake := clocktest.New(fillClockStart)
	// Cancelled when the test ends, so a loop that did not stop stops with it rather than logging
	// on against a closed pool for the rest of the package's run.
	fillCtx, stopFill := context.WithCancel(ctx)
	defer stopFill()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		runSearchItemsFillOn(fillCtx, fake, database, leases)
	}()
	errorLines := func() []string {
		var failures []string
		for _, record := range records.Records() {
			if record.Level >= slog.LevelError {
				failures = append(failures, record.Message)
			}
		}
		return failures
	}
	stopped := testwait.Until(t, fmt.Sprintf("the fill to return after %q, or to arm its wait before another try (whether it returned)", gone), func() (bool, bool) {
		select {
		case <-returned:
			return true, true
		default:
			return false, len(fake.Armed()) > 0
		}
	})
	if !stopped {
		t.Fatalf("the fill wrote the error lines %v after %q and armed its wait for another try at %v rather than return, so it takes the lease every interval for the life of the process",
			errorLines(), gone, fake.Armed())
	}

	// The loop has returned, so no later interval brings another line of it.
	if failures := errorLines(); len(failures) != 1 {
		t.Errorf("the fill logged %d errors after %q, want the one line that says so: %v", len(failures), gone, failures)
	}
}
