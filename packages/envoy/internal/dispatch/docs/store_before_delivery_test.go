package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/cluster"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A document socket receives no SyncStep2 or Update message holding an edit the store does not
// hold yet (send_hold.go). Each row makes a room hold such an edit while the store cannot take it,
// and judges every message the other sockets receive against doc_updates: a socket of a page with
// the document-delete capability and one of an earlier page, which the hold treats alike.
//
// The store is held by a transaction of the test's own that locks doc_updates in exclusive mode:
// that refuses the ROW EXCLUSIVE lock an insert takes, so every append of the room waits at its
// insert, and admits the ACCESS SHARE lock a select takes, so the gate's reads and the rows' own
// reads of doc_updates still answer.
//
// A message is judged by its bytes: ygo keeps a string an update inserts as its UTF-8 bytes, so a
// message carrying an edit carries the text that edit typed (historyCarries says the same of a
// stored row). Each row types texts of its own and asks two questions of every message that
// carries one: had the test let the store go before it arrived, and did doc_updates hold every
// edit it may only follow by then. Neither question reads a clock.

const (
	// heldEdit is the text each row types into the room while the store cannot take it.
	heldEdit = "THE EDIT THE STORE DOES NOT HOLD YET"
	// secondHeldEdit is a second such text, for a row that needs two.
	secondHeldEdit = "THE SECOND EDIT THE STORE DOES NOT HOLD YET"
	// broadcastBytes is the text of the bytes a row hands Server.BroadcastUpdate, which the room
	// sends its peers without applying them.
	broadcastBytes = "BYTES THE ROOM BROADCASTS AND NEVER APPLIES"
	// hocuspocusAuth is the Hocuspocus message type of an authentication message: a page's token,
	// and the room's answer to it.
	hocuspocusAuth = 2
)

// storeHoldRig is one document on an open issue, its service served over HTTP through a listener
// whose connections a row can make fail, the service's safe-delete switches, and the test's own
// transaction holding the store.
type storeHoldRig struct {
	service    *Service
	switches   *safedeletehooks.Switches
	database   *store.Store
	artifactID string
	serverURL  string
	listener   *failableListener
	// storeHeld is set while the test holds the store, and cleared before it lets the store go,
	// so a message that arrives while the store is held is told from one that arrives after by the
	// order of the two, not by a clock.
	storeHeld atomic.Bool
	// settling is set while a row holds a settlement open between its repair and its commit, so a
	// message that arrives then is told from one that arrives after (receivedMessage.whileSettling).
	settling atomic.Bool
	holding  pgx.Tx
}

// newStoreHoldRig seeds a document, serves its service and leaves no settlement to run of its own:
// a row that needs one runs it itself.
func newStoreHoldRig(t *testing.T) *storeHoldRig {
	t.Helper()
	return newStoreHoldRigWith(t, func(*Deps) {})
}

// newStoreHoldRigWith is newStoreHoldRig with shape over the service's dependencies, for a row
// that fails the store or shortens one of the hold's bounds, and with each of serve over the ygo
// server before it serves anything. A row holds the store while every other row of the binary runs
// beside it, and the hold's delivery limit would close its sockets meanwhile, so the limit is an
// hour unless shape sets one.
func newStoreHoldRigWith(t *testing.T, shape func(*Deps), serve ...func(*websocket.Server)) *storeHoldRig {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# Held")
	switches := &safedeletehooks.Switches{}
	deps := testServiceDeps(database)
	deps.SafeDeleteHooks = switches
	deps.StoreDeliveryLimit = time.Hour
	shape(&deps)
	service := New(deps)
	for _, shapeServer := range serve {
		shapeServer(service.srv.Server)
	}
	service.SetFormGate(formKept)
	testcleanup.Add(t, func() {
		// A row that failed with a pause still set would leave an appender or a settlement waiting
		// on it, which Shutdown waits for: every switch turns off first.
		switches.Set(safedeletehooks.Settings{})
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before\n")
	server := httptest.NewUnstartedServer(http.HandlerFunc(service.ServeHTTP))
	listener := &failableListener{Listener: server.Listener}
	server.Listener = listener
	server.Start()
	testcleanup.Add(t, server.Close)
	return &storeHoldRig{service: service, switches: switches, database: database, artifactID: artifactID, serverURL: server.URL, listener: listener}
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
	r.storeHeld.Store(true)
}

// releaseTheStore marks the store let go and then lets it go, so every message that arrived before
// this call arrived while the store was held.
func (r *storeHoldRig) releaseTheStore(t *testing.T) {
	t.Helper()
	r.storeHeld.Store(false)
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

// frameRule is a text a socket is watched for, and every edit doc_updates must hold once a message
// carrying that text arrives: the text itself where it is an edit of the room, and every edit the
// room held when the message was made where it is bytes the room broadcast or a state it answered.
type frameRule struct {
	text   string
	stored []string
}

// anEdit is the rule of an edit the room applied: a message carrying it follows its store.
func anEdit(text string) frameRule { return frameRule{text: text, stored: []string{text}} }

// carriedAfter is the rule of a text a message may carry only once doc_updates holds stored.
func carriedAfter(text string, stored ...string) frameRule {
	return frameRule{text: text, stored: stored}
}

// heldFrames is what one socket received: every sync message's update, the watched texts that have
// arrived, the messages that must never have arrived, the awareness messages, Pongs and answers to
// its token it read, the outer types of every other message it read, and how the socket ended.
type heldFrames struct {
	// connection is the socket watch reads, which sentThrough writes its Ping to.
	connection *gws.Conn
	mu         sync.Mutex
	seen       map[string]bool
	order      []string
	broken     []string
	received   []receivedMessage
	awareness  int
	pongs      int
	auths      int
	others     []uint64
	ended      error
}

// receivedMessage is one SyncStep2 or Update a socket received, and whether a settlement the row
// held open was still open when it arrived.
type receivedMessage struct {
	update        []byte
	whileSettling bool
}

func (f *heldFrames) saw(text string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.seen[text]
}

// arrivals is the watched texts in the order their first message arrived.
func (f *heldFrames) arrivals() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.order)
}

func (f *heldFrames) end() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ended
}

func (f *heldFrames) faults() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.broken, "\n")
}

func (f *heldFrames) counts() (awareness, pongs int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.awareness, f.pongs
}

// syncMessages is how many sync messages carrying an update - every SyncStep2 and Update - the
// socket has read.
func (f *heldFrames) syncMessages() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.received)
}

// carried reports whether a message holding update has reached the socket, and whether one did
// while the row held a settlement open.
func (f *heldFrames) carried(update []byte) (any, whileSettling bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, message := range f.received {
		if bytes.Contains(message.update, update) {
			any = true
			whileSettling = whileSettling || message.whileSettling
		}
	}
	return any, whileSettling
}

// carriedDeletionOf reports whether a message whose update deletes a struct of client has reached
// the socket: a deletion carries no text, so it is read from each update's delete set.
func (f *heldFrames) carriedDeletionOf(client crdt.ClientID) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, message := range f.received {
		ids, err := crdt.ContentIDsFromUpdateV1(message.update)
		if err != nil {
			return false, err
		}
		if slices.Contains(ids.Deletes.Clients(), client) {
			return true, nil
		}
	}
	return false, nil
}

// watch reads connection until it ends and judges every message it carries against the store. It
// runs on a goroutine of its own, so it fails no test itself: what it found is read through
// faults.
func (r *storeHoldRig) watch(who string, connection *gws.Conn, rules ...frameRule) *heldFrames {
	frames := &heldFrames{connection: connection, seen: map[string]bool{}}
	go func() {
		for {
			_, message, err := connection.ReadMessage()
			if err != nil {
				frames.mu.Lock()
				frames.ended = err
				frames.mu.Unlock()
				return
			}
			kind, update := heldMessageKind(message)
			switch kind {
			case hocuspocusAwareness:
				frames.mu.Lock()
				frames.awareness++
				frames.mu.Unlock()
				continue
			case hocuspocusPong:
				frames.mu.Lock()
				frames.pongs++
				frames.mu.Unlock()
				continue
			case hocuspocusAuth:
				frames.mu.Lock()
				frames.auths++
				frames.mu.Unlock()
				continue
			case hocuspocusSync:
			default:
				frames.mu.Lock()
				frames.others = append(frames.others, kind)
				frames.mu.Unlock()
				continue
			}
			if update == nil {
				continue
			}
			whileSettling := r.settling.Load()
			var faults []string
			var arrived []string
			for _, rule := range rules {
				if !bytes.Contains(update, []byte(rule.text)) {
					continue
				}
				arrived = append(arrived, rule.text)
				if fault := r.faultOf(who, rule); fault != "" {
					faults = append(faults, fault)
				}
			}
			frames.mu.Lock()
			frames.received = append(frames.received, receivedMessage{update: bytes.Clone(update), whileSettling: whileSettling})
			for _, text := range arrived {
				if !frames.seen[text] {
					frames.seen[text] = true
					frames.order = append(frames.order, text)
				}
			}
			frames.broken = append(frames.broken, faults...)
			frames.mu.Unlock()
		}
	}()
	return frames
}

// faultOf is what is wrong with a message carrying rule's text that has just arrived, the empty
// string for one that is in order.
func (r *storeHoldRig) faultOf(who string, rule frameRule) string {
	if r.storeHeld.Load() {
		return fmt.Sprintf("no frame holds an edit that doc_updates lacks: %s received %q while the store was still held", who, rule.text)
	}
	for _, text := range rule.stored {
		held, err := r.storeHolds(text)
		switch {
		case err != nil:
			return fmt.Sprintf("read doc_updates for the message %s received carrying %q: %v", who, rule.text, err)
		case !held:
			return fmt.Sprintf("no frame holds an edit that doc_updates lacks: %s received %q while doc_updates held no update carrying %q", who, rule.text, text)
		}
	}
	return ""
}

// heldMessageKind is a Hocuspocus message's outer tag, and the update it carries when it is a
// SyncStep2 or an Update, the two kinds a socket learns a document's text from.
func heldMessageKind(message []byte) (uint64, []byte) {
	decoder := encoding.NewDecoder(message)
	if _, err := decoder.ReadVarString(); err != nil {
		return 0, nil
	}
	kind, err := decoder.ReadVarUint()
	if err != nil {
		return 0, nil
	}
	if kind != hocuspocusSync {
		return kind, nil
	}
	subtype, err := decoder.ReadVarUint()
	if err != nil || (subtype != ygsync.MsgSyncStep2 && subtype != ygsync.MsgUpdate) {
		return kind, nil
	}
	update, err := decoder.ReadVarBytes()
	if err != nil {
		return kind, nil
	}
	return kind, update
}

// readerSocket is a socket that only reads the room, of a page with the document-delete
// capability or of an earlier one. It sends its token at once, as a page's provider does: ygo ends
// a socket whose peer sends nothing within its first-read deadline (Server.HandshakeTimeout,
// 30 s), which a loaded machine can reach while a row waits for the store.
func (r *storeHoldRig) readerSocket(t *testing.T, capable bool) *gws.Conn {
	t.Helper()
	query := page(pmdoc.SchemaVersion(), -1)
	if capable {
		query.Set(contracts.WebCapabilitiesParam, contracts.WebCapabilityDocumentDelete)
	}
	connection := mustDialPage(t, r.serverURL, r.artifactID, query)
	sendToken(t, connection, r.artifactID, strconv.Itoa(pmdoc.SchemaVersion()))
	return connection
}

// watchedReaders is a reading socket of an earlier page and one of a page with the capability,
// each watched for rules, and each in the room once this returns (awaitJoined).
func (r *storeHoldRig) watchedReaders(t *testing.T, rules ...frameRule) map[string]*heldFrames {
	t.Helper()
	readers := map[string]*heldFrames{
		"the reading socket without the capability": r.watch("the reading socket without the capability", r.readerSocket(t, false), rules...),
		"the reading socket with the capability":    r.watch("the reading socket with the capability", r.readerSocket(t, true), rules...),
	}
	for who, frames := range readers {
		awaitJoined(t, frames, who)
	}
	return readers
}

// awaitJoined waits until the socket frames watches has read the answer to its token. ygo reads a
// socket's messages only once the socket is a peer of its room, so from then on the room relays
// every edit to it: a reader that sends no SyncStep1, as these do not, and joins after an edit is
// relayed never receives that edit.
func awaitJoined(t *testing.T, frames *heldFrames, who string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the answer to the token of %s", who), func() (string, bool) {
		frames.mu.Lock()
		defer frames.mu.Unlock()
		if frames.ended != nil {
			t.Fatalf("%s ended before its token was answered: %v", who, frames.ended)
		}
		return fmt.Sprintf("%d answers", frames.auths), frames.auths > 0
	})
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

// awaitLiveInstance waits until the room ygo holds lists an instance other than not, and returns
// it: a socket's upgrade can answer before its room has loaded.
func (r *storeHoldRig) awaitLiveInstance(t *testing.T, not *roomInstance) *roomInstance {
	t.Helper()
	var live *roomInstance
	testwait.Until(t, "the room to load an instance", func() (string, bool) {
		live = r.service.liveInstance(r.artifactID)
		return fmt.Sprintf("instance %p", live), live != nil && live != not
	})
	return live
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

// sentThrough sends a Ping on connection and waits until its watcher has read the Pong. The Pong
// is queued behind every message the socket was let have before the Ping arrived, so once it is
// read every one of them has been read and judged.
func (r *storeHoldRig) sentThrough(t *testing.T, connection *gws.Conn, frames *heldFrames, who string) {
	t.Helper()
	_, before := frames.counts()
	writeHocuspocusFrame(t, connection, r.artifactID, hocuspocusPing, nil)
	testwait.Until(t, fmt.Sprintf("the room's Pong to %s", who), func() (string, bool) {
		if ended := frames.end(); ended != nil {
			t.Fatalf("%s ended before its Pong: %v", who, ended)
		}
		_, pongs := frames.counts()
		return fmt.Sprintf("%d Pongs", pongs), pongs > before
	})
}

// everySentThrough is sentThrough for each of readers. A watcher judges each message against the
// store when it reads it, so a message the room let a socket have before the store took its edit,
// read only after the release, would be judged against a store that holds the edit and pass. Once
// this returns, every message each socket was let have has been read and judged, so a check that
// follows it while the store is held sees each early one.
func (r *storeHoldRig) everySentThrough(t *testing.T, readers map[string]*heldFrames) {
	t.Helper()
	for who, frames := range readers {
		r.sentThrough(t, frames.connection, frames, who)
	}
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

// awaitEveryReader is awaitFrame for each of readers and each of texts.
func awaitEveryReader(t *testing.T, readers map[string]*heldFrames, texts ...string) {
	t.Helper()
	for who, frames := range readers {
		for _, text := range texts {
			awaitFrame(t, frames, who, text)
		}
	}
}

// requireNoEarlyFrame fails the test with every message that reached a socket too early.
func requireNoEarlyFrame(t *testing.T, where string, readers map[string]*heldFrames) {
	t.Helper()
	var faults []string
	for _, frames := range readers {
		if fault := frames.faults(); fault != "" {
			faults = append(faults, fault)
		}
	}
	if len(faults) > 0 {
		t.Fatalf("%s:\n%s", where, strings.Join(faults, "\n"))
	}
}

// requireClosedWith waits for the socket to end and fails the test unless the server closed it
// with code.
func requireClosedWith(t *testing.T, frames *heldFrames, who string, code int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the server to close %s", who), func() (string, bool) {
		ended := frames.end()
		return fmt.Sprintf("%v", ended), ended != nil
	})
	var closed *gws.CloseError
	if ended := frames.end(); !errors.As(ended, &closed) || closed.Code != code {
		t.Fatalf("%s ended with %v, want a close with %d", who, ended, code)
	}
}

// closeEverySocket closes every document socket of the rig's room with the store hold's code, as
// its instance's failure closes them (storeHoldClose), and fails nothing.
func (r *storeHoldRig) closeEverySocket(cause error) {
	admissions := &r.service.schemaAdmissions
	admissions.mu.Lock()
	defer admissions.mu.Unlock()
	for admission := range admissions.sockets {
		if admission.key.room == r.artifactID {
			admission.closeForStore(cause)
		}
	}
}

// requireEnded waits for the socket to end, however the server ended it.
func requireEnded(t *testing.T, frames *heldFrames, who string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the server to end %s", who), func() (string, bool) {
		ended := frames.end()
		return fmt.Sprintf("%v", ended), ended != nil
	})
}

// requireNoneSaw fails the test when any of readers received text.
func requireNoneSaw(t *testing.T, readers map[string]*heldFrames, text, why string) {
	t.Helper()
	for who, frames := range readers {
		if frames.saw(text) {
			t.Fatalf("no frame holds an edit that doc_updates lacks: %s received %q, %s", who, text, why)
		}
	}
}

// queuedRepair is the bytes of the repair the room's persistence has not finished with: a
// settlement's or a backfill's block-id stamp, queued until its writer's transaction has ended
// (consumeSuppressedPersistence waits for that).
func (r *storeHoldRig) queuedRepair(t *testing.T) []byte {
	t.Helper()
	var repair []byte
	testwait.Until(t, "the repair to be queued on the room", func() (string, bool) {
		state := r.service.lockExistingState(r.artifactID)
		if state == nil {
			return "the service holds no record of the room", false
		}
		defer r.service.unlockState(r.artifactID, state)
		for _, class := range state.updateClasses {
			if !class.durable {
				repair = bytes.Clone(class.update)
				return "the room queues the repair", true
			}
		}
		return fmt.Sprintf("the room queues %d updates, none of them a repair", len(state.updateClasses)), false
	})
	return repair
}

// appendedParagraph is a live edit that appends the paragraph text, parsed in the test's goroutine.
func appendedParagraph(t *testing.T, text string) func(*pmdoc.Node) *pmdoc.Node {
	t.Helper()
	parsed, err := pmdoc.Parse(text + "\n")
	if err != nil {
		t.Fatalf("parse the appended paragraph: %v", err)
	}
	return func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = append(tree.Children, parsed.Children...)
		return tree
	}
}

// applyInRoom writes edit into the room through Server.Apply's transaction, as a server write
// does, so ygo fans its update out to the room's sockets, and returns what failed: it may run on a
// goroutine other than the test's.
func applyInRoom(service *Service, artifactID string, edit func(*pmdoc.Node) *pmdoc.Node) error {
	var editErr error
	err := service.srv.Apply(context.Background(), artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		fragment := doc.GetXmlFragment(fragmentName)
		tree, err := pmdoc.Read(fragment)
		if err != nil {
			editErr = err
			return
		}
		want := edit(tree)
		transact(func(txn *crdt.Transaction) { editErr = pmdoc.Update(txn, fragment, want) })
	})
	return errors.Join(err, editErr)
}

// pingAnswered reads connection until the room's Pong and fails the test, naming what, when a
// SyncStatus of 1 comes first or the Pong does not come.
func pingAnswered(t *testing.T, connection *gws.Conn, artifactID, what string) {
	t.Helper()
	writeHocuspocusFrame(t, connection, artifactID, hocuspocusPing, nil)
	if err := connection.SetReadDeadline(socketDeadline(t)); err != nil {
		t.Fatalf("set the read deadline: %v", err)
	}
	defer func() { _ = connection.SetReadDeadline(time.Time{}) }()
	for {
		_, message, err := connection.ReadMessage()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		decoder := encoding.NewDecoder(message)
		if _, err := decoder.ReadVarString(); err != nil {
			continue
		}
		tag, err := decoder.ReadVarUint()
		if err != nil {
			continue
		}
		switch tag {
		case hocuspocusPong:
			return
		case hocuspocusSyncStatus:
			if status, err := decoder.ReadVarUint(); err == nil && status == 1 {
				t.Fatalf("the writer's receipt came while the store was held: its edit was answered 1 before doc_updates held it")
			}
		}
	}
}

// nextSyncStatus reads connection until its next SyncStatus and returns that status's flag.
func nextSyncStatus(t *testing.T, connection *gws.Conn) uint64 {
	t.Helper()
	if err := connection.SetReadDeadline(socketDeadline(t)); err != nil {
		t.Fatalf("set the read deadline: %v", err)
	}
	defer func() { _ = connection.SetReadDeadline(time.Time{}) }()
	for {
		_, message, err := connection.ReadMessage()
		if err != nil {
			t.Fatalf("read the writer's receipt: %v", err)
		}
		decoder := encoding.NewDecoder(message)
		if _, err := decoder.ReadVarString(); err != nil {
			continue
		}
		if tag, err := decoder.ReadVarUint(); err != nil || tag != hocuspocusSyncStatus {
			continue
		}
		status, err := decoder.ReadVarUint()
		if err != nil {
			t.Fatalf("read the writer's receipt: %v", err)
		}
		return status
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
				if err := applyInRoom(rig.service, rig.artifactID, appendedParagraph(t, heldEdit)); err != nil {
					t.Fatalf("apply the edit through Server.Apply: %v", err)
				}
			},
		},
		{
			name: "an injected update",
			write: func(t *testing.T, rig *storeHoldRig, _ *gws.Conn) {
				injected := cluster.Inbound{Room: rig.artifactID, Kind: cluster.KindSync, Data: typedParagraph(t, heldEdit)}
				if err := rig.service.srv.Inject(context.Background(), injected); err != nil {
					t.Fatalf("inject the update: %v", err)
				}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newStoreHoldRig(t)
			writer := rig.writerSocket(t)
			readers := rig.watchedReaders(t, anEdit(heldEdit))

			rig.holdTheStore(t)
			row.write(t, rig, writer)
			rig.roomHoldsUnstored(t, heldEdit)
			rig.everySentThrough(t, readers)
			requireNoEarlyFrame(t, "the room took an edit the store cannot take", readers)

			rig.releaseTheStore(t)
			awaitEveryReader(t, readers, heldEdit)
			requireNoEarlyFrame(t, "the store took the edit", readers)
		})
	}

	// The writer's own edit is answered 1 only once the store holds it, and the hook that holds
	// the edit's relay to the readers returns at once: the writer's read loop, which runs that
	// relay, answers its Ping while the store is held.
	t.Run("the writer's receipt waits for the store and its read loop is never blocked", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)
		readers := rig.watchedReaders(t, anEdit(heldEdit))

		rig.holdTheStore(t)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
		pingAnswered(t, writer, rig.artifactID, "the writer's Ping is answered while its receipt waits for the held store")
		rig.roomHoldsUnstored(t, heldEdit)
		rig.everySentThrough(t, readers)
		requireNoEarlyFrame(t, "the writer's Ping was answered", readers)

		rig.releaseTheStore(t)
		if status := nextSyncStatus(t, writer); status != 1 {
			t.Fatalf("the writer's edit was answered %d once the store took it, want 1", status)
		}
		awaitEveryReader(t, readers, heldEdit)
		requireNoEarlyFrame(t, "the store took the edit", readers)
	})

	// The answer to a SyncStep1 carries the room's whole state, the unstored edit among it, so a
	// socket that asks for the document while the store cannot take that edit waits for it too.
	t.Run("the answer to a SyncStep1", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)

		rig.holdTheStore(t)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
		rig.roomHoldsUnstored(t, heldEdit)

		askers := map[string]*heldFrames{}
		for _, capable := range []bool{false, true} {
			who := fmt.Sprintf("the asking socket (capability %t)", capable)
			asking := rig.readerSocket(t, capable)
			askers[who] = rig.watch(who, asking, anEdit(heldEdit))
			sendSyncStep1(t, asking, rig.artifactID)
			rig.sentThrough(t, asking, askers[who], who)
		}
		requireNoEarlyFrame(t, "a socket asked for the document while the store could not take an edit the room holds", askers)

		rig.releaseTheStore(t)
		awaitEveryReader(t, askers, heldEdit)
		requireNoEarlyFrame(t, "the store took the edit", askers)
	})

	// A page's frame that deletes an item the room has not received parks the deletion in the
	// room's ordinary pending queue, and the answer to a SyncStep1 carries what the room holds
	// parked (crdt.SplitStateAsUpdateV1). The deletion reaches the store only through the room's
	// appender of parked bytes, which parked_append_pause holds here, so a socket that asks for the
	// document meanwhile receives the deletion only once doc_updates holds it.
	t.Run("the answer to a SyncStep1 while a deletion the room parked waits for its store", func(t *testing.T) {
		t.Parallel()
		const deleter = crdt.ClientID(9)
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)
		rig.switches.Set(safedeletehooks.Settings{ParkedAppendPause: rig.artifactID})
		sendUpdate(t, writer, rig.artifactID, parkedDeletion(deleter))
		rig.awaitParkedTaken(t, 1)
		if pending := rig.service.srv.GetDoc(rig.artifactID).PendingStats(); pending.DeleteRanges == 0 || pending.Guarded != 0 {
			t.Fatalf("the room parks %+v, want the deletion parked as ordinary bytes, so nothing here is tested", pending)
		}

		askers := map[string]*heldFrames{}
		for _, capable := range []bool{false, true} {
			who := fmt.Sprintf("the asking socket (capability %t)", capable)
			asking := rig.readerSocket(t, capable)
			askers[who] = rig.watch(who, asking)
			sendSyncStep1(t, asking, rig.artifactID)
			rig.sentThrough(t, asking, askers[who], who)
		}
		if held, err := rig.storeHoldsDeletionOf(deleter); err != nil || held {
			t.Fatalf("doc_updates holds the parked deletion (%v) while its append is held, so the row tests nothing", err)
		}
		for who, frames := range askers {
			if carried, err := frames.carriedDeletionOf(deleter); err != nil || carried {
				t.Fatalf("no frame holds an edit that doc_updates lacks: %s received the deletion the room parked while its append was held (%v)", who, err)
			}
		}

		rig.switches.Set(safedeletehooks.Settings{})
		for who, frames := range askers {
			testwait.Until(t, fmt.Sprintf("%s to receive the parked deletion once doc_updates holds it", who), func() (string, bool) {
				if ended := frames.end(); ended != nil {
					t.Fatalf("%s ended before it received the parked deletion: %v", who, ended)
				}
				carried, err := frames.carriedDeletionOf(deleter)
				if err != nil {
					t.Fatalf("read what %s received: %v", who, err)
				}
				return fmt.Sprintf("received the deletion: %t", carried), carried
			})
		}
		if held, err := rig.storeHoldsDeletionOf(deleter); err != nil || !held {
			t.Fatalf("the asking sockets received the parked deletion, and doc_updates holds no deletion of client %d (%v)", deleter, err)
		}
	})

	// Server.BroadcastUpdate sends its bytes to the room's peers without applying them, which a
	// catch-up and a settlement's repair do. Its message waits behind the edits the room holds
	// unstored, as every other document message does.
	t.Run("Server.BroadcastUpdate", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)
		readers := rig.watchedReaders(t, anEdit(heldEdit), carriedAfter(broadcastBytes, heldEdit))

		rig.holdTheStore(t)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
		rig.roomHoldsUnstored(t, heldEdit)
		if err := rig.service.srv.BroadcastUpdate(context.Background(), rig.artifactID, typedParagraph(t, broadcastBytes)); err != nil {
			t.Fatalf("broadcast an update to the room's peers: %v", err)
		}
		rig.everySentThrough(t, readers)
		requireNoEarlyFrame(t, "the server broadcast an update while the room held an edit the store cannot take", readers)

		rig.releaseTheStore(t)
		awaitEveryReader(t, readers, heldEdit, broadcastBytes)
		requireNoEarlyFrame(t, "the store took the edit", readers)
	})

	// ygo numbers a commit when the room applies it, and the room's persistence observer lists it
	// as unstored only once it runs, after the document's lock is released. A message made in
	// between - an answer to a SyncStep1, the fan-out of another Apply, a broadcast - carries the
	// commit or follows it while no list names it yet. observer_delay_ms holds the observer
	// there, with the store free, so the commit reaches doc_updates only once the observer has run.
	t.Run("a commit the room has not classified yet", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)
		readers := rig.watchedReaders(t, anEdit(heldEdit), carriedAfter(secondHeldEdit, heldEdit, secondHeldEdit), carriedAfter(broadcastBytes, heldEdit))

		rig.switches.Set(safedeletehooks.Settings{ObserverDelayMS: 3000})
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
		testwait.Until(t, fmt.Sprintf("the room to hold %q before its observer lists it", heldEdit), func() (string, bool) {
			live := rig.service.srv.GetDoc(rig.artifactID)
			if live == nil {
				return "the room is not resident", false
			}
			if !bytes.Contains(crdt.EncodeStateAsUpdateV1(live, nil), []byte(heldEdit)) {
				return "the room does not hold it yet", false
			}
			if instance := rig.service.instanceOf(live); instance != nil {
				for _, class := range instance.unstoredUpdates() {
					if bytes.Contains(class.update, []byte(heldEdit)) {
						t.Fatalf("the room's observer listed %q before the row could act in the gap: observer_delay_ms did not hold it", heldEdit)
					}
				}
			}
			return "the room holds it, unlisted", true
		})
		if stored, err := rig.storeHolds(heldEdit); err != nil || stored {
			t.Fatalf("doc_updates holds %q (%v) while the room's observer has not run: the row has no gap to act in", heldEdit, err)
		}

		askers := map[string]*heldFrames{}
		for _, capable := range []bool{false, true} {
			who := fmt.Sprintf("the asking socket (capability %t)", capable)
			asking := rig.readerSocket(t, capable)
			askers[who] = rig.watch(who, asking, anEdit(heldEdit))
			sendSyncStep1(t, asking, rig.artifactID)
		}
		if err := rig.service.srv.BroadcastUpdate(context.Background(), rig.artifactID, typedParagraph(t, broadcastBytes)); err != nil {
			t.Fatalf("broadcast an update to the room's peers: %v", err)
		}
		gapEdit := appendedParagraph(t, secondHeldEdit)
		applied := make(chan error, 1)
		go func() { applied <- applyInRoom(rig.service, rig.artifactID, gapEdit) }()
		rig.switches.Set(safedeletehooks.Settings{})

		if err := testwait.Receive(t, "the Apply made in the gap to return", applied); err != nil {
			t.Fatalf("apply an edit in the gap: %v", err)
		}
		awaitEveryReader(t, readers, heldEdit, secondHeldEdit, broadcastBytes)
		awaitEveryReader(t, askers, heldEdit)
		requireNoEarlyFrame(t, "no reader receives E before doc_updates holds it", readers)
		requireNoEarlyFrame(t, "no reader receives E before doc_updates holds it", askers)
	})

	// A settlement writes its block-id stamp into the room, which sends it to the room's sockets
	// through Apply's fan-out and Server.BroadcastUpdate, from inside the transaction that stores
	// it, and the room never lists the stamp as unstored. settlement_commit_pause holds the
	// transaction between the stamp and its commit.
	for _, repair := range []struct {
		name string
		// run writes and stores the stamp; it runs on a goroutine of its own and returns what
		// failed.
		run func(rig *storeHoldRig) error
	}{
		{
			name: "a settlement's repair waits for its commit",
			run: func(rig *storeHoldRig) error {
				settleNow(rig.service, rig.artifactID)
				return nil
			},
		},
		{
			name: "the block-id backfill's repair waits for its commit",
			run: func(rig *storeHoldRig) error {
				reports, err := rig.service.BackfillBlockIDs(context.Background())
				if err != nil {
					return err
				}
				for _, report := range reports {
					if report.Err != nil {
						return report.Err
					}
					if report.ArtifactID == rig.artifactID && report.Stamped == 0 {
						return fmt.Errorf("the backfill stamped no block of %s: %+v", rig.artifactID, report)
					}
				}
				return nil
			},
		},
	} {
		t.Run(repair.name, func(t *testing.T) {
			t.Parallel()
			rig := newStoreHoldRig(t)
			readers := map[string]*heldFrames{}
			sockets := map[string]*gws.Conn{}
			for _, capable := range []bool{false, true} {
				who := fmt.Sprintf("the reading socket (capability %t)", capable)
				sockets[who] = rig.readerSocket(t, capable)
				readers[who] = rig.watch(who, sockets[who], anEdit(heldEdit))
			}
			// A block with no id, as a write that predates block ids leaves one, is what the stamp
			// gives an id: a paragraph a page types carries one already (pmdoc.Parse mints one).
			editLiveTree(t, rig.service, rig.artifactID, appendUnidentifiedBlocks(t, heldEdit))
			awaitEveryReader(t, readers, heldEdit)

			reached := make(chan struct{})
			var once sync.Once
			rig.service.beforeSettleCommit = func(room string) {
				if room == rig.artifactID {
					once.Do(func() { close(reached) })
				}
			}
			rig.switches.Set(safedeletehooks.Settings{SettlementCommitPause: rig.artifactID})
			rig.settling.Store(true)
			done := make(chan error, 1)
			go func() { done <- repair.run(rig) }()
			testwait.Receive(t, "the repair's transaction to reach its commit", reached)
			stamp := rig.queuedRepair(t)
			// The exact bytes the room applied for the repair, broadcast while its transaction is
			// open, as a settlement and the backfill broadcast theirs (Server.BroadcastUpdate), wait
			// for that commit too.
			if err := rig.service.srv.BroadcastUpdate(context.Background(), rig.artifactID, stamp); err != nil {
				t.Fatalf("broadcast the repair's bytes: %v", err)
			}
			for who, socket := range sockets {
				rig.sentThrough(t, socket, readers[who], who)
			}

			rig.settling.Store(false)
			rig.switches.Set(safedeletehooks.Settings{})
			if err := testwait.Receive(t, "the repair's transaction to end", done); err != nil {
				t.Fatalf("write and store the repair: %v", err)
			}
			for who, frames := range readers {
				testwait.Until(t, fmt.Sprintf("%s to receive the repair once its transaction committed", who), func() (string, bool) {
					if ended := frames.end(); ended != nil {
						t.Fatalf("%s ended before it received the repair: %v", who, ended)
					}
					received, _ := frames.carried(stamp)
					return fmt.Sprintf("received %t", received), received
				})
				if _, early := frames.carried(stamp); early {
					t.Fatalf("the repair waits for its commit: %s received the stamp while the transaction that stores it was still open", who)
				}
			}
			requireNoEarlyFrame(t, "the repair's transaction committed", readers)
		})
	}

	// A close goes to the socket at once, ahead of the messages the socket holds for the store, and
	// drops them: none of them is written after it.
	t.Run("a close while messages are held", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)
		readers := rig.watchedReaders(t, anEdit(heldEdit))

		rig.holdTheStore(t)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
		pingAnswered(t, writer, rig.artifactID, "the writer's Ping is answered once the room has relayed its edit")
		rig.closeEverySocket(errStoreLate)
		for who, frames := range readers {
			requireClosedWith(t, frames, who, contracts.DocumentAdmissionRevokedCloseCode)
		}
		rig.releaseTheStore(t)
		waitForPersistedProofTextHolding(t, rig.database, rig.artifactID, heldEdit)
		requireNoneSaw(t, readers, heldEdit, "after its close")
	})

	// An instance another path failed - an append the delete refused fails it before the refusal
	// closes its room - is that path's to end. The releaser, waiting for the store when the instance
	// fails, lets every held message drop and fails no room: a room failure there would drop the
	// edits the store is about to hold and replace the refusal's close.
	t.Run("a releaser leaves the room of an instance another path failed to that path", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)
		readers := rig.watchedReaders(t, anEdit(heldEdit))

		rig.holdTheStore(t)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
		pingAnswered(t, writer, rig.artifactID, "the writer's Ping is answered once the room has relayed its edit")
		instance := rig.service.liveInstance(rig.artifactID)
		testwait.Until(t, "a releaser to wait for the store", func() (string, bool) {
			instance.unstoredMu.Lock()
			defer instance.unstoredMu.Unlock()
			return fmt.Sprintf("releasing %t", instance.delivery.releasing), instance.delivery.releasing
		})
		instance.failDelivery(errStoreDropped)
		testwait.Until(t, "the releaser to end", func() (string, bool) {
			instance.unstoredMu.Lock()
			defer instance.unstoredMu.Unlock()
			return fmt.Sprintf("releasing %t", instance.delivery.releasing), !instance.delivery.releasing
		})
		if failure := rig.service.roomFailure(rig.artifactID); failure != nil {
			t.Fatalf("the releaser failed the room of an instance another path had failed: %v", failure)
		}

		rig.releaseTheStore(t)
		waitForPersistedProofTextHolding(t, rig.database, rig.artifactID, heldEdit)
		requireNoneSaw(t, readers, heldEdit, "after its close")
	})

	// A store that fails fails the room, which drops the edit the room took: it will never be in
	// doc_updates, so every socket of that room is closed before any of them receives it.
	t.Run("a failed store closes the room's sockets", func(t *testing.T) {
		t.Parallel()
		var failing failingRoomAppendStore
		rig := newStoreHoldRigWith(t, func(deps *Deps) {
			failing.VersionedStore = NewPgVersioned(deps.Store)
			deps.Persistence = &failing
		})
		writer := rig.writerSocket(t)
		sending := rig.watch("the sending socket", writer)
		readers := rig.watchedReaders(t, anEdit(heldEdit))

		failing.failing.Store(true)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))

		for who, frames := range readers {
			requireClosedWith(t, frames, who, contracts.DocumentAdmissionRevokedCloseCode)
		}
		requireClosedWith(t, sending, "the sending socket", contracts.DocumentAdmissionRevokedCloseCode)
		requireNoneSaw(t, readers, heldEdit, "whose store failed")
		requireNoEarlyFrame(t, "the store failed", readers)
	})

	// A store that takes longer than the delivery limit closes the room's sockets too: a page that
	// waits for ever reads nothing, and the page that reconnects reads what the store holds.
	t.Run("a store past its delivery limit closes the room's sockets", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRigWith(t, func(deps *Deps) { deps.StoreDeliveryLimit = 500 * time.Millisecond })
		writer := rig.writerSocket(t)
		sending := rig.watch("the sending socket", writer)
		readers := rig.watchedReaders(t, anEdit(heldEdit))

		rig.holdTheStore(t)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))

		for who, frames := range readers {
			requireClosedWith(t, frames, who, contracts.DocumentAdmissionRevokedCloseCode)
		}
		requireClosedWith(t, sending, "the sending socket", contracts.DocumentAdmissionRevokedCloseCode)
		requireNoneSaw(t, readers, heldEdit, "which the store never took in time")
	})

	// An append that fails while the room holds no message for the store fails its instance all
	// the same, and its sockets are closed with the hold's code, not by the eviction's close, which
	// sends no close frame. hold_off_artifact lets the edit's relay go out unheld, so the reading
	// socket holds nothing when the append fails, and is offered nothing after it: only the
	// instance's failure can close it with 4412.
	t.Run("an append that fails while nothing is held closes its sockets with 4412", func(t *testing.T) {
		t.Parallel()
		var failing failingRoomAppendStore
		rig := newStoreHoldRigWith(t, func(deps *Deps) {
			failing.VersionedStore = NewPgVersioned(deps.Store)
			deps.Persistence = &failing
		})
		writer := rig.writerSocket(t)
		sending := rig.watch("the sending socket", writer)
		reader := rig.watch("the reading socket", rig.readerSocket(t, true))
		awaitJoined(t, reader, "the reading socket")

		rig.switches.Set(safedeletehooks.Settings{HoldOffArtifact: rig.artifactID})
		failing.failing.Store(true)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
		requireClosedWith(t, reader, "the reading socket", contracts.DocumentAdmissionRevokedCloseCode)
		requireClosedWith(t, sending, "the sending socket", contracts.DocumentAdmissionRevokedCloseCode)
	})

	// Closing a socket cancels its context, and ygo writes the close frame later, from the socket's
	// context watcher, while the failed room's eviction closes every connection of the room with no
	// frame. The listener holds each close frame at its connection until the eviction is waiting for
	// it, or has ended a socket without it, which forces the order in which a frameless close would
	// win: every socket is closed with 4412 only where the eviction waits for the frames.
	t.Run("a failed instance's close frames go out before its room's eviction ends its sockets", func(t *testing.T) {
		t.Parallel()
		var failing failingRoomAppendStore
		rig := newStoreHoldRigWith(t, func(deps *Deps) {
			failing.VersionedStore = NewPgVersioned(deps.Store)
			deps.Persistence = &failing
			deps.CloseFrameDeadline = clock.DeadlineAt(testwait.GiveUpAt(t))
		})
		writer := rig.writerSocket(t)
		sockets := rig.watchedReaders(t, anEdit(heldEdit))
		sockets["the sending socket"] = rig.watch("the sending socket", writer)
		waiting := make(chan struct{})
		var once sync.Once
		rig.service.awaitingCloseFrames = func(room string) {
			if room == rig.artifactID {
				once.Do(func() { close(waiting) })
			}
		}

		hold := rig.listener.holdCloseFrames()
		failing.failing.Store(true)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
		testwait.Receive(t, "a close frame to reach its connection", hold.held)
		testwait.Until(t, "the eviction to wait for the close frames, or to end a socket without one", func() (string, bool) {
			select {
			case <-waiting:
				return "the eviction waits for them", true
			default:
			}
			for who, frames := range sockets {
				if ended := frames.end(); ended != nil {
					return fmt.Sprintf("%s ended: %v", who, ended), true
				}
			}
			return "neither yet", false
		})
		close(hold.release)
		for who, frames := range sockets {
			requireClosedWith(t, frames, who, contracts.DocumentAdmissionRevokedCloseCode)
		}
		requireNoneSaw(t, sockets, heldEdit, "whose store failed")
	})

	// A room fails with whatever its instance has queued: here only a settlement's repair, which no
	// list of unstored updates names. The failure fails the room's instance before its eviction
	// starts, while the eviction is held back, and the eviction, let go, closes the instance's
	// sockets with 4412; none receives the repair.
	t.Run("a room's failure fails its instance and its eviction closes the sockets while the instance holds only a repair", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		readers := map[string]*heldFrames{}
		sockets := map[string]*gws.Conn{}
		for _, capable := range []bool{false, true} {
			who := fmt.Sprintf("the reading socket (capability %t)", capable)
			sockets[who] = rig.readerSocket(t, capable)
			readers[who] = rig.watch(who, sockets[who], anEdit(heldEdit))
		}
		editLiveTree(t, rig.service, rig.artifactID, appendUnidentifiedBlocks(t, heldEdit))
		awaitEveryReader(t, readers, heldEdit)
		instance := rig.service.liveInstance(rig.artifactID)
		if instance == nil {
			t.Fatal("the room lists no instance")
		}

		reached := make(chan struct{})
		var once sync.Once
		rig.service.beforeSettleCommit = func(room string) {
			if room == rig.artifactID {
				once.Do(func() { close(reached) })
			}
		}
		rig.switches.Set(safedeletehooks.Settings{SettlementCommitPause: rig.artifactID})
		testcleanup.Add(t, func() { rig.switches.Set(safedeletehooks.Settings{}) })
		rig.settling.Store(true)
		settled := make(chan struct{})
		go func() {
			defer close(settled)
			settleNow(rig.service, rig.artifactID)
		}()
		testwait.Receive(t, "the settlement to reach its commit", reached)
		stamp := rig.queuedRepair(t)
		for who, socket := range sockets {
			rig.sentThrough(t, socket, readers[who], who)
		}

		evicting := make(chan error, 1)
		release := make(chan struct{})
		rig.service.beforeFailedEviction = func(room string) {
			if room == rig.artifactID {
				evicting <- instance.deliveryFailure()
				<-release
			}
		}
		rig.service.failRoom(rig.artifactID, errInjectedRoomFailure)
		if failure := testwait.Receive(t, "the failed room's eviction to start", evicting); !errors.Is(failure, errInjectedRoomFailure) {
			close(release)
			t.Fatalf("the room's failure left its instance failed with %v as the eviction started, want the room's failure: the instance holding only a repair was not failed with its room", failure)
		}
		close(release)
		for who, frames := range readers {
			requireClosedWith(t, frames, who, contracts.DocumentAdmissionRevokedCloseCode)
		}
		rig.settling.Store(false)
		rig.switches.Set(safedeletehooks.Settings{})
		testwait.Receive(t, "the paused settlement to end", settled)
		for who, frames := range readers {
			if received, _ := frames.carried(stamp); received {
				t.Fatalf("%s received the repair of a room that failed before the repair committed", who)
			}
		}
	})

	// A room instance the room has replaced can still fail late, its releaser's wait for the store
	// ending past the limit, say. That closes the old instance's sockets, which its eviction closed
	// already, and nothing of the instance that replaced it.
	t.Run("an old instance's late failure leaves its replacement's sockets open", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		first := rig.watch("the old instance's socket", rig.readerSocket(t, true))
		old := rig.awaitLiveInstance(t, nil)
		if err := closeRoomJoined(t, rig.service, rig.artifactID, true); err != nil {
			t.Fatalf("close the room: %v", err)
		}
		requireEnded(t, first, "the old instance's socket")
		reader := rig.readerSocket(t, true)
		second := rig.watch("the replacement's socket", reader)
		replacement := rig.awaitLiveInstance(t, old)

		rig.service.failInstance(rig.artifactID, old, errStoreLate)
		rig.sentThrough(t, reader, second, "the replacement's socket")
		if failure := replacement.deliveryFailure(); failure != nil {
			t.Fatalf("the old instance's late failure failed its replacement: %v", failure)
		}
		if failure := rig.service.roomFailure(rig.artifactID); failure != nil {
			t.Fatalf("the old instance's late failure failed the room that replaced it: %v", failure)
		}
	})

	// A refusal of the gate - for the closed issue or for the delete, whichever path met it: the
	// room's append, its batch's cut, a settlement's store write, a writer that found the instance
	// outlived a delete - closes the room on a goroutine of its own, which ends every socket with no
	// close frame. The refusal fails the refused instance first, on its caller's goroutine, so the
	// close, once let go, closes its sockets with a close frame before it closes the room; the row
	// holds the close back to see the failure come first. The closed issue's refusal closes each
	// socket with the store hold's 4412; the delete's with the delete's own code, 4410 for a page
	// with the capability and 4412 for an earlier page (refuseDeletedDocumentAppend).
	for _, refusal := range []struct {
		name   string
		refuse func(service *Service, room string, instance *roomInstance)
		// capable is the close a socket with the document-delete capability is closed with.
		capable int
	}{
		{"the closed issue's", (*Service).refuseClosedIssueAppend, contracts.DocumentAdmissionRevokedCloseCode},
		{"the delete's", (*Service).refuseDeletedDocumentAppend, contracts.DocumentDeletedCloseCode},
	} {
		t.Run(refusal.name+" refusal fails its instance before it closes the room", func(t *testing.T) {
			t.Parallel()
			rig := newStoreHoldRig(t)
			readers := rig.watchedReaders(t, anEdit(heldEdit))
			release := make(chan struct{})
			rig.service.beforeRefusedAppendClose = func(room string) {
				if room == rig.artifactID {
					<-release
				}
			}
			testcleanup.Add(t, func() {
				select {
				case <-release:
				default:
					close(release)
				}
			})
			instance := rig.service.liveInstance(rig.artifactID)
			refusal.refuse(rig.service, rig.artifactID, instance)
			if failure := instance.deliveryFailure(); failure == nil {
				t.Fatal("the refusal returned with its instance not failed: its close would end the instance's sockets with no close frame")
			}
			close(release)
			for who, frames := range readers {
				code := contracts.DocumentAdmissionRevokedCloseCode
				if who == "the reading socket with the capability" {
					code = refusal.capable
				}
				requireClosedWith(t, frames, who, code)
			}
			waitForRefusedAppendClose(t, rig.service)
		})
	}

	// From an instance's failure to its room's close, the instance sends no document message to any
	// socket (heldForGood). The row's reader is not the writer and holds nothing: every edit was
	// stored before the room failed, so no relay waits for it. It asks for the document after the
	// failure, while the eviction is held back, and reads its Pong, which the room answers after
	// the request, with no document message before it. A socket that does hold a message of the
	// instance - the relay of an edit the store dropped - would show nothing here, because ygo
	// keeps every later message behind that one until the socket closes.
	t.Run("a socket holding nothing reads no document message between the failure and the close", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)
		reader := rig.readerSocket(t, true)
		frames := rig.watch("the reading socket", reader, anEdit(heldEdit))
		awaitJoined(t, frames, "the reading socket")
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
		awaitEveryReader(t, map[string]*heldFrames{"the reading socket": frames}, heldEdit)
		waitForPersistedProofTextHolding(t, rig.database, rig.artifactID, heldEdit)

		evicting, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		rig.service.beforeFailedEviction = func(room string) {
			if room == rig.artifactID {
				once.Do(func() { close(evicting) })
				<-release
			}
		}
		testcleanup.Add(t, func() {
			select {
			case <-release:
			default:
				close(release)
			}
		})
		rig.service.failRoom(rig.artifactID, errInjectedRoomFailure)
		testwait.Receive(t, "the failed room's eviction to start", evicting)
		before := frames.syncMessages()
		_, pongs := frames.counts()
		sendSyncStep1(t, reader, rig.artifactID)
		writeHocuspocusFrame(t, reader, rig.artifactID, hocuspocusPing, nil)
		testwait.Until(t, "the reading socket's Pong after its request for the document", func() (int, bool) {
			_, read := frames.counts()
			return read, read > pongs
		})
		if read := frames.syncMessages() - before; read != 0 {
			t.Fatalf("the reading socket read %d document messages from the failed instance before its room's close", read)
		}
		close(release)
		requireClosedWith(t, frames, "the reading socket", contracts.DocumentAdmissionRevokedCloseCode)
	})

	// A socket can come to an instance after the instance failed and before its room closes: the
	// close of its room, which the failure started, would end a socket that joined meanwhile with no
	// close frame. Here the instance fails and nothing closes the room: the socket that comes is
	// refused before it joins.
	t.Run("a socket that comes to a failed instance is refused before it joins", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		rig.watchedReaders(t)
		rig.service.liveInstance(rig.artifactID).failDelivery(errStoreDropped)

		connection, response, err := dialPage(t, rig.serverURL, rig.artifactID, page(pmdoc.SchemaVersion(), -1))
		if err == nil {
			_ = connection.Close()
			t.Fatal("a socket that came to the failed instance joined it: the close of its room would end it with no close frame")
		}
		if response == nil || response.StatusCode != http.StatusUnauthorized {
			t.Fatalf("a socket that came to the failed instance was answered %v (%v), want the refused upgrade's 401", response, err)
		}
		_ = response.Body.Close()
	})

	// Held messages count against the socket's bound on what it may have queued (ygo's
	// PeerWriteQueueBytes): the bound is shortened here so one edit passes it, and the next message
	// offered to the socket closes it.
	t.Run("a held queue over its byte bound closes the socket", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRigWith(t, func(deps *Deps) { deps.PeerWriteQueueBytes = 1 << 10 })
		writer := rig.writerSocket(t)
		readers := rig.watchedReaders(t, anEdit(heldEdit))

		rig.holdTheStore(t)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit+" "+strings.Repeat("held past the bound ", 128)))
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, secondHeldEdit))
		for who, frames := range readers {
			requireEnded(t, frames, who)
		}
		rig.releaseTheStore(t)
		waitForPersistedProofTextHolding(t, rig.database, rig.artifactID, secondHeldEdit)
		requireNoneSaw(t, readers, heldEdit, "past its socket's bound")
		requireNoEarlyFrame(t, "the reading sockets' held messages passed their bound", readers)
	})

	// A write to the connection that fails ends the socket: ygo stops writing to it and closes it,
	// and the messages it held are never written.
	t.Run("a write that fails closes the socket", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)
		reader := rig.readerSocket(t, true)
		readers := map[string]*heldFrames{"the failing socket": rig.watch("the failing socket", reader, anEdit(heldEdit))}

		rig.holdTheStore(t)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
		pingAnswered(t, writer, rig.artifactID, "the writer's Ping is answered once the room has relayed its edit")
		rig.listener.failWritesTo(t, reader)
		rig.releaseTheStore(t)
		requireEnded(t, readers["the failing socket"], "the failing socket")
		requireNoneSaw(t, readers, heldEdit, "over a connection whose writes fail")
	})
}

// A document message is held, and an awareness message passes it: a reader's cursor moves while
// the edit waits for the store. The held messages then arrive in the order the room sent them.
func TestAnAwarenessMessageMayPassAHeldDocumentMessage(t *testing.T) {
	t.Parallel()
	rig := newStoreHoldRig(t)
	writer := rig.writerSocket(t)
	readers := rig.watchedReaders(t, anEdit(heldEdit), anEdit(secondHeldEdit))

	rig.holdTheStore(t)
	sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
	sendUpdate(t, writer, rig.artifactID, typedParagraph(t, secondHeldEdit))
	rig.roomHoldsUnstored(t, secondHeldEdit)
	if err := writer.WriteMessage(gws.BinaryMessage, awarenessMessageOf(rig.artifactID, awarenessStates(7_001, 1, 1, `{"user":{"name":"held"}}`))); err != nil {
		t.Fatalf("send the writer's awareness: %v", err)
	}
	for who, frames := range readers {
		testwait.Until(t, fmt.Sprintf("the writer's awareness to reach %s while its edits wait for the store", who), func() (string, bool) {
			if ended := frames.end(); ended != nil {
				t.Fatalf("%s ended: %v", who, ended)
			}
			awareness, _ := frames.counts()
			return fmt.Sprintf("%d awareness messages", awareness), awareness > 0
		})
	}
	rig.everySentThrough(t, readers)
	requireNoEarlyFrame(t, "the writer's awareness passed its held edits", readers)

	rig.releaseTheStore(t)
	awaitEveryReader(t, readers, heldEdit, secondHeldEdit)
	requireNoEarlyFrame(t, "the store took the edits", readers)
	for who, frames := range readers {
		if got, want := frames.arrivals(), []string{heldEdit, secondHeldEdit}; !slices.Equal(got, want) {
			t.Fatalf("%s received the held edits in the order %q, want the room's order %q", who, got, want)
		}
	}
}

// A socket whose reader stopped fills its own queue, which closes it at its bound, and delays no
// message to another socket of the room: the room's other reader receives every edit as it is
// sent. The stopped socket's write queue is shortened to a few frames and its bound to 64 KiB, so
// its messages pile up in ygo's held list behind a full queue well before the bound closes it.
func TestTheHoldBlocksOnlyItsOwnSocket(t *testing.T) {
	t.Parallel()
	const edits = 80
	rig := newStoreHoldRigWith(t, func(deps *Deps) { deps.PeerWriteQueueBytes = 64 << 10 },
		func(server *websocket.Server) { server.PeerWriteQueueSize = 8 })
	rig.listener.writeBuffer.Store(4 << 10)
	writer := rig.writerSocket(t)
	reading := rig.watch("the reading socket", rig.readerSocket(t, true))
	awaitJoined(t, reading, "the reading socket")

	// The stopped socket reads nothing after its token, through a receive buffer too small to hide
	// the edits in, so the server's writes to it block and its queue fills.
	dialer := documentDialer(t)
	dialer.NetDialContext = (&net.Dialer{Control: func(_, _ string, raw syscall.RawConn) error {
		var setErr error
		if err := raw.Control(func(fd uintptr) {
			setErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, 4<<10)
		}); err != nil {
			return err
		}
		return setErr
	}}).DialContext
	query := page(pmdoc.SchemaVersion(), -1)
	address := "ws" + strings.TrimPrefix(rig.serverURL, "http") + "/ws/doc/" + rig.artifactID + "?" + query.Encode()
	stopped, response, err := dialer.Dial(address, http.Header{"X-Dispatch-User": []string{"alice"}})
	if err != nil {
		t.Fatalf("dial the socket that stops reading: %v", err)
	}
	_ = response.Body.Close()
	testcleanup.Add(t, func() { _ = stopped.Close() })
	sendToken(t, stopped, rig.artifactID, strconv.Itoa(pmdoc.SchemaVersion()))

	pad := strings.Repeat("an edit the stopped socket never reads ", 50)
	for n := range edits {
		marker := fmt.Sprintf("EDIT %02d ", n)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, marker+pad))
		testwait.Until(t, fmt.Sprintf("the reading socket to receive edit %d while the other socket has stopped reading", n), func() (string, bool) {
			if ended := reading.end(); ended != nil {
				t.Fatalf("the reading socket ended: %v", ended)
			}
			received, _ := reading.carried([]byte(marker))
			return fmt.Sprintf("received %t", received), received
		})
	}
	// The stopped socket now reads what reached it: a socket its bound closed ends once that is
	// read, where one still open waits for messages until the read deadline.
	if err := stopped.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatalf("set the stopped socket's read deadline: %v", err)
	}
	for {
		_, _, err := stopped.ReadMessage()
		if err == nil {
			continue
		}
		if timeout := net.Error(nil); errors.As(err, &timeout) && timeout.Timeout() {
			t.Fatalf("the stopped socket was still open after the room sent it %d edits: its queued and held messages passed its bound and did not close it", edits)
		}
		break
	}
}

// awaitAppended answers true once every class it is handed is stored, and false once one is
// dropped, and it waits on the room's notification alone: it does not look again until an append
// returns or the room fails.
func TestAwaitAppendedTellsStoredFromDropped(t *testing.T) {
	t.Parallel()
	listed := func(instance *roomInstance, seq uint64) *queuedClass {
		class := &queuedClass{documentUpdateClass: documentUpdateClass{seq: seq, instance: instance}}
		instance.listUnstored(class)
		return class
	}
	ask := func(ctx context.Context, instance *roomInstance, classes ...*queuedClass) <-chan error {
		answered := make(chan error, 1)
		go func() {
			appended, err := awaitAppended(ctx, instance, classes)
			if err == nil && !appended {
				err = errStoreDropped
			}
			answered <- err
		}()
		return answered
	}
	requireWaiting := func(answered <-chan error, why string) {
		t.Helper()
		testwait.Quiet(t, "awaitAppended's answer "+why, answered, 50*time.Millisecond,
			"an answer before every class it waits on is stored has no state to show it but the answer itself, "+
				"and a wait that answers early does so within a clock tick of its call")
	}

	t.Run("appended", func(t *testing.T) {
		t.Parallel()
		instance := &roomInstance{}
		first, second := listed(instance, 1), listed(instance, 2)
		answered := ask(context.Background(), instance, first, second)
		requireWaiting(answered, "while both classes were listed")
		first.stored.Store(true)
		instance.unlistUnstored(first)
		requireWaiting(answered, "while the second class was still listed")
		second.stored.Store(true)
		instance.unlistUnstored(second)
		if err := testwait.Receive(t, "awaitAppended to answer once both classes were stored", answered); err != nil {
			t.Fatalf("awaitAppended answered %v for two stored classes, want appended", err)
		}
	})

	t.Run("dropped with a failed room", func(t *testing.T) {
		t.Parallel()
		instance := &roomInstance{}
		first, second := listed(instance, 1), listed(instance, 2)
		answered := ask(context.Background(), instance, first, second)
		requireWaiting(answered, "while both classes were listed")
		instance.unlistUnstored(first)
		if err := testwait.Receive(t, "awaitAppended to answer once a class was dropped", answered); !errors.Is(err, errStoreDropped) {
			t.Fatalf("awaitAppended answered %v once a class left the list unstored, want dropped", err)
		}
		if appended, err := awaitAppended(context.Background(), instance, []*queuedClass{second}); appended || err != nil {
			t.Fatalf("awaitAppended answered %t, %v for a listed class of an instance that dropped another, want false", appended, err)
		}
	})

	// A wait that looked again on a clock would take the instance's lock to look; this one, held
	// from outside, ends with its context while the lock is still taken.
	t.Run("neither polls", func(t *testing.T) {
		t.Parallel()
		instance := &roomInstance{}
		class := listed(instance, 1)
		ctx, cancel := context.WithCancel(context.Background())
		answered := ask(ctx, instance, class)
		requireWaiting(answered, "while its class was listed")
		instance.unstoredMu.Lock()
		testwait.Quiet(t, "awaitAppended's answer while its class is listed", answered, 50*time.Millisecond,
			"a look the wait must never make has no state or later action to show it: 50 ms is many of the "+
				"clock ticks a wait that looked again would take, so such a wait is by then blocked on the "+
				"instance's lock this row holds, and the context's end below cannot reach it")
		cancel()
		select {
		case err := <-answered:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("awaitAppended answered %v once its context ended, want %v", err, context.Canceled)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("awaitAppended did not end with its context while the instance's lock was held: it was looking again rather than waiting on the room's notification")
		}
		instance.unstoredMu.Unlock()
	})
}

// The hold's failure path at one instance: a failure closes a socket of the instance that was
// offered no message yet, a socket that joins a failed instance is closed as it joins, a wait whose
// store ended only past the delivery limit lets nothing go, a later message released with the
// oldest keeps its own limit, and a committed repair leaves its instance with no message sent.
func TestTheHoldsFailurePathAtTheInstance(t *testing.T) {
	t.Parallel()
	// A failure keeps the instance's sockets open, so the 0 answering the dropped edit still goes
	// out, and the close of its room closes every one of them with 4412, a socket that was offered
	// no message among them.
	t.Run("the close of a failed instance closes a socket that was offered no message", func(t *testing.T) {
		t.Parallel()
		instance := &roomInstance{}
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		admission := &schemaAdmission{cancel: cancel}
		instance.unstoredMu.Lock()
		instance.bindSocketLocked(admission)
		instance.unstoredMu.Unlock()
		if !instance.failDelivery(errStoreDropped) {
			t.Fatal("the instance's first failure reported it failed already")
		}
		if cause := context.Cause(ctx); cause != nil {
			t.Fatalf("the failure closed the socket itself (%v): the 0 answering the dropped edit would not go out", cause)
		}
		instance.closeSocketsForStore()
		var closed storeHoldClose
		if !errors.As(context.Cause(ctx), &closed) {
			t.Fatalf("the close of the failed instance left the socket that was offered no message open (cause %v): the room's eviction would end it with no close frame", context.Cause(ctx))
		}
		if code, _ := closed.CloseCode(); code != contracts.DocumentAdmissionRevokedCloseCode {
			t.Fatalf("the failure closed the socket with %d, want %d", code, contracts.DocumentAdmissionRevokedCloseCode)
		}
	})

	t.Run("a store that ends past the delivery limit lets nothing go", func(t *testing.T) {
		t.Parallel()
		instance := &roomInstance{}
		instance.delivery.classified = 1
		class := &queuedClass{documentUpdateClass: documentUpdateClass{instance: instance, seq: 1}}
		instance.listUnstored(class)
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancel()
		class.stored.Store(true)
		instance.unlistUnstored(class)
		if err := (&Service{}).awaitDeliverable(ctx, instance, 1); !errors.Is(err, errStoreLate) {
			t.Fatalf("a wait whose store ended past the limit answered %v, want %v: the late store's message would go out", err, errStoreLate)
		}
	})

	// A socket authorized before the instance failed can join it after: its join, or the first
	// message offered to it, closes it with the store hold's code.
	t.Run("a socket that joins a failed instance is closed", func(t *testing.T) {
		t.Parallel()
		instance := &roomInstance{}
		instance.failDelivery(errStoreDropped)
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		instance.unstoredMu.Lock()
		instance.bindSocketLocked(&schemaAdmission{cancel: cancel})
		instance.unstoredMu.Unlock()
		var closed storeHoldClose
		if !errors.As(context.Cause(ctx), &closed) {
			t.Fatalf("a socket that joined the failed instance was left open (cause %v)", context.Cause(ctx))
		}
	})

	// An append the delete refused fails its instance and records the delete's close with it
	// (failDeliveryForDelete), before the refusal's close closes the sockets that joined already. A
	// socket that joins the instance after that, as one authorized before the failure can, is closed
	// with the delete's own code, not the store hold's 4412: a page with the capability gets 4410,
	// on which it opens the fresh copy.
	t.Run("a socket that joins an instance whose append the delete refused is closed with the delete's code", func(t *testing.T) {
		t.Parallel()
		instance := &roomInstance{}
		instance.failDeliveryForDelete(errStoreDropped, false)
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		instance.unstoredMu.Lock()
		instance.bindSocketLocked(&schemaAdmission{cancel: cancel})
		instance.unstoredMu.Unlock()
		var closed deleteClose
		if !errors.As(context.Cause(ctx), &closed) {
			t.Fatalf("a page with the capability that joined the instance the delete refused was closed with %v, want the delete's close", context.Cause(ctx))
		}
		if code, _ := closed.CloseCode(); code != contracts.DocumentDeletedCloseCode {
			t.Fatalf("a page with the capability that joined the instance the delete refused was closed with %d, want %d", code, contracts.DocumentDeletedCloseCode)
		}
	})

	// The delete's refusal of an append marks the instance deleted at once and closes its sockets
	// later, on its own goroutine (refuseDeletedDocumentAppend). A close of the room that comes in
	// between, an eviction's or a closed issue's (awaitCloseFrames), closes them first, and a
	// socket's first close stands: it closes each with the delete's own code, so a page with the
	// capability gets 4410 and opens the fresh copy, and an earlier page gets 4412.
	t.Run("a close of the room between the delete's refusal and its close gives each socket the delete's code", func(t *testing.T) {
		t.Parallel()
		instance := &roomInstance{}
		capable, closeCapable := context.WithCancelCause(context.Background())
		defer closeCapable(nil)
		earlier, closeEarlier := context.WithCancelCause(context.Background())
		defer closeEarlier(nil)
		instance.unstoredMu.Lock()
		instance.bindSocketLocked(&schemaAdmission{cancel: closeCapable})
		instance.bindSocketLocked(&schemaAdmission{cancel: closeEarlier, earlierPage: true})
		instance.unstoredMu.Unlock()
		instance.failDeliveryForDelete(errStoreDropped, false)
		instance.closeSocketsForStore()
		for _, socket := range []struct {
			name string
			ctx  context.Context
			want int
		}{
			{"a page with the capability", capable, contracts.DocumentDeletedCloseCode},
			{"an earlier page", earlier, contracts.DocumentAdmissionRevokedCloseCode},
		} {
			var closed deleteClose
			if !errors.As(context.Cause(socket.ctx), &closed) {
				t.Fatalf("%s's socket was closed with %v, want the delete's close", socket.name, context.Cause(socket.ctx))
			}
			if code, _ := closed.CloseCode(); code != socket.want {
				t.Fatalf("%s's socket was closed with %d, want %d", socket.name, code, socket.want)
			}
		}
	})

	// The releaser lets later messages go with the oldest, whose wait it met. One whose own limit
	// has passed by then - the releaser can be held up between its wait and the release - stays held
	// for the releaser's next wait, which answers late. The release counts each position it lets go
	// once in the held part, from the position's offer to the release's own time.
	t.Run("a later message whose limit has passed is not let go with the oldest", func(t *testing.T) {
		t.Parallel()
		instance := &roomInstance{}
		instance.delivery.classified = 2
		start := time.Now()
		first := &heldPosition{position: 1, offered: start, release: make(chan struct{})}
		second := &heldPosition{position: 2, offered: start.Add(time.Second), release: make(chan struct{})}
		instance.delivery.waiting = []*heldPosition{first, second}
		var timings holdTimings
		instance.unstoredMu.Lock()
		instance.releaseThroughLocked(1, start.Add(12*time.Second), 10*time.Second, &timings)
		instance.unstoredMu.Unlock()
		select {
		case <-first.release:
		default:
			t.Fatal("the oldest message, whose wait the store met, was not let go")
		}
		select {
		case <-second.release:
			t.Fatal("a later message was let go 11 s after it was offered, past its 10 s limit")
		default:
		}
		if len(instance.delivery.waiting) != 1 || instance.delivery.waiting[0] != second {
			t.Fatalf("the instance holds %d waits after the release, want the later message's alone", len(instance.delivery.waiting))
		}
		if held := timings.figures()["held"]; held["inf"] != 1 || holdCountOf(held) != 1 {
			t.Fatalf("the release counted %v in the held part, want the one position it let go, 12 s after its offer", held)
		}
	})

	// A room that takes server writes with no socket to send to runs no releaser, and stays
	// resident while the writes keep coming. Each repair its writer committed leaves the instance's
	// list at that commit, with its bytes, and one committed before the drain lists it is never
	// listed.
	t.Run("a committed repair leaves its instance's list with no message sent", func(t *testing.T) {
		t.Parallel()
		service := &Service{}
		instance := &roomInstance{}
		listed := &suppressSlot{ready: make(chan struct{})}
		service.listRepair(instance, 1, listed)
		service.finishSuppressedPersistence(listed, []byte("repair"))
		committed := &suppressSlot{ready: make(chan struct{})}
		service.finishSuppressedPersistence(committed, []byte("earlier repair"))
		service.listRepair(instance, 2, committed)
		instance.unstoredMu.Lock()
		defer instance.unstoredMu.Unlock()
		if open := len(instance.delivery.repairs); open != 0 {
			t.Fatalf("the instance still lists %d committed repairs, with their bytes, until a socket's message runs a releaser", open)
		}
	})
}

// A release runs under the instance's lock, which every socket's send hook takes: it closes the
// waits it lets go and counts each in the held part, and allocates nothing.
func TestAReleaseAllocatesNothing(t *testing.T) {
	// Not parallel: testing.AllocsPerRun counts what the whole process allocates (runtime.MemStats),
	// which the allocations of the tests beside it would add to.
	const runs = 100
	start := time.Now()
	instances := make([]*roomInstance, runs+1)
	for i := range instances {
		instances[i] = &roomInstance{}
		instances[i].delivery.classified = 3
		for position := uint64(1); position <= 3; position++ {
			instances[i].delivery.waiting = append(instances[i].delivery.waiting,
				&heldPosition{position: position, offered: start, release: make(chan struct{})})
		}
	}
	var timings holdTimings
	next := 0
	allocs := testing.AllocsPerRun(runs, func() {
		instance := instances[next]
		next++
		instance.releaseThroughLocked(1, start.Add(time.Millisecond), 10*time.Second, &timings)
	})
	if allocs != 0 {
		t.Fatalf("a release of three positions allocated %v times under the instance's lock, want none", allocs)
	}
	if held := holdCountOf(timings.figures()["held"]); held != 3*(runs+1) {
		t.Fatalf("the releases counted %d positions in the held part, want %d", held, 3*(runs+1))
	}
}

// holdCountOf is how many durations one part's histogram counted.
func holdCountOf(buckets map[string]uint64) (n uint64) {
	for _, count := range buckets {
		n += count
	}
	return n
}

// Dispatch's ygo server keeps the default slow-peer policy, SlowPeerDisconnect, under which ygo's
// maybeResync, which writes a room's state to a slow peer past its write queue and so past the
// hold, never runs (ygo provider/websocket/peer.go, runWriter).
func TestDispatchKeepsSlowPeerDisconnect(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	if policy := service.srv.SlowPeerPolicy; policy != websocket.SlowPeerDisconnect {
		t.Fatalf("Dispatch's ygo server has slow-peer policy %d, want SlowPeerDisconnect (%d): another writes past the hold", policy, websocket.SlowPeerDisconnect)
	}
	if service.srv.OnPeerSend == nil {
		t.Fatal("Dispatch's ygo server holds no send hook: no document message waits for the store")
	}
}

// failingRoomAppendStore fails every append of a room's updates while failing is set, as a store
// whose transaction cannot commit does.
type failingRoomAppendStore struct {
	VersionedStore
	failing atomic.Bool
}

var errInjectedRoomAppend = errors.New("injected room append failure")

var errInjectedRoomFailure = errors.New("injected room failure")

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

// failableListener is the rig's listener: it can make the server's end of one connection fail
// every write, as a connection whose peer has gone does, hold every close frame the server writes
// until a row lets them go (holdCloseFrames), and it gives every connection it accepts writeBuffer
// bytes of send buffer when that is set.
type failableListener struct {
	net.Listener
	writeBuffer atomic.Int64
	closeFrames atomic.Pointer[closeFrameHold]
	mu          sync.Mutex
	conns       []*failableConn
}

// closeFrameHold holds the server's close frames: held closes once the first reaches its
// connection, and each waits there until release closes.
type closeFrameHold struct {
	held, release chan struct{}
	reached       sync.Once
}

// holdCloseFrames holds every close frame the server writes from now on, on its connection, before
// any of its bytes go out: ygo's write of that frame waits in the connection until the row closes
// the hold's release.
func (l *failableListener) holdCloseFrames() *closeFrameHold {
	hold := &closeFrameHold{held: make(chan struct{}), release: make(chan struct{})}
	l.closeFrames.Store(hold)
	return hold
}

// holdCloseFramesOf holds every close frame the server writes on client's connection from now on,
// after any hold of every connection's frames (holdCloseFrames) has let it go: a row lets the
// other sockets' close frames out and keeps this one's back until it closes the hold's release.
func (l *failableListener) holdCloseFramesOf(t *testing.T, client *gws.Conn) *closeFrameHold {
	t.Helper()
	address := client.NetConn().LocalAddr().String()
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, conn := range l.conns {
		if conn.RemoteAddr().String() == address {
			hold := &closeFrameHold{held: make(chan struct{}), release: make(chan struct{})}
			conn.closeFrames.Store(hold)
			return hold
		}
	}
	t.Fatalf("no accepted connection is the server's end of %s", address)
	return nil
}

func (l *failableListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	if tcp, ok := conn.(*net.TCPConn); ok && l.writeBuffer.Load() > 0 {
		if err := tcp.SetWriteBuffer(int(l.writeBuffer.Load())); err != nil {
			_ = conn.Close()
			return nil, err
		}
	}
	wrapped := &failableConn{Conn: conn, listener: l}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.conns = append(l.conns, wrapped)
	return wrapped, nil
}

// failWritesTo makes the server's end of client's connection fail every write from now on.
func (l *failableListener) failWritesTo(t *testing.T, client *gws.Conn) {
	t.Helper()
	address := client.NetConn().LocalAddr().String()
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, conn := range l.conns {
		if conn.RemoteAddr().String() == address {
			conn.failing.Store(true)
			return
		}
	}
	t.Fatalf("no accepted connection is the server's end of %s", address)
}

var errInjectedWrite = errors.New("injected connection write failure")

type failableConn struct {
	net.Conn
	listener *failableListener
	failing  atomic.Bool
	// closeFrames holds this connection's close frames alone (holdCloseFramesOf).
	closeFrames atomic.Pointer[closeFrameHold]
}

// Write writes p, but fails it once the connection is made to fail, and holds it while the
// listener holds close frames and p begins one, then while this connection's own hold does: a
// server's close frame is unmasked and final, so its first byte is 0x88, and gorilla writes the
// whole frame in one write.
func (c *failableConn) Write(p []byte) (int, error) {
	if c.failing.Load() {
		return 0, errInjectedWrite
	}
	if len(p) > 0 && p[0] == 0x80|gws.CloseMessage {
		// The connection's own hold is read once the listener's has let the frame go, so a hold a
		// row sets while the frame waits on the listener's still holds it.
		for _, holds := range []*atomic.Pointer[closeFrameHold]{&c.listener.closeFrames, &c.closeFrames} {
			if hold := holds.Load(); hold != nil {
				hold.reached.Do(func() { close(hold.held) })
				<-hold.release
			}
		}
	}
	return c.Conn.Write(p)
}
