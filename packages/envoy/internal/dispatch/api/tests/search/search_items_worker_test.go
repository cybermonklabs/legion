//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty/dutytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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

func searchItemVisibleTo(t *testing.T, database *store.Store, key searchItemKey, who model.Actor) bool {
	t.Helper()
	var visible bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from search_items s where s.kind = $1 and s.id = $2 and `+
		refs.VisibleEnd(searchkit.SearchRowKindsForTest, "s.node_kind", "s.node_id", true, "$3")+`)`,
		key.kind, key.id, refs.VisibilityArg(who)).Scan(&visible); err != nil {
		t.Fatalf("read %s %s through its node as %s: %v", key.kind, key.id, who.ID, err)
	}
	return visible
}

func reserveSearchItemNode(ctx context.Context, tx pgx.Tx, kind, id string) error {
	return graphseedtest.SeedAuthorOnly(ctx, tx, graphstore.Node{
		Kind: kind, ID: id, Supertag: kind, State: graphstore.StateLive,
		MadeAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), MadeBy: searchItemsAuthor, SourceEvent: graphstore.NoEvent,
	})
}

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

// A write of a searched item reaches search_items through the dispatch_events notification its
// queue row's statement sends (events.EventsChannel), and through no timer of the worker's. The worker's
// loop runs as RunSearchItemsWorker runs it, with its gap and its retries on the real clock, but on a
// wake on events.EventsChannel of a listener hub of the test's own (hubtest.Wakes). A server wakes it
// on events.SearchQueueChannel instead, with no notification (cmd/dispatch's configureWakes). Its boot
// pass, and the one pass the hub's LISTEN gives its wake (pglisten.Hub.Wake), each end, the second in
// a rest, a wait that holds no timer. A comment written on SRCH-1, which appends no event, then wakes
// it: the pass after it ends in a rest, and the comment's row is in search_items as the live tables
// give it, which only that pass can have written.
//
// Negative controls: with the queue's trigger notifying another channel than dispatch_events, or
// with the worker woken on another channel than the one the trigger notifies, no pass comes after
// the comment; and a worker that drains every second arms a timer after its second pass.
func TestAWriteReachesSearchItemsOnItsNotify(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	wake := hubtest.Wakes(t, database, events.EventsChannel)[0]
	run := apitest.RunWokenLoop(t, func(context.Context) duty.WokenLoop {
		return search.SearchItemsWorkerForTest(database, wake, clock.Real())
	})
	apitest.RestAfter(t, run, 2, "the worker's wait after its boot pass and the pass the hub's LISTEN owes it")

	comment := searchItemKey{"comment", uuid.NewString()}
	searchItemsCommit(t, database, "write a comment on SRCH-1", []searchItemsStatement{insertSearchComment(comment.id, "A comment about the quokka.")})
	apitest.RestAfter(t, run, 3, "the worker's wait after the comment's notification")
	const where = `where kind = $1 and id = $2`
	live, wanted := expectedSearchItems(t, database, where, comment.kind, comment.id)[comment]
	stored, held := storedSearchItems(t, database, where, comment.kind, comment.id)[comment]
	if !wanted || !held || stored != live {
		t.Fatalf("search_items holds %+v (a row: %v) for the comment after the pass its notification woke, want %+v (a row: %v)", stored, held, live, wanted)
	}
}

// A write that queues a searched item and appends no event wakes the worker in its own commit,
// through the dispatch_events notification its queue row's statement sends: a bare update of an
// ask's wording, and an insert of a document's row into document_search, whose own
// trigger queues the item. The worker's loop runs as RunSearchItemsWorker runs it, on a wake on
// events.EventsChannel of a listener hub of the test's own (hubtest.Wakes), with its gap and its retries
// on the real clock, and rests after its boot pass and the pass the hub's LISTEN owes it. Each write is then
// followed by one pass that ends in a rest, after which the written item's row in search_items is
// what the live tables give it, which only that pass can have written: before it the ask's row
// held its other wording and the document, with no document_search row, had none.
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
	seed = append(seed, insertSearchDocument(document.id, "", "field-notes-md", "field-notes.md", "Notes on the pelican.")...)
	seed = append(seed, searchItemsSQL(`delete from document_search where artifact_id = $1`, document.id))
	searchItemsCommit(t, database, "seed an ask, and a document with no document_search row", seed)
	wake := hubtest.Wakes(t, database, events.EventsChannel)[0]
	run := apitest.RunWokenLoop(t, func(context.Context) duty.WokenLoop {
		return search.SearchItemsWorkerForTest(database, wake, clock.Real())
	})
	apitest.RestAfter(t, run, 2, "the worker's wait after its boot pass and the pass the hub's LISTEN owes it")
	const where = `where kind = $1 and id = $2`
	if stored, held := storedSearchItems(t, database, where, ask.kind, ask.id)[ask]; !held || strings.Contains(stored.text, "capybara") {
		t.Fatalf("before the restore search_items holds %+v (a row: %v) for the ask, want its row with the wording it was seeded with", stored, held)
	}
	if stored, held := storedSearchItems(t, database, where, document.kind, document.id)[document]; held {
		t.Fatalf("before its document_search row is written search_items holds %+v for the document, want no row", stored)
	}

	searchItemsCommit(t, database, "restore the ask's decided wording", []searchItemsStatement{searchItemsSQL(`
		update asks set (question, options, multiple, urgency) = ('Which index holds the capybara?', options, multiple, urgency)
		 where id = $1::uuid`, ask.id)})
	apitest.RestAfter(t, run, 3, "the worker's wait after the restore's commit")
	live, wanted := expectedSearchItems(t, database, where, ask.kind, ask.id)[ask]
	stored, held := storedSearchItems(t, database, where, ask.kind, ask.id)[ask]
	if !wanted || !held || stored != live || !strings.Contains(stored.text, "capybara") {
		t.Fatalf("search_items holds %+v (a row: %v) for the ask after the pass the restore's commit woke, want %+v (a row: %v)", stored, held, live, wanted)
	}

	if _, err := database.Pool.Exec(testwait.Context(t), `
		insert into document_search (artifact_id, number, created_at, search)
		select artifact_id, number, created_at, search from artifact_versions where artifact_id = $1`, document.id); err != nil {
		t.Fatalf("write the document's document_search row: %v", err)
	}
	apitest.RestAfter(t, run, 4, "the worker's wait after the commit of the document's document_search row")
	live, wanted = expectedSearchItems(t, database, where, document.kind, document.id)[document]
	stored, held = storedSearchItems(t, database, where, document.kind, document.id)[document]
	if !wanted || !held || stored != live {
		t.Fatalf("search_items holds %+v (a row: %v) for the document after the pass the commit of its document_search row woke, want %+v (a row: %v)", stored, held, live, wanted)
	}
}

// One pass of the worker empties a queue of four files of 700 KB and the issue they are on, though its
// first batch takes the issue alone and the files go a few at a time (store.SearchItemsBatch), and
// ends in a rest.
//
// Negative control: a worker that reads a batch of few rows as the queue's last leaves files queued.
func TestOnePassOfTheWorkerWritesEveryLargeFile(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	const files = 4
	for n := range files {
		searchItemsCommit(t, database, "seed a large file",
			insertSearchFile(uuid.NewString(), fmt.Sprintf("service-%d.log", n), strings.Repeat("wombat ", 100_000)))
	}
	if read, err := database.ExtractFileTexts(ctx, nil, store.FileTextLane{}); err != nil || len(read.Texts) != files {
		t.Fatalf("the extractor read the text of %d files (%v), want %d", len(read.Texts), err, files)
	}
	if next := search.SearchItemsWorkerForTest(database, nil, clock.Real()).Pass(ctx); !next.IsZero() {
		t.Errorf("after its pass the worker asks to run again at %v, want a rest", next)
	}
	if queued, held := apitest.CountRows(t, database, `select count(*) from search_items_queue`),
		apitest.CountRows(t, database, `select count(*) from search_items where kind = 'document'`); queued != 0 || held != files {
		t.Errorf("after one pass the queue holds %d rows and the table %d files, want 0 and %d", queued, held, files)
	}
}

// Seven files wait, and a pass of the worker writes them in batches of one, two and four. The last one
// is full and leaves the queue empty, so the pass ends at its read of the queue and sends no batch that
// comes back short. Three files that wait later still start at one, whatever size the first ones
// reached. A stall makes the batches smaller and never larger, so the test asks that the batch of the
// oldest file took it alone, and logs the batches in their order.
//
// Negative control: a size of files that outlives the read of an empty queue writes the later three in
// one batch.
func TestAWorkerThatFindsItsQueueEmptyStartsTheNextFilesAtOne(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	worker := search.SearchItemsWorkerForTest(database, nil, clock.Real())
	pass := func(what string) {
		t.Helper()
		if next := worker.Pass(ctx); !next.IsZero() {
			t.Fatalf("after its pass over %s the worker asks to run again at %v, want a rest", what, next)
		}
		if queued := apitest.CountRows(t, database, `select count(*) from search_items_queue`); queued != 0 {
			t.Fatalf("the pass over %s left %d queue rows, want none", what, queued)
		}
	}
	pass("the issue")
	for _, burst := range []int{7, 3} {
		ids := make([]string, burst)
		for n := range ids {
			ids[n] = uuid.NewString()
			searchItemsCommit(t, database, "seed a short file", insertSearchFile(ids[n], fmt.Sprintf("burst-%d-%d.log", burst, n), "wombat"))
		}
		if read, err := database.ExtractFileTexts(ctx, nil, store.FileTextLane{}); err != nil || len(read.Texts) != burst {
			t.Fatalf("the extractor read the text of %d files (%v), want %d", len(read.Texts), err, burst)
		}
		pass(fmt.Sprintf("%d files", burst))
		var batches []int
		if err := database.Pool.QueryRow(ctx, `select array_agg(files order by oldest)
			from (select count(*) as files, min(array_position($1::text[], id)) as oldest from search_items where id = any($1) group by xmin::text) batches`, ids).Scan(&batches); err != nil {
			t.Fatal(err)
		}
		t.Logf("the pass wrote %d files in batches of %v", burst, batches)
		if len(batches) == 0 || batches[0] != 1 {
			t.Errorf("the pass wrote %d files in batches of %v, want the oldest file alone in the first", burst, batches)
		}
	}
}

// An idle worker sends no statement, and a pass that finds the queue empty sends one, a read that
// takes no lock. The loop runs as RunSearchItemsWorker runs it, on a store whose pool counts every
// statement it sends and gives up a wait on a lock after 2 s, on a wake the test signals as the
// listener hub does, and on a fake clock. Its boot pass finds the queue empty, sends one statement
// and ends in a rest, holding no timer. An hour on its clock then sends nothing. Another
// transaction then takes the lock a batch takes before it reads (store's lockSearchItemsQuery), and a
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
	run := apitest.RunWokenLoop(t, func(context.Context) duty.WokenLoop { return search.SearchItemsWorkerForTest(counted, wake, fake) })
	run.Next(t, "the worker's wait before its boot pass")
	if rest := run.Next(t, "the worker's wait after its boot pass"); rest.OK || rest.Passes != 1 {
		t.Fatalf("after its boot pass found the queue empty the worker waits %+v, want a rest after one pass", rest)
	}
	if sent := counter.Count(); sent != 1 {
		t.Errorf("the boot pass over an empty queue sent %d statements, want 1: the read of whether the queue holds a row", sent)
	}
	run.Release(t)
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
	run.Next(t, "the worker's wait for the pass the wake owes")
	if rest := run.Next(t, "the worker's wait after the woken pass"); rest.OK || rest.Passes != 2 {
		t.Fatalf("after an hour on its clock and one wake, with the batches' lock held elsewhere, the worker waits %+v, want a rest after two passes: "+
			"its boot pass and the wake's, none for the hour, and no retry of a pass that waited on the lock", rest)
	}
	if sent := counter.Count(); sent != 2 {
		t.Errorf("the boot pass, the hour and the woken pass over an empty queue sent %d statements, want 2: one read of the queue in each pass", sent)
	}
}

// A queue of rows that one full batch cannot write inside the statement_timeout is empty after one
// pass of the worker, which ends in a rest. The limit ends every batch of more than one row here, so
// the pass goes on with one row at once and arms no retry. The store's clock stands still, so the
// batches grow however slow the machine is. A trigger raises the limit's error
// (seedSearchItemsTheLimitEnds), since a real limit short enough for a test also ends other
// statements on a busy machine.
//
// Negative control: a worker that always takes a full batch has its first batch ended, keeps the
// seven rows queued and arms its retry.
func TestAWorkerPassDrainsRowsOneFullBatchCannotWrite(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	database.SetClockForTest(clocktest.New(time.Unix(0, 0).UTC()))
	const rows = 7
	seedSearchItemsTheLimitEnds(t, database, 1, strings.Split("slow"+strings.Repeat(",slow", rows-1), ",")...)
	wake := make(chan struct{}, 1)
	run := apitest.RunWokenLoop(t, func(context.Context) duty.WokenLoop {
		return search.SearchItemsWorkerForTest(database, wake, clocktest.New(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)))
	})
	run.Next(t, "the worker's wait before its boot pass")
	if rest := run.Next(t, "the worker's wait after its boot pass"); rest.OK || rest.Passes != 1 {
		t.Errorf("after its boot pass the worker waits %+v, want a rest after one pass and no retry", rest)
	}
	var queued, written int
	var ended bool
	if err := database.Pool.QueryRow(testwait.Context(t), `select (select count(*) from search_items_queue), (select count(*) from search_items where kind = 'comment'),
		(select is_called from batches_the_limit_ended)`).Scan(&queued, &written, &ended); err != nil {
		t.Fatal(err)
	}
	if !ended {
		t.Error("the limit ended no batch of the pass, want one of two rows ended")
	}
	if queued != 0 || written != rows {
		t.Errorf("after one pass the queue holds %d rows and search_items %d comments, want 0 and %d", queued, written, rows)
	}
}

// A row that the time limit ends even alone moves behind the others, and a pass goes on with them. The
// batch still holds the worker's lease when it sends the move, so no other process's worker takes the
// row first.
//
// Negative control: a batch that tries for the lease inside its savepoint has given it back by then,
// since the savepoint is rolled back before the move.
func TestAWorkerPassMovesARowItCannotWriteBehindTheOthers(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	seedSearchItemsTheLimitEnds(t, database, 0, "slow", "first", "second")
	var leaseAtMove []bool
	worker := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, searchWorkerSent(func(sql string) {
			if !strings.HasPrefix(sql, "update search_items_queue set id = default") {
				return
			}
			held, err := duty.LeaseHeld(ctx, database.Pool, "search-items-worker")
			if err != nil {
				t.Errorf("read the worker's lease as the batch moves its row: %v", err)
			}
			leaseAtMove = append(leaseAtMove, held)
		}))
	})
	requireQueued := func(when string, want ...string) {
		t.Helper()
		var queued []string
		if err := database.Pool.QueryRow(ctx, `select coalesce(array_agg(c.body order by q.id), '{}')
			from search_items_queue q join comments c on c.id::text = q.item_id`).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(queued, want) {
			t.Fatalf("%s left the queue %v, want %v", when, queued, want)
		}
	}
	var alone *store.SearchItemEndedAloneError
	if _, _, _, err := worker.TryDrainSearchItemsQueue(ctx, versions.HeadForm); !errors.As(err, &alone) {
		t.Fatalf("a batch of the row that cannot be written answered %v, want that the limit ended it alone", err)
	}
	requireQueued("the batch", "first", "second", "slow")
	if drain := search.DrainSearchItemsQueueForTest(ctx, worker); drain != search.SearchItemsDrainedForTest {
		t.Errorf("the pass ended %d, want it drained (%d)", drain, search.SearchItemsDrainedForTest)
	}
	requireQueued("the pass", "slow")
	if !slices.Equal(leaseAtMove, []bool{true, true}) {
		t.Errorf("another connection read the worker's lease as held %v at each move of the row, want it held at both", leaseAtMove)
	}
}

func seedSearchItemsTheLimitEnds(t *testing.T, database *store.Store, most int, comments ...string) {
	t.Helper()
	seedSearchItemsParent(t, database)
	apitest.DrainSearchItems(t, testwait.Context(t), database)
	searchItemsCommit(t, database, "seed comments and the limit on their batches", []searchItemsStatement{
		searchItemsSQL(`create sequence batches_the_limit_ended`),
		searchItemsSQL(fmt.Sprintf(`
			create function limit_ends_a_batch() returns trigger language plpgsql as $$
			begin
				if (select count(*) from written where text like 'slow%%') > %d then
					perform nextval('batches_the_limit_ended');
					raise exception 'canceling statement due to statement timeout' using errcode = 'query_canceled';
				end if;
				return null;
			end $$`, most)),
		searchItemsSQL(`create trigger limit_ends_a_batch after insert on search_items
			referencing new table as written for each statement execute function limit_ends_a_batch()`),
		searchItemsSQL(`insert into comments (issue_key, author, body)
			select 'SRCH-1', $1, body from unnest($2::text[]) with ordinality as c (body, n) order by n`, searchItemsAuthorJSON, comments),
	})
}

type steppedSearchWorker struct {
	run  *dutytest.Run
	fake *clocktest.Fake
	wake chan struct{}
	wait dutytest.Wait
}

func startSteppedSearchWorker(t *testing.T, database *store.Store) *steppedSearchWorker {
	t.Helper()
	w := &steppedSearchWorker{fake: clocktest.New(time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)), wake: make(chan struct{}, 1)}
	w.run = apitest.RunWokenLoop(t, func(context.Context) duty.WokenLoop { return search.SearchItemsWorkerForTest(database, w.wake, w.fake) })
	w.run.Next(t, "the worker's wait before its boot pass")
	w.wait = w.run.Next(t, "the worker's wait after its boot pass")
	return w
}

func (w *steppedSearchWorker) passesThrough(t *testing.T, until time.Time) {
	t.Helper()
	for w.wait.OK && !w.wait.At.After(until) {
		w.fake.Advance(max(0, w.wait.At.Sub(w.fake.Now())))
		w.wait = w.run.Next(t, "the worker's wait after a pass that the clock started")
	}
}

func (w *steppedSearchWorker) wakeAfter(t *testing.T, span time.Duration) {
	t.Helper()
	w.fake.Advance(span)
	w.wake <- struct{}{}
	w.wait = w.run.Next(t, "the worker's wait for the pass that a wake owes")
	w.passesThrough(t, w.fake.Now())
}

func (w *steppedSearchWorker) wakesFor(t *testing.T, span time.Duration) {
	t.Helper()
	for end := w.fake.Now().Add(span); w.fake.Now().Before(end); {
		w.wakeAfter(t, 0)
		at := w.fake.Now().Add(500 * time.Millisecond)
		w.passesThrough(t, at)
		w.fake.Advance(at.Sub(w.fake.Now()))
	}
}

// A drain that fails is tried again after 1, 2, 4 and 8 s, though the queue rows it left wake the
// worker every 500 ms meanwhile, as events.LogWaker does while a row stands. A row that joins the
// queue starts a drain with no wait for the retry. With no further wake, the worker drains at its
// retry's time and then rests. A read of the queue that fails keeps its wait the same way, and the next
// wake after it writes a row that stands there.
//
// Negative controls: a pause that every wake ends drains at each second; one that no new row ends
// leaves the new row for the retry; a wake in the pause that answers a rest loses the retry; and a
// read that fails in the pause and starts a pass moves the retry on.
func TestAFailingDrainKeepsItsPauseWhileTheQueueWakesTheWorker(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	apitest.DrainSearchItems(t, t.Context(), database)
	rename := func(from, to string) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), `alter table `+from+` rename to `+to); err != nil {
			t.Fatalf("rename %s to %s: %v", from, to, err)
		}
	}
	comment := func(text string) {
		t.Helper()
		searchItemsCommit(t, database, "write a comment on SRCH-1", []searchItemsStatement{insertSearchComment(uuid.NewString(), text)})
	}
	sent := &storetest.StatementRecorder{}
	drains := func() (n int) {
		for _, sql := range sent.Statements() {
			if strings.Contains(sql, "delete from search_items_queue") {
				n++
			}
		}
		return n
	}
	rename("search_items", "search_items_away")
	comment("A comment about the quokka.")
	worker := startSteppedSearchWorker(t, &store.Store{Pool: storetest.Traced(t, database.Pool, sent, nil)})
	worker.wakesFor(t, 15*time.Second)
	if n := drains(); n != 5 {
		t.Errorf("a drain that fails was tried %d times in 15 s of wakes, want 5: at once and after 1, 2, 4 and 8 s", n)
	}

	comment("A comment about the numbat.")
	worker.wakeAfter(t, 0)
	worker.passesThrough(t, worker.fake.Now().Add(time.Second))
	if n := drains(); n != 6 {
		t.Errorf("a second after a row joined the queue the worker had drained %d times, want 6", n)
	}

	rename("search_items_away", "search_items")
	worker.passesThrough(t, worker.fake.Now().Add(time.Minute))
	if worker.wait.OK {
		t.Errorf("a minute later, with no wake, the worker waits %+v, want a rest after its retry", worker.wait)
	}
	var queued int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from search_items_queue`).Scan(&queued); err != nil || queued != 0 {
		t.Errorf("the queue holds %d rows after the retry (%v), want none", queued, err)
	}

	comment("A comment about the okapi.")
	rename("search_items_queue", "search_items_queue_away")
	worker.wakeAfter(t, time.Minute)
	worker.passesThrough(t, worker.wait.At)
	worker.passesThrough(t, worker.wait.At)
	retryAt := worker.wait.At
	if pause := retryAt.Sub(worker.fake.Now()); pause != 4*time.Second {
		t.Fatalf("after a third read that failed the worker waits %v, want 4s", pause)
	}
	worker.wakeAfter(t, time.Second)
	if !worker.wait.OK || !worker.wait.At.Equal(retryAt) {
		t.Errorf("a wake in the pause of a failed read left the worker waiting %+v, want the retry at %v that it had", worker.wait, retryAt)
	}
	rename("search_items_queue_away", "search_items_queue")
	worker.wakeAfter(t, time.Second)
	if queued := apitest.CountRows(t, database, `select count(*) from search_items_queue`); queued != 0 || worker.wait.OK {
		t.Errorf("the wake after four reads of the queue that failed left %d rows there and the worker waits %+v, want none and a rest", queued, worker.wait)
	}
}

const batchesTheLimitEnded = `select case when is_called then last_value else 0 end from batches_the_limit_ended`

// A row takes its id before its write commits, so one can join the queue below the newest row that a
// failed batch saw, in the pause or while that batch runs. It ends the pause as any new row does, also
// where another process took a row meanwhile, and at the next wake where the first look at the queue
// fails.
//
// Negative controls: a pause that looks for an id above the newest one leaves the rows for the
// retry, and so does one that reads the queue after the batch failed, for the row that committed
// while the batch ran, and one that compares the newest id and the number of rows.
func TestARowThatCommitsLateEndsTheWorkersPause(t *testing.T) {
	t.Parallel()
	const inTheBatch, afterATake, beforeALookThatFails = "the batch that fails", "the pause, after another process took a row", "the pause, before a look that fails"
	for _, during := range []string{"the pause", inTheBatch, afterATake, beforeALookThatFails} {
		t.Run(during, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := storetest.Open(t)
			seedSearchItemsParent(t, database)
			apitest.DrainSearchItems(t, ctx, database)
			rename := func(from, to string) {
				t.Helper()
				if _, err := database.Pool.Exec(ctx, `alter table `+from+` rename to `+to); err != nil {
					t.Fatalf("rename %s to %s: %v", from, to, err)
				}
			}
			late, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer late.Rollback(ctx)
			if err := searchItemsRun(ctx, late, []searchItemsStatement{insertSearchComment(uuid.NewString(), "A comment that commits late.")}); err != nil {
				t.Fatalf("write the comment that commits late: %v", err)
			}
			searchItemsCommit(t, database, "write two comments behind the open one", []searchItemsStatement{
				insertSearchComment(uuid.NewString(), "A comment about the quokka."), insertSearchComment(uuid.NewString(), "A comment about the numbat."),
			})
			rename("search_items", "search_items_away")

			var commitInBatch atomic.Bool
			worker := startSteppedSearchWorker(t, storetest.Reopened(t, database, func(config *pgxpool.Config) {
				config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, searchWorkerSent(func(sql string) {
					if strings.Contains(sql, "insert into search_items ") && commitInBatch.CompareAndSwap(true, false) {
						if err := late.Commit(ctx); err != nil {
							t.Errorf("commit the open write while the batch runs: %v", err)
						}
					}
				}))
			}))
			worker.passesThrough(t, worker.fake.Now().Add(time.Second))
			commitInBatch.Store(during == inTheBatch)
			worker.passesThrough(t, worker.fake.Now().Add(2*time.Second))
			if pause := worker.wait.At.Sub(worker.fake.Now()); pause != 4*time.Second || commitInBatch.Load() {
				t.Fatalf("after its third failure the worker waits %v and the open write still waits for a batch: %v, want 4s and false", pause, commitInBatch.Load())
			}
			if during == afterATake {
				if _, err := database.Pool.Exec(ctx, `delete from search_items_queue where id = (select min(id) from search_items_queue)`); err != nil {
					t.Fatalf("take the older of the two committed rows: %v", err)
				}
			}
			if during != inTheBatch {
				if err := late.Commit(ctx); err != nil {
					t.Fatalf("commit the open write in the pause: %v", err)
				}
			}
			rename("search_items_away", "search_items")

			if during == beforeALookThatFails {
				rename("search_items_queue", "search_items_queue_away")
				worker.wakeAfter(t, time.Second)
				rename("search_items_queue_away", "search_items_queue")
			}
			worker.wakeAfter(t, time.Second)
			if queued := apitest.CountRows(t, database, `select count(*) from search_items_queue`); queued != 0 || worker.wait.OK {
				t.Errorf("a wake after the late commit left %d rows in the queue and the worker waits %+v, want none and a rest", queued, worker.wait)
			}
		})
	}
}

// Two workers and two rows that the limit ends alone. Each worker tries both rows once, and then one
// of them at each of its retries, after 1, 2, 4 and 8 s, though the other worker moves the rows behind
// each other meanwhile and the rows wake both workers.
//
// Negative controls: a worker whose batch takes a listed row of the other's, or that forgets which
// rows it listed, tries one at each second.
func TestTwoWorkersPauseOverTheRowsThatNeitherCanWrite(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedSearchItemsTheLimitEnds(t, database, 0, "slow one", "slow two")
	workers := []*steppedSearchWorker{
		startSteppedSearchWorker(t, &store.Store{Pool: database.Pool}),
		startSteppedSearchWorker(t, &store.Store{Pool: database.Pool}),
	}
	for range 60 {
		for _, worker := range workers {
			worker.wakesFor(t, 500*time.Millisecond)
		}
	}
	if tries := apitest.CountRows(t, database, batchesTheLimitEnded); tries != 12 {
		t.Errorf("two workers tried two rows that cannot be written %d times in 30 s of wakes, want 12: each row once and four retries for each worker", tries)
	}
}

// Three rows that the limit ends alone share one wait: once the worker knows all three, which takes no
// time on its clock here, it tries one of them after 1, 2, 4 and 8 s, so it holds the search items lock
// for one of them in each wait. A row
// that a try writes leaves the list, though another row ended that round of tries: the next write of
// its item is written at the next wake. A retry that writes them all clears the list, and the wait of
// the next such row starts at 1 s.
//
// Negative controls: a retry that takes the whole list off at once tries all three each time; a list
// that keeps the items whose rows a retry wrote leaves the next write for a retry; and a wait that
// stays once the list is empty leaves the worker no rest.
func TestRowsThatCannotBeWrittenShareOneWait(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedSearchItemsTheLimitEnds(t, database, 0, "slow one", "slow two", "slow three")
	worker := startSteppedSearchWorker(t, &store.Store{Pool: database.Pool})
	worker.wakesFor(t, 15*time.Second)
	if tries := apitest.CountRows(t, database, batchesTheLimitEnded); tries != 7 {
		t.Errorf("three rows that cannot be written were tried %d times in 15 s of wakes, want 7: each once and one at each of four retries", tries)
	}

	edit := func(from, to string) {
		t.Helper()
		searchItemsCommit(t, database, "edit the comment "+from, []searchItemsStatement{searchItemsSQL(`update comments set body = $2 where body = $1`, from, to)})
	}
	written := func(text string) bool {
		t.Helper()
		return apitest.CountRows(t, database, `select count(*) from search_items where kind = 'comment' and text = $1`, text) == 1
	}
	edit("slow two", "quick two")
	worker.wakesFor(t, 10*time.Second)
	if written("quick two") {
		t.Error("the edit of a listed item was written before the list's retry")
	}
	worker.wakesFor(t, 10*time.Second)
	if !written("quick two") {
		t.Fatal("the list's retry left the row that it can write now")
	}
	edit("quick two", "quicker two")
	worker.wakesFor(t, time.Second)
	if !written("quicker two") {
		t.Error("the next write of an item that a retry wrote still waits")
	}

	edit("slow one", "quick one")
	edit("slow three", "quick three")
	worker.wakesFor(t, time.Minute)
	if !written("quick one") || !written("quick three") || worker.wait.OK {
		t.Errorf("a minute after each row can be written the worker waits %+v, want both rows written and a rest", worker.wait)
	}
	searchItemsCommit(t, database, "write one more comment that cannot be written", []searchItemsStatement{insertSearchComment(uuid.NewString(), "slow four")})
	worker.wakeAfter(t, time.Second)
	if pause := worker.wait.At.Sub(worker.fake.Now()); pause != time.Second {
		t.Errorf("the first row that the limit ends after a retry that wrote them all waits %v, want 1s", pause)
	}
}

// The limit ends at most one try in a retry of the list. The limit ends an item alone, four queue rows
// name the item when its second wait ends, and the worker takes up to eight rows a batch by then. The
// retry has one batch ended, also where a row of another item joins the queue as its try begins, and
// where another process's batch refuses that try. The other item's row is written in the same pass. An
// item of four rows that the limit ends for the first time costs one limit too.
//
// Negative controls: a batch that counts its rows and not its items has the batches of four, two and
// one row ended; a try that takes the rows of other items has two batches ended or more; and an item
// that leaves the list before its try is tried with them in the next pass.
func TestOneRetryHoldsTheSearchItemsLockForOneTimeLimit(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ joins, refused bool }{
		"its rows alone": {}, "another item's row behind them": {joins: true}, "a try that is refused": {joins: true, refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := storetest.Open(t)
			seedSearchItemsTheLimitEnds(t, database, 0, "slow one")
			joining, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer joining.Rollback(ctx)
			elsewhere, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer elsewhere.Rollback(ctx)

			var atRetry atomic.Bool
			worker := startSteppedSearchWorker(t, storetest.Reopened(t, database, func(config *pgxpool.Config) {
				config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, searchWorkerSent(func(sql string) {
					if !strings.Contains(sql, "idle_in_transaction_session_timeout") || !atRetry.Load() {
						return
					}
					var others int
					if err := database.Pool.QueryRow(ctx, `select count(*) from search_items_queue q join comments c on c.id::text = q.item_id where c.body not like 'slow%'`).Scan(&others); err != nil {
						t.Errorf("count the queue rows of other items as a batch begins: %v", err)
					}
					if others > 0 || !atRetry.CompareAndSwap(true, false) {
						return
					}
					if c.joins {
						if err := joining.Commit(ctx); err != nil {
							t.Errorf("commit the other item's row as the retry begins: %v", err)
						}
					}
					if c.refused {
						if held, err := duty.TryTransactionLease(ctx, elsewhere, "search-items-worker"); err != nil || !held {
							t.Errorf("take the worker's lease as another process does: held %v, %v", held, err)
						}
					}
				}))
			}))
			saveThrice := func(body string) {
				t.Helper()
				for range 3 {
					searchItemsCommit(t, database, "save "+body+" again", []searchItemsStatement{searchItemsSQL(`update comments set body = body || '.' where body like $1 || '%'`, body)})
				}
				if rows := apitest.CountRows(t, database, `select count(*) from search_items_queue q join comments c on c.id::text = q.item_id where c.body like $1 || '%'`, body); rows != 4 {
					t.Fatalf("the queue holds %d rows of %s, want 4", rows, body)
				}
			}
			worker.passesThrough(t, worker.fake.Now().Add(time.Second))
			saveThrice("slow one")
			if err := searchItemsRun(ctx, joining, []searchItemsStatement{insertSearchComment(uuid.NewString(), "A comment that joins the queue late.")}); err != nil {
				t.Fatalf("write the other item's row behind the listed one's: %v", err)
			}
			written := int64(7)
			for range written {
				searchItemsCommit(t, database, "write a comment that can be written", []searchItemsStatement{insertSearchComment(uuid.NewString(), "A comment about the numbat.")})
			}
			worker.wakeAfter(t, time.Second)
			atRetry.Store(true)
			worker.passesThrough(t, worker.fake.Now().Add(time.Second))
			if c.refused {
				if pause := worker.wait.At.Sub(worker.fake.Now()); pause != time.Second {
					t.Fatalf("after its try was refused the worker waits %v, want 1s", pause)
				}
				if err := elsewhere.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				worker.passesThrough(t, worker.fake.Now().Add(time.Second))
			}
			if atRetry.Load() {
				t.Fatal("no batch began after the rows of the other items were written")
			}
			if c.joins {
				written++
			}
			if n := apitest.CountRows(t, database, `select count(*) from search_items where kind = 'comment'`); n != written {
				t.Errorf("the retry's pass left %d comments in search_items, want the %d that can be written", n, written)
			}
			if ended := apitest.CountRows(t, database, batchesTheLimitEnded); ended != 3 {
				t.Errorf("the limit ended %d batches, want 3: the item's first and one of each retry", ended)
			}

			searchItemsCommit(t, database, "write another comment that cannot be written", []searchItemsStatement{insertSearchComment(uuid.NewString(), "slow two")})
			saveThrice("slow two")
			worker.wakeAfter(t, time.Second)
			if ended := apitest.CountRows(t, database, batchesTheLimitEnded); ended != 4 {
				t.Errorf("the limit ended %d batches, want 4: one more for the four rows of an item that it ended for the first time", ended)
			}
			worker.passesThrough(t, worker.fake.Now().Add(3*time.Second))
			if ended := apitest.CountRows(t, database, batchesTheLimitEnded); ended != 5 {
				t.Errorf("the limit ended %d batches, want 5: one more for the list's next retry", ended)
			}
		})
	}
}

const takesAListedItem = "where q.kind = $1 and q.item_id = $2"

// A retry writes the last listed item, and the same pass then ends another item alone, whose row joins
// the queue as the retry begins. The wait of that one is 1 s, though the list's last wait was 4 s.
//
// Negative control: a wait that starts new only at the end of a pass goes on at 8 s.
func TestARetryThatEmptiesTheListStartsItsWaitNew(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	seedSearchItemsTheLimitEnds(t, database, 0, "slow one")
	joining, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer joining.Rollback(ctx)
	var atRetry atomic.Bool
	worker := startSteppedSearchWorker(t, storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, searchWorkerSent(func(sql string) {
			if strings.Contains(sql, takesAListedItem) && atRetry.CompareAndSwap(true, false) {
				if err := joining.Commit(ctx); err != nil {
					t.Errorf("commit the other item's row as the retry begins: %v", err)
				}
			}
		}))
	}))
	worker.passesThrough(t, worker.fake.Now().Add(3*time.Second))
	if pause := worker.wait.At.Sub(worker.fake.Now()); pause != 4*time.Second {
		t.Fatalf("after the third try of the listed item the worker waits %v, want 4s", pause)
	}
	searchItemsCommit(t, database, "make the listed comment one that can be written", []searchItemsStatement{searchItemsSQL(`update comments set body = 'quick one' where body = 'slow one'`)})
	if err := searchItemsRun(ctx, joining, []searchItemsStatement{insertSearchComment(uuid.NewString(), "slow two")}); err != nil {
		t.Fatalf("write the comment that joins the queue late: %v", err)
	}

	atRetry.Store(true)
	worker.passesThrough(t, worker.wait.At)
	written := apitest.CountRows(t, database, `select count(*) from search_items where kind = 'comment' and text = 'quick one'`)
	if ended := apitest.CountRows(t, database, batchesTheLimitEnded); written != 1 || ended != 4 {
		t.Fatalf("the retry's pass wrote the listed comment %d times and the limit has ended %d batches, want 1 and 4: three of that comment and one of the other", written, ended)
	}
	if pause := worker.wait.At.Sub(worker.fake.Now()); pause != time.Second {
		t.Errorf("the item that the limit ended after the retry emptied the list waits %v, want 1s", pause)
	}
}

// A backlog fills every batch, and the wait of a listed item ends while the first of them runs. The
// worker tries the item before it takes the rest of the backlog.
//
// Negative control: a pass that reads only at its start whether the wait is over tries the item once the
// backlog is written.
func TestAListedItemIsTriedBetweenTwoFullBatches(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	seedSearchItemsTheLimitEnds(t, database, 0, "slow")
	var worker *steppedSearchWorker
	var waitEnds atomic.Bool
	var leftAtTry atomic.Int64
	worker = startSteppedSearchWorker(t, storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, searchWorkerSent(func(sql string) {
			switch {
			case strings.Contains(sql, "insert into search_items ") && waitEnds.CompareAndSwap(true, false):
				worker.fake.Advance(3 * time.Second)
			case strings.Contains(sql, takesAListedItem):
				var left int64
				if err := database.Pool.QueryRow(ctx, `select count(*) from search_items_queue q join comments c on c.id::text = q.item_id where c.body not like 'slow%'`).Scan(&left); err != nil {
					t.Errorf("count the backlog as a try begins: %v", err)
				}
				leftAtTry.Store(left)
			}
		}))
	}))
	worker.passesThrough(t, worker.fake.Now().Add(3*time.Second))
	for range 3 {
		searchItemsCommit(t, database, "write a comment of the backlog", []searchItemsStatement{insertSearchComment(uuid.NewString(), "A comment about the numbat.")})
	}

	waitEnds.Store(true)
	worker.wakeAfter(t, time.Second)
	if left := leftAtTry.Load(); left != 2 || waitEnds.Load() {
		t.Errorf("the try of the listed item began with %d rows of the backlog left and its wait still to end: %v, want 2, after the first batch of one row, and false", left, waitEnds.Load())
	}
	written := apitest.CountRows(t, database, `select count(*) from search_items where kind = 'comment'`)
	if ended := apitest.CountRows(t, database, batchesTheLimitEnded); written != 3 || ended != 4 {
		t.Errorf("the pass left %d comments in search_items and the limit has ended %d batches, want the 3 of the backlog and 4: one more try of the listed item", written, ended)
	}
	if pause := worker.wait.At.Sub(worker.fake.Now()); pause != 8*time.Second {
		t.Errorf("after its fourth try the listed item waits %v, want 8s", pause)
	}
}

// A row that cannot be written holds up no other. The worker has failed on the row alone three times
// and waits 4 s. The next wake's pass writes a row that joins the queue behind it, tries the older row
// no sooner, and leaves its retry as it was.
//
// Negative control: a pass that takes the oldest row, listed or not, fails on it again before it
// writes the new one.
func TestARowBehindOneThatCannotBeWrittenIsWrittenAtTheNextWake(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedSearchItemsTheLimitEnds(t, database, 0, "slow")
	worker := startSteppedSearchWorker(t, database)
	worker.passesThrough(t, worker.fake.Now().Add(3*time.Second))
	retryAt := worker.wait.At
	searchItemsCommit(t, database, "write a comment behind the one that cannot be written", []searchItemsStatement{insertSearchComment(uuid.NewString(), "A comment about the numbat.")})

	worker.wakeAfter(t, time.Second)
	if n := apitest.CountRows(t, database, `select count(*) from search_items where kind = 'comment'`); n != 1 {
		t.Errorf("a wake after a row joined the queue behind one that cannot be written search_items holds %d comments, want the new one", n)
	}
	if tries := apitest.CountRows(t, database, batchesTheLimitEnded); tries != 3 || !worker.wait.OK || !worker.wait.At.Equal(retryAt) {
		t.Errorf("the pass that wrote the new row left the older one tried %d times and the worker waiting %+v, want 3 times and the retry at %v", tries, worker.wait, retryAt)
	}
}

// A row that this worker listed and that another process then moved to the queue's end is no new work,
// though its id is the queue's newest: it ends no pause that began beside it.
//
// Negative control: a pause that counts the listed rows starts a pass, which fails and moves the retry
// on.
func TestARowThatAnotherProcessMovedStartsNoPass(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	seedSearchItemsTheLimitEnds(t, database, 0, "slow")
	worker := startSteppedSearchWorker(t, database)
	worker.passesThrough(t, worker.fake.Now().Add(3*time.Second))
	if _, err := database.Pool.Exec(ctx, `alter table search_items rename to search_items_away`); err != nil {
		t.Fatal(err)
	}
	searchItemsCommit(t, database, "write a comment whose batch fails", []searchItemsStatement{insertSearchComment(uuid.NewString(), "A comment about the numbat.")})
	worker.wakeAfter(t, time.Second)
	worker.passesThrough(t, worker.wait.At)
	retryAt := worker.wait.At
	if pause := retryAt.Sub(worker.fake.Now()); pause != 2*time.Second {
		t.Fatalf("after its second failure the worker waits %v, want 2s", pause)
	}
	if moved, err := database.Pool.Exec(ctx, `update search_items_queue set id = default where item_id = (select id::text from comments where body = 'slow')`); err != nil || moved.RowsAffected() != 1 {
		t.Fatalf("move the listed row as another process does: moved %d rows (%v), want 1", moved.RowsAffected(), err)
	}

	worker.wakeAfter(t, time.Second)
	if !worker.wait.OK || !worker.wait.At.Equal(retryAt) {
		t.Errorf("a wake after the move left the worker waiting %+v, want the retry at %v that it had", worker.wait, retryAt)
	}
}

// A statement that queues a row of search_items_queue notifies dispatch_events (events.EventsChannel),
// and one that queues no row notifies nothing. The wakes are a listener hub's of the test's own
// (hubtest.Wakes); a notification on a marker channel sent after the insert of no row, which the
// hub's one connection delivers in commit order, says that the insert's commit sent nothing.
//
// Negative controls: a statement trigger that notifies without reading its transition table fails
// the insert of no row, and a trigger that notifies another channel fails the insert of one.
func TestOnlyAQueueInsertThatQueuedARowNotifies(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	wakes := hubtest.Wakes(t, database, events.EventsChannel, "search_items_queue_test_marker")
	queued, marker := wakes[0], wakes[1]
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
func TestSearchTableFollowsWritesOffTheWritePath(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	testserver.StartSearchItemsWorker(t, database)

	issue := searchItemKey{"issue", "SRCH-2"}
	spec := uuid.NewString()
	document := searchItemKey{"document", uuid.NewString()}
	comment := searchItemKey{"comment", uuid.NewString()}
	ask := searchItemKey{"ask", uuid.NewString()}
	message := searchItemKey{"message", uuid.NewString()}
	statements := func(statements ...searchItemsStatement) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error { return searchItemsRun(ctx, tx, statements) }
	}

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
	if _, err := database.DrainSearchItemsQueue(context.Background(), versions.HeadForm); err != nil {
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

func loggedSearchWrites(t *testing.T, logged *logtest.Buffer, message string) map[searchItemKey][]time.Time {
	t.Helper()
	return loggedSearchTimes(t, logged, message, "committed_at")
}

func loggedSearchTimes(t *testing.T, logged *logtest.Buffer, message, attribute string) map[searchItemKey][]time.Time {
	t.Helper()
	stamps := map[searchItemKey][]time.Time{}
	for _, line := range logtest.JSONLines(t, logged.String()) {
		if line[slog.MessageKey] != message {
			continue
		}
		kind, _ := line["kind"].(string)
		id, _ := line["id"].(string)
		stamp, _ := line[attribute].(string)
		at, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil || !strings.HasSuffix(stamp, "Z") {
			t.Fatalf("the line %v names %s %q, which is no RFC 3339 time in UTC (%v)", line, attribute, stamp, err)
		}
		key := searchItemKey{kind, id}
		stamps[key] = append(stamps[key], at)
	}
	return stamps
}

func queuedInTransaction(ctx context.Context, tx pgx.Tx, key searchItemKey) (bool, error) {
	var queued bool
	err := tx.QueryRow(ctx, `select exists (select from search_items_queue where kind = $1 and item_id = $2)`,
		key.kind, key.id).Scan(&queued)
	return queued, err
}

// Each write of a searchable kind logs store.SearchWriteCommittedLine for its item once its commit
// has returned, one line stamped between the moment before that commit and the moment after it,
// and none before it: an insert of each of the five kinds, sent as raw SQL through the store's
// pool, which appends no event, as a maintenance writer or an older build writes it. A document's
// insert queues its item twice, by its artifact and by its document_search row, and logs it once.
//
// Controls: a write in a transaction that rolls back, and one in a savepoint that its transaction
// rolls back before the transaction commits, log no line, though each is queued inside its
// transaction; the committed transaction's other write logs its own line. A write whose commit
// fails after the commit sent its item's notice, at a deferred unique check queued after the
// write's stamp, logs no line either, and its transaction answers the commit's error.
//
// Last, a write through a store opened on a database whose own client_min_messages is warning logs
// its line too: the notice that names the item reaches the store at whatever level the database sets.
// A migration's warning, raised on that write's connection, is logged beside it under the
// migration's name: the write stamps and pgmigrate.LogWarning share the connection's one notice handler.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), which the store writes its lines to.
func TestEachSearchableWriteLogsItsCommitOnceItHasReturned(t *testing.T) {
	logged := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(logged, nil))
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	ctx := context.Background()
	committed := func(key searchItemKey) []time.Time {
		return loggedSearchWrites(t, logged, store.SearchWriteCommittedLine)[key]
	}
	within := func(stamp, before, after time.Time) bool { return !stamp.Before(before) && !stamp.After(after) }

	document := searchItemKey{"document", uuid.NewString()}
	comment := searchItemKey{"comment", uuid.NewString()}
	ask := searchItemKey{"ask", uuid.NewString()}
	message := searchItemKey{"message", uuid.NewString()}
	for _, write := range []struct {
		key        searchItemKey
		statements []searchItemsStatement
	}{
		{searchItemKey{"issue", "SRCH-2"}, []searchItemsStatement{insertSearchIssue("SRCH-2", 2, "Issue zephyr")}},
		{document, insertSearchDocument(document.id, "", "notes-md", "notes.md", "Notes on the walrus.")},
		{comment, []searchItemsStatement{insertSearchComment(comment.id, "A comment about the pangolin.")}},
		{ask, []searchItemsStatement{insertSearchAsk(ask.id, "Which index holds the tapir?")}},
		{message, []searchItemsStatement{insertSearchMessage(message.id, "A message about the wombat.")}},
	} {
		var before time.Time
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if err := searchItemsRun(ctx, tx, write.statements); err != nil {
				return err
			}
			if early := committed(write.key); len(early) > 0 {
				t.Errorf("%s %s's write logged %v before its commit", write.key.kind, write.key.id, early)
			}
			before = time.Now()
			return nil
		}); err != nil {
			t.Fatalf("write %s %s: %v", write.key.kind, write.key.id, err)
		}
		after := time.Now()
		if stamps := committed(write.key); len(stamps) != 1 || !within(stamps[0], before, after) {
			t.Errorf("%s %s's write logged %v, want one line stamped from %s to %s, around its commit",
				write.key.kind, write.key.id, stamps, before.UTC().Format(time.RFC3339Nano), after.UTC().Format(time.RFC3339Nano))
		}
	}

	rolledBack := searchItemKey{"comment", uuid.NewString()}
	errRolledBack := errors.New("the control rolls its write back")
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if err := searchItemsRun(ctx, tx, []searchItemsStatement{insertSearchComment(rolledBack.id, "A comment that never was.")}); err != nil {
			return err
		}
		if queued, err := queuedInTransaction(ctx, tx, rolledBack); err != nil || !queued {
			t.Errorf("the control's comment is queued in its transaction: %v (%v), want true", queued, err)
		}
		return errRolledBack
	}); !errors.Is(err, errRolledBack) {
		t.Fatalf("the control's transaction ended with %v, want its rollback", err)
	}
	kept := searchItemKey{"comment", uuid.NewString()}
	undone := searchItemKey{"ask", uuid.NewString()}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if err := searchItemsRun(ctx, tx, []searchItemsStatement{insertSearchComment(kept.id, "A comment that stays.")}); err != nil {
			return err
		}
		savepoint, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		if err := searchItemsRun(ctx, savepoint, []searchItemsStatement{insertSearchAsk(undone.id, "Which ask was undone?")}); err != nil {
			return err
		}
		if queued, err := queuedInTransaction(ctx, savepoint, undone); err != nil || !queued {
			t.Errorf("the control's ask is queued in its savepoint: %v (%v), want true", queued, err)
		}
		return savepoint.Rollback(ctx)
	}); err != nil {
		t.Fatalf("the transaction with the rolled-back savepoint: %v", err)
	}
	failedCommit := searchItemKey{"comment", uuid.NewString()}
	config := database.Pool.Config().ConnConfig.Copy()
	collect := config.OnNotice
	var stamped int
	config.OnNotice = func(conn *pgconn.PgConn, notice *pgconn.Notice) {
		if notice.Detail == failedCommit.kind+" "+failedCommit.id {
			stamped++
		}
		collect(conn, notice)
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect with the store's configuration: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		return searchItemsRun(ctx, tx, []searchItemsStatement{
			insertSearchComment(failedCommit.id, "A comment whose commit fails."),
			searchItemsSQL(`create temporary table commit_fails (n int, constraint commit_fails_n unique (n) deferrable initially deferred) on commit drop`),
			searchItemsSQL(`insert into commit_fails values (1)`),
			searchItemsSQL(`insert into commit_fails values (1)`),
		})
	})
	if !store.ReadSQLState(err).Is(pgerrcode.UniqueViolation) {
		t.Fatalf("the transaction whose commit breaks a deferred unique constraint ended with %v, want the commit's unique violation", err)
	}
	if stamped != 1 {
		t.Errorf("the failed commit sent %d notices for comment %s, want the one its stamp sends before the unique check fails it", stamped, failedCommit.id)
	}
	if stamps := committed(kept); len(stamps) != 1 {
		t.Errorf("the comment committed beside the rolled-back savepoint logged %v, want one line", stamps)
	}
	for _, key := range []searchItemKey{rolledBack, undone, failedCommit} {
		if stamps := committed(key); len(stamps) > 0 {
			t.Errorf("%s %s, whose write rolled back, logged %v", key.kind, key.id, stamps)
		}
	}

	if err := storetest.RunScript(ctx, database.Pool, `do $$ begin execute format('alter database %I set client_min_messages = warning', current_database()); end $$`); err != nil {
		t.Fatalf("set the database's client_min_messages to warning: %v", err)
	}
	quiet := storetest.SecondProcess(t, database)
	heard := searchItemKey{"comment", uuid.NewString()}
	if err := quiet.Pool.AcquireFunc(ctx, func(conn *pgxpool.Conn) error {
		return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if err := searchItemsRun(ctx, tx, []searchItemsStatement{insertSearchComment(heard.id, "A comment on a quiet database.")}); err != nil {
				return err
			}
			return pgmigrate.Exec(ctx, tx, pgmigrate.Migration{Version: 1, Name: "0001_warns.up.sql",
				SQL: `do $$ begin raise warning 'two transactions are still open'; end $$;`}, nil)
		})
	}); err != nil {
		t.Fatalf("write a comment, then run a migration that warns, on a database that sends no notice: %v", err)
	}
	if stamps := committed(heard); len(stamps) != 1 {
		t.Errorf("the comment written on a database whose client_min_messages is warning logged %v, want one line", stamps)
	}
	if warning := `"migration":"0001_warns.up.sql","warning":"two transactions are still open"`; !strings.Contains(logged.String(), warning) {
		t.Errorf("the migration's warning was not logged as %s", warning)
	}
}

// The worker logs store.SearchWriteTakenLine once for each item its batch applied to search_items,
// once the batch's commit has returned, stamped no earlier than the commit of any write of that
// item the batch took: a comment written once and an issue retitled in two transactions, whose two
// queue rows the batch takes together, log one line each. The seven comments before them are what
// lets it: a new Store's batches start at one row and double.
//
// Each line gives the start of its batch's read too (read_at), by which a write pairs with the
// batch that took it: a comment edited after a batch read it, and before that batch committed, is
// taken by the next one, though the first one's line is stamped after the edit's.
//
// Control: a batch that waits on the search items lock until its context ends commits nothing and
// logs no line; the next batch takes the same queue rows and logs them.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), which the store writes its lines to.
func TestTheWorkerLogsEachItemItTookOnceItsBatchHasCommitted(t *testing.T) {
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	ctx := context.Background()
	for range 7 {
		searchItemsCommit(t, database, "write a comment before the batch", []searchItemsStatement{insertSearchComment(uuid.NewString(), "A comment about the wombat.")})
	}
	if _, err := database.DrainSearchItemsQueue(ctx, versions.HeadForm); err != nil {
		t.Fatalf("drain the seed's queue rows: %v", err)
	}
	logged := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(logged, nil))
	comment := searchItemKey{"comment", uuid.NewString()}
	issue := searchItemKey{"issue", "SRCH-1"}
	searchItemsCommit(t, database, "write a comment on SRCH-1", []searchItemsStatement{insertSearchComment(comment.id, "A comment about the quokka.")})
	searchItemsCommit(t, database, "retitle SRCH-1", []searchItemsStatement{searchItemsSQL(`update issues set title = 'The quokka issue' where key = $1`, issue.id)})
	searchItemsCommit(t, database, "retitle SRCH-1 again", []searchItemsStatement{searchItemsSQL(`update issues set title = 'The okapi issue' where key = $1`, issue.id)})
	written := loggedSearchWrites(t, logged, store.SearchWriteCommittedLine)
	if len(written[comment]) != 1 || len(written[issue]) != 2 {
		t.Fatalf("the writes logged %v for the comment and %v for the issue, want one line and two", written[comment], written[issue])
	}

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the search items lock: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)`); err != nil {
		t.Fatalf("take the search items lock: %v", err)
	}
	waiting, stop := context.WithCancel(ctx)
	defer stop()
	ended := make(chan error, 1)
	go func() {
		_, err := database.DrainSearchItemsQueue(waiting, versions.HeadForm)
		ended <- err
	}()
	apitest.WaitForDatabaseLocks(t, holder, 1)
	stop()
	if err := testwait.Receive(t, "the batch that waited on the search items lock", ended); err == nil {
		t.Fatal("the batch that waited on the search items lock until its context ended answered no error")
	}
	if took := loggedSearchWrites(t, logged, store.SearchWriteTakenLine); len(took[comment])+len(took[issue]) > 0 {
		t.Errorf("the batch that never committed logged %v for the comment and %v for the issue", took[comment], took[issue])
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let the search items lock go: %v", err)
	}

	if taken, err := database.DrainSearchItemsQueue(ctx, versions.HeadForm); err != nil || taken != 3 {
		t.Fatalf("the next batch took %d queue rows (%v), want the comment's one and the issue's two", taken, err)
	}
	took := loggedSearchWrites(t, logged, store.SearchWriteTakenLine)
	for _, key := range []searchItemKey{comment, issue} {
		if len(took[key]) != 1 {
			t.Errorf("the batch logged %v for %s %s, want one line", took[key], key.kind, key.id)
			continue
		}
		for _, write := range written[key] {
			if took[key][0].Before(write) {
				t.Errorf("the batch logged %s %s taken at %s, before its write committed at %s", key.kind, key.id,
					took[key][0].Format(time.RFC3339Nano), write.Format(time.RFC3339Nano))
			}
		}
	}
	for _, commit := range []bool{false, true} {
		t.Run(fmt.Sprintf("caller commits %t", commit), func(t *testing.T) {
			key := searchItemKey{"comment", uuid.NewString()}
			searchItemsCommit(t, database, "write a caller-owned batch's comment",
				[]searchItemsStatement{insertSearchComment(key.id, "A comment about the quokka.")})
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if batch, err := store.DrainSearchItemsQueueIn(ctx, tx, versions.HeadForm, true, store.SearchItemsAsk{Rows: store.SearchItemsQueueBatch}); err != nil || batch.Taken != 1 {
				t.Fatalf("the caller-owned batch took %d queue rows (%v), want one", batch.Taken, err)
			}
			var applied bool
			if err := tx.QueryRow(ctx, `select exists (select from search_items where kind = $1 and id = $2)`,
				key.kind, key.id).Scan(&applied); err != nil || !applied {
				t.Fatalf("read the applied item in the caller's still-open transaction: %t, %v", applied, err)
			}
			if stamps := loggedSearchWrites(t, logged, store.SearchWriteTakenLine)[key]; len(stamps) != 0 {
				t.Fatalf("the uncommitted batch logged %v, want no line", stamps)
			}
			if commit {
				err = tx.Commit(ctx)
			} else {
				err = tx.Rollback(ctx)
			}
			if err != nil {
				t.Fatal(err)
			}
			want := 0
			if commit {
				want = 1
			}
			if stamps := loggedSearchWrites(t, logged, store.SearchWriteTakenLine)[key]; len(stamps) != want {
				t.Fatalf("the caller ended its transaction (commit %t) and logged %v, want %d lines", commit, stamps, want)
			}
			if !commit {
				if taken, err := database.DrainSearchItemsQueue(ctx, versions.HeadForm); err != nil || taken != 1 {
					t.Fatalf("the batch after rollback took %d queue rows (%v), want one", taken, err)
				}
				if stamps := loggedSearchWrites(t, logged, store.SearchWriteTakenLine)[key]; len(stamps) != 1 {
					t.Fatalf("the committed batch after rollback logged %v, want one line", stamps)
				}
			}
		})
	}
	t.Run("edited after the batch read it", func(t *testing.T) {
		key := searchItemKey{"comment", uuid.NewString()}
		searchItemsCommit(t, database, "write a comment", []searchItemsStatement{insertSearchComment(key.id, "A comment about the numbat.")})
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if batch, err := store.DrainSearchItemsQueueIn(ctx, tx, versions.HeadForm, true, store.SearchItemsAsk{Rows: store.SearchItemsQueueBatch}); err != nil || batch.Taken != 1 {
			t.Fatalf("the first batch took %d queue rows (%v), want one", batch.Taken, err)
		}
		searchItemsCommit(t, database, "edit the comment the open batch has read",
			[]searchItemsStatement{searchItemsSQL(`update comments set body = 'A comment about the bilby.', edited_at = now() where id = $1`, key.id)})
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if taken, err := database.DrainSearchItemsQueue(ctx, versions.HeadForm); err != nil || taken != 1 {
			t.Fatalf("the second batch took %d queue rows (%v), want the edit's one", taken, err)
		}
		writes := loggedSearchWrites(t, logged, store.SearchWriteCommittedLine)[key]
		took := loggedSearchWrites(t, logged, store.SearchWriteTakenLine)[key]
		read := loggedSearchTimes(t, logged, store.SearchWriteTakenLine, "read_at")[key]
		if len(writes) != 2 || len(took) != 2 || len(read) != 2 {
			t.Fatalf("the two writes logged %v and the two batches %v, read at %v, want two lines each", writes, took, read)
		}
		if took[0].Before(writes[1]) {
			t.Fatalf("control: the first batch committed at %s, before the edit at %s, so its commit alone tells the two apart", took[0], writes[1])
		}
		for write, want := range []int{0, 1} {
			if batch := slices.IndexFunc(read, func(at time.Time) bool { return at.After(writes[write]) }); batch != want {
				t.Errorf("write %d, committed at %s, pairs with batch %d of those read at %v, want batch %d, the first that read its text",
					write, writes[write].Format(time.RFC3339Nano), batch, read, want)
			}
		}
	})
}
