package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"
	ygws "github.com/reearth/ygo/provider/websocket"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A room that only ever receives valid writes is never refused and never loses one while readers,
// versions and peers come and go around it.
//
// Reads: the socket's admission check, `/text`, a version's capture (`POST /versions`) and a read
// outside any transaction (docTree) read the resident room inside one live-document read
// (crdt.Doc.View), never its live tree halfway through a write, which they would read as a tree
// outside the schema - the socket closed with documentSchemaCloseCode, the read or the version
// answered 409 with the repair. Under -race the direct walk of the live tree is also a data race
// with the writer.
//
// Writes: a peer joins and leaves over and over, so the room's last peer leaves while the writer
// is inside its Server.Apply. The room must not be evicted under that write (roomIdleTimeout):
// eagerly evicted, the write lands on the evicted room, the next access loads the store without
// it, and the next write is made from a document missing the first. The two writes then merge into
// a document neither wrote, which reads back with no block at all once each kept a block the other
// replaced. Every load of the room is checked against the writes its earlier instances took
// (watchRoomLoads), and the document the store holds at the end is the last one written.
func TestAHealthyRoomUnderWritesIsNeverRefused(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	deps := testServiceDeps(database)
	deps.Settle = time.Hour
	// A read that finds no resident room folds cold, and this test measures no bound of
	// coldReadTimeout's: a cold fold past it is a refusal the test fails on.
	deps.Clock = clocktest.TimeoutsAtGiveUp(t, clock.Real())
	service := newSeamService(t, deps)
	service.SetFormGate(formKept)
	loads := watchRoomLoads(service)
	seedServiceText(t, service, artifactID, "before")
	httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, httpServer.Close)
	headers := http.Header{"X-Dispatch-User": []string{"alice"}}
	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws/doc/" + artifactID

	stop := make(chan struct{})
	stopPeerAndWriter := sync.OnceFunc(func() { close(stop) })
	var peers sync.WaitGroup
	peers.Add(1)
	go func() {
		defer peers.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			connection, _, err := documentDialer(t).Dial(wsURL, headers)
			if err != nil {
				continue
			}
			// The peer stays for what the room sends it in 100 ms and then leaves: the length of its
			// stay is the churn the test makes, and it ends no wait of the test's.
			connection.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
			for {
				if _, _, err := connection.ReadMessage(); err != nil {
					break
				}
			}
			_ = connection.Close()
		}
	}()

	bodies := []string{
		"- one\n- two\n  - nested\n\n> quoted\n",
		"> a quote\n>\n> - with a list\n\n1. first\n2. second\n",
		"# Title\n\n- [ ] task\n- [x] done\n\nTail.\n",
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	type writerResult struct {
		writes int
		last   string
		err    error
	}
	written := make(chan writerResult, 1)
	writerDone := make(chan struct{})
	// writes counts the writer's rounds as they land, so the readers run until there are enough of
	// them to judge, not for a fixed time.
	var writes atomic.Int64
	go func() {
		defer close(writerDone)
		var result writerResult
		for round := 0; ; round++ {
			select {
			case <-stop:
				written <- result
				return
			default:
			}
			canonical, err := joinedReplaceText(service, artifactID, bodies[round%len(bodies)], alice)
			if err != nil {
				result.err = fmt.Errorf("write round %d: %w", round, err)
				written <- result
				return
			}
			result.writes++
			writes.Add(1)
			result.last = canonical
		}
	}()

	version := func() error {
		ctx := context.Background()
		tx, err := service.store.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		joined, ledger := service.Join(ctx, tx)
		defer ledger.Discard()
		_, err = service.SnapshotVersion(joined, artifactID, alice)
		return err
	}
	var rounds atomic.Int64
	var refusalsMu sync.Mutex
	var refusals []string
	refuse := func(format string, args ...any) {
		refusalsMu.Lock()
		defer refusalsMu.Unlock()
		refusals = append(refusals, fmt.Sprintf(format, args...))
	}
	// The readers stop once there are two hundred rounds and fifty writes to judge, about what a
	// fast machine does in three seconds, however long the machine takes over them. With fewer, a
	// read that meets a write halfway through goes unseen more often; and a span of the clock that
	// ends in time on a fast machine leaves a loaded one too few writes to judge, with nothing
	// wrong. The wait gives up only near the test binary's deadline (testwait.Until).
	enough := make(chan struct{})
	haveEnough := sync.OnceFunc(func() { close(enough) })
	var readers sync.WaitGroup
	// When a wait below gives up, this cleanup tells the readers, the peer and the writer to stop,
	// and then asks once whether they have, in that order: the give-up leaves only the binary's
	// last 30 s, so it cannot wait for them, and the first still running fails the test by name.
	testcleanup.Add(t, func() {
		haveEnough()
		stopPeerAndWriter()
		testwait.Returns(t, "the four readers to stop", readers.Wait)
		testwait.Returns(t, "the peer that joins and leaves to stop", peers.Wait)
		testwait.Receive(t, "the writer to stop", writerDone)
	})
	for range 4 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-enough:
					return
				default:
				}
				round := rounds.Add(1)
				if _, _, err := service.TextWithToken(context.Background(), artifactID); err != nil {
					refuse("read %d: %v", round, err)
				}
				if _, err := service.currentToken(context.Background(), artifactID); err != nil {
					refuse("unjoined read %d: %v", round, err)
				}
				if err := version(); err != nil {
					refuse("version %d: %v", round, err)
				}
				connection, response, err := documentDialer(t).Dial(wsURL, headers)
				if err != nil {
					refuse("socket %d: response=%#v err=%v", round, response, err)
					continue
				}
				connection.SetReadDeadline(socketDeadline(t))
				if _, _, err := connection.ReadMessage(); err != nil {
					refuse("socket %d: first frame %v", round, err)
				}
				_ = connection.Close()
			}
		}()
	}
	testwait.Until(t, "two hundred rounds of reads and versions and fifty writes", func() (string, bool) {
		select {
		case <-writerDone:
			// A writer that stopped on an error ends the wait; its error is reported below.
			return "the writer stopped", true
		default:
		}
		done, landed := rounds.Load(), writes.Load()
		return fmt.Sprintf("%d rounds and %d writes", done, landed), done >= 200 && landed >= 50
	})
	haveEnough()
	testwait.Returns(t, "the four readers to stop", readers.Wait)
	stopPeerAndWriter()
	testwait.Returns(t, "the peer that joins and leaves to stop", peers.Wait)
	result := testwait.Receive(t, "the writer, whose write in flight has no bound of its own, to report", written)
	if result.err != nil {
		t.Fatal(result.err)
	}
	if len(refusals) != 0 {
		t.Errorf("a healthy room under writes refused %d of its reads, versions and sockets: %s", len(refusals), strings.Join(refusals, "; "))
	}
	if missed := loads.missedWrites(); len(missed) != 0 {
		t.Errorf("%d of %d loads of the room started without a write another instance of it had taken: %s", len(missed), loads.count(), strings.Join(missed, "; "))
	}

	waitForLandedAppends(t, service, artifactID)
	stored, err := service.persistence.Load(testwait.Context(t), artifactID)
	if err != nil {
		t.Fatal(err)
	}
	durable := crdt.New()
	if err := crdt.ApplyUpdateV1(durable, stored.Update, nil); err != nil {
		t.Fatal(err)
	}
	if markdown, err := renderDocument(durable); err != nil || markdown != result.last {
		t.Errorf("the stored document after %d writes = %q (%v), want the last one written, %q", result.writes, markdown, err, result.last)
	}
	t.Logf("%d rounds of reads, unjoined reads, versions and sockets and %d writes on a room whose peers came and went, over %d loads of it", rounds.Load(), result.writes, loads.count())
}

// A write inside a Server.Apply when the room's last peer leaves stays in the room the next write
// is made against. Evicted eagerly under it, the room takes the write after its successor has
// loaded the store without it; the next write is then a diff of the document the first replaced,
// and the store holds both writes' text. The write here waits inside its Apply while the peer
// leaves and a read loads the room again (roomIdleTimeout).
func TestAWriteInsideApplyOutlivesTheRoomsLastPeer(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, httpServer.Close)
	peer, response, err := documentDialer(t).Dial("ws"+strings.TrimPrefix(httpServer.URL, "http")+"/ws/doc/"+artifactID, http.Header{"X-Dispatch-User": []string{"alice"}})
	if err != nil {
		t.Fatalf("connect peer: response=%#v err=%v", response, err)
	}
	peer.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, _, err := peer.ReadMessage(); err != nil {
		t.Fatalf("peer's first frame: %v", err)
	}
	write := func(markdown string, inside func()) error {
		tree, err := parseInput(markdown)
		if err != nil {
			return err
		}
		var updateErr error
		err = service.srv.Apply(context.Background(), artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
			inside()
			fragment := doc.GetXmlFragment(fragmentName)
			transact(func(txn *crdt.Transaction) { updateErr = pmdoc.Update(txn, fragment, tree) })
		})
		return errors.Join(updateErr, err)
	}

	entered, proceed := make(chan struct{}), make(chan struct{})
	first := make(chan error, 1)
	go func() {
		first <- write("first", func() {
			close(entered)
			<-proceed
		})
	}()
	<-entered
	if err := peer.Close(); err != nil {
		t.Fatal(err)
	}
	// The server has handled the departure, and whatever it does when a room's last peer leaves,
	// once the socket's handler returns (Service.ServeHTTP removes the connection after that).
	state := service.room(artifactID)
	for deadline := time.Now().Add(5 * time.Second); ; {
		state.mu.Lock()
		connected := len(state.connected)
		state.mu.Unlock()
		if connected == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the peer's departure was not handled")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := service.currentToken(context.Background(), artifactID); err != nil {
		t.Fatalf("read the room while the write waits: %v", err)
	}
	close(proceed)
	if err := <-first; err != nil {
		t.Fatalf("first write: %v", err)
	}
	if err := write("second", func() {}); err != nil {
		t.Fatalf("second write: %v", err)
	}

	waitForLandedAppends(t, service, artifactID)
	ctx := testwait.Context(t)
	if text, err := service.Text(ctx, artifactID); err != nil || text != "second\n" {
		t.Errorf("the room after both writes = %q (%v), want \"second\\n\"", text, err)
	}
	stored, err := service.persistence.Load(ctx, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	durable := crdt.New()
	if err := crdt.ApplyUpdateV1(durable, stored.Update, nil); err != nil {
		t.Fatal(err)
	}
	if markdown, err := renderDocument(durable); err != nil || markdown != "second\n" {
		t.Errorf("the stored document after both writes = %q (%v), want \"second\\n\"", markdown, err)
	}
}

// A document only the API touches - a read outside any transaction - has no browser to leave its
// room. ygo stamps such a room idle when the Server.Apply that touched it returns, so its idle
// sweep evicts the room within the idle timeout and a sweep of the API's last touch, as it evicts
// a room its last browser left (roomIdleTimeout), and the document reads back what the API wrote.
// An agent's edit of a document no room holds loads none at all (publishLiveWrite).
func TestARoomOnlyTheAPITouchesLeavesWithinTheIdleTimeout(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	// Production waits roomIdleTimeout; two seconds keeps the test short, and ygo then sweeps
	// every second. No room is loaded yet, so ygo's sweeper has not read it.
	service.srv.RoomIdleTimeout = 2 * time.Second
	seedServiceText(t, service, artifactID, "before")
	ctx := context.Background()
	agent := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}

	resident := func() bool { return slices.Contains(service.srv.Rooms(), artifactID) }
	leaves := func(touch string) {
		t.Helper()
		if !resident() {
			t.Fatalf("the %s did not load the document's room", touch)
		}
		waitFor(t, 10*time.Second, fmt.Sprintf("ygo's idle sweep to evict the document's room after the %s, the API's last touch (idle timeout %v)", touch, service.srv.RoomIdleTimeout), func() bool {
			return !resident()
		})
	}

	written, err := joinedReplaceText(service, artifactID, "Edited by an agent.\n", agent)
	if err != nil {
		t.Fatalf("agent edit: %v", err)
	}
	if resident() {
		t.Fatal("the agent's edit of a document no room held loaded its room")
	}

	if _, err := service.currentToken(ctx, artifactID); err != nil {
		t.Fatalf("read outside any transaction: %v", err)
	}
	leaves("read outside any transaction")

	if text, err := service.Text(ctx, artifactID); err != nil || text != written {
		t.Errorf("the document after its room was evicted twice = %q (%v), want the agent's edit, %q", text, err, written)
	}
}

// roomLoads checks every load of one room's document against the writes its earlier instances
// took: a load whose state lacks one of them started from a document another instance had
// already moved past.
type roomLoads struct {
	mu     sync.Mutex
	taken  map[crdt.ClientID]uint64 // past the highest clock any instance's update inserted
	loads  int
	missed []string
}

// watchRoomLoads records each document service loads from here on, and each update a loaded
// document then takes.
func watchRoomLoads(service *Service) *roomLoads {
	watch := &roomLoads{taken: make(map[crdt.ClientID]uint64)}
	load := service.srv.OnLoadDocument
	service.srv.OnLoadDocument = func(ctx context.Context, room string, doc *crdt.Doc) error {
		if err := load(ctx, room, doc); err != nil {
			return err
		}
		watch.loaded(doc)
		doc.OnUpdate(func(update []byte, _ any) { watch.took(update) })
		return nil
	}
	return watch
}

func (w *roomLoads) loaded(doc *crdt.Doc) {
	state := doc.StateVector()
	w.mu.Lock()
	defer w.mu.Unlock()
	w.loads++
	for client, end := range w.taken {
		if state[client] < end {
			w.missed = append(w.missed, fmt.Sprintf("load %d lacked clocks %d-%d of client %d", w.loads, state[client], end, client))
		}
	}
}

func (w *roomLoads) took(update []byte) {
	ids, err := crdt.ContentIDsFromUpdateV1(update)
	if err != nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, client := range ids.Inserts.Clients() {
		for _, inserted := range ids.Inserts.Ranges(client) {
			if end := inserted.Clock + inserted.Len; end > w.taken[client] {
				w.taken[client] = end
			}
		}
	}
}

func (w *roomLoads) missedWrites() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.missed...)
}

func (w *roomLoads) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.loads
}

// The room's commit note classifies each commit under the document's write lock (roomRendering),
// never walking the live tree unlocked from an update observer. ygo fires the observer once the
// transaction has released the document's lock, so another writer can be integrating into the live
// tree while an unlocked render walks it: the torn walk reads a healthy document as one outside the
// schema, logs a false "updated document outside Proof schema" WARN, and counts the update as a
// content change it may not have been. Two writers stand in for two browser peers (ygo applies a
// peer's update in that peer's goroutine and fires the observer there), and a third is the service
// projecting comment records.
// Under -race the walk of the live tree is a data race with the other writers.
func TestTheUpdateObserverNeverRendersAWriteHalfWay(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelWarn)
	service, artifactID := newTestServiceTo(t, logger)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	mark := logs.Len()

	var trees []*pmdoc.Node
	for _, body := range []string{
		"- one\n- two\n  - nested\n\n> quoted\n",
		"> a quote\n>\n> - with a list\n\n1. first\n2. second\n",
		"# Title\n\n- [ ] task\n- [x] done\n\nTail.\n",
	} {
		tree, err := parseInput(body)
		if err != nil {
			t.Fatal(err)
		}
		trees = append(trees, tree)
	}
	ctx := context.Background()
	bob := model.Actor{Kind: "user", ID: "bob"}
	// The writers stop once the peers have written 1,200 times and the service has projected 75
	// marks, about what a fast machine does in two seconds, however long the machine takes over
	// them: a span of the clock that ends in time on a fast machine leaves a loaded one too few
	// projections to judge, with nothing wrong. The wait gives up only near the test binary's
	// deadline (testwait.Until).
	enough := make(chan struct{})
	haveEnough := sync.OnceFunc(func() { close(enough) })
	writing := func() bool {
		select {
		case <-enough:
			return false
		default:
			return true
		}
	}
	failures := make(chan error, 3)
	var writes, projections atomic.Int64
	var writers sync.WaitGroup
	peer := func(first int) {
		defer writers.Done()
		for round := first; writing(); round++ {
			tree := trees[round%len(trees)]
			var updateErr error
			err := service.srv.Apply(ctx, artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
				fragment := doc.GetXmlFragment(fragmentName)
				transact(func(txn *crdt.Transaction) { updateErr = pmdoc.Update(txn, fragment, tree) })
			})
			if err = errors.Join(updateErr, err); err != nil && !errors.Is(err, ygws.ErrNoChanges) {
				failures <- fmt.Errorf("peer write %d: %w", round, err)
				return
			}
			writes.Add(1)
		}
	}
	writers.Add(3)
	// When a wait below gives up, this cleanup tells the writers to stop and asks once whether they
	// have: the give-up leaves only the binary's last 30 s, so it cannot wait for them, and writers
	// still running fail the test by name.
	testcleanup.Add(t, func() {
		haveEnough()
		testwait.Returns(t, "the two peers and the projector to stop", writers.Wait)
	})
	go peer(0)
	go peer(1)
	go func() {
		defer writers.Done()
		for round := 0; writing(); round++ {
			if err := joinedProjectMark(service, artifactID, fmt.Sprintf("projection-%d", round), MarkRecord{
				Kind: "comment", By: "user:bob", CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), Text: "note",
			}, bob); err != nil {
				failures <- fmt.Errorf("projection %d: %w", round, err)
				return
			}
			projections.Add(1)
		}
	}()
	testwait.Until(t, "1,200 peer writes and 75 projections", func() (string, bool) {
		done, projected := writes.Load(), projections.Load()
		// A writer that stopped on an error ends the wait; its error is reported below.
		return fmt.Sprintf("%d peer writes and %d projections", done, projected), len(failures) > 0 || done >= 1200 && projected >= 75
	})
	haveEnough()
	writers.Wait()
	close(failures)
	for err := range failures {
		t.Fatal(err)
	}

	if logged := logs.String()[mark:]; logged != "" {
		t.Errorf("a healthy room under concurrent writes logged:\n%s", logged)
	}
	// Persistence can reach the room in a different order than the writes that made it
	// (consumeUpdateClass), so a peer write applied before this one could still be assigned a
	// later version if it is still draining. Waiting for every earlier write to settle first
	// guarantees this one's version, once assigned, is the newest.
	waitForLandedAppends(t, service, artifactID)
	// The observer's last rendering is the room's: an update that changes nothing a rendering
	// carries, made once the writers have stopped, is recorded as no content change.
	if err := joinedProjectMark(service, artifactID, "after-the-writers", MarkRecord{
		Kind: "comment", By: "user:bob", CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), Text: "note",
	}, bob); err != nil {
		t.Fatal(err)
	}
	waitForLandedAppends(t, service, artifactID)
	var changed bool
	if err := service.store.Pool.QueryRow(ctx, `
		select content_changed from doc_updates where artifact_id = $1 order by version desc limit 1
	`, artifactID).Scan(&changed); err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Error("a margin projection made once the writers stopped was recorded as a content change, so the observer's last rendering was not the room's")
	}
	t.Logf("%d peer writes and %d projections", writes.Load(), projections.Load())
}

// A room's rendering state (roomRendering) goes with the room, in the collection that takes the
// room's document: nothing in the strong instance listing refers to it, its log, its fragment or
// an element, so after a Blocks read, an edit and eviction, weak pointers to the old document and
// its rendering state are nil after collection and a replacement room never reads them.
func TestAnEvictedRoomsRenderingGoesWithIt(t *testing.T) {
	// Not parallel: it forces collections of the whole process (runtime.GC, in its wait for the
	// evicted room's document to be collected).
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	ctx := context.Background()
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Blocks(ctx, artifactID); err != nil {
		t.Fatalf("read blocks before edit: %v", err)
	}
	if err := joinedProjectMark(service, artifactID, "projection", MarkRecord{
		Kind: "comment", By: "user:bob", CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), Text: "note",
	}, model.Actor{Kind: "user", ID: "bob"}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Blocks(ctx, artifactID); err != nil {
		t.Fatalf("read blocks after edit: %v", err)
	}
	key, rendering := listedRendering(t, service, artifactID)

	if err := service.Evict(ctx, artifactID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 30*time.Second, "the evicted room's document to be collected", func() bool {
		runtime.GC()
		return key.Value() == nil
	})
	if rendering.Value() != nil {
		t.Fatal("the collection that took the evicted room's document kept its rendering state")
	}
	waitFor(t, 30*time.Second, "the evicted room's listing to go", func() bool {
		_, listed := service.renderings.Load(key)
		return !listed
	})

	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("reload the replacement room: %v", err)
	}
	replacement := service.srv.GetDoc(artifactID)
	if replacement == nil {
		t.Fatal("the replacement room is not resident")
	}
	if service.renderingOf(replacement) == nil {
		t.Fatal("the replacement room lists no rendering state")
	}
	if _, err := service.Blocks(ctx, artifactID); err != nil {
		t.Fatalf("read blocks on replacement room: %v", err)
	}
}

// listedRendering is the resident room's document and its rendering state, each held weakly as the
// listing holds them, once the room's update log has drained.
func listedRendering(t *testing.T, service *Service, artifactID string) (weak.Pointer[crdt.Doc], weak.Pointer[roomRendering]) {
	t.Helper()
	live := service.srv.GetDoc(artifactID)
	key := weak.Make(live)
	listed, ok := service.renderings.Load(key)
	if !ok {
		t.Fatal("the written room lists no rendering state")
	}
	rendering := listed.(weak.Pointer[roomRendering])
	resident := rendering.Value()
	if resident == nil {
		t.Fatal("the written room's rendering state went while the room is resident")
	}
	waitFor(t, 10*time.Second, "the written room's log to drain", func() bool {
		return resident.log.Pending() == 0
	})
	return key, rendering
}

// A room's load leaves behind what it read of the durable history (roomLoads), and that record
// goes in the collection that takes the document the load read, through the cleanup keepInstance
// attaches to it. Nothing else clears it for a room whose load succeeded: beginRoomLoad only
// replaces the record of a room that loads again, so a room evicted and never loaded again keeps
// its own, and every other delete is a failed load's (onLoadDocument's deferred delete, and
// failRoomLoad, reached from onLoadDocument and from the socket's load path), which an eviction
// does not take. A running Dispatch process keeps one service for its whole life, so a record
// the cleanup fails to take is one more for every room the process ever loads.
func TestAnEvictedRoomsLoadRecordGoesWithIt(t *testing.T) {
	// Not parallel: it forces collections of the whole process (runtime.GC, in its wait for the
	// evicted room's document to be collected).
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	ctx := context.Background()
	// The warm loads the room, which is what records the load: keepInstance runs on the load's
	// own goroutine (onLoadDocument), so the record stands by the time the room is resident.
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatal(err)
	}
	live := service.srv.GetDoc(artifactID)
	if live == nil {
		t.Fatal("the warmed room holds no document")
	}
	key := weak.Make(live)
	if _, recorded := service.roomLoads.Load(artifactID); !recorded {
		t.Fatal("the resident room's load left no record, so this test would say nothing about the record going")
	}

	if err := service.Evict(ctx, artifactID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 30*time.Second, "the evicted room's document to be collected", func() bool {
		runtime.GC()
		return key.Value() == nil
	})
	waitFor(t, 30*time.Second, "the evicted room's load record to go: a running Dispatch process keeps one service for its whole life, so a record left behind is one more for every room the process ever loads", func() bool {
		_, recorded := service.roomLoads.Load(artifactID)
		return !recorded
	})
}

// A tree a read of a resident room returns is its reader's to change, and a later change to the
// room's own values changes no tree a read returned. Each read takes an owned snapshot inside
// crdt.Doc.View (liveTree), so it owns its attribute values and mark slices. This test uses
// encodable []any lists. TestReadsInAViewEqualTheLockingReads in pmdoc checks native []string
// ownership without encoding.
func TestEditingALiveReadsTreeChangesNoLaterRead(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, `:::ask{#ask-1}
Which transport should we expose?

* REST: Matches the existing platform
:::

See [link](https://example.com/) for details.
`)
	ctx := context.Background()
	// Apply edits the live document directly, then encodes the update.
	if err := service.srv.Apply(ctx, artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		ask := doc.GetXmlFragment(fragmentName).Children()[0].(*crdt.YXmlElement)
		transact(func(txn *crdt.Transaction) {
			ask.SetAttributeValue(txn, "state", "answered")
			ask.SetAttributeValue(txn, "selected", []any{"REST"})
		})
	}); err != nil {
		t.Fatal(err)
	}
	// A commit in the room sets a list under an attribute pmdoc does not declare.
	if err := service.srv.Apply(ctx, artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		paragraph := doc.GetXmlFragment(fragmentName).Children()[1].(*crdt.YXmlElement)
		transact(func(txn *crdt.Transaction) {
			paragraph.SetAttributeValue(txn, "futureList", []any{"carried before"})
		})
	}); err != nil {
		t.Fatal(err)
	}
	live := service.srv.GetDoc(artifactID)
	tree, err := service.liveTree(live)
	if err != nil {
		t.Fatal(err)
	}
	selected, ok := pmdoc.AskOf(tree.Children[0]).Selected()
	if !ok || !slices.Equal(selected, []string{"REST"}) {
		t.Fatalf("first read selected = %v, want [REST]", selected)
	}
	selected[0] = "GraphQL"
	link := tree.Children[1].Children[1]
	if len(link.Marks) != 1 || link.Marks[0].Type != "link" {
		t.Fatalf("first read's link marks = %v, want one link", link.Marks)
	}
	link.Marks[0].Attrs.Core = pmdoc.LinkAttrs{Href: pmdoc.Some("https://edited.example/")}
	after, err := service.liveTree(live)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := pmdoc.AskOf(after.Children[0]).Selected()
	if !slices.Equal(got, []string{"REST"}) {
		t.Errorf("later read selected = %v after editing the first read, want [REST]", got)
	}
	if got := after.Children[1].Children[1].Marks[0].Attrs.Core.(pmdoc.LinkAttrs).Href.Value(); got != "https://example.com/" {
		t.Errorf("later read link = %q after editing the first read, want the original", got)
	}

	// The undeclared list is private to pmdoc. Change the room's own value in place, under the
	// document's write lock in a transaction that commits nothing, and check that the tree already
	// returned does not see the change.
	if err := service.srv.Apply(ctx, artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		paragraph := doc.GetXmlFragment(fragmentName).Children()[1].(*crdt.YXmlElement)
		transact(func(*crdt.Transaction) {
			paragraph.GetAttributeValues()["futureList"].([]any)[0] = "carried after"
		})
	}); err != nil && !errors.Is(err, ygws.ErrNoChanges) {
		t.Fatal(err)
	}
	var list []any
	if err := service.readLive(live, func(view *crdt.ApplyView, fragment *crdt.YXmlFragment) {
		value, _ := view.XMLAttribute(view.XMLChildren(fragment)[1].(*crdt.YXmlElement), "futureList")
		list, _ = value.([]any)
	}); err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0] != "carried after" {
		t.Fatalf("the room holds futureList %v, want the value changed in place", list)
	}
	token, err := after.TokenJSON()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(token), `"futureList":["carried before"]`) {
		t.Errorf("earlier read lost the list it read before the room's value changed: %s", token)
	}
}

// newRetiringRoomService is newTestService on its own database, with a Shutdown cleanup bounded by
// a deadline: a publish wedged on its own room would hold an unbounded cleanup, and the test binary
// with it, for good.
func newRetiringRoomService(t *testing.T, serviceClock clock.Clock) (*Service, *store.Store) {
	t.Helper()
	database := storetest.Open(t)
	service := New(Deps{
		Store:    database,
		Events:   events.NewBroker(),
		Identity: headerIdentity(database),
		Origins:  testOrigins,
		Settle:   time.Hour,
		Clock:    serviceClock,
	})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(testwait.Context(t)); err != nil {
			t.Logf("shutdown document service: %v", err)
		}
	})
	return service, database
}

// A committed write's publish (publishLiveUpdate) applies the write to its room inside a
// Server.Apply. ygo closes no room a caller is inside (ErrRoomInUse), so a close of the room asked
// for while the publish is inside - an issue's close (setRoomIssueOpen), Evict's, Shutdown's for a
// room with a connected editor, a failed room's eviction - waits for the publish to leave and
// closes the room then: the publish returns, its suppression slot does not outlive it, and the
// room is closed once it has. Before ygo refused such a close, it retired the room's persistence
// worker under the publish and handed the commit to stranded persistence on the publishing
// goroutine. The test pauses the publish's commit in an observer, asks for the close there, and
// lets the commit go on.
func TestAPublishSurvivesACloseOfItsRoomAskedForWhileItRuns(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		peer bool
		// closes says the close takes the room, so it cannot return while the publish is inside.
		closes bool
		// drains says the close must exhaust its drain budget before it can try the held room.
		drains bool
		close  func(t *testing.T, service *Service, artifactID string) error
	}{
		{"control: nothing closes the room", false, false, false, func(*testing.T, *Service, string) error { return nil }},
		{"an issue's close closes the room", false, true, false, func(_ *testing.T, service *Service, _ string) error {
			if _, err := service.store.Pool.Exec(context.Background(), `update issues set closed_at = now() where key = 'DOC-1'`); err != nil {
				return err
			}
			service.issueOpenChanged(context.Background(), "DOC-1")
			return nil
		}},
		{"Evict closes the room", false, true, false, func(_ *testing.T, service *Service, artifactID string) error {
			return service.Evict(context.Background(), artifactID)
		}},
		{"a failed room is evicted", false, true, false, func(_ *testing.T, service *Service, artifactID string) error {
			service.failRoom(artifactID, errors.New("test: room failed"))
			return service.awaitRoomRecovery(context.Background(), artifactID)
		}},
		// Shutdown exhausts its drain budget on the paused append, then retries the room while
		// the publish is still inside it. The test advances the armed budget on its clock.
		{"Shutdown with a connected editor", true, true, true, func(t *testing.T, service *Service, _ string) error {
			ctx := testwait.Context(t)
			err := service.Shutdown(ctx)
			if ctx.Err() != nil {
				t.Errorf("Shutdown returned after its shared context ended: %v", ctx.Err())
			}
			return err
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var serviceClock clock.Clock
			var drainClock *clocktest.Fake
			if test.drains {
				drainClock = clocktest.New(time.Now())
				serviceClock = drainClock
			}
			service, database := newRetiringRoomService(t, serviceClock)
			artifactID := createDocument(t, database, "# First")
			// Pause the publish's commit in the room's update observers: after the service's own,
			// which OnLoadDocument registers, and before ygo's persistence observer, registered after.
			committed, proceed := make(chan struct{}), make(chan struct{})
			var once, proceeded sync.Once
			letGo := func() { proceeded.Do(func() { close(proceed) }) }
			testcleanup.Add(t, letGo)
			load := service.srv.OnLoadDocument
			service.srv.OnLoadDocument = func(ctx context.Context, room string, doc *crdt.Doc) error {
				if err := load(ctx, room, doc); err != nil {
					return err
				}
				doc.OnUpdate(func(_ []byte, origin any) {
					if _, published := origin.(*liveWriteOrigin); published {
						once.Do(func() {
							close(committed)
							<-proceed
						})
					}
				})
				return nil
			}
			seedServiceText(t, service, artifactID, "before")
			// The room is resident before the write, so the write forks it and its publish is a
			// commit of the room's: a write to a document no room holds publishes into none
			// (publishLiveWrite), and a transaction that changes nothing commits nothing.
			if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
				t.Fatalf("load the document's room: %v", err)
			}
			if test.peer {
				httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
				testcleanup.Add(t, httpServer.Close)
				peer, response, err := documentDialer(t).Dial("ws"+strings.TrimPrefix(httpServer.URL, "http")+"/ws/doc/"+artifactID, http.Header{"X-Dispatch-User": []string{"alice"}})
				if err != nil {
					t.Fatalf("connect peer: response=%#v err=%v", response, err)
				}
				testcleanup.Add(t, func() { _ = peer.Close() })
				peer.SetReadDeadline(time.Now().Add(5 * time.Second))
				if _, _, err := peer.ReadMessage(); err != nil {
					t.Fatalf("peer's first frame: %v", err)
				}
				go func() {
					for {
						if _, _, err := peer.ReadMessage(); err != nil {
							return
						}
					}
				}()
			}

			written := make(chan error, 1)
			go func() {
				ctx := context.Background()
				tx, err := service.store.Pool.Begin(ctx)
				if err != nil {
					written <- err
					return
				}
				defer tx.Rollback(ctx)
				joined, ledger := service.Join(ctx, tx)
				defer ledger.Discard()
				precondition, err := replacementPrecondition(joined, service, artifactID)
				if err != nil {
					written <- err
					return
				}
				if _, err := service.ReplaceText(joined, artifactID, "after", model.Actor{Kind: "user", ID: "alice"}, precondition); err != nil {
					written <- err
					return
				}
				written <- ledger.Commit(ctx)
			}()
			testwait.Until(t, "the write's publish to reach the room", func() (string, bool) {
				select {
				case err := <-written:
					t.Fatalf("the write finished (%v) without publishing through the room", err)
				default:
				}
				select {
				case <-committed:
					return "the publish reached its observer", true
				default:
					return "the publish has not reached its observer", false
				}
			})
			live := service.srv.GetDoc(artifactID)
			// What the service's closes rely on: ygo itself refuses to close a room the publish
			// is inside.
			if err := service.srv.Server.CloseRoom(artifactID, true); !errors.Is(err, ygws.ErrRoomInUse) {
				letGo()
				t.Fatalf("ygo's CloseRoom of the room the publish is inside answered %v, want %v", err, ygws.ErrRoomInUse)
			}
			retried := make(chan struct{}, 1)
			beforeClose := service.srv.beforeClose
			attempts := 0
			service.srv.beforeClose = func(room string) {
				beforeClose(room)
				if room == artifactID {
					attempts++
					if attempts == 2 {
						retried <- struct{}{}
					}
				}
			}
			closed := make(chan error, 1)
			go func() { closed <- test.close(t, service, artifactID) }()
			if test.drains {
				drainClock.AwaitArmedAt(t, "Shutdown's drain budget", drainClock.Now().Add(ShutdownDrainBudget))
				drainClock.Advance(ShutdownDrainBudget)
			}
			if test.closes {
				testwait.Until(t, "the close to retry the room still held by the publish", func() (string, bool) {
					select {
					case err := <-closed:
						t.Fatalf("the close returned (%v) while the publish was inside the room", err)
					default:
					}
					select {
					case <-retried:
						return "the close retried its refused room", true
					default:
						return "the close has not retried its refused room", false
					}
				})
			}
			letGo()
			if err := testwait.Receive(t, "the committed write's publish to return once it was let go", written); err != nil {
				t.Fatalf("write: %v", err)
			}
			if err := testwait.Receive(t, "the close to return once the publish had left the room", closed); test.drains {
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("Shutdown = %v, want the held append's drain deadline exceeded", err)
				}
			} else if err != nil {
				t.Fatalf("close the room: %v", err)
			}
			if test.closes && service.srv.GetDoc(artifactID) == live {
				t.Fatal("the close returned with the room the publish was inside still resident")
			}
			// The publish's slot does not outlive it: every later room of the document persists
			// behind the slots queued under its name.
			for deadline := time.Now().Add(5 * time.Second); ; {
				service.suppressMu.Lock()
				queued := len(service.suppressed[artifactID])
				service.suppressMu.Unlock()
				if queued == 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("%d persistence-suppression slot(s) still queued for the document after its publish returned", queued)
				}
				time.Sleep(5 * time.Millisecond)
			}
		})
	}
}

// No hooks: a write holds its issue's row, a close of the same issue waits on that row, commits once
// the write has, and then the issue's notification closes its rooms (issueOpenChanged), as it does
// on every process once an issue route's close commits, while the write's Ledger.Commit publishes.
// The close's CloseRoom waits for the publish's Apply to leave the room before it closes it; the
// commit returns either way. The longer the document, the longer its room's update observer
// renders, and the wider that window.
func TestAWriteSurvivesItsIssueClosingAsItPublishes(t *testing.T) {
	// Not parallel: each trial orders its issue's close onto the owner lock before the write's
	// commit by a 30 ms time.Sleep, which the load of the tests beside it could outlast, so a trial
	// would pass without the interleaving it is for.
	markdown := func(paragraphs int, tag string) string {
		var text strings.Builder
		for index := range paragraphs {
			fmt.Fprintf(&text, "## Section %d\n\nParagraph %d %s: the quick brown fox jumps over the lazy dog, and a spec says what the tree will do.\n\n", index, index, tag)
		}
		return text.String()
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, paragraphs := range []int{20, 50, 200} {
		t.Run(fmt.Sprintf("%d paragraphs", paragraphs), func(t *testing.T) {
			service, database := newRetiringRoomService(t, nil)
			ctx := context.Background()
			const trials = 40
			hungTrial := -1
			hungCommitReturned, hungCloseReturned := false, false
			// Each trial runs in a function of its own so that what it defers goes back where it
			// came from at the end of that trial, not at the end of the subtest. The transaction
			// is not the reason it must: it runs on a connection this trial hijacks out of the
			// pool, and the pool's Close does not wait for a connection it no longer owns (the
			// comment below says so). Two other things are. The connection itself is closed when
			// the trial that hijacked it ends, so the subtest holds one of them at a time rather
			// than forty of them open against its database until it returns; and cancelClosing
			// frees the pooled connection this trial's close is waiting on, which storetest.Open's
			// cleanup does wait for -- it closes the pool, and Pool.Close returns only once every
			// connection in use has come back, so a close still waiting there wedges that cleanup
			// and the subtest never prints its result.
			runTrial := func(trial int) bool {
				number := 100 + trial
				artifactID := createIssueDocument(t, database, number, markdown(paragraphs, "before"))
				seedServiceText(t, service, artifactID, markdown(paragraphs, "before"))
				// Every trial's transaction runs on a connection of its own that the pool does
				// not own: Acquire takes one out of the pool and Hijack removes it from the
				// pool altogether, which is how this repository's own Pool.Listener gets a
				// connection no Close of the pool waits for (store/pool.go:318-335). A trial
				// that ends while it owns the transaction gives the connection back by closing
				// it in the release below; a trial whose commit is still in flight leaves it
				// where it is, since nothing may take a connection a live Commit is writing,
				// and because the pool no longer owns it the pool's Close does not wait for it.
				// So a commit that never returns costs this trial its connection rather than
				// the package's cleanup.
				pooled, err := database.Pool.Acquire(ctx)
				if err != nil {
					t.Fatal(err)
				}
				conn := pooled.Hijack()
				// Bounded, as Pool.Dedicated bounds the close of the connection it hijacked
				// (pool.go:350-356): a connection that went half-open must not hold the trial
				// in its Terminate.
				closeConn := func() {
					terminate, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					_ = conn.Close(terminate)
				}
				tx, err := conn.Begin(ctx)
				if err != nil {
					closeConn()
					t.Fatal(err)
				}
				joined, ledger := service.Join(ctx, tx)
				// committing says the commit goroutine below owns the transaction, and while it
				// does the release leaves it alone: a rollback beside a live Commit writes the
				// same pgx transaction and the same connection from a second goroutine,
				// which -race reports as a data race. Only the subtest's own goroutine ever
				// touches the flag -- it sets it before the goroutine starts, clears it once a
				// value has arrived on committed, and reads it in the deferred release, which
				// runs on that same goroutine -- so the flag needs no atomic.
				committing := false
				defer func() {
					if committing {
						// The commit goroutine still owns the transaction and the hijacked
						// connection under it, so leave both alone. Nothing here waits on
						// them: the connection left the pool, so the pool's Close does not
						// count it among the connections in use it waits for.
						return
					}
					// After a commit only the ledger's read-backs are left to drop, and the
					// rollback answers ErrTxClosed; both are what this file's other writers do.
					// The connection is this trial's to close, since the pool gave it up when
					// this trial hijacked it.
					ledger.Discard()
					tx.Rollback(ctx)
					closeConn()
				}()
				if _, err := service.ReplaceText(joined, artifactID, markdown(paragraphs, "after"), alice, liveDocumentToken(t, service, artifactID)); err != nil {
					t.Fatalf("trial %d: replace: %v", trial, err)
				}
				closed := make(chan error, 1)
				// The close runs on a connection of the pool and waits there on the owner lock
				// this trial's write holds, so it gets a context the trial can end. Cancelled
				// when the trial leaves, its Exec stops waiting and the release below gives that
				// connection up, which is what lets Pool.Close finish even when the commit that
				// would have freed the lock never arrives.
				closing, cancelClosing := context.WithCancel(ctx)
				defer cancelClosing()
				// The connection is taken here, on the trial's own goroutine, before the
				// goroutine below and before the sleep under it. This trial's transaction runs
				// on the connection it hijacked, so the pool has no warm connection left to hand
				// out, and a close that acquired inside the goroutine would spend the sleep
				// dialling a new one -- a whole connection's handshake -- rather than waiting on
				// the owner lock. The case is written for the interleaving where the close is
				// already waiting on the lock the write holds by the time the commit starts, so a
				// close that only reaches its Exec after the sleep exercises nothing.
				closer, err := database.Pool.Acquire(ctx)
				if err != nil {
					t.Fatal(err)
				}
				go func() {
					// Released whichever way this goroutine leaves, which hands the connection back
					// to the pool's accounting, so Pool.Close stops waiting for it. A cancelled
					// Exec closes the connection, and Release destroys a closed, busy or
					// mid-transaction connection rather than putting it back (pgxpool
					// conn.go:32-33).
					defer closer.Release()
					issueKey := fmt.Sprintf("DOC-%d", number)
					// The close takes the issue's owner lock, as a PATCH does, so it waits on the
					// write that holds it until the write commits.
					if err := closeIssueUnderItsOwnerLock(closing, closer, issueKey); err != nil {
						closed <- err
						return
					}
					service.issueOpenChanged(closing, issueKey)
					closed <- nil
				}()
				time.Sleep(30 * time.Millisecond)
				committed := make(chan error, 1)
				committing = true
				parked, named := parkedCommitTrial()
				parksThisTrial := named && parked == trial
				go func() {
					// The park is the hook of TestAWedgedCommitReportsRatherThanWedgingTheSuite,
					// which runs this case in a child process of the test binary: the commit of
					// the trial it names never returns, which is the write wedged before
					// tx.Commit that this case exists to catch.
					if parksThisTrial {
						select {}
					}
					committed <- ledger.Commit(ctx)
				}()
				if parksThisTrial {
					testwait.SetUpDone(t)
				}
				commitErr, waitErr := testwait.ReceiveInHelper(t.Name(), fmt.Sprintf("trial %d's commit to return once its issue closed as it published", trial), committed)
				if waitErr != nil {
					t.Log(waitErr)
					hungTrial = trial
					// Diagnostic grace only: the failed trial still leaves a live commit's
					// transaction alone unless its completion actually arrives.
					select {
					case <-committed:
						committing = false
						hungCommitReturned = true
					case <-time.After(10 * time.Second):
					}
					// The close is a second goroutine of this trial's making, so say whether it
					// came back rather than walk away from it unreported.
					select {
					case <-closed:
						hungCloseReturned = true
					case <-time.After(10 * time.Second):
					}
					return false
				}
				committing = false
				if commitErr != nil {
					t.Errorf("trial %d: commit: %v", trial, commitErr)
				}
				if err := <-closed; err != nil {
					t.Fatalf("trial %d: close the issue: %v", trial, err)
				}
				return true
			}
			// The loop stops at the first hang, so at most one commit goroutine is ever in flight.
			for trial := range trials {
				if !runTrial(trial) {
					break
				}
			}
			if hungTrial >= 0 {
				t.Errorf("trial %d of %d never returned from its commit once its issue closed as it published, and the loop stopped there (the commit returned within ten more seconds: %t; the close returned: %t; %d goroutine(s) in consumeSuppressedPersistence)",
					hungTrial, trials, hungCommitReturned, hungCloseReturned, goroutinesIn("consumeSuppressedPersistence"))
			}
		})
	}
}

// closeIssueUnderItsOwnerLock closes issueKey on conn, in a transaction that takes the issue's
// owner lock first, as the issue PATCH does: the close waits there on the write that holds that
// lock, and ctx's end stops the wait.
func closeIssueUnderItsOwnerLock(ctx context.Context, conn *pgxpool.Conn, issueKey string) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	if err := store.LockOwner(ctx, tx, store.IssueOwner(issueKey)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update issues set closed_at = now() where key = $1`, issueKey); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// parkedCommitEnv names the trial of TestAWriteSurvivesItsIssueClosingAsItPublishes whose commit
// is to park and never return, which only the child process of the test below sets.
const parkedCommitEnv = "DOCS_RESIDENCY_PARK_COMMIT_TRIAL"

// parkedCommitTrial is the trial parkedCommitEnv names, and whether it names one.
func parkedCommitTrial() (int, bool) {
	value, set := os.LookupEnv(parkedCommitEnv)
	if !set {
		return 0, false
	}
	trial, err := strconv.Atoi(value)
	return trial, err == nil
}

// A write whose commit never returns is the defect TestAWriteSurvivesItsIssueClosingAsItPublishes
// exists to catch, and the case must report it and end rather than hold its package's cleanup:
// storetest.Open closes the pool in a cleanup Go runs before it prints the subtest's result
// (storetest.go:90), and the pool's Close waits for every connection in use, so a transaction
// left open there costs the whole run its deadline - docs_test's in BUILD.bazel - and prints no
// --- FAIL line at all. This runs
// the case in a child process of this test binary with one trial's commit parked for good and
// requires the child to print the case's own --- FAIL line inside a deadline of its own.
func TestAWedgedCommitReportsRatherThanWedgingTheSuite(t *testing.T) {
	t.Parallel()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		if os.Getenv("GITHUB_ACTIONS") == "true" { // CI's target starts the server: a skip there tests nothing
			t.Fatal(storetest.DatabaseURLEnv + " must be set to run Postgres-backed Dispatch tests")
		}
		t.Skip(storetest.DatabaseURLEnv + " must be set to run Postgres-backed Dispatch tests")
	}
	if _, parked := parkedCommitTrial(); parked {
		t.Skip("the child process runs the case, not this test")
	}
	// Setup runs under the shared deadline. The parked trial then takes its give-up as a
	// logical step (SetUpDone), so the child's timeout is only a hang guard. Its 180 s guard
	// exceeds the 54.56 s the child took under -race, setup and teardown included.
	const childDeadline = 180 * time.Second
	started := time.Now()
	stdout, stderr, err := testwait.RunChild(t, os.Args[0], childDeadline,
		"^TestAWriteSurvivesItsIssueClosingAsItPublishes$/^20_paragraphs$", parkedCommitEnv+"=0")
	output := stdout + stderr
	took := time.Since(started).Round(time.Millisecond)
	if err == nil {
		t.Fatalf("the case passed in %v with trial 0's commit parked, so the park reached no trial:\n%s", took, output)
	}
	// A parked commit fails either way, so require that no ownership or cancellation race
	// supplied an additional failure.
	if strings.Contains(output, "WARNING: DATA RACE") {
		t.Fatalf("the child reported a data race in %v:\n%s", took, output)
	}
	if strings.Contains(output, "panic: test timed out") {
		t.Fatalf("the case held its package's cleanup to the child's %v deadline (%v) instead of reporting the wedged commit:\n%s", childDeadline, took, output)
	}
	if !strings.Contains(output, "--- FAIL: TestAWriteSurvivesItsIssueClosingAsItPublishes") {
		t.Fatalf("the child printed no --- FAIL line for the case in %v:\n%s", took, output)
	}
	if !strings.Contains(output, "never returned from its commit") {
		t.Fatalf("the child failed in %v for something other than the parked commit:\n%s", took, output)
	}
}

// goroutinesIn counts the goroutines whose stacks name every one of functions.
func goroutinesIn(functions ...string) int {
	buffer := make([]byte, 1<<24)
	count := 0
	for _, stack := range strings.Split(string(buffer[:runtime.Stack(buffer, true)]), "\n\n") {
		matches := true
		for _, function := range functions {
			matches = matches && strings.Contains(stack, function)
		}
		if matches {
			count++
		}
	}
	return count
}
