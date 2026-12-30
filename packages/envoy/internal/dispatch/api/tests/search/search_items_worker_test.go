//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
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
		refs.VisibleEnd(core.SearchRowKindsForTest, "s.node_kind", "s.node_id", true, "$3")+`)`,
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
// queue row's statement sends (EventsChannel), and through no timer of the worker's. The worker's
// loop runs as RunSearchItemsWorker runs it, on a wake on EventsChannel of a listener hub of the
// test's own (hubtest.Wakes), as configureWakes registers the worker's, with its gap and its
// retries on the real clock. Its boot pass, and the one pass the hub's LISTEN gives its wake
// (pglisten.Hub.Wake), each end, the second in a rest, a wait that holds no timer. A comment
// written on SRCH-1, which appends no event, then wakes it: the pass after it ends in a rest, and
// the comment's row is in search_items as the live tables give it, which only that pass can have
// written.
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
		return api.SearchItemsWorkerForTest(database, wake, clock.Real())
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
// EventsChannel of a listener hub of the test's own (hubtest.Wakes), with its gap and its retries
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
		return api.SearchItemsWorkerForTest(database, wake, clock.Real())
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
	if next := api.SearchItemsWorkerForTest(database, nil, clock.Real()).Pass(ctx); !next.IsZero() {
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
	worker := api.SearchItemsWorkerForTest(database, nil, clock.Real())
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
	run := apitest.RunWokenLoop(t, func(context.Context) duty.WokenLoop { return api.SearchItemsWorkerForTest(counted, wake, fake) })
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
		return api.SearchItemsWorkerForTest(database, wake, clocktest.New(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)))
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

// A row that the time limit ends even alone fails the worker's pass and moves behind the others, so
// the next pass writes them. The batch still holds the worker's lease when it sends the move, so no
// other process's worker takes the row first.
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
	for pass, want := range [][]string{{"first", "second", "slow"}, {"slow"}} {
		if drain := api.DrainSearchItemsQueueForTest(ctx, worker); drain != api.SearchItemsDrainFailedForTest {
			t.Errorf("pass %d over a row that cannot be written ended %d, want it failed (%d)", pass+1, drain, api.SearchItemsDrainFailedForTest)
		}
		var queued []string
		if err := database.Pool.QueryRow(ctx, `select coalesce(array_agg(c.body order by q.id), '{}')
			from search_items_queue q join comments c on c.id::text = q.item_id`).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(queued, want) {
			t.Fatalf("pass %d left the queue %v, want %v", pass+1, queued, want)
		}
	}
	if !slices.Equal(leaseAtMove, []bool{true, true}) {
		t.Errorf("another connection read the worker's lease as held %v when each pass moved the row, want it held at both", leaseAtMove)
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

// A statement that queues a row of search_items_queue notifies dispatch_events (EventsChannel),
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
	if pgErr := (*pgconn.PgError)(nil); !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.UniqueViolation {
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

	apitest.SeedExec(t, database, "set the database's client_min_messages to warning", `do $$ begin execute format('alter database %I set client_min_messages = warning', current_database()); end $$`)
	quiet := storetest.SecondProcess(t, database)
	heard := searchItemKey{"comment", uuid.NewString()}
	if err := pgx.BeginFunc(ctx, quiet.Pool, func(tx pgx.Tx) error {
		if err := searchItemsRun(ctx, tx, []searchItemsStatement{insertSearchComment(heard.id, "A comment on a quiet database.")}); err != nil {
			return err
		}
		return pgmigrate.Exec(ctx, tx, pgmigrate.Migration{Version: 1, Name: "0001_warns.up.sql",
			SQL: `do $$ begin raise warning 'two transactions are still open'; end $$;`}, nil)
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
// Last, a store whose connections have dispatch.search_write_stamps off writes a comment and takes it,
// and logs neither line.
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
	t.Run("the lines are off", func(t *testing.T) {
		quiet := storetest.Reopened(t, database, func(config *pgxpool.Config) {
			config.ConnConfig.RuntimeParams["dispatch.search_write_stamps"] = "off"
		})
		key := searchItemKey{"comment", uuid.NewString()}
		searchItemsCommit(t, quiet, "write a comment", []searchItemsStatement{insertSearchComment(key.id, "A comment about the quoll.")})
		if taken, err := quiet.DrainSearchItemsQueue(ctx, versions.HeadForm); err != nil || taken != 1 {
			t.Fatalf("the batch took %d queue rows (%v), want the comment's one", taken, err)
		}
		for _, line := range []string{store.SearchWriteCommittedLine, store.SearchWriteTakenLine} {
			if stamps := loggedSearchWrites(t, logged, line)[key]; len(stamps) != 0 {
				t.Errorf("the store logged %q at %v for the comment, want no line", line, stamps)
			}
		}
	})
}
