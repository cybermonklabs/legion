package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/cluster"
	"github.com/reearth/ygo/encoding"
	"github.com/reearth/ygo/persistence"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A document socket receives no SyncStep2 or Update frame holding an edit the store does not hold
// yet (store_hold.go). Each row here makes a room hold such an edit while the store cannot take
// it, and judges every frame the other sockets receive against doc_updates.
//
// The store is held by a transaction of the test's own that locks doc_updates in exclusive mode:
// that refuses the ROW EXCLUSIVE lock an insert takes, so every append of the room waits at its
// insert, and admits the ACCESS SHARE lock a select takes, so the gate's reads and the rows' own
// reads of doc_updates still answer.
//
// A frame is judged by its bytes: ygo keeps a string an update inserts as its UTF-8 bytes, so a
// frame carrying an edit carries the text that edit typed (historyCarries says the same of a
// stored row). Each row types a text of its own and asks two questions of every frame that
// carries it: had the test let the store go before the frame arrived, and did doc_updates hold
// that text by then. Neither question reads a clock.

const (
	// heldEdit is the text each row types into the room while the store cannot take it.
	heldEdit = "THE EDIT THE STORE DOES NOT HOLD YET"
	// secondHeldEdit is a second such text, for a row that needs two.
	secondHeldEdit = "THE SECOND EDIT THE STORE DOES NOT HOLD YET"
)

// storeHoldRig is one document on an open issue, its service served over HTTP, and the test's own
// transaction holding the store.
type storeHoldRig struct {
	service    *Service
	database   *store.Store
	artifactID string
	serverURL  string
	// released is set before the test lets the store go, so a frame that arrives while the store
	// is held is told from one that arrives after by the order of the two, not by a clock.
	released atomic.Bool
	holding  pgx.Tx
}

// newStoreHoldRig seeds a document, serves its service and leaves no settlement to run of its own:
// a row that needs one runs it itself.
func newStoreHoldRig(t *testing.T) *storeHoldRig {
	t.Helper()
	// A row holds the store while the machine runs every other row beside it, and the hold's own
	// delivery limit would close its sockets meanwhile: the rows that mean to meet that limit
	// set one of their own.
	return newStoreHoldRigWith(t, func(deps *Deps) { deps.StoreDeliveryLimit = time.Hour })
}

// newStoreHoldRigWith is newStoreHoldRig with shape over the service's dependencies, for a row
// that fails the store or shortens one of the hold's bounds.
func newStoreHoldRigWith(t *testing.T, shape func(*Deps)) *storeHoldRig {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# Held")
	deps := testServiceDeps(database)
	shape(&deps)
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

// holdTheStore takes the lock every append of the room waits at.
func (r *storeHoldRig) holdTheStore(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the store: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, `lock table doc_updates in exclusive mode`); err != nil {
		t.Fatalf("hold the store: %v", err)
	}
	r.holding = tx
}

// releaseTheStore marks the store let go and then lets it go, so every frame that arrived before
// this call arrived while the store was held.
func (r *storeHoldRig) releaseTheStore(t *testing.T) {
	t.Helper()
	r.released.Store(true)
	if err := r.holding.Rollback(context.Background()); err != nil {
		t.Fatalf("let the store go: %v", err)
	}
}

// storeHolds reports whether doc_updates holds text now, read on a connection of its own.
func (r *storeHoldRig) storeHolds(text string) (bool, error) {
	rows, err := r.database.Pool.Query(context.Background(),
		`select update from doc_updates where artifact_id = $1 order by version`, r.artifactID)
	if err != nil {
		return false, err
	}
	updates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([]byte, error) {
		var update []byte
		return update, row.Scan(&update)
	})
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(updates, func(update []byte) bool { return bytes.Contains(update, []byte(text)) }), nil
}

// heldFrames is what one socket received: every sync frame's update with whether the test had
// let the store go when it arrived, the watched texts that have arrived, the frames that must
// never have arrived - one that carried a text while the store was still held, and one that
// carried an edit doc_updates did not hold when it landed - and how the socket ended.
type heldFrames struct {
	mu       sync.Mutex
	seen     map[string]bool
	broken   []string
	received []receivedFrame
	// watchedBytes are the raw updates a row added once it knew them (alsoWatch): doc_updates
	// must hold each by the time a frame carries it.
	watchedBytes [][]byte
	ended        error
}

// receivedFrame is one SyncStep2 or Update a socket received, and whether the store had been let
// go by then.
type receivedFrame struct {
	update       []byte
	afterRelease bool
}

func (f *heldFrames) saw(text string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.seen[text]
}

// end is how the socket ended, nil while it is open.
func (f *heldFrames) end() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ended
}

func (f *heldFrames) noteEnd(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ended = err
}

// carriedBeforeTheStore reports whether a frame holding update reached the socket while the
// store was still held.
func (f *heldFrames) carriedBeforeTheStore(update []byte) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, frame := range f.received {
		if !frame.afterRelease && bytes.Contains(frame.update, update) {
			return true
		}
	}
	return false
}

// faults is every frame that must never have arrived, as a reader of the failure reads them.
func (f *heldFrames) faults() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.broken, "\n")
}

func (f *heldFrames) record(frame receivedFrame, text string, fault string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.seen == nil {
		f.seen = map[string]bool{}
	}
	f.received = append(f.received, frame)
	if text != "" {
		f.seen[text] = true
	}
	if fault != "" {
		f.broken = append(f.broken, fault)
	}
}

// watchedText is one text a socket is watched for. edited says the room's own store is the one
// that holds it: an edit a peer typed or a write applied is in doc_updates once its append has
// committed, where the bytes Server.BroadcastUpdate fans out are stored, if at all, by their own
// writer's transaction, so only the order of that frame against the store's hold is judged.
type watchedText struct {
	text   string
	edited bool
}

func roomEdit(text string) watchedText { return watchedText{text: text, edited: true} }

func relayedBytes(text string) watchedText { return watchedText{text: text} }

// watch reads connection until it ends and judges every sync frame it carries against the store.
// It runs on a goroutine of its own, so it fails no test itself: what it found is read through
// faults.
func (r *storeHoldRig) watch(t *testing.T, who string, connection *gws.Conn, watched ...watchedText) *heldFrames {
	t.Helper()
	frames := &heldFrames{}
	go func() {
		for {
			_, message, err := connection.ReadMessage()
			if err != nil {
				frames.noteEnd(err)
				return
			}
			update, ok := syncFrameUpdate(message)
			if !ok {
				continue
			}
			received := receivedFrame{update: bytes.Clone(update), afterRelease: r.released.Load()}
			matched := false
			for _, want := range watched {
				if !bytes.Contains(update, []byte(want.text)) {
					continue
				}
				matched = true
				frames.record(received, want.text, r.faultOf(who, want))
			}
			for _, want := range frames.watching() {
				if !bytes.Contains(update, want) {
					continue
				}
				matched = true
				frames.record(received, "", r.faultOfUpdate(who, want))
			}
			if !matched {
				frames.record(received, "", "")
			}
		}
	}()
	return frames
}

// faultOf is what is wrong with a frame carrying a watched text that has just arrived, the empty
// string for a frame that is in order.
func (r *storeHoldRig) faultOf(who string, want watchedText) string {
	if !r.released.Load() {
		return fmt.Sprintf("no frame holds an edit that doc_updates lacks: %s received %q while the store was still held", who, want.text)
	}
	if !want.edited {
		return ""
	}
	held, err := r.storeHolds(want.text)
	switch {
	case err != nil:
		return fmt.Sprintf("read doc_updates for the frame %s received carrying %q: %v", who, want.text, err)
	case !held:
		return fmt.Sprintf("no frame holds an edit that doc_updates lacks: %s received %q and doc_updates holds no update carrying it", who, want.text)
	}
	return ""
}

// faultOfUpdate is what is wrong with a frame carrying a watched update that has just arrived:
// doc_updates must hold those bytes by then.
func (r *storeHoldRig) faultOfUpdate(who string, update []byte) string {
	rows, err := r.database.Pool.Query(context.Background(),
		`select update from doc_updates where artifact_id = $1 order by version`, r.artifactID)
	if err != nil {
		return fmt.Sprintf("read doc_updates for the frame %s received: %v", who, err)
	}
	stored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([]byte, error) {
		var held []byte
		return held, row.Scan(&held)
	})
	switch {
	case err != nil:
		return fmt.Sprintf("read doc_updates for the frame %s received: %v", who, err)
	case !slices.ContainsFunc(stored, func(held []byte) bool { return bytes.Contains(held, update) }):
		return fmt.Sprintf("no frame holds an edit that doc_updates lacks: %s received a %d-byte update doc_updates does not hold", who, len(update))
	}
	return ""
}

// syncFrameUpdate is the update a Hocuspocus message carries when it is a SyncStep2 or an Update,
// the two kinds a socket learns a document's text from.
func syncFrameUpdate(message []byte) ([]byte, bool) {
	decoder := encoding.NewDecoder(message)
	if _, err := decoder.ReadVarString(); err != nil {
		return nil, false
	}
	kind, err := decoder.ReadVarUint()
	if err != nil || kind != hocuspocusSync {
		return nil, false
	}
	subtype, err := decoder.ReadVarUint()
	if err != nil || (subtype != ygsync.MsgSyncStep2 && subtype != ygsync.MsgUpdate) {
		return nil, false
	}
	update, err := decoder.ReadVarBytes()
	if err != nil {
		return nil, false
	}
	return update, true
}

// writerSocket is a socket the room takes edits from: it joins read-only and its token makes it
// writable (Service.authorizeSchemaVersion).
func (r *storeHoldRig) writerSocket(t *testing.T) *gws.Conn {
	t.Helper()
	connection := mustDialPage(t, r.serverURL, r.artifactID, page(pmdoc.SchemaVersion(), -1))
	if !tokenWritable(t, connection, r.artifactID, strconv.Itoa(pmdoc.SchemaVersion())) {
		t.Fatal("the writing socket was admitted read-only, so the room would take none of its edits")
	}
	return connection
}

// roomHoldsUnstored waits until the room holds an update carrying text that has not left its
// instance's unstored updates: the room took the edit and the store does not hold it. It delivers
// the room's update log itself, as a test with no socket to ask on does (observeRoomDoc).
func (r *storeHoldRig) roomHoldsUnstored(t *testing.T, text string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the room to hold %q with the store unable to take it", text), func() (string, bool) {
		live := r.service.srv.GetDoc(r.artifactID)
		if live == nil {
			return "the room is not resident", false
		}
		r.service.observeRoomDoc(r.artifactID, live)
		instance := r.service.instanceOf(live)
		if instance == nil {
			return "the room lists no instance", false
		}
		unstored := instance.unstoredUpdates()
		for _, class := range unstored {
			if bytes.Contains(class.update, []byte(text)) {
				return "the room holds it, unstored", true
			}
		}
		return fmt.Sprintf("the room holds %d unstored updates, none carrying it", len(unstored)), false
	})
}

// awaitFrame waits until the socket frames watches has received text, and fails the test where
// that socket ends first: a socket the server closed receives nothing more.
func awaitFrame(t *testing.T, frames *heldFrames, who, text string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s to receive %q once the store holds it", who, text), func() (string, bool) {
		if frames.saw(text) {
			return "received", true
		}
		if ended := frames.end(); ended != nil {
			t.Fatalf("%s ended before it received %q: %v", who, text, ended)
		}
		return "not received yet", false
	})
}

// requireNoEarlyFrame fails the test with every frame that reached a socket too early.
func requireNoEarlyFrame(t *testing.T, where string, readers ...*heldFrames) {
	t.Helper()
	var faults []string
	for _, reader := range readers {
		if fault := reader.faults(); fault != "" {
			faults = append(faults, fault)
		}
	}
	if len(faults) > 0 {
		t.Fatalf("%s:\n%s", where, strings.Join(faults, "\n"))
	}
}

func TestNoSocketReceivesAnUnstoredEdit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// write makes the room hold heldEdit while the store cannot take it. writer is a socket
		// the room takes edits from.
		write func(t *testing.T, rig *storeHoldRig, writer *gws.Conn)
	}{
		{
			name: "the relay of a peer's update",
			write: func(t *testing.T, rig *storeHoldRig, writer *gws.Conn) {
				sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
			},
		},
		{
			name: "the fan-out of Apply",
			write: func(t *testing.T, rig *storeHoldRig, _ *gws.Conn) {
				written, err := pmdoc.Parse(heldEdit + "\n")
				if err != nil {
					t.Fatalf("parse the text Apply writes: %v", err)
				}
				editLiveTree(t, rig.service, rig.artifactID, func(*pmdoc.Node) *pmdoc.Node { return written })
			},
		},
		{
			name: "an injected update",
			write: func(t *testing.T, rig *storeHoldRig, _ *gws.Conn) {
				injected := cluster.Inbound{Room: rig.artifactID, Kind: cluster.KindSync, Data: typedParagraph(t, heldEdit)}
				if err := rig.service.srv.Inject(context.Background(), injected); err != nil {
					t.Fatalf("inject the update another process relayed: %v", err)
				}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newStoreHoldRig(t)
			writer := rig.writerSocket(t)
			reader := mustDialPage(t, rig.serverURL, rig.artifactID, page(pmdoc.SchemaVersion(), -1))
			frames := rig.watch(t, "the reading socket", reader, roomEdit(heldEdit))

			rig.holdTheStore(t)
			row.write(t, rig, writer)
			rig.roomHoldsUnstored(t, heldEdit)
			requireNoEarlyFrame(t, "the room took an edit the store cannot take", frames)

			rig.releaseTheStore(t)
			awaitFrame(t, frames, "the reading socket", heldEdit)
			requireNoEarlyFrame(t, "the store took the edit", frames)
		})
	}

	// The answer to a SyncStep1 carries the room's whole state, the unstored edit among it, so a
	// socket that asks for the document while the store cannot take that edit waits for it too.
	t.Run("the answer to a SyncStep1", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)

		rig.holdTheStore(t)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
		rig.roomHoldsUnstored(t, heldEdit)

		asking := mustDialPage(t, rig.serverURL, rig.artifactID, page(pmdoc.SchemaVersion(), -1))
		frames := rig.watch(t, "the asking socket", asking, roomEdit(heldEdit))
		sendSyncStep1(t, asking, rig.artifactID)
		requireNoEarlyFrame(t, "a socket asked for the document while the store could not take an edit the room holds", frames)

		rig.releaseTheStore(t)
		awaitFrame(t, frames, "the asking socket", heldEdit)
		requireNoEarlyFrame(t, "the store took the edit", frames)
	})

	// Server.BroadcastUpdate sends its bytes to the room's peers without applying them, which a
	// catch-up and a settlement's repair do once their own transaction holds them. Its frame
	// waits behind the edits the room holds unstored, as every other frame does.
	t.Run("Server.BroadcastUpdate", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)
		reader := mustDialPage(t, rig.serverURL, rig.artifactID, page(pmdoc.SchemaVersion(), -1))
		frames := rig.watch(t, "the reading socket", reader, roomEdit(heldEdit), relayedBytes(secondHeldEdit))

		rig.holdTheStore(t)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
		rig.roomHoldsUnstored(t, heldEdit)
		if err := rig.service.srv.BroadcastUpdate(context.Background(), rig.artifactID, typedParagraph(t, secondHeldEdit)); err != nil {
			t.Fatalf("broadcast an update to the room's peers: %v", err)
		}
		requireNoEarlyFrame(t, "the server broadcast an update while the room held an edit the store cannot take", frames)

		rig.releaseTheStore(t)
		awaitFrame(t, frames, "the reading socket", heldEdit)
		requireNoEarlyFrame(t, "the store took the edit", frames)
	})

	// The hold queues frames; it never holds up the socket that sends them. The room takes the
	// sender's next edit while the store still cannot take the first, which is the read loop
	// running, proven by the room's own state rather than by how long the next edit took.
	t.Run("the sending socket's read loop is never blocked", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)

		rig.holdTheStore(t)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
		rig.roomHoldsUnstored(t, heldEdit)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, secondHeldEdit))
		rig.roomHoldsUnstored(t, secondHeldEdit)

		rig.releaseTheStore(t)
		waitForPersistedProofTextHolding(t, rig.database, rig.artifactID, secondHeldEdit)
	})

	// A settlement writes its block-id stamp into the room and broadcasts it to the room's peers
	// from inside the transaction that stores it. The stamp is one of the room's unstored updates
	// until that transaction has ended, so no socket reads it before the store holds it. The
	// store is not held here: the settlement takes the document's advisory lock, which a blocked
	// append holds, so the row holds the settlement itself, between its broadcast and its commit
	// (afterSettleAuthorsTake, which the version read calls after the broadcast).
	t.Run("a settlement's broadcast waits until its transaction commits", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		// Every edit of this row is stored as it is made, so a frame carrying one is judged
		// against doc_updates alone.
		rig.released.Store(true)
		writer := rig.writerSocket(t)
		reader := mustDialPage(t, rig.serverURL, rig.artifactID, page(pmdoc.SchemaVersion(), -1))
		frames := rig.watch(t, "the reading socket", reader, roomEdit(heldEdit))

		broadcast, release := make(chan struct{}), make(chan struct{})
		var reads atomic.Int64
		rig.service.afterSettleAuthorsTake = func(room string) {
			// The first read is the settlement's own, before it writes anything; the version
			// read, after the broadcast, is the second.
			if room != rig.artifactID || reads.Add(1) != 2 {
				return
			}
			close(broadcast)
			<-release
		}
		// A paragraph a page types carries no block id, so the settlement stamps one into the
		// room and has something to broadcast.
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
		awaitFrame(t, frames, "the reading socket", heldEdit)
		settled := make(chan struct{})
		go func() {
			defer close(settled)
			rig.service.settleRoom(rig.artifactID, 0)
		}()
		testwait.Receive(t, "the settlement to broadcast its stamp and reach its version read", broadcast)
		stamp := rig.unstoredRepair(t)
		if frames.carried(stamp) {
			t.Fatal("no frame holds an edit that doc_updates lacks: the reading socket received the settlement's stamp while the transaction that stores it was still open")
		}
		frames.alsoWatch(stamp)

		close(release)
		testwait.Receive(t, "the settlement to end", settled)
		awaitFrameBytes(t, frames, "the reading socket", stamp)
		requireNoEarlyFrame(t, "the settlement's transaction committed", frames)
	})

	// A store that fails fails the room, which drops the edit the room took: it will never be in
	// doc_updates, so every socket of that room is closed before any of them receives it.
	t.Run("a failed store closes the room's sockets", func(t *testing.T) {
		t.Parallel()
		var store failingRoomAppendStore
		rig := newStoreHoldRigWith(t, func(deps *Deps) {
			store.VersionedStore = NewPgVersioned(deps.Store)
			deps.Persistence = &store
		})
		writer := rig.writerSocket(t)
		sending := rig.watch(t, "the sending socket", writer)
		reader := mustDialPage(t, rig.serverURL, rig.artifactID, page(pmdoc.SchemaVersion(), -1))
		frames := rig.watch(t, "the reading socket", reader, roomEdit(heldEdit))

		store.failing.Store(true)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))

		requireHoldClosed(t, frames, "the reading socket")
		requireHoldClosed(t, sending, "the sending socket")
		if frames.saw(heldEdit) {
			t.Fatal("no frame holds an edit that doc_updates lacks: the reading socket received the edit whose store failed")
		}
		requireNoEarlyFrame(t, "the store failed", frames, sending)
	})

	// A store that takes longer than the socket's delivery limit closes the room's sockets too:
	// a page that waits for ever reads nothing, and the page that reconnects reads the document
	// the store holds.
	t.Run("a store past its delivery limit closes the room's sockets", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRigWith(t, func(deps *Deps) { deps.StoreDeliveryLimit = 500 * time.Millisecond })
		writer := rig.writerSocket(t)
		sending := rig.watch(t, "the sending socket", writer)
		reader := mustDialPage(t, rig.serverURL, rig.artifactID, page(pmdoc.SchemaVersion(), -1))
		frames := rig.watch(t, "the reading socket", reader, roomEdit(heldEdit))

		rig.holdTheStore(t)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))

		requireHoldClosed(t, frames, "the reading socket")
		requireHoldClosed(t, sending, "the sending socket")
		if frames.saw(heldEdit) {
			t.Fatal("no frame holds an edit that doc_updates lacks: the reading socket received the edit the store never took")
		}
		requireNoEarlyFrame(t, "the store never took the edit", frames, sending)
	})
}

// countBeforeTheStore and count are how many frames of the document the socket received before
// the test let the store go, and in all.
func (f *heldFrames) countBeforeTheStore() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	before := 0
	for _, frame := range f.received {
		if !frame.afterRelease {
			before++
		}
	}
	return before
}

func (f *heldFrames) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.received)
}

// roomHoldsUnstoredRepair waits until the room holds a repair of its own that the store does not
// hold: a settlement's block-id stamp, which is listed among the instance's unstored updates and
// is no browser's durable edit.
func (r *storeHoldRig) roomHoldsUnstoredRepair(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the settlement to write a repair into the room the store has not taken", func() (string, bool) {
		live := r.service.srv.GetDoc(r.artifactID)
		if live == nil {
			return "the room is not resident", false
		}
		instance := r.service.instanceOf(live)
		if instance == nil {
			return "the room lists no instance", false
		}
		unstored := instance.unstoredUpdates()
		for _, class := range unstored {
			if !class.durable {
				return "the room holds the repair, unstored", true
			}
		}
		return fmt.Sprintf("the room holds %d unstored updates, none of them a repair", len(unstored)), false
	})
}

// requireHoldClosed waits for the socket to end and fails the test unless the server closed it
// with the admission-revoked code, on which the page's provider reconnects.
func requireHoldClosed(t *testing.T, frames *heldFrames, who string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the server to close %s", who), func() (string, bool) {
		ended := frames.end()
		return fmt.Sprintf("%v", ended), ended != nil
	})
	var closed *gws.CloseError
	if ended := frames.end(); !errors.As(ended, &closed) || closed.Code != contracts.DocumentAdmissionRevokedCloseCode {
		t.Fatalf("%s ended with %v, want a close with %d", who, ended, contracts.DocumentAdmissionRevokedCloseCode)
	}
}

// failingRoomAppendStore fails every append of a room's updates while failing is set, as a store
// whose transaction cannot commit does.
type failingRoomAppendStore struct {
	VersionedStore
	failing atomic.Bool
}

var errInjectedRoomAppend = errors.New("injected room append failure")

func (s *failingRoomAppendStore) AppendRoomFlush(ctx context.Context, room string, flush *RoomFlush, through uint64, credit *UpdateCredit) (persistence.Version, error) {
	if s.failing.Load() {
		return 0, errInjectedRoomAppend
	}
	return s.VersionedStore.AppendRoomFlush(ctx, room, flush, through, credit)
}

func (s *failingRoomAppendStore) AppendUpdatesWithCredit(ctx context.Context, room string, updates []BrowserUpdate) (persistence.Version, error) {
	if s.failing.Load() {
		return 0, errInjectedRoomAppend
	}
	return s.VersionedStore.AppendUpdatesWithCredit(ctx, room, updates)
}

// waitForPersistedProofTextHolding waits until doc_updates holds an update carrying text.
func waitForPersistedProofTextHolding(t *testing.T, database *store.Store, artifactID, text string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("doc_updates to hold an update carrying %q", text), func() (string, bool) {
		history := storedHistory(t, database, artifactID)
		return fmt.Sprintf("%d stored rows", len(history)), historyCarries(history, text)
	})
}

// carried reports whether a frame holding update has reached the socket.
func (f *heldFrames) carried(update []byte) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, frame := range f.received {
		if bytes.Contains(frame.update, update) {
			return true
		}
	}
	return false
}

// alsoWatch adds update to what the socket is watched for from now on: a frame carrying it must
// find those bytes in doc_updates.
func (f *heldFrames) alsoWatch(update []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.watchedBytes = append(f.watchedBytes, bytes.Clone(update))
}

// watching is the raw updates alsoWatch added.
func (f *heldFrames) watching() [][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.watchedBytes)
}

// awaitFrameBytes waits until the socket has received a frame carrying update.
func awaitFrameBytes(t *testing.T, frames *heldFrames, who string, update []byte) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s to receive the %d-byte update once the store holds it", who, len(update)), func() (string, bool) {
		if frames.carried(update) {
			return "received", true
		}
		if ended := frames.end(); ended != nil {
			t.Fatalf("%s ended before it received the update: %v", who, ended)
		}
		return "not received yet", false
	})
}

// unstoredRepair is the bytes of the repair the room holds that the store does not: a
// settlement's block-id stamp, which is no browser's durable edit.
func (r *storeHoldRig) unstoredRepair(t *testing.T) []byte {
	t.Helper()
	var repair []byte
	testwait.Until(t, "the settlement's repair to be one of the room's unstored updates", func() (string, bool) {
		live := r.service.srv.GetDoc(r.artifactID)
		if live == nil {
			return "the room is not resident", false
		}
		instance := r.service.instanceOf(live)
		if instance == nil {
			return "the room lists no instance", false
		}
		unstored := instance.unstoredUpdates()
		for _, class := range unstored {
			if !class.durable {
				repair = bytes.Clone(class.update)
				return "the room holds the repair, unstored", true
			}
		}
		return fmt.Sprintf("the room holds %d unstored updates, none of them a repair", len(unstored)), false
	})
	return repair
}
