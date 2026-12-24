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
	"github.com/reearth/ygo/encoding"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	heldEdit       = "THE EDIT THE STORE DOES NOT HOLD YET"
	secondHeldEdit = "THE SECOND EDIT THE STORE DOES NOT HOLD YET"
	broadcastBytes = "BYTES THE ROOM BROADCASTS AND NEVER APPLIES"
	hocuspocusAuth = 2
)

type storeHoldRig struct {
	service    *Service
	switches   *safedeletehooks.Switches
	database   *store.Store
	artifactID string
	serverURL  string
	listener   *failableListener
	storeHeld  atomic.Bool
	settling   atomic.Bool
	holding    pgx.Tx
}

func newStoreHoldRig(t *testing.T) *storeHoldRig {
	t.Helper()
	return newStoreHoldRigWith(t, func(*Deps) {})
}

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
		resetSafeDeleteSwitches(switches)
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

func (r *storeHoldRig) releaseTheStore(t *testing.T) {
	t.Helper()
	r.storeHeld.Store(false)
	if err := r.holding.Rollback(context.Background()); err != nil {
		t.Fatalf("let the store go: %v", err)
	}
}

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

type frameRule struct {
	text   string
	stored []string
}

func anEdit(text string) frameRule { return frameRule{text: text, stored: []string{text}} }

type heldFrames struct {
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

type receivedMessage struct {
	update        []byte
	whileSettling bool
}

func (f *heldFrames) saw(text string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.seen[text]
}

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

func (r *storeHoldRig) writerSocket(t *testing.T) *gws.Conn {
	t.Helper()
	connection := mustDialPage(t, r.serverURL, r.artifactID, page(pmdoc.SchemaVersion(), -1))
	if !tokenWritable(t, connection, r.artifactID, strconv.Itoa(pmdoc.SchemaVersion())) {
		t.Fatal("the writing socket was admitted read-only, so the room would take none of its edits")
	}
	return connection
}

func (r *storeHoldRig) awaitLiveInstance(t *testing.T, not *roomInstance) *roomInstance {
	t.Helper()
	var live *roomInstance
	testwait.Until(t, "the room to load an instance", func() (string, bool) {
		live = r.service.liveInstance(r.artifactID)
		return fmt.Sprintf("instance %p", live), live != nil && live != not
	})
	return live
}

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

func (r *storeHoldRig) everySentThrough(t *testing.T, readers map[string]*heldFrames) {
	t.Helper()
	for who, frames := range readers {
		r.sentThrough(t, frames.connection, frames, who)
	}
}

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

func awaitEveryReader(t *testing.T, readers map[string]*heldFrames, texts ...string) {
	t.Helper()
	for who, frames := range readers {
		for _, text := range texts {
			awaitFrame(t, frames, who, text)
		}
	}
}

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

func requireEnded(t *testing.T, frames *heldFrames, who string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the server to end %s", who), func() (string, bool) {
		ended := frames.end()
		return fmt.Sprintf("%v", ended), ended != nil
	})
}

func requireNoneSaw(t *testing.T, readers map[string]*heldFrames, text, why string) {
	t.Helper()
	for who, frames := range readers {
		if frames.saw(text) {
			t.Fatalf("no frame holds an edit that doc_updates lacks: %s received %q, %s", who, text, why)
		}
	}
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
	if err := stopped.SetReadDeadline(socketDeadline(t)); err != nil {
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

type failableListener struct {
	net.Listener
	writeBuffer atomic.Int64
	closeFrames atomic.Pointer[closeFrameHold]
	mu          sync.Mutex
	conns       []*failableConn
}

type closeFrameHold struct {
	held, release chan struct{}
	reached       sync.Once
}

func (l *failableListener) holdCloseFrames() *closeFrameHold {
	hold := &closeFrameHold{held: make(chan struct{}), release: make(chan struct{})}
	l.closeFrames.Store(hold)
	return hold
}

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

var errInjectedWrite = errors.New("injected connection write failure")

type failableConn struct {
	net.Conn
	listener    *failableListener
	failing     atomic.Bool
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
		for _, holds := range []*atomic.Pointer[closeFrameHold]{&c.listener.closeFrames, &c.closeFrames} {
			if hold := holds.Load(); hold != nil {
				hold.reached.Do(func() { close(hold.held) })
				<-hold.release
			}
		}
	}
	return c.Conn.Write(p)
}
