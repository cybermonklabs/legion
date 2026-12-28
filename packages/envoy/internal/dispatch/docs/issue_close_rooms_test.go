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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func writeIssueClosed(t *testing.T, database *store.Store, issueKey string, closed bool) {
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
}

func waitPastCloseMargin(t *testing.T, database *store.Store, issueKey string) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		select pg_sleep(greatest(0::double precision,
			$2::double precision - extract(epoch from clock_timestamp() - closed_at)::double precision))
		from issues where key = $1
	`, issueKey, (closeMargin + 50*time.Millisecond).Seconds()); err != nil {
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
	if closedFor := time.Duration(*micros) * time.Microsecond; closedFor <= closeMargin {
		t.Fatalf("the database's clock stands %s past issue %s's close, want more than the gate's close margin of %s",
			closedFor.Round(time.Millisecond), issueKey, closeMargin)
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
	alice = connectWithScope(t, serverA.URL, artifactID, "alice", "read-write", "before\n")
	typeOver(t, alice, "before", "reopened by alice")
	waitFor(t, roomWait(t), "alice's edit on the reopened issue to be stored", func() bool {
		return strings.Contains(storedMarkdown(t, database, artifactID), "reopened by alice")
	})
	bob = connectWithScope(t, serverB.URL, artifactID, "bob", "read-write", "reopened by alice\n")
	typeOver(t, bob, "reopened by alice", "reopened by bob")
	waitFor(t, roomWait(t), "bob's edit on the reopened issue to be stored", func() bool {
		return strings.Contains(storedMarkdown(t, database, artifactID), "reopened by bob")
	})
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
	storetest.WaitForLockWaiters(t, holder, 2)

	foldHistoryPastRoom(t, holder, artifactID, head)
	alicesRoom := taskA.srv.GetDoc(artifactID)
	if alicesRoom == nil {
		t.Fatal("task A's room closed before its append reached the store, so nothing here is tested")
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release the document's lock: %v", err)
	}

	requireEnds(t, alice, "closing the issue left alice's browser on task A connected")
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
	service, server := newTestServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	var failed atomic.Bool
	service.beforeFailedEviction = func(string) { failed.Store(true) }
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	alicesRoom := service.srv.GetDoc(artifactID)

	writeIssueClosedAgo(t, database, "DOC-1", closeMargin+30*time.Second)
	head := storedHead(t, database, artifactID)
	typeOver(t, alice, "before", "typed after the close")
	requireEnds(t, alice, "the gate refused alice's keystroke on the closed issue and left her browser connected")
	if moved := storedHead(t, database, artifactID); moved != head {
		t.Fatalf("the document moved from update %d to %d: the gate stored a browser's update on a closed issue", head, moved)
	}
	if failed.Load() {
		t.Fatal("the refusal failed the room rather than closing it for its issue")
	}
	waitForRoomGone(t, service, artifactID, "DOC-1", alicesRoom)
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

	writeIssueClosed(t, database, "DOC-1", true)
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

func parkRefusedAppendClose(service *Service) (parked chan struct{}, release chan struct{}) {
	parked, release = make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	service.beforeRefusedAppendClose = func(string) {
		if !first.CompareAndSwap(false, true) {
			return
		}
		close(parked)
		<-release
	}
	return parked, release
}

func awaitRefusedAppendCloseParked(t *testing.T, parked <-chan struct{}) {
	t.Helper()
	testwait.Receive(t, "the close the gate's refusal started to park", parked)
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

func requireRecordLastActor(t *testing.T, service *Service, artifactID string, actor model.Actor) {
	t.Helper()
	state := service.lockExistingState(artifactID)
	if state == nil {
		t.Fatalf("the service holds no record of %s's room, so it holds no latest edit source", artifactID)
	}
	lastActor := state.lastActor
	service.unlockState(artifactID, state)
	if lastActor == nil || *lastActor != actor {
		t.Fatalf("the record of %s's room holds %+v as its latest edit source, want %+v", artifactID, lastActor, actor)
	}
}

func recordRowEditSource(t *testing.T, service *Service, artifactID string, actor model.Actor) {
	t.Helper()
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin naming %s on the row: %v", actor.ID, err)
	}
	defer tx.Rollback(ctx)
	if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
		t.Fatalf("lock the document to name %s on the row: %v", actor.ID, err)
	}
	if err := recordLatestEditSource(ctx, tx, artifactID, &actor); err != nil {
		t.Fatalf("name %s on the row: %v", actor.ID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit %s as the row's latest edit source: %v", actor.ID, err)
	}
}

func TestAnIssuesCloseWritesNoPendingSettlementRowASettlementTookInsideItsSnapshot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	taskA, _ := newTestServiceInstance(t, database)
	seedServiceText(t, taskA, artifactID, "before")
	waitForLandedAppends(t, taskA, artifactID)
	if err := taskA.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("evict the room the seed loaded: %v", err)
	}
	alicesEdit := model.Actor{Kind: "user", ID: "alice"}
	taskA.recordActor(t, artifactID, alicesEdit)
	recordRowEditSource(t, taskA, artifactID, model.Actor{Kind: "user", ID: "seed"})
	requireRecordLastActor(t, taskA, artifactID, alicesEdit)
	requirePendingSettlementActor(t, taskA, artifactID, model.Actor{Kind: "user", ID: "seed"},
		"the seed's append, which leaves the row the close reads at its snapshot")

	taskB, _ := newTestServiceInstance(t, database)
	carolsEdit := model.Actor{Kind: "user", ID: "carol"}
	parked, release := parkCloseBetweenItsSnapshotReads(taskA, artifactID)
	handled := closeIssueOnItsOwnGoroutine(t, taskA, "DOC-1")
	awaitCloseParked(t, parked)

	writeIssueClosed(t, database, "DOC-1", false)
	settleTheDocumentNow(t, taskB, artifactID)
	requireNoPendingSettlement(t, taskB, artifactID, "the settlement on the other task, which took the row the close had read")
	writeThroughLedger(t, taskB, artifactID, carolsEdit, "Carol typed on the other task.\n", withoutVersion)
	requirePendingSettlementActor(t, taskB, artifactID, carolsEdit,
		"carol's write on the other task, the edit its settlement did not cover")
	requireRecordLastActor(t, taskA, artifactID, alicesEdit)

	close(release)
	awaitNotifiedClose(t, handled)
	requirePendingSettlementActor(t, taskA, artifactID, carolsEdit,
		"the close let go once a settlement on the other task had taken the row it read and the edit after it had written another")
	requireRecordClosed(t, taskA, artifactID)
	requireRecordLastActor(t, taskA, artifactID, alicesEdit)
}

func parkCloseBetweenItsSnapshotReads(service *Service, artifactID string) (parked chan struct{}, release chan struct{}) {
	parked, release = make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	service.betweenCloseSnapshotReads = func(room string) {
		if room != artifactID || !first.CompareAndSwap(false, true) {
			return
		}
		close(parked)
		<-release
	}
	return parked, release
}

func awaitCloseParked(t *testing.T, parked <-chan struct{}) {
	t.Helper()
	testwait.Receive(t, "the close to park between the two readings of its snapshot", parked)
}

func closeIssueOnItsOwnGoroutine(t *testing.T, service *Service, issueKey string) chan struct{} {
	t.Helper()
	writeIssueClosed(t, service.store, issueKey, true)
	handled := make(chan struct{})
	go func() {
		defer close(handled)
		service.issueOpenChanged(poolguard.WithTransactionTracking(context.Background()), issueKey)
	}()
	return handled
}

func pendingSettlementActor(t *testing.T, service *Service, artifactID string) *model.Actor {
	t.Helper()
	owed, named, err := readOwedSettlement(context.Background(), service.store.Pool, artifactID)
	if err != nil {
		t.Fatalf("read the pending settlement of %s: %v", artifactID, err)
	}
	if !owed {
		return nil
	}
	return named
}

func requirePendingSettlementActor(t *testing.T, service *Service, artifactID string, actor model.Actor, where string) {
	t.Helper()
	if named := pendingSettlementActor(t, service, artifactID); named == nil || *named != actor {
		t.Fatalf("%s: the pending-settlement row of %s names %+v as its latest editor, want %+v", where, artifactID, named, actor)
	}
}

func requireNoPendingSettlement(t *testing.T, service *Service, artifactID, where string) {
	t.Helper()
	owed, named, err := readOwedSettlement(context.Background(), service.store.Pool, artifactID)
	if err != nil {
		t.Fatalf("%s: read the pending settlement of %s: %v", where, artifactID, err)
	}
	if owed {
		t.Fatalf("%s: the document %s owes a settlement, on a row naming %+v as its latest editor, and it owes none",
			where, artifactID, named)
	}
}

func recordReadsClosed(service *Service, artifactID string) bool {
	state := service.lockExistingState(artifactID)
	if state == nil {
		return false
	}
	closed := state.closed
	service.unlockState(artifactID, state)
	return closed
}

func awaitNotifiedClose(t *testing.T, handled <-chan struct{}) {
	t.Helper()
	testwait.Receive(t, "the close handed to the issue-open lane to return", handled)
}

func settleTheDocumentNow(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	window := service.settle
	service.settle = 20 * time.Millisecond
	defer func() { service.settle = window }()
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load %s for its settlement: %v", artifactID, err)
	}
	service.SettleNow(artifactID)
	waitFor(t, roomWait(t), "the settlement of "+artifactID+" to take its pending-settlement row", func() bool {
		owed, _, err := readOwedSettlement(context.Background(), service.store.Pool, artifactID)
		if err != nil {
			t.Fatalf("read the pending settlement of %s: %v", artifactID, err)
		}
		return !owed
	})
}
