package api

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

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
// Where owed is set it runs the owed writes (storetest.WriteOwedIssueSearch) after the write and
// before the count, beside the lock too: a spec version leaves its issue's search write owed, and
// that write queues the issue's row.
func writeBesideALockedTable(t *testing.T, database *store.Store, key searchItemKey, owed bool, write func(context.Context, pgx.Tx) error) int64 {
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
	if owed {
		storetest.WriteOwedIssueSearch(t, database)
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

// startSearchItemsWorker runs the worker loop as the boot runs it, on a wake on EventsChannel of a
// listener hub of the test's own (hubtest.Wakes), as configureWakes registers the worker's, until
// the test ends.
func startSearchItemsWorker(t *testing.T, database *store.Store) {
	t.Helper()
	wake := hubtest.Wakes(t, database, EventsChannel)[0]
	ctx, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		RunSearchItemsWorker(ctx, database, wake)
	}()
	testcleanup.Add(t, func() {
		stop()
		<-stopped
	})
}

// runWokenLoop runs the loop build makes as dutytest.RunWoken runs it, under poolguard's
// transaction tracking, until the test ends.
func runWokenLoop(t *testing.T, build func(ctx context.Context) duty.WokenLoop) *dutytest.Run {
	t.Helper()
	return dutytest.RunWoken(t, dutytest.Loop{
		Name:     "the loop",
		Build:    build,
		Within:   poolguard.WithTransactionTracking,
		Register: func(end func()) { testcleanup.Add(t, end) },
	})
}

// restAfter lets the loop go on until the wait it reports after its passes-th pass, and fails
// unless that wait is a rest, which holds no timer: no pass the loop makes later may come of
// anything but a wake.
func restAfter(t *testing.T, run *dutytest.Run, passes int64, what string) {
	t.Helper()
	for {
		wait := run.Next(t, what)
		if wait.Passes < passes {
			continue
		}
		if wait.OK {
			t.Fatalf("%s: after %d passes the worker arms a timer for %v, want a rest", what, wait.Passes, wait.At)
		}
		return
	}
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
	wake := hubtest.Wakes(t, database, EventsChannel)[0]
	run := runWokenLoop(t, func(context.Context) duty.WokenLoop {
		return searchItemsWorker(database, wake, clock.Real())
	})
	restAfter(t, run, 2, "the worker's wait after its boot pass and the pass the hub's LISTEN owes it")

	comment := searchItemKey{"comment", uuid.NewString()}
	searchItemsCommit(t, database, "write a comment on SRCH-1", []searchItemsStatement{insertSearchComment(comment.id, "A comment about the quokka.")})
	restAfter(t, run, 3, "the worker's wait after the comment's notification")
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
// run as the boot runs it. The worker's loop runs as RunSearchItemsWorker runs it, on a wake on
// EventsChannel of a listener hub of the test's own (hubtest.Wakes), with its gap and its retries
// on the real clock, and rests after its boot pass and the pass the hub's LISTEN owes it. Each write is then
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
	wake := hubtest.Wakes(t, database, EventsChannel)[0]
	run := runWokenLoop(t, func(context.Context) duty.WokenLoop {
		return searchItemsWorker(database, wake, clock.Real())
	})
	restAfter(t, run, 2, "the worker's wait after its boot pass and the pass the hub's LISTEN owes it")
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
	restAfter(t, run, 3, "the worker's wait after the restore's commit")
	live, wanted := expectedSearchItems(t, database, where, ask.kind, ask.id)[ask]
	stored, held := storedSearchItems(t, database, where, ask.kind, ask.id)[ask]
	if !wanted || !held || stored != live || !strings.Contains(stored.text, "capybara") {
		t.Fatalf("search_items holds %+v (a row: %v) for the ask after the pass the restore's commit woke, want %+v (a row: %v)", stored, held, live, wanted)
	}

	if written, err := database.FillDocumentSearch(testwait.Context(t), versions.HeadForm); err != nil || written == 0 {
		t.Fatalf("the document_search fill wrote %d rows (%v), want the document's row among them", written, err)
	}
	restAfter(t, run, 4, "the worker's wait after the fill's commit")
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
	wakes := hubtest.Wakes(t, database, EventsChannel, "search_items_queue_test_marker")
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
// visibility write leaves a queue row for its item (an issue's spec version through the owed write
// it leaves, run beside the lock), and the visibility write leaves none. Then,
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
		owed         bool
		apply        func(context.Context, pgx.Tx) error
	}{
		{key: issue, write: "insert", holds: "zephyr",
			apply: statements(append([]searchItemsStatement{insertSearchIssue(issue.id, 2, "Issue zephyr")},
				insertSearchDocument(spec, issue.id, "spec", "spec.md", "The first spec.")...)...)},
		{key: issue, write: "title", holds: "quokka", name: "srch 2 issue quokka",
			apply: statements(searchItemsSQL(`update issues set title = 'Issue quokka' where key = $1`, issue.id))},
		{key: issue, write: "spec version", holds: "narwhal", owed: true,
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
			if queued := writeBesideALockedTable(t, database, row.key, row.owed, row.apply); queued == 0 {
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

// The latency the search items worker is held to: with the real worker loop running, 210 writes,
// one every 10 ms in three bursts, cycling through the five kinds and through an insert, a change
// of text and a deletion of each item, each timed from its commit to the first read of the table,
// every 10 ms at testwait's pace, that shows it (followWritesWithinTheLatency). The 95th
// percentile, nearest rank, is at most 2 s.
//
// Negative control: a worker that drains only every 5 s, woken by nothing else, fails the
// latency, its p95 near 5 s.
//
//nolint:paralleltest // the latency is the two seconds at p95 the worker is held to, and a parallel test's load would be in it.
func TestTheSearchWorkerBringsEachWriteToTheTableWithinItsLatency(t *testing.T) {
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
	if queued := writeBesideALockedTable(t, database, key, false, func(ctx context.Context, tx pgx.Tx) error {
		return reserveSearchItemNode(ctx, tx, before.nodeKind, before.nodeID)
	}); queued != 0 {
		t.Errorf("reserving %s %s's node for its author queued %d rows; a change of who may see an item writes nothing to the table", key.kind, key.id, queued)
	}
	// One batch of the worker's own: it takes the lock every batch takes, so it returns only once
	// any batch in flight has committed, and it would take and write a row the write had queued.
	if _, _, err := database.DrainSearchItemsQueue(context.Background(), versions.HeadForm); err != nil {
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
// change, then every item's deletion. Each stage is one wait at testwait's pace (testwait.Until
// reads every 10 ms): each read first commits the stage's next write, while there is one, then reads
// the rows of every item, so the writes come one every 10 ms, a burst a pass of the worker drains
// together, while earlier ones are still on their way. Each write is timed from its commit to the
// first read that shows it, which is the measurement, and the stage's wait ends once every write
// of it shows. The wait has testwait's bound: a write the table has not shown once the moment every
// testwait wait gives up has passed (testwait.GiveUpAt) fails the test, and a write that is only
// slow is timed as it is.
func followWritesWithinTheLatency(t *testing.T, database *store.Store) {
	t.Helper()
	const items = 70
	run := searchItemsLatencyItems(items)
	ids := make([]string, 0, len(run))
	for _, item := range run {
		ids = append(ids, item.key.id)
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
		committed := make([]time.Time, len(run))
		shown := make([]bool, len(run))
		next, left := 0, len(run)
		testwait.Until(t, fmt.Sprintf("every %s of the run in search_items", stage.name), func() (int, bool) {
			if next < len(run) {
				item := run[next]
				searchItemsCommit(t, database, fmt.Sprintf("the %s of %s %s", stage.name, item.key.kind, item.key.id), stage.write(item))
				committed[next] = time.Now()
				next++
			}
			stored := storedSearchItems(t, database, `where id = any($1)`, ids)
			read := time.Now()
			for i, item := range run[:next] {
				if shown[i] {
					continue
				}
				if state, held := stored[item.key]; stage.shows(item, state, held) {
					shown[i] = true
					left--
					latencies = append(latencies, read.Sub(committed[i]))
				}
			}
			return left, left == 0
		})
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
