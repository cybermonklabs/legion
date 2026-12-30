//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func waitForCatchUpsIdle(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	catchUps := service.catchUps
	waitFor(t, roomWait(t), "the room's scheduled catch-up to run", func() bool {
		catchUps.mu.Lock()
		defer catchUps.mu.Unlock()
		_, loading := catchUps.loading[artifactID]
		_, deferred := catchUps.deferred[artifactID]
		return !catchUps.pending[artifactID] && !loading && !deferred
	})
}

func newResidentProcessPair(t *testing.T) processPair {
	t.Helper()
	pair := seededProcessPair(t, "First.\n\nSecond.\n", nil, nil, true)
	settleCurrentGeneration(t, pair.taskA, pair.artifactID)
	return pair
}

func TestAHeadAnnouncementFromThisProcessReadsNothing(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	announced := make(chan string, 16)
	pair.taskA.persistence.pgVersioned().afterAppendRelease = func(room string) { announced <- room }
	alice := model.Actor{Kind: "user", ID: "alice"}
	types := func(markdown string) {
		t.Helper()
		editAsConnectedPeer(t, pair.taskA, pair.artifactID, 1, alice, appendBlocks(t, markdown))
		waitForLandedAppends(t, pair.taskA, pair.artifactID)
		waitNote(t, announced, pair.artifactID, "the append to announce its head")
	}
	types("Alice types once.\n")
	setRoomFaults(t, pair.taskA, roombus.FaultSettings{RereadOff: true})
	notes := runCatchUps(t, pair.taskA)

	for range 3 {
		types("Alice types again.\n")
	}
	signalWireOf(pair.database).Fence(t, pair.taskA.roomBus)
	awaitCatchUpLane(t, pair.taskA)
	if reads := countNotes(notes.reads, pair.artifactID); reads != 0 {
		t.Fatalf("task A's own appends cost %d catch-up reads, want none", reads)
	}

	editAsBrowserPeer(t, pair.taskB, pair.artifactID, 2, model.Actor{Kind: "user", ID: "bob"}, appendBlocks(t, "Bob writes.\n"))
	waitForLandedAppends(t, pair.taskB, pair.artifactID)
	waitNote(t, notes.reads, pair.artifactID, "the other process's append")
}

type catchUpAcquireRoomKey struct{}

type catchUpAcquire struct {
	pool *pgxpool.Pool
	err  error
}

type catchUpAcquireBarrier struct {
	entered  chan string
	release  chan struct{}
	acquired chan catchUpAcquire
}

func (*catchUpAcquireBarrier) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (*catchUpAcquireBarrier) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (b *catchUpAcquireBarrier) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if room, marked := ctx.Value(catchUpAcquireRoomKey{}).(string); marked {
		select {
		case <-b.release:
			return ctx
		default:
		}
		select {
		case b.entered <- room:
		case <-ctx.Done():
			return ctx
		}
		select {
		case <-b.release:
		case <-ctx.Done():
		}
	}
	return ctx
}

func (b *catchUpAcquireBarrier) TraceAcquireEnd(ctx context.Context, pool *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	if _, marked := ctx.Value(catchUpAcquireRoomKey{}).(string); marked {
		select {
		case b.acquired <- catchUpAcquire{pool: pool, err: data.Err}:
		default:
		}
	}
}

func TestTwoRoomsCatchUpWhileSettlementsHoldBothSharedConnections(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	database := storetest.Open(t)
	rooms := []string{
		createIssueDocument(t, database, 1, "First.\n"),
		createIssueDocument(t, database, 2, "First.\n"),
	}
	barrier := &catchUpAcquireBarrier{
		entered: make(chan string, len(rooms)), release: make(chan struct{}), acquired: make(chan catchUpAcquire, len(rooms)),
	}
	small, shared := storetest.ReopenedWithPool(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 2, 0, 0
		config.ConnConfig.Tracer = multitracer.New(barrier)
	})
	service, server := newTestServiceInstance(t, small)
	holdRoomsResident(t, service)
	other, _ := newTestServiceInstance(t, database)
	readers := make([]func() error, 0, len(rooms))
	heads := make(map[string]int64, len(rooms))
	for _, room := range rooms {
		seedServiceText(t, service, room, "First.\n")
		reader := connectWithScope(t, server.URL, room, "alice", "read-write", "First.\n")
		editAsBrowserPeer(t, other, room, 1, model.Actor{Kind: "user", ID: "bob"}, appendBlocks(t, "Bob's paragraph.\n"))
		waitForLandedAppends(t, other, room)
		if !roomBehind(t, service, room) {
			t.Fatalf("room %s already holds the other process's write", room)
		}
		heads[room] = storedHead(t, database, room)
		readers = append(readers, func() error {
			return reader.AwaitText(t, peerMarkdown, "First.\n\nBob's paragraph.\n")
		})
	}

	locked, proceed := make(chan string, len(rooms)), make(chan struct{})
	service.afterSettleLock = func(room string) {
		locked <- room
		select {
		case <-proceed:
		case <-ctx.Done():
		}
	}
	releaseCatchUps := sync.OnceFunc(func() { close(barrier.release) })
	releaseSettlements := sync.OnceFunc(func() { close(proceed) })
	var workers sync.WaitGroup
	testcleanup.Add(t, func() {
		cancel()
		releaseCatchUps()
		releaseSettlements()
		workers.Wait()
		service.afterSettleLock = nil
	})
	type settledRoom struct {
		room    string
		outcome settleOutcome
	}
	settled := make(chan settledRoom, len(rooms))
	for _, room := range rooms {
		state := service.lockState(room)
		generation := state.roomGeneration
		service.unlockState(room, state)
		workers.Go(func() {
			settled <- settledRoom{room: room, outcome: service.settleRoomWithin(ctx, room, generation, false)}
		})
	}
	for range rooms {
		testwait.Receive(t, "both settlements to hold their connection and document lock", locked)
	}
	if held := shared.Stat().AcquiredConns(); held != 2 {
		t.Fatalf("settlements hold %d shared connections, want both", held)
	}
	caught := make(chan string, len(rooms))
	for _, room := range rooms {
		workers.Go(func() {
			readCtx := context.WithValue(poolguard.ForConcurrentWorker(ctx), catchUpAcquireRoomKey{}, room)
			service.roomReread.perform(readCtx, roomWorkKey{room: room}, roomWork{behind: true, head: heads[room]})
			caught <- room
		})
	}
	for range rooms {
		testwait.Receive(t, "both catch-ups to ask for a read connection", barrier.entered)
	}
	releaseCatchUps()
	for range rooms {
		testwait.Receive(t, "a catch-up to finish while the settlements hold the shared connections", caught)
	}
	for range rooms {
		acquired := testwait.Receive(t, "a catch-up to have taken its connection", barrier.acquired)
		if acquired.err != nil || acquired.pool == shared {
			t.Errorf("a catch-up asked the shared pool for its connection: %t, with error %v; want one from the rooms pool", acquired.pool == shared, acquired.err)
		}
	}
	for _, room := range rooms {
		live := service.srv.GetDoc(room)
		if live == nil {
			t.Fatalf("room %s closed while its settlement holds a shared connection", room)
		}
		cursor := service.cursorOf(live)
		if cursor == nil {
			t.Fatalf("room %s has no cursor after its catch-up", room)
		}
		if through, head := cursor.heldThrough(), storedHead(t, database, room); through != head {
			t.Fatalf("room %s holds version %d while its settlement holds a shared connection, want the stored head %d", room, through, head)
		}
	}
	if held := shared.Stat().AcquiredConns(); held != 2 {
		t.Fatalf("settlements hold %d shared connections after both catch-ups, want both", held)
	}
	releaseSettlements()
	for range rooms {
		result := testwait.Receive(t, "a settlement to finish after the catch-up", settled)
		if result.outcome.err != nil {
			t.Fatalf("settle room %s: %v", result.room, result.outcome.err)
		}
	}
	for i, read := range readers {
		if err := read(); err != nil {
			t.Fatalf("room %s's reader never received the other process's write: %v", rooms[i], err)
		}
		if roomBehind(t, service, rooms[i]) {
			t.Errorf("room %s remains behind its stored head", rooms[i])
		}
	}
}

type heldCatchUpRead struct {
	store.Queryer
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	closed  sync.Once
}

func (q *heldCatchUpRead) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.once.Do(func() {
		close(q.entered)
		<-q.release
	})
	return q.Queryer.Query(ctx, sql, args...)
}

func (q *heldCatchUpRead) releaseRead() {
	q.closed.Do(func() { close(q.release) })
}

// A catch-up of a room reads the committed run of its cursor, which names no version a writer
// has in flight, so between a live write's commit and its publish the catch-up applies the
// write's own stored row rather than skipping it. Applied, that row leaves the publish nothing
// to record: ygo calls no update observer for an update the room already holds, so the publish
// cancels the suppression slot it queued and broadcasts nothing, and the room's next browser
// update is stored. A publish that left its slot queued would hold the room's persistence worker
// at that update for good.
func TestACatchUpThatAppliesALiveWritesRowBeforeItsPublishLeavesTheRoomWriting(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.hooks = newTestHooks()
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	live := service.srv.GetDoc(artifactID)
	if live == nil {
		t.Fatal("no room is resident")
	}

	read := &heldCatchUpRead{Queryer: service.store.Pool, entered: make(chan struct{}), release: make(chan struct{})}
	testcleanup.Add(t, read.releaseRead)
	var outcome catchUpOutcome
	caught := make(chan error, 1)
	go func() {
		var err error
		outcome, err = service.catchUpRoom(context.Background(), read, artifactID, live)
		caught <- err
	}()
	testwait.Receive(t, "the catch-up to take the room's committed run", read.entered)

	if err := service.ArmLiveWritePause(artifactID, PauseAfterCommit); err != nil {
		t.Fatalf("arm the pause after the write's commit: %v", err)
	}
	var releaseOnce sync.Once
	var released bool
	var releaseErr error
	releaseWrite := func() (bool, error) {
		releaseOnce.Do(func() {
			released, releaseErr = service.ReleaseLiveWritePause(artifactID, PauseAfterCommit)
		})
		return released, releaseErr
	}
	testcleanup.Add(t, func() {
		if released, err := releaseWrite(); err != nil || !released {
			t.Errorf("release the write's publish = %v, %v; want it released", released, err)
		}
	})
	written := make(chan error, 1)
	go func() {
		_, err := joinedApplyOps(service, artifactID, []model.EditOp{
			{Op: "insert", Markdown: "Agent's paragraph.", After: "Second."},
		}, model.Actor{Kind: "session", ID: "agent-session"}, nil)
		written <- err
	}()
	if err := service.AwaitLiveWriteParked(testwait.Context(t), artifactID, PauseAfterCommit); err != nil {
		t.Fatalf("wait for the write to park at its publish: %v", err)
	}

	read.releaseRead()
	if err := testwait.Receive(t, "the catch-up to apply the stored rows it read", caught); err != nil {
		t.Fatalf("catch the room up between the write's commit and its publish: %v", err)
	}
	if outcome != catchUpApplied {
		t.Fatalf("the catch-up answered %v, want catchUpApplied: it skipped the write's row, so nothing here is tested", outcome)
	}
	if markdown := liveMarkdownOf(t, service, artifactID); !strings.Contains(markdown, "Agent's paragraph.") {
		t.Fatalf("the room = %q after the catch-up, want it to hold the write's paragraph", markdown)
	}

	if released, err := releaseWrite(); err != nil || !released {
		t.Fatalf("release the write's publish = %v, %v; want it released", released, err)
	}
	if err := testwait.Receive(t, "the write to publish", written); err != nil {
		t.Fatalf("the write whose row the catch-up applied: %v", err)
	}

	state := service.lockState(artifactID)
	queued := service.suppressionQueued(artifactID)
	failed := state.failed
	service.unlockState(artifactID, state)
	if queued {
		t.Error("the publish left a suppression slot queued for a room that already held its update")
	}
	if failed != nil {
		t.Errorf("the room failed under the publish: %v", failed)
	}
	requireRoomStillWrites(t, service, artifactID, 1)
	if rows := storedUpdateRows(t, service, artifactID, persistence.Version(storedHead(t, service.store, artifactID))); rows != 1 {
		t.Errorf("the room's latest update is stored in %d rows, want 1", rows)
	}
}

func TestACompletedCatchUpKeepsANewerBusyRetry(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	pair := newResidentProcessPair(t)
	bob := model.Actor{Kind: "user", ID: "bob"}
	pair.leaveTaskABehind(t, 1, bob, "Bob's first paragraph.\n")
	firstHead := storedHead(t, pair.database, pair.artifactID)
	live := pair.taskA.srv.GetDoc(pair.artifactID)
	cursor := pair.taskA.cursorOf(live)
	catchUps := pair.taskA.catchUps
	now := time.Now()
	catchUps.now = func() time.Time { return now }
	gate := holdCatchUps(pair.taskA, pair.artifactID)
	gate.hold()
	var workers sync.WaitGroup
	testcleanup.Add(t, func() {
		cancel()
		gate.open()
		workers.Wait()
	})
	caught := make(chan struct{})
	workers.Go(func() {
		defer close(caught)
		catchUps.catchUpFor(ctx, pair.artifactID, catchUpNotified)
	})
	gate.awaitHeld(t, "the first stored head")

	editAsBrowserPeer(t, pair.taskB, pair.artifactID, 1, bob, appendBlocks(t, "Bob's newer paragraph.\n"))
	waitForLandedAppends(t, pair.taskB, pair.artifactID)
	latestHead := storedHead(t, pair.database, pair.artifactID)
	if latestHead <= firstHead {
		t.Fatalf("the newer write left head %d, want it past the first catch-up's %d", latestHead, firstHead)
	}
	pair.taskA.roomReread.perform(ctx, roomWorkKey{room: pair.artifactID}, roomWork{behind: true, head: latestHead})
	if wake := catchUps.wakeIn(); wake <= 0 {
		t.Fatalf("the catch-up that found the room busy armed no retry (wakeIn = %s)", wake)
	}

	gate.open()
	testwait.Receive(t, "the first catch-up to finish after the newer retry was armed", caught)
	if through := cursor.heldThrough(); through != firstHead {
		t.Fatalf("the first catch-up reached version %d, want only the head it read, %d", through, firstHead)
	}
	counters, err := pair.taskA.RoomCounters(pair.artifactID)
	if err != nil {
		t.Fatalf("read the room counters after the first catch-up: %v", err)
	}
	if counters.NotifiedHead != firstHead || counters.SweptHead >= latestHead {
		t.Fatalf("the first catch-up recorded notified head %d and swept head %d, want notified head %d and swept head below %d",
			counters.NotifiedHead, counters.SweptHead, firstHead, latestHead)
	}
	wake := catchUps.wakeIn()
	if wake <= 0 {
		t.Fatalf("the completed catch-up erased the newer busy retry (wakeIn = %s)", wake)
	}
	now = now.Add(wake)
	catchUps.woke(ctx)
	if pair.taskA.srv.GetDoc(pair.artifactID) != live {
		t.Fatal("the retry replaced the room")
	}
	if roomBehind(t, pair.taskA, pair.artifactID) {
		t.Fatal("the retry left the room behind its latest stored head")
	}
	if text, stored := liveMarkdownOf(t, pair.taskA, pair.artifactID), storedMarkdown(t, pair.database, pair.artifactID); text != stored || !strings.Contains(text, "Bob's newer paragraph.") {
		t.Fatalf("the retried room renders %q, want the latest stored text %q with the newer paragraph", text, stored)
	}
	counters, err = pair.taskA.RoomCounters(pair.artifactID)
	if err != nil {
		t.Fatalf("read the room counters after the retry: %v", err)
	}
	if counters.SweptHead != latestHead {
		t.Fatalf("the retry recorded swept head %d, want the latest stored head %d", counters.SweptHead, latestHead)
	}
	if wake := catchUps.wakeIn(); wake != 0 {
		t.Fatalf("the successful retry left another armed (wakeIn = %s)", wake)
	}
}

func TestARoomLeftBehindWhileTheListenerWasDownIsCaughtUpOnTheReconnect(t *testing.T) {
	t.Parallel()
	pair := newResidentProcessPair(t)
	setRoomFaults(t, pair.taskA, roombus.FaultSettings{DropReceived: []roombus.Kind{roombus.KindSignal}})
	hub := newListenerHub(pair.taskA)
	up := make(chan struct{})
	var dials atomic.Int32
	dial := hub.Dial
	hub.Dial = func(ctx context.Context) (*pgx.Conn, error) {
		if dials.Add(1) == 1 {
			return nil, errors.New("the listener hub has no connection")
		}
		select {
		case <-up:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return dial(ctx)
	}
	connected, _ := startRoomSync(t, hub, newRoomSync(pair.taskA))
	room := func() *crdt.Doc {
		if err := pair.taskA.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
			t.Fatalf("load task A's room: %v", err)
		}
		return pair.taskA.srv.GetDoc(pair.artifactID)
	}()
	waitForCatchUpsIdle(t, pair.taskA, pair.artifactID)

	pair.leaveTaskABehind(t, 2, model.Actor{Kind: "user", ID: "bob"}, "Bob writes while the listener is redialing.\n")
	close(up)
	testwait.Receive(t, "the room sync to reconnect", connected)
	testwait.Until(t, "task A's room to reach the stored head after the reconnect", func() (string, bool) {
		behind := roomBehind(t, pair.taskA, pair.artifactID)
		return fmt.Sprintf("task A's room behind the stored head: %t", behind), !behind
	})
	if pair.taskA.srv.GetDoc(pair.artifactID) != room {
		t.Fatal("task A's room was replaced rather than caught up")
	}
}

func TestABurstOfHeadSignalsCostsOneCatchUp(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	if err := pair.taskA.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task A's room: %v", err)
	}
	waitForLandedAppends(t, pair.taskA, pair.artifactID)
	setRoomFaults(t, pair.taskA, roombus.FaultSettings{RereadOff: true})
	notes := runCatchUps(t, pair.taskA)
	release := holdCatchUpLane(t, pair.taskA)

	const burst = 5
	update := paragraphUpdate()
	for range burst {
		var head int64
		if err := pair.database.Pool.QueryRow(context.Background(), `
			insert into doc_updates (artifact_id, version, update, content_changed)
			select $1, coalesce(max(version), 0) + 1, $2, true from doc_updates where artifact_id = $1
			returning version
		`, pair.artifactID, update).Scan(&head); err != nil {
			t.Fatalf("append as an old build: %v", err)
		}
		signalFromAnotherProcess(t, pair.database, headSignal(pair.artifactID, 0, head))
		waitNote(t, notes.decided, pair.artifactID, "the burst's signal")
	}
	release()
	waitNote(t, notes.reads, pair.artifactID, "the burst's catch-up")
	awaitCatchUpLane(t, pair.taskA)
	if reads := countNotes(notes.reads, pair.artifactID); reads != 0 {
		t.Fatalf("a burst of %d head signals cost %d catch-up reads, want one", burst, reads+1)
	}
	if roomBehind(t, pair.taskA, pair.artifactID) {
		t.Fatal("task A's room is behind the head after the burst's catch-up")
	}
}
