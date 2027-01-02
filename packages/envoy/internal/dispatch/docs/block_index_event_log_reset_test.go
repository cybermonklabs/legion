package docs

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheBlockIndexTickReadsAResetEventLogFromItsFirstEvent(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	oldTop, _ := resetUnderTheCursor(t, database, service)

	appendIssueEvent(t, database)
	appendIssueEvent(t, database)
	document := unseenDocument(t, database, service, "reset")
	recordDocument(t, database, document)
	if newTop := latestEventID(t, database); newTop >= oldTop {
		t.Fatalf("the reset log ends at %d against the old cursor %d, want a lower top", newTop, oldTop)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		update block_index_event_cursors set event_at = null where build_commit = $1
	`, service.buildCommit); err != nil {
		t.Fatalf("leave the lower-top cursor without a recorded timestamp: %v", err)
	}
	requireTheTicksReadTheResetLog(t, database, service, oldTop, document)
}

func TestTheBlockIndexTickFindsAResetEventLogRefilledPastItsCursor(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	oldTop, oldAt := resetUnderTheCursor(t, database, service)
	document := unseenDocument(t, database, service, "refilled")
	created := recordDocument(t, database, document)
	for range oldTop {
		appendIssueEvent(t, database)
	}
	var refilledAt time.Time
	if err := database.Pool.QueryRow(context.Background(), `select created_at from events where id = $1`, oldTop).Scan(&refilledAt); err != nil {
		t.Fatalf("read the reset log's event at the old cursor: %v", err)
	}
	if latestEventID(t, database) <= oldTop || created >= oldTop || refilledAt.Equal(oldAt) {
		t.Fatalf("the reset log must pass cursor %d, put the document's event %d below it and change its timestamp %s to %s",
			oldTop, created, oldAt, refilledAt)
	}
	requireTheTicksReadTheResetLog(t, database, service, oldTop, document)
}

func TestANewProcessOfTheSameBuildReadsAResetLogRefilledPastItsCursor(t *testing.T) {
	t.Parallel()
	database, first := blockIndexService(t)
	oldTop, _ := resetUnderTheCursor(t, database, first)
	document := unseenDocument(t, database, first, "below")
	created := recordDocument(t, database, document)
	for range oldTop {
		appendIssueEvent(t, database)
	}
	if created >= oldTop || latestEventID(t, database) <= oldTop {
		t.Fatal("the reset log must put a document's event below the old top and refill past it")
	}
	second := blockIndexProcess(t, storetest.SecondProcess(t, database), "")
	requireTheTicksReadTheResetLog(t, database, second, oldTop, document)
	awaitedBlockIndexTick(t, second)
	if tick := awaitedBlockIndexTick(t, first); tick.Events != 0 {
		t.Errorf("A read %d events after B caught up; want none", tick.Events)
	}
}

func TestTheBlockIndexTickBootstrapsANullCursorTimestamp(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	for range 3 {
		appendIssueEvent(t, database)
	}
	oldTop := latestEventID(t, database)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into block_index_event_cursors (build_commit, event_id, marking_rule) values ('', $1, $2)
	`, oldTop, service.markingRule); err != nil {
		t.Fatalf("insert an old-style cursor row: %v", err)
	}
	if tick := awaitedBlockIndexTick(t, service); tick.Events != 0 {
		t.Errorf("a nullable cursor reread %d old events; want none", tick.Events)
	}
	requireCursorTimestampMatches(t, database)
	appendIssueEvent(t, database)
	if tick := awaitedBlockIndexTick(t, service); tick.Events != 1 {
		t.Errorf("the bootstrapped cursor read %d new events; want one", tick.Events)
	}
	requireCursorTimestampMatches(t, database)
}

// If this test fails because it is brittle, delete it.
func TestAStaleBlockIndexTickKeepsTheNewerCursorTimestampPaired(t *testing.T) {
	t.Parallel()
	database, _ := blockIndexService(t)
	between := storetest.NewCommitBetweenReads("select (select created_at from events")
	service := blockIndexProcess(t, storetest.TracedStore(t, database, between), "")
	appendIssueEvent(t, database)
	awaitedBlockIndexTick(t, service)
	appendIssueEvent(t, database)
	var newer int64
	between.Arm(func() {
		newer = appendIssueEvent(t, database)
		if _, err := database.Pool.Exec(context.Background(), `
			update block_index_event_cursors set event_id = $1, event_at = (select created_at from events where id = $1)
			where build_commit = ''
		`, newer); err != nil {
			t.Fatalf("advance the competing tick's cursor pair: %v", err)
		}
	})
	if tick := awaitedBlockIndexTick(t, service); tick.Events != 1 || !between.Fired() {
		t.Fatalf("the stale tick read %d events, competing update ran %t; want one event and the update", tick.Events, between.Fired())
	}
	if cursor := blockIndexEventCursor(t, database, ""); cursor != newer {
		t.Errorf("stale tick moved the cursor to %d; want competing cursor %d", cursor, newer)
	}
	requireCursorTimestampMatches(t, database)
}

// If this test fails because it is brittle, delete it.
func TestBlockIndexRecoveryKeepsARepairedCursorAtTheSameID(t *testing.T) {
	t.Parallel()
	database, _ := blockIndexService(t)
	between := storetest.NewCommitBetweenReads("select coalesce((select max(id) from events)")
	service := blockIndexProcess(t, storetest.TracedStore(t, database, between), "")
	oldTop, _ := resetUnderTheCursor(t, database, service)
	for range oldTop + 1 {
		appendIssueEvent(t, database)
	}
	between.Arm(func() {
		if _, err := database.Pool.Exec(context.Background(), `
			update block_index_event_cursors set event_at = (select created_at from events where id = event_id)
			where build_commit = ''
		`); err != nil {
			t.Fatalf("repair the cursor at the same id: %v", err)
		}
	})
	if err := service.startAgainIfTheEventLogWasReset(context.Background()); err != nil {
		t.Fatalf("check the reset log: %v", err)
	}
	if cursor := blockIndexEventCursor(t, database, ""); cursor != oldTop || !between.Fired() {
		t.Errorf("recovery left cursor %d, competing repair ran %t; want cursor %d and the repair", cursor, between.Fired(), oldTop)
	}
	requireCursorTimestampMatches(t, database)
}

func TestTheBlockIndexTickRechecksAResetBeforeCapturingItsCursor(t *testing.T) {
	t.Parallel()
	database, _ := blockIndexService(t)
	facts.LetRowsDiffer(t, database.Pool)
	between := storetest.NewCommitBetweenReads("begin")
	service := blockIndexProcess(t, storetest.TracedStore(t, database, between), "")
	appendIssueEvent(t, database)
	awaitedBlockIndexTick(t, service)
	for range 6 {
		appendIssueEvent(t, database)
	}
	awaitedBlockIndexTick(t, service)
	oldTop := blockIndexEventCursor(t, database, "")
	document := unseenDocument(t, database, service, "raced")
	between.Arm(func() {
		if _, err := database.Pool.Exec(context.Background(), `truncate events restart identity cascade`); err != nil {
			t.Fatalf("reset the log after the pool check: %v", err)
		}
		recordDocument(t, database, document)
		for range oldTop {
			appendIssueEvent(t, database)
		}
	})
	var tick BlockIndexTick
	if _, err := service.readEventsAfterCursor(context.Background(), &tick); err != nil {
		t.Fatalf("tick across the reset: %v", err)
	}
	if cursor := blockIndexEventCursor(t, database, ""); !between.Fired() || tick.Events != 0 || cursor != 0 {
		t.Fatalf("raced tick read %d events and left cursor %d, reset ran %t; want no events and a recovered cursor at 0", tick.Events, cursor, between.Fired())
	}
	requireTheTicksReadTheResetLog(t, database, service, oldTop, document)
}

func TestAProcessForgetsItsOldHorizonAfterAPeerRecoversTheCursor(t *testing.T) {
	t.Parallel()
	database, first := blockIndexService(t)
	oldTop, _ := resetUnderTheCursor(t, database, first)
	document := unseenDocument(t, database, first, "recovered")
	recordDocument(t, database, document)
	appendIssueEvent(t, database)
	second := blockIndexProcess(t, storetest.SecondProcess(t, database), "")
	requireTheTicksReadTheResetLog(t, database, second, oldTop, document)
	recovered := blockIndexEventCursor(t, database, "")

	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a lower-id event writer of the new log: %v", err)
	}
	defer holder.Rollback(ctx)
	held, err := recordIssueEvent(ctx, holder, "CORE-2", "issue.updated", aliceActor, []byte(`{}`))
	if err != nil {
		t.Fatalf("hold a lower-id event open: %v", err)
	}
	document = unseenDocument(t, database, first, "behind-the-held")
	recordDocument(t, database, document)
	for range oldTop {
		appendIssueEvent(t, database)
	}
	if held >= oldTop || latestEventID(t, database) <= oldTop {
		t.Fatal("the new log must hold an open event below A's old horizon and refill past it")
	}
	var tick BlockIndexTick
	if _, err := first.readEventsAfterCursor(ctx, &tick); err != nil {
		t.Fatalf("A's tick after B repaired the row: %v", err)
	}
	if cursor := blockIndexEventCursor(t, database, ""); tick.Events != 0 || cursor != recovered {
		t.Errorf("A read %d events and moved cursor %d to %d while event %d remained open; want no read or move", tick.Events, recovered, cursor, held)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the lower-id refill event: %v", err)
	}
	written := countEventsAfter(t, database, recovered)
	after := awaitedBlockIndexTick(t, first)
	if after.Events != written || after.Marked != 1 || !documentIsIndexed(t, database, document) {
		t.Errorf("A read %d of %d new events and marked %d documents, the document is indexed %t; want every event including the held one and the document",
			after.Events, written, after.Marked, documentIsIndexed(t, database, document))
	}
	awaitedBlockIndexTick(t, first)
	if cursor, top := blockIndexEventCursor(t, database, ""), latestEventID(t, database); cursor != top {
		t.Errorf("A left cursor %d; want new top %d", cursor, top)
	}
	requireCursorTimestampMatches(t, database)
}

func TestTheBlockIndexTickCommitsWhileAnEventLogResetWaits(t *testing.T) {
	t.Parallel()
	database, _ := blockIndexService(t)
	gate := &blockIndexEventReadGate{held: make(chan uint32, 1), release: make(chan struct{})}
	service := blockIndexProcess(t, storetest.TracedStore(t, database, gate), "")
	ctx := testwait.Context(t)
	appendIssueEvent(t, database)
	awaitedBlockIndexTick(t, service)
	next := appendIssueEvent(t, database)
	if _, err := service.blockIndexHorizon().Await(ctx); err != nil {
		t.Fatalf("prove the next event safe: %v", err)
	}

	release := sync.OnceFunc(func() { close(gate.release) })
	tickCtx, cancelTick := context.WithCancel(ctx)
	answered, tickDone := make(chan error, 1), make(chan struct{})
	var tick BlockIndexTick
	gate.armed.Store(true)
	go func() {
		defer close(tickDone)
		_, err := service.readEventsAfterCursor(tickCtx, &tick)
		answered <- err
	}()
	defer func() {
		release()
		cancelTick()
		<-tickDone
	}()
	tickPID := testwait.Receive(t, "the tick's first in-transaction events read", gate.held)

	resetter, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the event-log reset's transaction: %v", err)
	}
	defer resetter.Rollback(context.Background())
	if _, err := resetter.Exec(ctx, `set local lock_timeout = 0`); err != nil {
		t.Fatalf("let the reset's exclusive lock wait for the tick: %v", err)
	}
	resetPID := storetest.ConnOf(resetter).PgConn().PID()
	lockCtx, cancelLock := context.WithCancel(ctx)
	locked, lockDone := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(lockDone)
		_, err := resetter.Exec(lockCtx, `lock table events in access exclusive mode`)
		locked <- err
	}()
	defer func() {
		cancelLock()
		<-lockDone
	}()
	testwait.Until(t, "the reset's ACCESS EXCLUSIVE request on events to queue behind the tick", func() (bool, bool) {
		select {
		case err := <-locked:
			t.Fatalf("the reset's lock request returned before the held tick committed: %v", err)
		default:
		}
		var waiting bool
		if err := database.Pool.QueryRow(ctx, `
			select exists (
				select 1 from pg_locks
				where pid = $1 and database = (select oid from pg_database where datname = current_database())
				  and relation = 'events'::regclass and mode = 'AccessExclusiveLock' and not granted
				  and $2 = any(pg_blocking_pids(pid)))
		`, resetPID, tickPID).Scan(&waiting); err != nil {
			t.Fatalf("read the reset's queued lock request on events: %v", err)
		}
		return waiting, waiting
	})
	t.Log("pg_locks reports the reset's ungranted ACCESS EXCLUSIVE request behind the held tick")

	release()
	if err := testwait.Receive(t, "the tick to commit while an ACCESS EXCLUSIVE event-log reset waits", answered); err != nil {
		t.Fatalf("commit the tick while the reset waits: %v", err)
	}
	if tick.Events != 1 || blockIndexEventCursor(t, database, "") != next {
		t.Fatalf("the tick read %d events and left cursor %d; want one event and cursor %d",
			tick.Events, blockIndexEventCursor(t, database, ""), next)
	}
	if err := testwait.Receive(t, "the reset's exclusive lock to be granted after the tick committed", locked); err != nil {
		t.Fatalf("grant the reset's exclusive lock after the tick committed: %v", err)
	}
	var granted bool
	if err := database.Pool.QueryRow(ctx, `
		select exists (
			select 1 from pg_locks
			where pid = $1 and database = (select oid from pg_database where datname = current_database())
			  and relation = 'events'::regclass and mode = 'AccessExclusiveLock' and granted)
	`, resetPID).Scan(&granted); err != nil {
		t.Fatalf("read the reset's granted lock on events: %v", err)
	}
	if !granted {
		t.Fatal("the reset holds no ACCESS EXCLUSIVE lock after the tick committed")
	}
	t.Log("the tick committed its event and cursor; the queued reset now holds ACCESS EXCLUSIVE")
}

type blockIndexEventReadGate struct {
	armed   atomic.Bool
	held    chan uint32
	release chan struct{}
}

type blockIndexHeldEventRead struct{}

func (g *blockIndexEventReadGate) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if conn.PgConn().TxStatus() == 'T' &&
		strings.HasPrefix(strings.TrimSpace(data.SQL), "select coalesce((select max(id) from events)") &&
		g.armed.CompareAndSwap(true, false) {
		return context.WithValue(ctx, blockIndexHeldEventRead{}, true)
	}
	return ctx
}

func (g *blockIndexEventReadGate) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(blockIndexHeldEventRead{}) != nil && data.Err == nil {
		g.held <- conn.PgConn().PID()
		<-g.release
	}
}

func resetUnderTheCursor(t *testing.T, database *store.Store, service *Service) (int64, time.Time) {
	t.Helper()
	ctx := context.Background()
	facts.LetRowsDiffer(t, database.Pool)
	appendIssueEvent(t, database)
	awaitedBlockIndexTick(t, service)
	started := blockIndexEventCursor(t, database, "")
	const oldEvents = 6
	for range oldEvents {
		appendIssueEvent(t, database)
	}
	tick := awaitedBlockIndexTick(t, service)
	oldTop := blockIndexEventCursor(t, database, "")
	if tick.Events != oldEvents || oldTop != latestEventID(t, database) || oldTop <= started {
		t.Fatalf("the old tick read %d events and moved cursor %d to %d, top %d; want %d events and the cursor advanced to the top",
			tick.Events, started, oldTop, latestEventID(t, database), oldEvents)
	}
	var oldAt time.Time
	if err := database.Pool.QueryRow(ctx, `select created_at from events where id = $1`, oldTop).Scan(&oldAt); err != nil {
		t.Fatalf("read the old event at cursor %d: %v", oldTop, err)
	}
	if _, err := database.Pool.Exec(ctx, `truncate events restart identity cascade`); err != nil {
		t.Fatalf("reset the event log: %v", err)
	}
	return oldTop, oldAt
}

func requireTheTicksReadTheResetLog(t *testing.T, database *store.Store, service *Service, oldTop int64, document string) {
	t.Helper()
	newTop := latestEventID(t, database)
	written := countEventsAfter(t, database, 0)
	after := awaitedBlockIndexTick(t, service)
	ticks := 1
	if after.Events == 0 {
		more := awaitedBlockIndexTick(t, service)
		after.Events += more.Events
		after.Marked += more.Marked
		ticks++
	}
	if after.Events != written || after.Marked != 1 {
		t.Errorf("%d tick(s) read %d events and marked %d documents; want all %d events from the first and one document", ticks, after.Events, after.Marked, written)
	}
	if !documentIsIndexed(t, database, document) {
		t.Errorf("the document whose event is below the old cursor %d is not indexed after %d ticks", oldTop, ticks)
	}
	if cursor := blockIndexEventCursor(t, database, ""); cursor != newTop {
		t.Errorf("cursor is %d after reset; want new top %d", cursor, newTop)
	}
	requireCursorTimestampMatches(t, database)
}

func unseenDocument(t *testing.T, database *store.Store, service *Service, slug string) string {
	t.Helper()
	document := createOwedDocument(t, database, service, "CORE-1", "", slug, "# "+slug+"\n\nA paragraph of another build.\n", "")
	settle(t, database, document)
	return document
}

func recordDocument(t *testing.T, database *store.Store, document string) int64 {
	t.Helper()
	id, err := recordIssueEvent(context.Background(), database.Pool, "CORE-1", "artifact.created", aliceActor, []byte(`{"artifact":{"id":"`+document+`"}}`))
	if err != nil {
		t.Fatalf("record the document %s: %v", document, err)
	}
	return id
}

func documentIsIndexed(t *testing.T, database *store.Store, document string) bool {
	t.Helper()
	var indexed bool
	if err := database.Pool.QueryRow(context.Background(), `select exists (select from document_blocks where artifact_id = $1 and node_kind is not null)`, document).Scan(&indexed); err != nil {
		t.Fatalf("read the blocks of %s: %v", document, err)
	}
	return indexed
}

func requireCursorTimestampMatches(t *testing.T, database *store.Store) {
	t.Helper()
	var matches bool
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(c.event_at = e.created_at, false)
		from block_index_event_cursors c left join events e on e.id = c.event_id
		where c.build_commit = ''
	`).Scan(&matches); err != nil {
		t.Fatalf("read the persisted cursor timestamp: %v", err)
	}
	if !matches {
		t.Error("the persisted cursor's timestamp does not match its event")
	}
}
