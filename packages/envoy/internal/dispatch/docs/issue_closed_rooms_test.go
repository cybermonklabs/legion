package docs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func writeIssueClosed(t *testing.T, database *store.Store, issueKey string, closed bool) {
	t.Helper()
	storeIssueClosed(t, database, issueKey, closed)
	signalIssueChange(t, database, issueKey)
}

func signalIssueChange(t *testing.T, database *store.Store, issueKey string) {
	t.Helper()
	signalFromAnotherProcess(t, database, roombus.Signal{Change: roombus.ChangeIssue, Issue: issueKey})
}

func storeIssueClosed(t *testing.T, database *store.Store, issueKey string, closed bool) {
	t.Helper()
	statement := `update issues set closed_at = null where key = $1`
	if closed {
		statement = `update issues set closed_at = now() where key = $1`
	}
	if _, err := database.Pool.Exec(context.Background(), statement, issueKey); err != nil {
		t.Fatalf("set issue %s closed=%t: %v", issueKey, closed, err)
	}
}

func writeIssueClosedAgo(t *testing.T, database *store.Store, issueKey string, closedAgo time.Duration) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(),
		`update issues set closed_at = now() - make_interval(secs => $2) where key = $1`, issueKey, closedAgo.Seconds()); err != nil {
		t.Fatalf("close issue %s %v ago: %v", issueKey, closedAgo, err)
	}
	signalIssueChange(t, database, issueKey)
}

func waitPastCloseMargin(t *testing.T, database *store.Store, issueKey string) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		select pg_sleep(greatest(0::double precision,
			$2::double precision - extract(epoch from clock_timestamp() - closed_at)::double precision))
		from issues where key = $1
	`, issueKey, (2*time.Second + 50*time.Millisecond).Seconds()); err != nil {
		t.Fatalf("wait out issue %s's close margin: %v", issueKey, err)
	}
	var micros *int64
	if err := database.Pool.QueryRow(ctx, `
		select (extract(epoch from clock_timestamp() - closed_at) * 1000000)::bigint from issues where key = $1
	`, issueKey).Scan(&micros); err != nil {
		t.Fatalf("read how long ago issue %s closed: %v", issueKey, err)
	}
	if micros == nil {
		t.Fatalf("issue %s is open, so no close margin applies and nothing waits it out", issueKey)
	}
	if closedFor := time.Duration(*micros) * time.Microsecond; closedFor <= 2*time.Second {
		t.Fatalf("the database's clock stands %s past issue %s's close, want more than two seconds",
			closedFor.Round(time.Millisecond), issueKey)
	}
}

func setIssueClosedHere(t *testing.T, service *Service, issueKey string, closed bool) {
	t.Helper()
	writeIssueClosed(t, service.store, issueKey, closed)
	service.issueOpenChanged(poolguard.WithTransactionTracking(context.Background()), issueKey)
}

func connectWithScope(t *testing.T, serverURL, artifactID, login, scope, text string) *docstest.Peer {
	t.Helper()
	return requireScopeAndText(t, connectPeer(t, serverURL, artifactID, login), login, scope, text)
}

func connectCurrentPage(t *testing.T, database *store.Store, serverURL, artifactID, login, scope, text string) *docstest.Peer {
	t.Helper()
	peer := docstest.Dial(t, currentPageURL(t, database, serverURL, artifactID),
		http.Header{"X-Dispatch-User": []string{login}}, artifactID, crdt.New())
	return requireScopeAndText(t, peer, login, scope, text)
}

func currentPageURL(t *testing.T, database *store.Store, serverURL, artifactID string) string {
	t.Helper()
	deletes, _, err := readDeletes(context.Background(), database.Pool, artifactID)
	if err != nil {
		t.Fatalf("read the count of deletes of %s: %v", artifactID, err)
	}
	return countedSocketURL(serverURL, artifactID, strconv.FormatInt(deletes, 10))
}

func requireScopeAndText(t *testing.T, peer *docstest.Peer, login, scope, text string) *docstest.Peer {
	t.Helper()
	granted, err := peer.AwaitAuthentication(t, strconv.Itoa(pmdoc.SchemaVersion()))
	if err != nil {
		t.Fatalf("authenticate %s's browser: %v", login, err)
	}
	if granted != scope {
		t.Fatalf("%s's browser was granted %q, want %q", login, granted, scope)
	}
	if err := peer.AwaitText(t, peerMarkdown, text); err != nil {
		t.Fatalf("%s's browser: %v", login, err)
	}
	return peer
}

func requireEnds(t *testing.T, peer *docstest.Peer, what string) {
	t.Helper()
	testwait.Receive(t, fmt.Sprintf("the room to close the browser's socket (%s)", what), peer.Ended)
}

func residentRoomMarkdown(t *testing.T, service *Service, artifactID string) string {
	t.Helper()
	live := service.srv.GetDoc(artifactID)
	if live == nil {
		return ""
	}
	tree, err := treeOf(live)
	if err != nil {
		t.Fatalf("read the room's document: %v", err)
	}
	markdown, err := renderTree(tree)
	if err != nil {
		t.Fatalf("render the room's document: %v", err)
	}
	return markdown
}

func requireKeystrokeDropped(t *testing.T, service *Service, peer *docstest.Peer, artifactID string, head int64) {
	t.Helper()
	for drained := false; !drained; {
		select {
		case <-peer.Answers:
		default:
			drained = true
		}
	}
	typeOver(t, peer, "before", "typed on a closed issue")
	if err := peer.AskForDocument(); err != nil {
		t.Fatalf("ask the room for its document: %v", err)
	}
	testwait.Receive(t, "the room to answer the request for its document", peer.Answers)
	if markdown := residentRoomMarkdown(t, service, artifactID); strings.Contains(markdown, "typed on a closed issue") {
		t.Fatalf("the room took a read-only browser's keystroke on the closed issue: it holds %q", markdown)
	}
	if moved := storedHead(t, service.store, artifactID); moved != head {
		t.Fatalf("the document moved from update %d to %d after the close: an update on a closed issue was stored", head, moved)
	}
}

func TestClosingAnIssueOnOneProcessClosesEveryProcessesRoomsAndReopeningMakesThemWritable(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	taskA, serverA := newTestServiceInstance(t, database)
	taskB, serverB := newTestServiceInstance(t, storetest.SecondProcess(t, database))
	seedServiceText(t, taskA, artifactID, "before")
	waitForLandedAppends(t, taskA, artifactID)
	runRoomSync(t, newRoomSync(taskA))
	runRoomSync(t, newRoomSync(taskB))

	alice := connectWithScope(t, serverA.URL, artifactID, "alice", "read-write", "before\n")
	bob := connectWithScope(t, serverB.URL, artifactID, "bob", "read-write", "before\n")

	roomA, roomB := taskA.srv.GetDoc(artifactID), taskB.srv.GetDoc(artifactID)
	writeIssueClosed(t, taskB.store, "DOC-1", true)
	requireEnds(t, alice, "closing the issue through task B left alice's browser on task A connected")
	requireEnds(t, bob, "closing the issue through task B left bob's browser on task B connected")
	waitForRoomGone(t, taskA, artifactID, "DOC-1", roomA)
	waitForRoomGone(t, taskB, artifactID, "DOC-1", roomB)
	alice = connectWithScope(t, serverA.URL, artifactID, "alice", "readonly", "before\n")
	bob = connectWithScope(t, serverB.URL, artifactID, "bob", "readonly", "before\n")
	closedHead := storedHead(t, database, artifactID)
	requireKeystrokeDropped(t, taskA, alice, artifactID, closedHead)
	requireKeystrokeDropped(t, taskB, bob, artifactID, closedHead)

	roomA, roomB = taskA.srv.GetDoc(artifactID), taskB.srv.GetDoc(artifactID)
	writeIssueClosed(t, taskA.store, "DOC-1", false)
	requireEnds(t, alice, "reopening the issue through task A left alice's read-only browser on task A connected")
	requireEnds(t, bob, "reopening the issue through task A left bob's read-only browser on task B connected")
	waitForRoomGone(t, taskA, artifactID, "DOC-1", roomA)
	waitForRoomGone(t, taskB, artifactID, "DOC-1", roomB)
	reading := testwait.ReadingContext(t)
	storedHolds := func(text string) func() (readOrError[string], bool) {
		return func() (readOrError[string], bool) {
			stored, err := readStoredMarkdown(t, reading, database, artifactID)
			return readOrError[string]{Read: stored, Err: err}, err == nil && strings.Contains(stored, text)
		}
	}
	alice = connectWithScope(t, serverA.URL, artifactID, "alice", "read-write", "before\n")
	typeOver(t, alice, "before", "reopened by alice")
	testwait.Until(t, "alice's edit on the reopened issue to be stored", storedHolds("reopened by alice"))
	bob = connectWithScope(t, serverB.URL, artifactID, "bob", "read-write", "reopened by alice\n")
	typeOver(t, bob, "reopened by alice", "reopened by bob")
	testwait.Until(t, "bob's edit on the reopened issue to be stored", storedHolds("reopened by bob"))
}

func TestAKeystrokeTakenBeforeTheIssueClosedIsStoredWhenItsAppendReachesTheGateAfter(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	taskA, appends := newGatedServiceInstance(t, database)
	serverA := newTestServer(t, taskA)
	taskB, _ := newTestServiceInstance(t, storetest.SecondProcess(t, database))
	seedServiceText(t, taskA, artifactID, "before")
	waitForLandedAppends(t, taskA, artifactID)
	runRoomSync(t, newRoomSync(taskA))
	runRoomSync(t, newRoomSync(taskB))
	alice := connectWithScope(t, serverA.URL, artifactID, "alice", "read-write", "before\n")
	waitForLandedAppends(t, taskA, artifactID)

	appends.hold()
	testcleanup.Add(t, appends.release)
	typeOver(t, alice, "before", "typed before the close")
	waitFor(t, roomWait(t), "task A's room to take alice's keystroke and its append to reach the held gate", func() bool {
		return appends.waiting.Load() > 0 &&
			strings.Contains(residentRoomMarkdown(t, taskA, artifactID), "typed before the close")
	})
	alicesRoom := taskA.srv.GetDoc(artifactID)
	if alicesRoom == nil {
		t.Fatalf("task A holds no room of %s after alice's keystroke reached it", artifactID)
	}
	writeIssueClosed(t, taskB.store, "DOC-1", true)
	requireEnds(t, alice, "closing the issue through task B left alice's browser on task A connected")
	if stored := storedMarkdown(t, database, artifactID); strings.Contains(stored, "typed before the close") {
		t.Fatalf("the close was meant to take effect while task A held alice's keystroke at the gate, but the store already holds %q", stored)
	}
	waitPastCloseMargin(t, database, "DOC-1")
	appends.release()
	waitForRoomGone(t, taskA, artifactID, "DOC-1", alicesRoom)
	if stored := storedMarkdown(t, database, artifactID); !strings.Contains(stored, "typed before the close") {
		t.Fatalf("the keystroke alice typed while the issue was open was dropped by its close: the store holds %q", stored)
	}
	connectWithScope(t, serverA.URL, artifactID, "alice", "readonly", "typed before the close\n")
}

func TestAKeystrokeTakenBeforeTheIssueClosedIsStoredWhenACompactionFoldedTheHistoryItsRoomHeld(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	taskA, serverA := newTestServiceInstance(t, database)
	taskB, _ := newTestServiceInstance(t, storetest.SecondProcess(t, database))
	seedServiceText(t, taskA, artifactID, "before")
	waitForLandedAppends(t, taskA, artifactID)
	runRoomSync(t, newRoomSync(taskA))
	var failed atomic.Bool
	taskA.beforeFailedEviction = func(string) { failed.Store(true) }
	alice := connectWithScope(t, serverA.URL, artifactID, "alice", "read-write", "before\n")
	head := storedHead(t, database, artifactID)

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the document's lock: %v", err)
	}
	defer holder.Rollback(ctx)
	if err := lockDocumentRoom(ctx, holder, artifactID); err != nil {
		t.Fatalf("hold the document's lock: %v", err)
	}
	typeOver(t, alice, "before", "typed before the close")
	storetest.WaitForLockWaiters(t, holder, 1)
	writeIssueClosed(t, taskB.store, "DOC-1", true)
	requireEnds(t, alice, "closing the issue left alice's browser on task A connected")

	foldHistoryPastRoom(t, holder, artifactID, head)
	alicesRoom := taskA.srv.GetDoc(artifactID)
	if alicesRoom == nil {
		t.Fatal("task A's room closed before its append reached the store, so nothing here is tested")
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release the document's lock: %v", err)
	}

	waitForRoomGone(t, taskA, artifactID, "DOC-1", alicesRoom)
	if stored := storedMarkdown(t, database, artifactID); !strings.Contains(stored, "typed before the close") {
		t.Fatalf("the keystroke alice typed while the issue was open was dropped: the store holds %q", stored)
	}
	if failed.Load() {
		t.Fatal("the keystroke's append failed task A's room")
	}
}

func foldHistoryPastRoom(t *testing.T, holder pgx.Tx, artifactID string, head int64) {
	t.Helper()
	ctx := context.Background()
	through := persistence.Version(head)
	stored, err := documentThrough(nil, artifactID, through, storedUpdates(ctx, holder, artifactID, through, nil), maxUpdateItems)
	if err != nil {
		t.Fatalf("read the stored document: %v", err)
	}
	before := stored.StateVector()
	written := stored.GetMap("written-by-task-b")
	stored.Transact(func(txn *crdt.Transaction) {
		written.Set(txn, "key", "value")
	})
	writtenAt := head + 1
	if _, err := holder.Exec(ctx, `insert into doc_updates (artifact_id, version, update, content_changed) values ($1, $2, $3, false)`,
		artifactID, writtenAt, crdt.EncodeStateAsUpdateV1(stored, before)); err != nil {
		t.Fatalf("write the document as task B: %v", err)
	}
	folding := persistence.Version(writtenAt)
	state, _, misread, err := fold(storedUpdates(ctx, holder, artifactID, folding, nil), maxUpdateItems)
	if err != nil {
		t.Fatalf("fold the document's history: %v", err)
	}
	if misread != nil {
		t.Fatalf("the folded history does not read back as the rows it folds, so a compaction would leave them: %v", misread)
	}
	if _, err := holder.Exec(ctx, `update doc_updates set update = $3 where artifact_id = $1 and version = $2`, artifactID, writtenAt, state); err != nil {
		t.Fatalf("fold the document's history into task B's write: %v", err)
	}
	if _, err := holder.Exec(ctx, `delete from doc_updates where artifact_id = $1 and version < $2`, artifactID, writtenAt); err != nil {
		t.Fatalf("delete the folded rows: %v", err)
	}
}

func TestABrowserAppendOnAClosedIssueIsRefusedWithoutItsNotification(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	deps := testServiceDeps(database)
	deps.Settle, deps.TestHooks = time.Hour, true
	service := newSeamService(t, deps)
	server := newTestServer(t, service)
	setRoomFaults(t, service, roombus.FaultSettings{
		RereadOff:    true,
		DropReceived: []roombus.Kind{roombus.KindRelay, roombus.KindSignal, roombus.KindQuery, roombus.KindOwner},
	})
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	var failed atomic.Bool
	service.beforeFailedEviction = func(string) { failed.Store(true) }
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	alicesRoom := service.srv.GetDoc(artifactID)
	runRoomSync(t, newRoomSync(service))
	readCounters := func() RoomCounters {
		t.Helper()
		counters, err := service.RoomCounters(artifactID)
		if err != nil {
			t.Fatalf("read the room counters: %v", err)
		}
		return counters
	}
	before := readCounters()
	requireUnnotifiedOpen := func() {
		t.Helper()
		state := service.lockExistingState(artifactID)
		if state == nil {
			t.Fatal("the room lost the open admission before the refused append")
		}
		open := !state.closed
		service.unlockState(artifactID, state)
		if !open {
			t.Fatal("the room learned the close before the browser's late append")
		}
	}
	requireUnnotifiedOpen()

	writeIssueClosed(t, database, "DOC-1", true)
	waitPastCloseMargin(t, database, "DOC-1")
	requireUnnotifiedOpen()
	requireRoomAnswers(t, alice, "with every wake and reread off the browser keeps its old admission")
	head := storedHead(t, database, artifactID)
	typeOver(t, alice, "before", "typed after the close")
	testwait.Until(t, "the room to close the late writer without storing its edit", func() (string, bool) {
		moved := storedHead(t, database, artifactID)
		if moved != head {
			t.Fatalf("the document moved from update %d to %d: the gate stored a browser's update on a closed issue; stored text %q", head, moved, storedMarkdown(t, database, artifactID))
		}
		select {
		case <-alice.Ended:
			return "the socket ended and the stored head stayed unchanged", true
		default:
			return "the socket remains open and the stored head is unchanged", false
		}
	})
	if moved := storedHead(t, database, artifactID); moved != head {
		t.Fatalf("the document moved from update %d to %d: the gate stored a browser's update on a closed issue", head, moved)
	}
	if failed.Load() {
		t.Fatal("the refusal failed the room rather than closing it for its issue")
	}
	waitForRoomGone(t, service, artifactID, "DOC-1", alicesRoom)
	after := readCounters()
	if after.NotifiedIssueCloses != before.NotifiedIssueCloses || after.RecheckedIssueCloses != before.RecheckedIssueCloses {
		t.Fatalf("an issue wake or reread reached the room: before=%+v after=%+v", before, after)
	}
	connectWithScope(t, server.URL, artifactID, "alice", "readonly", "before\n")
}

func TestAnIssueClosedWhileTheListenerWasDownClosesItsRoomsOnTheReconnect(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	hub := newListenerHub(service)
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
	startRoomSync(t, hub, newRoomSync(service))
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	room := service.srv.GetDoc(artifactID)

	storeIssueClosed(t, database, "DOC-1", true)
	close(up)
	requireEnds(t, alice, "the issue closed while the listener was down, and the reconnect left alice's browser connected")
	waitForRoomGone(t, service, artifactID, "DOC-1", room)
	connectWithScope(t, server.URL, artifactID, "alice", "readonly", "before\n")
}

func waitForRoomGone(t *testing.T, service *Service, artifactID, issueKey string, room *crdt.Doc) {
	t.Helper()
	if room == nil {
		t.Fatalf("no room of %s was resident to wait on", artifactID)
	}
	waitFor(t, roomWait(t), "the room of "+artifactID+", whose issue "+issueKey+" closed or reopened, to stop being resident", func() bool {
		return service.srv.GetDoc(artifactID) != room
	})
}

func requireRecordClosed(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	state := service.lockExistingState(artifactID)
	if state == nil {
		t.Fatalf("the service holds no record of %s's room, so no load of it read the issue", artifactID)
	}
	closed := state.closed
	service.unlockState(artifactID, state)
	if !closed {
		t.Fatalf("the record of %s's room reads its issue open: its load did not mark it closed, and the close below meets the record it would have met anyway", artifactID)
	}
}

func waitForRefusedAppendClose(t *testing.T, service *Service) {
	t.Helper()
	testwait.Returns(t, "the close the gate's refusal started to finish (the service's evictions to drain)", service.evictions.Wait)
}

func requireRoomAnswers(t *testing.T, peer *docstest.Peer, what string) {
	t.Helper()
	for drained := false; !drained; {
		select {
		case <-peer.Answers:
		default:
			drained = true
		}
	}
	if err := peer.AskForDocument(); err != nil {
		t.Fatalf("%s: ask the room for its document: %v", what, err)
	}
	select {
	case <-peer.Answers:
	case <-peer.Ended:
		t.Fatalf("%s: the browser's socket was closed", what)
	case <-testwait.Context(t).Done():
		t.Fatalf("%s: the room had not answered the request for its document by the test's deadline", what)
	}
}
