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
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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
		select {
		case locked <- room:
		case <-ctx.Done():
			return
		}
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

func TestARoomLeftBehindWhileTheListenerWasDownIsCaughtUpOnTheReconnect(t *testing.T) {
	t.Parallel()
	pair := newResidentProcessPair(t)
	setRoomFaults(t, pair.taskA, roombus.FaultSettings{RereadTicksOff: true, DropReceived: []roombus.Kind{roombus.KindSignal}})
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

func watchCatchUps(t *testing.T, service *Service) catchUpNotes {
	t.Helper()
	notes := catchUpNotes{decided: make(chan string, 256), reads: make(chan string, 256)}
	note := func(into chan string, what string) func(string) {
		return func(room string) {
			select {
			case into <- room:
			default:
				t.Errorf("the test read no %s note for %s", what, room)
			}
		}
	}
	service.catchUps.decided = note(notes.decided, "decision")
	service.catchUps.afterRead = note(notes.reads, "read")
	return notes
}

func runCatchUps(t *testing.T, service *Service) catchUpNotes {
	t.Helper()
	notes := watchCatchUps(t, service)
	runRoomSync(t, newRoomSync(service))
	drain(notes.reads)
	return notes
}

func TestAStepThatPanicsAfterACommitLeavesTheRoomCurrentAndItsWritersFree(t *testing.T) {
	t.Parallel()
	for name, replaced := range map[string]bool{"a room of the write's history": false, "a room whose history was replaced": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			holdRoomsResident(t, service)
			seedServiceText(t, service, artifactID, "First.\n")
			if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
				t.Fatalf("load the room: %v", err)
			}
			waitForLandedAppends(t, service, artifactID)
			room := service.srv.GetDoc(artifactID)
			if replaced {
				replaceStoredHistory(t, service.store, artifactID, "First.\n")
			}
			var published *liveWrite
			service.beforePublish = func(write *liveWrite) {
				if published == nil {
					runCatchUpLane(t, service)
				}
				published = write
			}
			write := func(find, with string, afterPublish func()) error {
				ctx, owner := testwait.Context(t), store.IssueOwner("DOC-1")
				tx, err := service.store.Pool.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
					if err := store.LockOwner(ctx, tx, owner); err != nil {
						return err
					}
					return store.ClaimDocument(tx, owner, artifactID)
				})
				if err != nil {
					return err
				}
				defer tx.Rollback(ctx)
				joined, ledger := service.Join(ctx, tx)
				defer ledger.Discard()
				if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "replace", Find: find, With: with}},
					model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil); err != nil {
					return err
				}
				ledger.AfterPublish(afterPublish)
				return ledger.Commit(ctx)
			}
			cause := func() (cause any) {
				defer func() { cause = recover() }()
				return write("First.", "First, edited.", func() {
					awaitCatchUpLane(t, service)
					if service.srv.GetDoc(artifactID) != room {
						t.Error("the catch-up closed the room under the open write, so nothing here is tested")
					}
					panic("a step after the commit")
				})
			}()
			if cause != "a step after the commit" {
				t.Fatalf("the write ended with %v, want the step's panic", cause)
			}
			published.state.mu.Lock()
			shadow := published.state.shadow
			published.state.mu.Unlock()
			if shadow != nil {
				t.Error("the room keeps the write's shadow after the panic")
			}
			awaitCatchUpLane(t, service)
			if stays := service.srv.GetDoc(artifactID) == room; stays == replaced {
				t.Errorf("after the panic the room stays = %t, want %t", stays, !replaced)
			}
			if !replaced {
				if text := liveMarkdownOf(t, service, artifactID); text != "First, edited.\n" {
					t.Errorf("the room = %q after the panic, want the text that was committed", text)
				}
			}
			if err := write("First, edited.", "First, edited again.", func() {}); err != nil {
				t.Fatalf("the next write of the issue and of the document: %v", err)
			}
			if text := storedMarkdownOf(t, service, artifactID); text != "First, edited again.\n" {
				t.Errorf("the document reads %q after the next write, want its text", text)
			}
		})
	}
}

func runCatchUpLane(t *testing.T, service *Service) {
	t.Helper()
	lane := newRoomSyncLane(roomSyncHandler{})
	service.catchUps.attach(lane)
	ctx, stop := context.WithCancel(poolguard.ForConcurrentWorker(context.Background()))
	var running sync.WaitGroup
	running.Go(func() { lane.run(ctx) })
	testcleanup.Add(t, func() {
		stop()
		running.Wait()
	})
}

func TestAWriteOnTheOtherProcessReachesThisProcessesBrowserWithoutAClose(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	runCatchUps(t, pair.taskA)
	browser := connectPeer(t, pair.serverA.URL, pair.artifactID, "alice")
	if err := browser.AwaitText(t, peerMarkdown, storedMarkdown(t, pair.database, pair.artifactID)); err != nil {
		t.Fatal(err)
	}
	room := pair.taskA.srv.GetDoc(pair.artifactID)

	started := time.Now()
	editAsBrowserPeer(t, pair.taskB, pair.artifactID, 2,
		model.Actor{Kind: "user", ID: "bob"}, appendBlocks(t, "Bob writes on the other process.\n"))
	waitForLandedAppends(t, pair.taskB, pair.artifactID)
	stored := storedMarkdown(t, pair.database, pair.artifactID)
	if !strings.Contains(stored, "Bob writes on the other process.") {
		t.Fatalf("the stored document after the other process's write = %q, want its paragraph", stored)
	}
	if err := browser.AwaitText(t, peerMarkdown, stored); err != nil {
		t.Fatalf("the browser on task A never saw task B's write: %v", err)
	}
	t.Logf("task B's write reached the browser on task A %v after it began", time.Since(started).Round(time.Millisecond))
	select {
	case <-browser.Ended:
		t.Fatal("the browser's socket closed: the room was closed rather than caught up")
	default:
	}
	if pair.taskA.srv.GetDoc(pair.artifactID) != room {
		t.Fatal("task A's room was replaced rather than caught up")
	}
	waitFor(t, roomWait(t), "task A's room to stand at the head", func() bool {
		return !roomBehind(t, pair.taskA, pair.artifactID)
	})
	requireRoomStillWrites(t, pair.taskA, pair.artifactID, 3)
}

func TestARebuildOnTheOtherProcessClosesAResidentRoom(t *testing.T) {
	t.Parallel()
	for _, build := range []struct {
		name       string
		rebuild    func(t *testing.T, database *store.Store, artifactID, markdown string)
		generation int64
	}{
		{"this build's rebuild", replaceStoredHistory, 1},
		{"the build before's rebuild", rebuildAsTheBuildBefore, 0},
	} {
		t.Run(build.name, func(t *testing.T) {
			t.Parallel()
			pair := newProcessPair(t)
			runCatchUps(t, pair.taskA)
			browser := connectPeer(t, pair.serverA.URL, pair.artifactID, "alice")
			if err := browser.AwaitText(t, peerMarkdown, storedMarkdown(t, pair.database, pair.artifactID)); err != nil {
				t.Fatal(err)
			}
			cursor := pair.taskA.cursorOf(pair.taskA.srv.GetDoc(pair.artifactID))
			if cursor == nil {
				t.Fatal("this process holds no room of the document its browser reads")
			}
			through := cursor.heldThrough()

			build.rebuild(t, pair.database, pair.artifactID, "Rebuilt elsewhere.\n")
			if generation, _ := docRoomStateRow(t, pair.database, pair.artifactID); generation != build.generation {
				t.Fatalf("the rebuild left generation %d, want %d", generation, build.generation)
			}
			if low, head := lowestStoredVersion(t, pair.database, pair.artifactID), storedHead(t, pair.database, pair.artifactID); low != through+1 || head != through+1 {
				t.Fatalf("the rebuilt history runs from version %d to %d, want the one version %d, just past the room's %d", low, head, through+1, through)
			}
			requireSocketEndedAndReloadsNewHistory(t, pair, browser, build.name, "Rebuilt elsewhere.\n", "First.")
		})
	}
}

func TestACatchUpForADocumentWithNoRoomHereDoesNothing(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	elsewhere := createDocument(t, pair.database, "# Elsewhere")
	seedServiceText(t, pair.taskB, elsewhere, "Only the other process holds this.\n")
	waitForLandedAppends(t, pair.taskB, elsewhere)
	notes := watchCatchUps(t, pair.taskA)

	pair.taskA.catchUps.catchUp(context.Background(), elsewhere)
	if pair.taskA.srv.GetDoc(elsewhere) != nil {
		t.Fatal("the catch-up loaded a room for a document nobody here had open")
	}
	if reads := countNotes(notes.reads, elsewhere); reads != 0 {
		t.Fatalf("the catch-up read %d time(s) for a document with no room here", reads)
	}
}

func TestACatchUpInsideARepairingSettlementsCommitWindowClosesNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	service, _ := newTestServiceInstance(t, database)
	holdRoomsResident(t, service)
	alice := model.Actor{Kind: "user", ID: "alice"}
	seedServiceText(t, service, artifactID, "First.\n")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	editAsConnectedPeer(t, service, artifactID, 1, alice,
		appendBlocks(t, ":::ask{#ask-block urgency=\"med\" multiple=\"false\"}\nShip it?\n:::\n"))
	waitForLandedAppends(t, service, artifactID)
	settleCurrentGeneration(t, service, artifactID)
	answerBlockAsk(t, service, artifactID)
	editAsConnectedPeer(t, service, artifactID, 1, alice, func(tree *pmdoc.Node) *pmdoc.Node {
		return replaceRun("First.", "First, edited.")(replaceRun("Ship it?", "Ship it now?")(tree))
	})
	waitForLandedAppends(t, service, artifactID)
	if roomBehind(t, service, artifactID) {
		t.Fatal("the room stands behind the head before its settlement, so nothing here is tested")
	}
	before := latestVersionNumber(t, service, artifactID)
	room := service.srv.GetDoc(artifactID)

	caught := make(chan struct{})
	var endedInWindow, closedInWindow, lockWaited bool
	service.beforeSettleCommit = func(settling string) {
		if settling != artifactID {
			return
		}
		service.beforeSettleCommit = nil
		go func() {
			defer close(caught)
			service.catchUps.catchUp(context.Background(), artifactID)
		}()
		waitFor(t, roomWait(t), "the catch-up to end or to wait on the document's lock", func() bool {
			select {
			case <-caught:
				endedInWindow = true
				return true
			default:
			}
			lockWaited = waitingAdvisoryLocks(t, database) > 0
			return lockWaited
		})
		closedInWindow = endedInWindow && service.srv.GetDoc(artifactID) != room
	}
	settleCurrentGeneration(t, service, artifactID)
	testwait.Receive(t, "the catch-up to finish once the settlement committed", caught)
	if lockWaited {
		t.Fatal("the catch-up inside the settlement's commit window waited on the document's lock: it counted the repair's in-flight versions as held")
	}
	if !endedInWindow {
		t.Fatal("the catch-up did not end inside the settlement's commit window")
	}
	if closedInWindow {
		t.Fatal("the catch-up inside the settlement's commit window closed the room")
	}
	if service.srv.GetDoc(artifactID) != room {
		t.Fatal("the room was closed under this process's own repairing settlement")
	}
	if roomBehind(t, service, artifactID) {
		t.Fatal("the room stands behind the head after its own settlement's repair")
	}
	if latest := latestVersionNumber(t, service, artifactID); latest != before+1 {
		t.Fatalf("latest version = %d, want %d, the repair's", latest, before+1)
	}
	const repaired = "First, edited.\n\n:::ask{#ask-block urgency=\"med\" multiple=\"false\"}\nShip it?\n:::\n"
	if saved := latestVersionMarkdown(t, service, artifactID); saved != repaired {
		t.Fatalf("the repair's version reads\n%s\nwant alice's edit and the answered question in its decided words\n%s", saved, repaired)
	}
	requireRoomStillWrites(t, service, artifactID, 2)
}

// If this test fails because it is brittle, delete it.
func TestACatchUpWhoseTimeEndsAfterItsReadStillReachesTheOpenEditor(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	editor := pair.openReader(t, pair.serverA, "alice")
	pair.leaveTaskABehind(t, 1, model.Actor{Kind: "user", ID: "bob-on-task-b"}, "Bob's paragraph.\n")
	ctx, end := context.WithCancel(context.Background())
	pair.taskA.catchUps.afterRead = func(string) { end() }

	outcome, err := pair.taskA.catchUpRoom(ctx, pair.database.Pool, pair.artifactID, pair.taskA.srv.GetDoc(pair.artifactID))
	if err != nil || outcome != catchUpApplied {
		t.Fatalf("catch task A's room up = %v, %v, want catchUpApplied", outcome, err)
	}
	if err := pair.taskA.roomFailure(pair.artifactID); err != nil {
		t.Fatalf("task A's room failed because the time of its catch-up ended: %v", err)
	}
	stored := storedMarkdown(t, pair.database, pair.artifactID)
	testwait.Eventually(t, "the open editor to get task B's edit without asking", func() bool { return peerMarkdown(editor) == stored })
}

func TestACatchUpThatEndsKeepsTheRetryOfALaterOne(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	pair.leaveTaskABehind(t, 1, model.Actor{Kind: "user", ID: "bob-on-task-b"}, "Bob's paragraph.\n")
	catchUps := pair.taskA.catchUps
	read, held, ended := make(chan struct{}), make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	testcleanup.Add(t, release)
	catchUps.afterRead = func(string) {
		close(read)
		<-held
	}
	go func() {
		defer close(ended)
		catchUps.catchUp(context.Background(), pair.artifactID)
	}()
	testwait.Receive(t, "the first catch-up to read the stored rows", read)
	cut, cancel := context.WithCancel(context.Background())
	cancel()
	catchUps.catchUp(cut, pair.artifactID)
	if wake := catchUps.wakeIn(); wake <= 0 {
		t.Fatalf("the later catch-up failed and armed no retry (wakeIn = %s), so nothing here is tested", wake)
	}

	release()
	testwait.Receive(t, "the first catch-up to end", ended)

	if wake := catchUps.wakeIn(); wake <= 0 {
		t.Fatalf("the first catch-up ended and dropped the later one's retry (wakeIn = %s)", wake)
	}
}
