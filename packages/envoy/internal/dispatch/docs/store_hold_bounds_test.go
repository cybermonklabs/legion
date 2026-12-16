package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	ygws "github.com/reearth/ygo/provider/websocket"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// upgradeAnswer is what a hand-built socket writes first, as the websocket upgrade does: the
// connection's first write, which goes out as it is (storeHold.takeUpgrade).
var upgradeAnswer = []byte("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\n\r\n")

// handHold is a document socket's writer over a connection the test controls, with a room of a
// real service behind it: the test writes the frames ygo would, through the wrapper ygo writes
// through.
type handHold struct {
	hold *storeHold
	conn *socketEndConn
	// own is the socket's own context, which a close the hold makes cancels.
	own context.Context
}

func newHandHold(t *testing.T, service *Service, room string, underneath net.Conn) handHold {
	t.Helper()
	request, endRequest := context.WithCancel(context.Background())
	testcleanup.Add(t, endRequest)
	own, cancel := context.WithCancelCause(request)
	testcleanup.Add(t, func() { cancel(nil) })
	end := newSocketEnd(own, request)
	connection := &connectionState{room: room, admission: &schemaAdmission{cancel: cancel, end: end}}
	hold := newStoreHold(service, room, connection, end, underneath)
	testcleanup.Add(t, hold.stopWriting)
	conn := &socketEndConn{Conn: underneath, end: end, hold: hold}
	if n, err := conn.Write(upgradeAnswer); n != len(upgradeAnswer) || err != nil {
		t.Fatalf("the upgrade's answer was written as %d bytes, %v; want %d", n, err, len(upgradeAnswer))
	}
	return handHold{hold: hold, conn: conn, own: own}
}

// heldFrameOf is the Update frame ygo relays to a room's other sockets once the room has applied
// update. The guard keeps a row from judging a frame the hold lets through without the store.
func heldFrameOf(t *testing.T, room string, update []byte) []byte {
	t.Helper()
	frame := serverFrame(gws.BinaryMessage, hocuspocusSyncMessage(room, ygsync.EncodeUpdate(update)))
	if parsed := new(outboundFrames).take(frame); len(parsed) != 1 || parsed[0].class != outboundHeld {
		t.Fatalf("the hold reads the relayed update as %+v, not one frame it holds for the store", parsed)
	}
	return frame
}

// listedClass is an update the room's update observer listed on instance as unstored
// (classifyDrained).
func listedClass(instance *roomInstance) *queuedClass {
	class := &queuedClass{documentUpdateClass: documentUpdateClass{contentChanged: true, durable: true, instance: instance}}
	instance.listUnstored(class)
	return class
}

// requireAppended asks awaitAppended about classes while they are listed, then has leave take them
// off the list as the append that ends with them does, and fails unless the answer is want.
func requireAppended(t *testing.T, what string, instance *roomInstance, classes []*queuedClass, want bool, leave func()) {
	t.Helper()
	if len(classes) > 0 {
		// While they are listed the wait has no answer yet: one whose context has ended answers
		// that context's error, not a verdict.
		ended, cancel := context.WithCancel(context.Background())
		cancel()
		if appended, err := awaitAppended(ended, instance, classes); appended || !errors.Is(err, context.Canceled) {
			t.Fatalf("%s: with the classes still listed awaitAppended answered %t, %v; want false and its context's error", what, appended, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	testcleanup.Add(t, cancel)
	verdicts := make(chan storeVerdict, 1)
	go func() {
		appended, err := awaitAppended(ctx, instance, classes)
		verdicts <- storeVerdict{appended: appended, err: err}
	}()
	if leave != nil {
		leave()
	}
	verdict := testwait.Receive(t, fmt.Sprintf("awaitAppended's answer for %s", what), verdicts)
	if verdict.err != nil || verdict.appended != want {
		t.Fatalf("%s: awaitAppended answered %t, %v; want %t, nil", what, verdict.appended, verdict.err, want)
	}
}

// A held frame goes out on awaitAppended's true and closes the room's sockets on its false
// (store_hold.go), so the answer must tell an update the store took from one that left the list
// without it.
func TestAwaitAppendedTellsStoredFromDropped(t *testing.T) {
	t.Parallel()
	// took and dropped are two updates one room instance lists unstored. dropped is queued
	// stored, as a repair's class is before the repair's transaction commits (classifyDrained), and
	// a room that fails before that commit drops it (StoreUpdateStored), so only the instance's
	// failure tells it from an update the store holds.
	instance := &roomInstance{}
	took, dropped := listedClass(instance), listedClass(instance)
	dropped.stored.Store(true)
	requireAppended(t, "a class the store took", instance, []*queuedClass{took}, true, func() {
		took.stored.Store(true)
		instance.unlistUnstored(took)
	})
	requireAppended(t, "a class dropped with a room that failed", instance, []*queuedClass{dropped}, false, func() {
		instance.markFailed()
		instance.unlistUnstored(dropped)
	})

	unfailed := &roomInstance{}
	left := listedClass(unfailed)
	requireAppended(t, "a class that left the list unstored, its instance not failed", unfailed, []*queuedClass{left}, false, func() {
		unfailed.unlistUnstored(left)
	})

	requireAppended(t, "no class", &roomInstance{}, nil, true, nil)
}

// holdLiveDocLock holds the room's crdt.Doc lock: an Apply on the room waits inside its
// transaction, which runs with that lock held, until the release.
func holdLiveDocLock(t *testing.T, rig *storeHoldRig) (release func()) {
	t.Helper()
	inside, leave := make(chan struct{}), make(chan struct{})
	applied := make(chan error, 1)
	go func() {
		applied <- rig.service.srv.Apply(context.Background(), rig.artifactID, func(_ *crdt.Doc, transact func(func(*crdt.Transaction))) {
			transact(func(*crdt.Transaction) {
				close(inside)
				<-leave
			})
		})
	}()
	testwait.Until(t, "an Apply to hold the room's crdt.Doc lock", func() (string, bool) {
		select {
		case <-inside:
			return "inside its transaction", true
		case err := <-applied:
			t.Fatalf("the Apply that was to hold the room's crdt.Doc lock returned %v without entering its transaction", err)
		default:
		}
		return "not inside its transaction yet", false
	})
	return func() {
		close(leave)
		if err := testwait.Receive(t, "the Apply holding the room's crdt.Doc lock to return", applied); err != nil && !errors.Is(err, ygws.ErrNoChanges) {
			t.Errorf("the Apply that held the room's crdt.Doc lock returned %v", err)
		}
	}
}

// holdRoomState holds the room's state.mu, as the room's own code does around a change of the
// room's record.
func holdRoomState(t *testing.T, rig *storeHoldRig) (release func()) {
	t.Helper()
	state := rig.service.lockState(rig.artifactID)
	return func() { rig.service.unlockState(rig.artifactID, state) }
}

// awaitWire waits until the connection under a hand-built socket holds want.
func awaitWire(t *testing.T, connection wireConn, want []byte, what string) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		got := connection.read()
		return fmt.Sprintf("%d of %d bytes: %s", len(got), len(want), describeWire(got, want)), bytes.Equal(got, want)
	})
}

// A write to the socket's wrapper takes the outbox's mutex alone (store_hold.go, lock order), so it
// waits for neither the room's crdt.Doc lock nor its state.mu, which code that reaches ygo's writes
// may hold. The hold's writer takes no crdt.Doc lock either: with that lock held it snapshots the
// room, waits for the store and lets the frame out. Its snapshot does take state.mu, so under that
// lock only the write is judged.
func TestTheHoldTakesNoDocumentLock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		take func(t *testing.T, rig *storeHoldRig) (release func())
		// writerPasses says the frame goes out while the test still holds the lock, once the store
		// holds the edit the frame carries.
		writerPasses bool
	}{
		{name: "the room's crdt.Doc lock", take: holdLiveDocLock, writerPasses: true},
		{name: "the room's state.mu", take: holdRoomState},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newStoreHoldRig(t)
			writer := rig.writerSocket(t)
			update := typedParagraph(t, heldEdit)
			rig.holdTheStore(t)
			sendUpdate(t, writer, rig.artifactID, update)
			rig.roomHoldsUnstored(t, heldEdit)
			frame := heldFrameOf(t, rig.artifactID, update)
			var mu sync.Mutex
			var wire bytes.Buffer
			underneath := wireConn{mu: &mu, wire: &wire}
			socket := newHandHold(t, rig.service, rig.artifactID, underneath)

			release := sync.OnceFunc(row.take(t, rig))
			testcleanup.Add(t, release)
			var n int
			var err error
			testwait.Returns(t, fmt.Sprintf("a frame written to the socket's wrapper while the test holds %s", row.name), func() {
				n, err = socket.conn.Write(frame)
			})
			if n != len(frame) || err != nil {
				t.Fatalf("with the test holding %s the frame was written as %d bytes, %v; want %d, nil", row.name, n, err, len(frame))
			}

			want := bytes.Join([][]byte{upgradeAnswer, frame}, nil)
			if row.writerPasses {
				rig.releaseTheStore(t)
				awaitWire(t, underneath, want, fmt.Sprintf("the frame to go out once the store holds its edit, the test still holding %s", row.name))
				release()
				return
			}
			release()
			rig.releaseTheStore(t)
			awaitWire(t, underneath, want, "the frame to go out once the store holds its edit")
		})
	}
}

const (
	// slowStoreDelay is how long each append of the room waits before it runs (store_delay_ms).
	slowStoreDelay = 150 * time.Millisecond
	// slowStorePace is how often the peer sends an edit: many to each append.
	slowStorePace = 10 * time.Millisecond
	// slowStoreEdits is how many edits the peer sends: enough for a snapshot taken per frame to
	// fall more than boundAppends appends behind the frames coming in well before the last.
	slowStoreEdits = 180
	// boundAppends is the outbox's bound, in appends: no frame it holds was queued more than
	// boundAppends appends ago. A frame queued while one append runs waits for the snapshot in
	// front of it, which waits for that append and the next (the batch in flight may have been
	// cut before the snapshot's last update), and then for its own snapshot's append: three, and
	// one more because an append is counted as it commits, a moment before the room takes its
	// updates off the unstored list. The bound leaves two more for a loaded machine. Over 40 runs
	// at a load average of 650 the oldest held frame had waited at most 4 appends (in 2 runs; 3 in
	// 16, 2 or 1 in the rest), and a snapshot taken per frame passed 6 in each of 40 runs, holding
	// 73 to 112 frames when it did.
	boundAppends = 6
)

// newSlowStoreRig is newStoreHoldRig on a service whose appends switches can slow.
func newSlowStoreRig(t *testing.T, switches *safedeletehooks.Switches) *storeHoldRig {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# Held")
	deps := testServiceDeps(database)
	deps.SafeDeleteHooks = switches
	service := New(deps)
	service.SetFormGate(formKept)
	testcleanup.Add(t, func() {
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before\n")
	server := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, server.Close)
	return &storeHoldRig{service: service, database: database, artifactID: artifactID, serverURL: server.URL}
}

// roomTook waits until the room has applied the edit carrying text: its instance lists it
// unstored, or doc_updates holds it. ygo builds a relayed frame only after that, so a frame
// written then is one the hold's next snapshot covers.
func roomTook(t *testing.T, rig *storeHoldRig, text string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the room to apply %q", text), func() (string, bool) {
		live := rig.service.srv.GetDoc(rig.artifactID)
		if live == nil {
			return "the room is not resident", false
		}
		rig.service.observeRoomDoc(rig.artifactID, live)
		if instance := rig.service.instanceOf(live); instance != nil {
			for _, class := range instance.unstoredUpdates() {
				if bytes.Contains(class.update, []byte(text)) {
					return "listed unstored", true
				}
			}
		}
		held, err := rig.storeHolds(text)
		if err != nil {
			t.Fatalf("read doc_updates for %q: %v", text, err)
		}
		return "neither listed nor stored", held
	})
}

// slowStoreWire is the connection under the slow store's socket. At each frame the hold's writer
// writes, before the frame would reach a page, it judges the frame against doc_updates and counts
// the snapshot that let it out.
type slowStoreWire struct {
	net.Conn
	rig   *storeHoldRig
	texts []string

	mu       sync.Mutex
	hold     *storeHold
	upgraded bool
	frames   int
	// snapshots counts the hold's snapshots: each one raises clearedThrough past the frame that
	// waited for it (storeHold.clear), and that frame is the next one the writer writes, so a value
	// a frame's write finds that the last one did not is one snapshot more.
	snapshots int
	cleared   uint64
	// stored is the texts doc_updates is known to hold, read again only for a frame carrying one
	// it is not known to, so the reads follow the store's appends rather than the frames.
	stored map[string]bool
	faults []string
}

func (w *slowStoreWire) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.upgraded {
		w.upgraded = true
		return len(p), nil
	}
	w.frames++
	if cleared := w.hold.cleared(); cleared != w.cleared {
		w.cleared = cleared
		w.snapshots++
	}
	update, ok := syncFrameUpdate(p[frameHeaderLength(p):])
	if !ok {
		w.faults = append(w.faults, fmt.Sprintf("frame %d carries no SyncStep2 or Update", w.frames))
		return len(p), nil
	}
	text := w.carried(update)
	if text == "" {
		w.faults = append(w.faults, fmt.Sprintf("frame %d carries none of the peer's edits", w.frames))
		return len(p), nil
	}
	if !w.stored[text] {
		if err := w.readStored(); err != nil {
			w.faults = append(w.faults, fmt.Sprintf("read doc_updates for frame %d: %v", w.frames, err))
			return len(p), nil
		}
	}
	if !w.stored[text] {
		w.faults = append(w.faults, fmt.Sprintf("no frame holds an edit that doc_updates lacks: frame %d carrying %q left before doc_updates held it", w.frames, text))
	}
	return len(p), nil
}

func (w *slowStoreWire) carried(update []byte) string {
	for _, text := range w.texts {
		if bytes.Contains(update, []byte(text)) {
			return text
		}
	}
	return ""
}

// readStored notes every peer's edit doc_updates holds now; w.mu is held.
func (w *slowStoreWire) readStored() error {
	rows, err := w.rig.database.Pool.Query(context.Background(),
		`select update from doc_updates where artifact_id = $1`, w.rig.artifactID)
	if err != nil {
		return err
	}
	updates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([]byte, error) {
		var update []byte
		return update, row.Scan(&update)
	})
	if err != nil {
		return err
	}
	for _, update := range updates {
		if text := w.carried(update); text != "" {
			w.stored[text] = true
		}
	}
	return nil
}

func (w *slowStoreWire) SetWriteDeadline(time.Time) error { return nil }

func (w *slowStoreWire) Close() error { return nil }

func (w *slowStoreWire) setHold(hold *storeHold) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.hold = hold
}

func (w *slowStoreWire) counts() (frames, snapshots int, faults string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.frames, w.snapshots, strings.Join(w.faults, "\n")
}

// One snapshot covers every frame queued when it is taken (store_hold.go), so under a store slower
// than the frames coming in the outbox stays bounded: it holds no more than the frames queued
// over the last boundAppends appends. A frame has left once that many appends have completed
// after it was queued, and one more: an append's count rises as its transaction commits, a moment
// before the room takes the batch's updates off its unstored list. A snapshot per frame would let
// about one frame out per append and fall behind. Here one peer sends many edits to each append
// of a store slowed by store_delay_ms, the room relays each to a socket of the test's own, and
// the test reads that socket's outbox after each frame it queues, the most the outbox holds.
func TestTheOutboxStaysBoundedUnderASlowStore(t *testing.T) {
	t.Parallel()
	switches := &safedeletehooks.Switches{}
	rig := newSlowStoreRig(t, switches)
	writer := rig.writerSocket(t)
	texts := make([]string, slowStoreEdits)
	for i := range texts {
		texts[i] = fmt.Sprintf("SLOW STORE EDIT %03d", i)
	}
	switches.Set(safedeletehooks.Settings{StoreDelayMS: slowStoreDelay.Milliseconds()})
	appendsBefore := rig.service.appendFigures.batches.Load()
	appended := func() uint64 { return rig.service.appendFigures.batches.Load() - appendsBefore }
	wire := &slowStoreWire{rig: rig, texts: texts, stored: map[string]bool{}}
	socket := newHandHold(t, rig.service, rig.artifactID, wire)
	wire.setHold(socket.hold)

	pace := time.NewTicker(slowStorePace)
	defer pace.Stop()
	// appendsAt[j] is the appends completed by the time the test read the count just after
	// queueing frame j: no more had completed when the frame was queued.
	appendsAt := make([]uint64, 0, len(texts))
	// lag is how many appends have completed since the oldest frame the outbox holds was queued,
	// and longest the most it reached, which the test logs for the comment above boundAppends.
	// Frames leave in the order they were queued, so the outbox holds no frame older than its
	// oldest: a lag within boundAppends is every held frame within it.
	var longest uint64
	for i, text := range texts {
		<-pace.C
		update := typedParagraph(t, text)
		sendUpdate(t, writer, rig.artifactID, update)
		roomTook(t, rig, text)
		frame := heldFrameOf(t, rig.artifactID, update)
		if n, err := socket.conn.Write(frame); n != len(frame) || err != nil {
			t.Fatalf("the frame carrying %q was written as %d bytes, %v; want %d, nil", text, n, err, len(frame))
		}
		// Read before the outbox, so every append this counts completed before that read.
		now := appended()
		appendsAt = append(appendsAt, now)
		socket.hold.mu.Lock()
		held := len(socket.hold.queue)
		var oldest uint64
		if held > 0 {
			// The test's frames are the only ones this socket queues, numbered from 1.
			oldest = socket.hold.queue[0].number
		}
		socket.hold.mu.Unlock()
		if held == 0 {
			continue
		}
		lag := now - appendsAt[oldest-1]
		if lag > boundAppends {
			t.Fatalf("the outbox stays bounded: after frame %d it holds %d frames, the oldest queued %d appends ago, more than the %d it may hold frames over",
				i, held, lag, boundAppends)
		}
		longest = max(longest, lag)
	}
	t.Logf("the oldest frame the outbox held had waited %d appends at most", longest)
	testwait.Until(t, "every frame to leave once the store holds its edit", func() (string, bool) {
		if cause := context.Cause(socket.own); cause != nil {
			t.Fatalf("the hold closed the socket before every frame left: %v", cause)
		}
		frames, _, _ := wire.counts()
		return fmt.Sprintf("%d of %d frames out", frames, len(texts)), frames == len(texts)
	})
	_, snapshots, faults := wire.counts()
	appends := appended()
	if faults != "" {
		t.Fatal(faults)
	}
	if uint64(len(texts)) < 3*appends {
		t.Fatalf("the peer sent %d edits over %d appends, too few to each append for a snapshot per frame to fall behind: nothing here is tested", len(texts), appends)
	}
	if uint64(snapshots) > appends+1 {
		t.Fatalf("one snapshot covers a batch: the hold took %d snapshots for %d appends of the room's edits, more than one beyond them", snapshots, appends)
	}
}
