package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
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

const closeCutTestMargin = time.Hour

func newHeldAppendsService(t *testing.T, database *store.Store) (*Service, *httptest.Server) {
	t.Helper()
	return newHeldAppendsServiceWithCloseMargin(t, database, 0)
}

func newHeldAppendsServiceWithCloseMargin(t *testing.T, database *store.Store, margin time.Duration) (*Service, *httptest.Server) {
	t.Helper()
	service := New(Deps{
		Store:       database,
		Events:      events.NewBroker(),
		Identity:    headerIdentity(database),
		Origins:     testOrigins,
		Settle:      time.Hour,
		CloseMargin: margin,
		TestHooks:   true,
	})
	testcleanup.Add(t, func() {
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	return service, newTestServer(t, service)
}

func TestABatchStraddlingTheIssuesCloseStoresWhatTheRoomTookInTime(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newHeldAppendsServiceWithCloseMargin(t, database, closeCutTestMargin)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	var failed atomic.Bool
	service.beforeFailedEviction = func(string) { failed.Store(true) }
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	alicesRoom := service.srv.GetDoc(artifactID)
	head := storedHead(t, database, artifactID)

	queued := queueAKeystrokeEachSideOfTheClose(t, database, service, artifactID, "before", closeCutTestMargin, func(old, text string) { typeOver(t, alice, old, text) })
	if through, _, _ := service.roomBatchThrough(artifactID, queued[0], false); through != queued[1].seq {
		t.Fatalf("the batch of the first keystroke runs through position %d, not the second keystroke's %d: the two are not one run", through, queued[1].seq)
	}
	service.hooks.releaseFlushHold(artifactID)

	requireEnds(t, alice, "the gate refused the keystroke alice made after the close and left her browser connected")
	waitFor(t, roomWait(t), "the batch's admitted prefix to be stored", func() bool {
		return storedHead(t, database, artifactID) > head
	})
	if moved := storedHead(t, database, artifactID); moved != head+1 {
		t.Fatalf("the document moved from update %d to %d, want one stored update: the batch's admitted prefix", head, moved)
	}
	stored := storedMarkdown(t, database, artifactID)
	if !strings.Contains(stored, "typed in time") {
		t.Fatalf("the store reads %q, without the keystroke the room took while the issue was open: the batch was refused whole", stored)
	}
	if strings.Contains(stored, "typed after the close") {
		t.Fatalf("the store reads %q, holding the keystroke the room took after the close margin was out", stored)
	}
	if failed.Load() {
		t.Fatal("the refusal of the batch's rest failed the room rather than closing it for its issue")
	}
	waitForRoomGone(t, service, artifactID, "DOC-1", alicesRoom)
	connectWithScope(t, server.URL, artifactID, "alice", "readonly", stored)
}

func queueAKeystrokeEachSideOfTheClose(t *testing.T, database *store.Store, service *Service, artifactID, from string, margin time.Duration, keystroke func(old, text string)) []*queuedClass {
	t.Helper()
	if err := service.HoldRoomPersistenceUntilFlush(artifactID, time.Hour); err != nil {
		t.Fatalf("hold the room's appends: %v", err)
	}
	testcleanup.Add(t, func() { service.hooks.releaseFlushHold(artifactID) })
	queuedOnRoom := func(want int) []*queuedClass {
		var queued []*queuedClass
		waitFor(t, roomWait(t), fmt.Sprintf("%d keystroke(s) to be queued on the room", want), func() bool {
			if state := service.lockExistingState(artifactID); state != nil {
				queued = slices.Clone(state.updateClasses)
				service.unlockState(artifactID, state)
			}
			return len(queued) == want
		})
		return queued
	}
	firstBefore := time.Now()
	keystroke(from, "typed in time")
	queuedOnRoom(1)
	firstAfter := time.Now()
	secondBefore := time.Now()
	keystroke("typed in time", "typed after the close")
	queued := queuedOnRoom(2)
	secondAfter := time.Now()
	state := service.lockExistingState(artifactID)
	if state == nil {
		t.Fatal("the room keeps no state while its appends are held, so it queued its two keystrokes on none")
	}
	inTime, late := queued[0].observed, queued[1].observed
	inOrder := !inTime.IsZero() && !late.IsZero() && !inTime.After(late)
	inBrackets := !inTime.Before(firstBefore) && !inTime.After(firstAfter) &&
		!late.Before(secondBefore) && !late.After(secondAfter)
	early := late.Add(-time.Hour)
	if inOrder && inBrackets {
		queued[0].observed = early
	}
	service.unlockState(artifactID, state)
	if !inOrder {
		t.Fatalf("the room observed its two keystrokes at %v and %v, want both set and in order: the gate compares those times with the close", inTime, late)
	}
	if !inBrackets {
		t.Fatalf("the room observed its keystrokes at %v and %v, want within their send-to-queue intervals [%v, %v] and [%v, %v]",
			inTime, late, firstBefore, firstAfter, secondBefore, secondAfter)
	}
	if _, err := database.Pool.Exec(context.Background(), `update issues set closed_at = $2 where key = $1`, "DOC-1", early.Add(-margin/2)); err != nil {
		t.Fatalf("close issue DOC-1 half a close margin before the room observed its first keystroke: %v", err)
	}
	return queued
}

func requireStillQueuedAndUnstored(t *testing.T, service *Service, artifactID string, queued []*queuedClass) {
	t.Helper()
	for index, class := range queued {
		if class.stored.Load() {
			t.Fatalf("keystroke %d is marked stored by a transaction that stored nothing of the run: the room drops it from its queue though no row holds it", index+1)
		}
	}
	state := service.lockExistingState(artifactID)
	if state == nil {
		t.Fatal("the room keeps no state after the failed flush, so the keystrokes it queued are gone")
	}
	still := slices.Clone(state.updateClasses)
	service.unlockState(artifactID, state)
	if !slices.Equal(still, queued) {
		t.Fatalf("the room's queue holds %d classes after the failed flush, want the %d it read: none of them is dropped", len(still), len(queued))
	}
}

func TestAJoinedFlushTheCloseCutsFailsAndMarksNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newHeldAppendsServiceWithCloseMargin(t, database, closeCutTestMargin)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	head := storedHead(t, database, artifactID)

	queued := queueAKeystrokeEachSideOfTheClose(t, database, service, artifactID, "before", closeCutTestMargin, func(old, text string) { typeOver(t, alice, old, text) })

	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the flushing transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if err := lockDocumentRoom(joined, tx, artifactID); err != nil {
		t.Fatalf("lock the document: %v", err)
	}
	if err := ledger.flushThrough(joined, tx, artifactID, roomPoint{cursor: queued[1].cursor, seq: queued[1].seq}); !errors.Is(err, ErrIssueClosed) {
		t.Fatalf("the flush of a run the close cuts = %v, want ErrIssueClosed", err)
	}
	if flush := ledger.flushFor(artifactID); flush != nil && len(flush.classes) != 0 {
		t.Fatalf("the failed flush records %d classes at versions %v, want none: its transaction stores nothing of the run",
			len(flush.classes), flush.versions)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll the flushing transaction back: %v", err)
	}
	ledger.Discard()
	if moved := storedHead(t, database, artifactID); moved != head {
		t.Fatalf("the document moved from update %d to %d, want neither keystroke stored: the failed flush left a row behind", head, moved)
	}
	requireStillQueuedAndUnstored(t, service, artifactID, queued)
	service.hooks.releaseFlushHold(artifactID)

	requireEnds(t, alice, "the room's own call refused the keystroke alice made after the close and left her browser connected")
	if moved := storedHead(t, database, artifactID); moved != head+1 {
		t.Fatalf("the document stands at update %d after the room's own call, want %d: the keystroke it took in time", moved, head+1)
	}
	stored := storedMarkdown(t, database, artifactID)
	if !strings.Contains(stored, "typed in time") {
		t.Fatalf("the store reads %q, without the keystroke the room took while the issue was open", stored)
	}
	if strings.Contains(stored, "typed after the close") {
		t.Fatalf("the store reads %q, holding the keystroke the room took after the close margin was out", stored)
	}
}

func TestWritingIssueAskStatesOnARunTheCloseCutsStoresNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	serveTwoBuilds(t, database)
	artifactID := createDocument(t, database, "before")
	service, server := newHeldAppendsServiceWithCloseMargin(t, database, closeCutTestMargin)
	seedServiceText(t, service, artifactID, "Context\n\n"+regionBlock)
	settleCurrentGeneration(t, service, artifactID)
	region := blockAskOn(t, service, artifactID, "region")
	waitForLandedAppends(t, service, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", storedMarkdown(t, database, artifactID))
	head := storedHead(t, database, artifactID)

	queued := queueAKeystrokeEachSideOfTheClose(t, database, service, artifactID, "Context", closeCutTestMargin, func(old, text string) { typeOver(t, alice, old, text) })

	closer := model.Actor{Kind: "user", ID: "carol"}
	err := joinedWrite(service, func(ctx context.Context) error {
		tx, _ := txFromContext(ctx)
		if err := store.LockOwner(ctx, tx, store.IssueOwner("DOC-1")); err != nil {
			return fmt.Errorf("lock the issue: %w", err)
		}
		_, err := service.WriteIssueAskStates(ctx, "DOC-1", []model.Ask{withdrawnAsk(region, closer)}, closer, false)
		return err
	})
	if !errors.Is(err, ErrIssueClosed) {
		t.Fatalf("the ask-state write over a run the close cuts = %v, want ErrIssueClosed", err)
	}
	if moved := storedHead(t, database, artifactID); moved != head {
		t.Fatalf("the document moved from update %d to %d, want nothing stored: the failed write stored the run's admitted prefix, its own update, or both", head, moved)
	}
	if stored := storedMarkdown(t, database, artifactID); strings.Contains(stored, `state="resolved"`) || strings.Contains(stored, "typed in time") {
		t.Fatalf("the store reads %q, want the document as the write found it: a write over a run the close cuts stores nothing", stored)
	}
	requireStillQueuedAndUnstored(t, service, artifactID, queued)
	service.hooks.releaseFlushHold(artifactID)

	requireEnds(t, alice, "the room's own call refused the keystroke alice made after the close and left her browser connected")
	if moved := storedHead(t, database, artifactID); moved != head+1 {
		t.Fatalf("the document stands at update %d after the room's own call, want %d: the keystroke it took in time", moved, head+1)
	}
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

func roomResident(service *Service, artifactID string) bool {
	return slices.Contains(service.ResidentRooms(), artifactID)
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

func requireRecordOpen(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	state := service.lockExistingState(artifactID)
	if state == nil {
		t.Fatalf("the service holds no record of %s's room, so nothing here holds the issue's state", artifactID)
	}
	closed := state.closed
	service.unlockState(artifactID, state)
	if closed {
		t.Fatalf("the record of %s's room reads its issue closed, and the issue is open: the room takes no write of this service", artifactID)
	}
}

func TestAnIssuesCloseClosesARoomWhoseRecordAlreadyReadsItsIssueClosed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	alicesRoom := service.srv.GetDoc(artifactID)
	writeIssueClosed(t, database, "DOC-1", true)
	bob := connectWithScope(t, server.URL, artifactID, "bob", "readonly", "before\n")
	requireRecordClosed(t, service, artifactID)

	service.issueOpenChanged(poolguard.WithTransactionTracking(context.Background()), "DOC-1")
	waitForRoomGone(t, service, artifactID, "DOC-1", alicesRoom)
	requireEnds(t, alice, "the close of issue DOC-1 left alice's browser on the room of "+artifactID+" connected")
	requireEnds(t, bob, "the first wake left bob on the room that held alice's old admission")
	connectWithScope(t, server.URL, artifactID, "alice", "readonly", "before\n")
}

func TestTheAppendGateClosesARoomWhoseRecordAlreadyReadsItsIssueClosed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	var failed atomic.Bool
	service.beforeFailedEviction = func(string) { failed.Store(true) }
	if err := service.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("evict the room the seed loaded: %v", err)
	}
	if roomResident(service, artifactID) {
		t.Fatalf("the process still holds a room of %s before alice connects, so her connect loads none", artifactID)
	}

	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	if !roomResident(service, artifactID) {
		t.Fatalf("alice's browser loaded no room of %s, so her keystroke below is typed into none", artifactID)
	}
	alicesRoom := service.srv.GetDoc(artifactID)
	requireRecordOpen(t, service, artifactID)

	writeIssueClosed(t, database, "DOC-1", true)
	bob := connectWithScope(t, server.URL, artifactID, "bob", "readonly", "before\n")
	requireRecordClosed(t, service, artifactID)

	waitForLandedAppends(t, service, artifactID)
	head := storedHead(t, database, artifactID)
	writeIssueClosedAgo(t, database, "DOC-1", closeMargin+30*time.Second)

	typeOver(t, alice, "before", "typed after the close")
	requireEnds(t, alice, "the gate refused alice's keystroke on the room whose record reads its issue closed and left her browser connected")
	requireEnds(t, bob, "the gate's close of the room whose record reads its issue closed left bob's read-only browser connected")
	waitForRoomGone(t, service, artifactID, "DOC-1", alicesRoom)
	if moved := storedHead(t, database, artifactID); moved != head {
		t.Fatalf("the document moved from update %d to %d: the gate stored a browser's update on a closed issue", head, moved)
	}
	if failed.Load() {
		t.Fatal("the refusal failed the room rather than closing it for its issue")
	}
	connectWithScope(t, server.URL, artifactID, "alice", "readonly", "before\n")
}

func TestTheAppendGatesCloseStandsOverASocketAdmittedWhileItRan(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)

	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	if !roomResident(service, artifactID) {
		t.Fatalf("alice's browser loaded no room of %s, so her keystroke below is typed into none", artifactID)
	}
	alicesRoom := service.srv.GetDoc(artifactID)
	requireRecordOpen(t, service, artifactID)

	parked, release := parkSocketAfterItsIssueRead(service, artifactID)
	dialed := connectBrowserAsync(server.URL, artifactID, "bob")
	awaitSocketParked(t, parked)
	requireRecordOpen(t, service, artifactID)

	writeIssueClosedAgo(t, database, "DOC-1", closeMargin+30*time.Second)
	typeOver(t, alice, "before", "typed after the close")
	requireEnds(t, alice, "the gate refused alice's keystroke on the closed issue and left her browser connected")
	waitForRoomGone(t, service, artifactID, "DOC-1", alicesRoom)
	waitForRefusedAppendClose(t, service)
	requireRecordClosed(t, service, artifactID)

	close(release)
	bob := awaitConnectedBrowser(t, dialed, "bob")
	requireScopeAndText(t, bob, "bob", "readonly", "before\n")
	requireRecordClosed(t, service, artifactID)
	waitForLandedAppends(t, service, artifactID)
	requireKeystrokeDropped(t, service, bob, artifactID, storedHead(t, database, artifactID))
}

func parkSocketAfterItsIssueRead(service *Service, artifactID string) (parked chan struct{}, release chan struct{}) {
	parked, release = make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	service.afterSocketIssueRead = func(room string) {
		if room != artifactID || !first.CompareAndSwap(false, true) {
			return
		}
		close(parked)
		<-release
	}
	return parked, release
}

func awaitSocketParked(t *testing.T, parked <-chan struct{}) {
	t.Helper()
	testwait.Receive(t, "the socket's admission to park after its read of the issue", parked)
}

type dialedBrowser struct {
	peer *docspeer.Peer
	err  error
}

func connectBrowserAsync(serverURL, artifactID, login string) chan dialedBrowser {
	dialed := make(chan dialedBrowser, 1)
	go func() {
		peer, err := docspeer.DialContext(context.Background(), socketURL(serverURL, artifactID),
			http.Header{"X-Dispatch-User": []string{login}}, artifactID, crdt.New())
		dialed <- dialedBrowser{peer: peer, err: err}
	}()
	return dialed
}

func awaitConnectedBrowser(t *testing.T, dialed <-chan dialedBrowser, login string) *docstest.Peer {
	t.Helper()
	connected := testwait.Receive(t, login+"'s browser to connect", dialed)
	if connected.err != nil {
		t.Fatalf("connect %s's browser: %v", login, connected.err)
	}
	testcleanup.Add(t, connected.peer.Close)
	return &docstest.Peer{Peer: connected.peer}
}

func TestABurstOfRefusedKeystrokesClosesItsRoomOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, appends := newGatedServiceInstance(t, database)
	service.hooks = newTestHooks()
	server := newTestServer(t, service)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	var failed atomic.Bool
	service.beforeFailedEviction = func(string) { failed.Store(true) }
	var started atomic.Int64
	service.beforeRefusedAppendClose = func(string) { started.Add(1) }
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	waitForLandedAppends(t, service, artifactID)
	alicesRoom := service.srv.GetDoc(artifactID)
	if alicesRoom == nil {
		t.Fatalf("alice's browser loaded no room of %s, so her keystrokes below are typed into none", artifactID)
	}

	writeIssueClosedAgo(t, database, "DOC-1", closeMargin+30*time.Second)
	appends.hold()
	const keystrokes = 4
	typed := "before"
	for stroke := 1; stroke <= keystrokes; stroke++ {
		next := "keystroke " + strconv.Itoa(stroke)
		typeOver(t, alice, typed, next)
		typed = next
	}
	waitFor(t, roomWait(t), "the room to take all four of alice's keystrokes, the last of them "+strconv.Quote(typed), func() bool {
		return strings.Contains(residentRoomMarkdown(t, service, artifactID), typed)
	})
	appends.release()

	requireEnds(t, alice, "the gate refused alice's burst of keystrokes on the closed issue and left her browser connected")
	waitForRefusedAppendClose(t, service)
	if service.srv.GetDoc(artifactID) == alicesRoom {
		t.Fatalf("the close the refused keystrokes started left alice's room of %s resident", artifactID)
	}
	counters := requireRoomCounters(t, service, artifactID)
	if closes := counters.RoomCloses; closes != 1 {
		t.Fatalf("the service closed a room of %s %d times for a burst of %d refused keystrokes, want once", artifactID, closes, keystrokes)
	}
	if begun := started.Load(); begun != 1 {
		t.Fatalf("the refusals of a burst of %d keystrokes on %s started %d closes, want one", keystrokes, artifactID, begun)
	}
	if failed.Load() {
		t.Fatal("the refusals failed the room rather than closing it for its issue")
	}
}

func TestACloseForARefusedAppendLeavesTheRoomThatLoadedInBetweenAlone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	refused := service.instanceOf(service.srv.GetDoc(artifactID))
	if refused == nil {
		t.Fatalf("the service lists no instance for the room of %s alice is in", artifactID)
	}
	parked, release := parkRefusedAppendClose(service)

	writeIssueClosedAgo(t, database, "DOC-1", closeMargin+30*time.Second)
	typeOver(t, alice, "before", "typed after the close")
	awaitRefusedAppendCloseParked(t, parked)

	if err := service.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("evict the room whose append was refused: %v", err)
	}
	requireEnds(t, alice, "evicting the room alice typed into left her browser connected")
	bob := connectWithScope(t, server.URL, artifactID, "bob", "readonly", "before\n")
	if !roomResident(service, artifactID) {
		t.Fatalf("bob's browser loaded no room of %s, so the parked close has none to leave alone", artifactID)
	}
	reloaded := service.instanceOf(service.srv.GetDoc(artifactID))
	if reloaded == nil || reloaded == refused {
		t.Fatalf("the room of %s bob loaded holds the instance whose append was refused, so nothing here is tested", artifactID)
	}

	close(release)
	waitForRefusedAppendClose(t, service)
	if !roomResident(service, artifactID) {
		t.Fatalf("the close of the instance whose append was refused took the room of %s that loaded while it waited", artifactID)
	}
	if held := service.instanceOf(service.srv.GetDoc(artifactID)); held != reloaded {
		t.Fatalf("the room of %s holds an instance other than the one bob loaded: that close took his room", artifactID)
	}
	requireRoomAnswers(t, bob, "the close of the refused append's instance left bob on the room that loaded while it waited")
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

func TestACloseForARefusedAppendLeavesTheRecordOfTheRoomThatLoadedInBetweenAlone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	refused := service.instanceOf(service.srv.GetDoc(artifactID))
	if refused == nil {
		t.Fatalf("the service lists no instance for the room of %s alice is in", artifactID)
	}
	parked, release := parkRefusedAppendClose(service)

	writeIssueClosedAgo(t, database, "DOC-1", closeMargin+30*time.Second)
	typeOver(t, alice, "before", "typed after the close")
	awaitRefusedAppendCloseParked(t, parked)

	if err := service.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("evict the room whose append was refused: %v", err)
	}
	requireEnds(t, alice, "evicting the room alice typed into left her browser connected")
	writeIssueClosed(t, database, "DOC-1", false)
	bob := connectWithScope(t, server.URL, artifactID, "bob", "read-write", "before\n")
	if !roomResident(service, artifactID) {
		t.Fatalf("bob's browser loaded no room of %s, so the parked close has none to leave alone", artifactID)
	}
	reloaded := service.instanceOf(service.srv.GetDoc(artifactID))
	if reloaded == nil || reloaded == refused {
		t.Fatalf("the room of %s bob loaded holds the instance whose append was refused, so nothing here is tested", artifactID)
	}

	close(release)
	waitForRefusedAppendClose(t, service)
	if !roomResident(service, artifactID) {
		t.Fatalf("the close of the instance whose append was refused took the room of %s that loaded while it waited", artifactID)
	}
	if held := service.instanceOf(service.srv.GetDoc(artifactID)); held != reloaded {
		t.Fatalf("the room of %s holds an instance other than the one bob loaded: that close took his room", artifactID)
	}
	requireRecordOpen(t, service, artifactID)
	waitForLandedAppends(t, service, artifactID)
	head := storedHead(t, database, artifactID)
	typeOver(t, bob, "before", "typed into the room the close left alone")
	waitFor(t, roomWait(t), "bob's keystroke into the room the close left alone to be stored", func() bool {
		return storedHead(t, database, artifactID) > head
	})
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

func TestTheAppendGatesCloseMovesTheRecordsLatestEditSourceToThePendingSettlementRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	holdSettlements := holdSettlementsOnceArmed(t, service)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	if err := service.Evict(ctx, artifactID); err != nil {
		t.Fatalf("evict the room the seed loaded: %v", err)
	}

	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	waitForLandedAppends(t, service, artifactID)
	alicesRoom := service.srv.GetDoc(artifactID)
	editor := model.Actor{Kind: "user", ID: "alice", Proven: true}
	service.recordActor(t, artifactID, editor)
	recordRowEditSource(t, service, artifactID, model.Actor{Kind: "user", ID: "seed"})

	holdSettlements()
	writeIssueClosed(t, database, "DOC-1", true)
	bob := connectWithScope(t, server.URL, artifactID, "bob", "readonly", "before\n")
	requireRecordClosed(t, service, artifactID)
	requireRecordLastActor(t, service, artifactID, editor)
	owed, named, err := readOwedSettlement(ctx, service.store.Pool, artifactID)
	if err != nil {
		t.Fatalf("read the document's pending settlement before the close: %v", err)
	}
	if !owed {
		t.Fatalf("the document owes no settlement before the close, so its row is not the one a landed edit left behind")
	}
	if named != nil && *named == editor {
		t.Fatalf("the pending-settlement row already names %+v as the latest editor, so the close below is not what puts her there", editor)
	}

	bob.Close()
	waitFor(t, roomWait(t), "the record of the room to hold alice's browser alone", func() bool {
		return connectedBrowsers(service, artifactID) == 1
	})

	writeIssueClosedAgo(t, database, "DOC-1", closeMargin+30*time.Second)
	typeOver(t, alice, "before", "typed after the close")
	requireEnds(t, alice, "the gate refused alice's keystroke on the room whose record reads its issue closed and left her browser connected")
	waitForRoomGone(t, service, artifactID, "DOC-1", alicesRoom)
	waitForRefusedAppendClose(t, service)
	owed, named, err = readOwedSettlement(ctx, service.store.Pool, artifactID)
	if err != nil {
		t.Fatalf("read the document's pending settlement after the close: %v", err)
	}
	if !owed || named == nil || *named != editor {
		t.Fatalf("the pending-settlement row of %s names %+v as its latest editor (owed=%t), want %+v: the gate's close left the record's source behind",
			artifactID, named, owed, editor)
	}
}

func TestACloseForARefusedAppendLeavesThePendingSettlementRowTheRoomThatLoadedInBetweenWrote(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	holdSettlements := holdSettlementsOnceArmed(t, service)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	refused := service.instanceOf(service.srv.GetDoc(artifactID))
	if refused == nil {
		t.Fatalf("the service lists no instance for the room of %s alice is in", artifactID)
	}
	waitForLandedAppends(t, service, artifactID)
	head := storedHead(t, database, artifactID)
	alicesEdit := model.Actor{Kind: "user", ID: "alice", Proven: true}
	typeOver(t, alice, "before", "alice typed")
	waitFor(t, roomWait(t), "alice's keystroke on the open issue to be stored", func() bool {
		return storedHead(t, database, artifactID) > head
	})
	waitForLandedAppends(t, service, artifactID)
	requireRecordLastActor(t, service, artifactID, alicesEdit)
	requirePendingSettlementActor(t, service, artifactID, alicesEdit,
		"alice's keystroke landed on the open issue, before the close reads her off the record")
	parked, release := parkCloseAfterRoomClosed(service, artifactID)

	holdSettlements()
	writeIssueClosedAgo(t, database, "DOC-1", closeMargin+30*time.Second)
	typeOver(t, alice, "alice typed", "alice typed after the close")
	awaitRefusedAppendCloseParked(t, parked)
	requireEnds(t, alice, "the close the gate's refusal started closed the room and left alice's browser connected")
	if roomResident(service, artifactID) {
		t.Fatalf("a room of %s is resident while the close is parked after it closed the room, so bob loads no new instance", artifactID)
	}
	requireRecordClosed(t, service, artifactID)
	requireRecordLastActor(t, service, artifactID, alicesEdit)
	creditSeq := recordCreditSeq(t, service, artifactID)

	writeIssueClosed(t, database, "DOC-1", false)
	bob := connectWithScope(t, server.URL, artifactID, "bob", "read-write", "alice typed\n")
	reloaded := service.instanceOf(service.srv.GetDoc(artifactID))
	if reloaded == nil || reloaded == refused {
		t.Fatalf("the room of %s bob loaded holds the instance whose append was refused, so nothing here is tested", artifactID)
	}
	waitForLandedAppends(t, service, artifactID)
	waitFor(t, roomWait(t), "the record of the room that loaded while the close waited to hold bob's browser alone", func() bool {
		return connectedBrowsers(service, artifactID) == 1
	})
	bobsEdit := model.Actor{Kind: "user", ID: "bob", Proven: true}
	typeOver(t, bob, "alice typed", "bob typed while the close waited")
	waitFor(t, roomWait(t), "bob's keystroke to write him to the pending-settlement row of "+artifactID, func() bool {
		named := pendingSettlementActor(t, service, artifactID)
		return named != nil && *named == bobsEdit
	})
	requireRecordLastActor(t, service, artifactID, bobsEdit)
	requireRecordOpen(t, service, artifactID)

	handled := closeIssueBehindAParkedClose(t, service, "DOC-1", artifactID)
	waitFor(t, roomWait(t), "the second close to take bob off the record, which is its write of him to the row", func() bool {
		return recordLastActor(service, artifactID) == nil
	})
	requirePendingSettlementActor(t, service, artifactID, bobsEdit,
		"the second close wrote the source its record held, bob's, to the row")
	service.recordActor(t, artifactID, bobsEdit)
	if moved := recordCreditSeq(t, service, artifactID); moved == creditSeq {
		t.Fatalf("the record of %s still stands at credit sequence %d, the one the parked close read its source at: bob's keystroke and his recorded edit must move it, or the write below is refused by the record's flag alone",
			artifactID, moved)
	}

	close(release)
	waitForRefusedAppendClose(t, service)
	awaitNotifiedClose(t, handled)
	requirePendingSettlementActor(t, service, artifactID, bobsEdit,
		"the close let go once the room that loaded while it waited had written the row and the second close had marked the record closed again")
	requireRecordLastActor(t, service, artifactID, bobsEdit)
	requireRecordClosed(t, service, artifactID)
}

func TestACloseForARefusedAppendWritesNoPendingSettlementRowASettlementTookWhileItWaited(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	taskA, serverA := newTestServiceInstance(t, database)
	holdSettlements := holdSettlementsOnceArmed(t, taskA)
	seedServiceText(t, taskA, artifactID, "before")
	waitForLandedAppends(t, taskA, artifactID)
	alice := connectWithScope(t, serverA.URL, artifactID, "alice", "read-write", "before\n")
	waitForLandedAppends(t, taskA, artifactID)
	head := storedHead(t, database, artifactID)
	alicesEdit := model.Actor{Kind: "user", ID: "alice", Proven: true}
	typeOver(t, alice, "before", "alice typed")
	waitFor(t, roomWait(t), "alice's keystroke on the open issue to be stored", func() bool {
		return storedHead(t, database, artifactID) > head
	})
	waitForLandedAppends(t, taskA, artifactID)
	requireRecordLastActor(t, taskA, artifactID, alicesEdit)
	requirePendingSettlementActor(t, taskA, artifactID, alicesEdit,
		"alice's keystroke landed on the open issue, before the close reads her off the record")
	parked, release := parkCloseAfterRoomClosed(taskA, artifactID)

	holdSettlements()
	writeIssueClosedAgo(t, database, "DOC-1", closeMargin+30*time.Second)
	typeOver(t, alice, "alice typed", "alice typed after the close")
	awaitRefusedAppendCloseParked(t, parked)
	requireEnds(t, alice, "the close the gate's refusal started closed the room and left alice's browser connected")
	requireRecordClosed(t, taskA, artifactID)
	requireRecordLastActor(t, taskA, artifactID, alicesEdit)
	creditSeq := recordCreditSeq(t, taskA, artifactID)
	requirePendingSettlementActor(t, taskA, artifactID, alicesEdit,
		"the close parked with that row still to write")

	writeIssueClosed(t, database, "DOC-1", false)
	taskB, _ := newTestServiceInstance(t, database)
	settleTheDocumentNow(t, taskB, artifactID)
	requireRecordClosed(t, taskA, artifactID)
	requireRecordLastActor(t, taskA, artifactID, alicesEdit)
	if moved := recordCreditSeq(t, taskA, artifactID); moved != creditSeq {
		t.Fatalf("the record of %s stands at credit sequence %d, want %d, the one the close read its source at: the write below would be refused by the record rather than by the row",
			artifactID, moved, creditSeq)
	}

	close(release)
	waitForRefusedAppendClose(t, taskA)
	requireNoPendingSettlement(t, taskA, artifactID,
		"the close let go once the settlement on the other task had taken the row it read")
	requireRecordClosed(t, taskA, artifactID)
	requireRecordLastActor(t, taskA, artifactID, alicesEdit)
}

func TestACloseForARefusedAppendWritesNoPendingSettlementRowWhereItsSnapshotReadNone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	taskA, serverA := newTestServiceInstance(t, database)
	holdSettlements := holdSettlementsOnceArmed(t, taskA)
	seedServiceText(t, taskA, artifactID, "before")
	waitForLandedAppends(t, taskA, artifactID)
	alice := connectWithScope(t, serverA.URL, artifactID, "alice", "read-write", "before\n")
	waitForLandedAppends(t, taskA, artifactID)
	settleTheDocumentNow(t, taskA, artifactID)
	requireNoPendingSettlement(t, taskA, artifactID, "the settlement before the close")
	alicesEdit := model.Actor{Kind: "user", ID: "alice", Proven: true}
	taskA.recordActor(t, artifactID, alicesEdit)
	clearPendingSettlementRow(t, taskA, artifactID)
	requireNoPendingSettlement(t, taskA, artifactID, "the row alice's recorded edit wrote, deleted as the settlement before it left the document")
	head := storedHead(t, database, artifactID)
	parked, release := parkCloseAfterRoomClosed(taskA, artifactID)

	holdSettlements()
	writeIssueClosedAgo(t, database, "DOC-1", closeMargin+30*time.Second)
	typeOver(t, alice, "before", "alice typed after the close")
	awaitRefusedAppendCloseParked(t, parked)
	requireEnds(t, alice, "the close the gate's refusal started closed the room and left alice's browser connected")
	requireRecordClosed(t, taskA, artifactID)
	requireRecordLastActor(t, taskA, artifactID, alicesEdit)
	creditSeq := recordCreditSeq(t, taskA, artifactID)
	requireNoPendingSettlement(t, taskA, artifactID, "the close parked with the record's source still to write")
	if stored := storedHead(t, database, artifactID); stored != head {
		t.Fatalf("the stored head of %s is %d, want %d: the refused keystroke stored nothing, so the document stands where it stood when the close read no row",
			artifactID, stored, head)
	}

	writeIssueClosed(t, database, "DOC-1", false)
	taskB, _ := newTestServiceInstance(t, database)
	carolsEdit := model.Actor{Kind: "user", ID: "carol"}
	writeThroughLedger(t, taskB, artifactID, carolsEdit, "Carol typed on the other task.\n", withoutVersion)
	requirePendingSettlementActor(t, taskB, artifactID, carolsEdit,
		"carol's write on the other task, whose row the settlement below takes")
	settleTheDocumentNow(t, taskB, artifactID)
	requireNoPendingSettlement(t, taskB, artifactID, "the settlement of carol's write on the other task")
	if stored := storedHead(t, database, artifactID); stored <= head {
		t.Fatalf("the stored head of %s is %d, want more than %d: carol's write on the other task is what moves the document between the close's reading of the row and its write, and no reading of the row shows it",
			artifactID, stored, head)
	}
	requireRecordClosed(t, taskA, artifactID)
	requireRecordLastActor(t, taskA, artifactID, alicesEdit)
	if moved := recordCreditSeq(t, taskA, artifactID); moved != creditSeq {
		t.Fatalf("the record of %s stands at credit sequence %d, want %d, the one the close read its source at: the write below would be refused by the record rather than by its snapshot having read no row",
			artifactID, moved, creditSeq)
	}

	close(release)
	waitForRefusedAppendClose(t, taskA)
	requireNoPendingSettlement(t, taskA, artifactID,
		"the close let go once the other task had written and settled, leaving the row reading at the write exactly as the close read it: none")
	requireRecordClosed(t, taskA, artifactID)
	requireRecordLastActor(t, taskA, artifactID, alicesEdit)
}

func TestACloseForARefusedAppendWritesNoPendingSettlementRowWhereTheRecordsSourceAloneMoved(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	holdSettlements := holdSettlementsOnceArmed(t, service)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	waitForLandedAppends(t, service, artifactID)
	head := storedHead(t, database, artifactID)
	alicesEdit := model.Actor{Kind: "user", ID: "alice", Proven: true}
	typeOver(t, alice, "before", "alice typed")
	waitFor(t, roomWait(t), "alice's keystroke on the open issue to be stored", func() bool {
		return storedHead(t, database, artifactID) > head
	})
	waitForLandedAppends(t, service, artifactID)
	requireRecordLastActor(t, service, artifactID, alicesEdit)
	requirePendingSettlementActor(t, service, artifactID, alicesEdit,
		"alice's keystroke landed on the open issue, the last append to write the row")

	bobsEdit := model.Actor{Kind: "user", ID: "bob"}
	recordRowEditSource(t, service, artifactID, bobsEdit)
	requirePendingSettlementActor(t, service, artifactID, bobsEdit,
		"bob's committed write, which names him on the row and leaves the record alone")
	requireRecordLastActor(t, service, artifactID, alicesEdit)
	landed := storedHead(t, database, artifactID)
	parked, release := parkCloseAfterRoomClosed(service, artifactID)

	holdSettlements()
	writeIssueClosedAgo(t, database, "DOC-1", closeMargin+30*time.Second)
	typeOver(t, alice, "alice typed", "alice typed after the close")
	awaitRefusedAppendCloseParked(t, parked)
	requireEnds(t, alice, "the close the gate's refusal started closed the room and left alice's browser connected")
	requireRecordClosed(t, service, artifactID)
	requireRecordLastActor(t, service, artifactID, alicesEdit)
	requirePendingSettlementActor(t, service, artifactID, bobsEdit, "the close parked with that row still to write")
	if moved := storedHead(t, database, artifactID); moved != landed {
		t.Fatalf("the document moved from update %d to %d while the close waited: an append has written the row, and the write below would be refused by the row's own facts rather than by the credit sequence",
			landed, moved)
	}
	creditSeq := recordCreditSeq(t, service, artifactID)

	carolsEdit := model.Actor{Kind: "user", ID: "carol"}
	recordRoomEditSource(service, artifactID, carolsEdit)
	if moved := recordCreditSeq(t, service, artifactID); moved == creditSeq {
		t.Fatalf("the record of %s still stands at credit sequence %d, the one the parked close read its source at: carol's recorded edit must move it, or there is nothing here for the sequence to refuse",
			artifactID, moved)
	}

	close(release)
	waitForRefusedAppendClose(t, service)
	requirePendingSettlementActor(t, service, artifactID, bobsEdit,
		"the close let go once an edit the record took had moved it past the source that close read")
	requireRecordLastActor(t, service, artifactID, carolsEdit)
	requireRecordClosed(t, service, artifactID)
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

func recordRoomEditSource(service *Service, artifactID string, actor model.Actor) {
	state := service.lockState(artifactID)
	state.creditSeq.Add(1)
	state.lastActor = new(actor)
	state.unsettled = true
	service.unlockState(artifactID, state)
}

func clearPendingSettlementRow(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin clearing the pending settlement of %s: %v", artifactID, err)
	}
	defer tx.Rollback(ctx)
	if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
		t.Fatalf("lock the document to clear the pending settlement of %s: %v", artifactID, err)
	}
	if err := clearSettlementPending(ctx, tx, artifactID, nil); err != nil {
		t.Fatalf("clear the pending settlement of %s: %v", artifactID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the cleared pending settlement of %s: %v", artifactID, err)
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

func TestTheAppendGatesCloseWritesNoPendingSettlementRowASettlementTookInsideItsSnapshot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	taskA, serverA := newTestServiceInstance(t, database)
	holdSettlements := holdSettlementsOnceArmed(t, taskA)
	seedServiceText(t, taskA, artifactID, "before")
	waitForLandedAppends(t, taskA, artifactID)
	alice := connectWithScope(t, serverA.URL, artifactID, "alice", "read-write", "before\n")
	waitForLandedAppends(t, taskA, artifactID)
	head := storedHead(t, database, artifactID)
	alicesEdit := model.Actor{Kind: "user", ID: "alice", Proven: true}
	typeOver(t, alice, "before", "alice typed")
	waitFor(t, roomWait(t), "alice's keystroke on the open issue to be stored", func() bool {
		return storedHead(t, database, artifactID) > head
	})
	waitForLandedAppends(t, taskA, artifactID)
	requireRecordLastActor(t, taskA, artifactID, alicesEdit)
	requirePendingSettlementActor(t, taskA, artifactID, alicesEdit,
		"alice's keystroke landed on the open issue, the row the close reads at its snapshot")

	taskB, _ := newTestServiceInstance(t, database)
	carolsEdit := model.Actor{Kind: "user", ID: "carol"}
	parked, release := parkCloseBetweenItsSnapshotReads(taskA, artifactID)

	holdSettlements()
	writeIssueClosedAgo(t, database, "DOC-1", closeMargin+30*time.Second)
	typeOver(t, alice, "alice typed", "alice typed after the close")
	awaitCloseParked(t, parked)
	creditSeq := recordCreditSeq(t, taskA, artifactID)

	writeIssueClosed(t, database, "DOC-1", false)
	settleTheDocumentNow(t, taskB, artifactID)
	requireNoPendingSettlement(t, taskB, artifactID, "the settlement on the other task, which took the row the close had read")
	writeThroughLedger(t, taskB, artifactID, carolsEdit, "Carol typed on the other task.\n", withoutVersion)
	requirePendingSettlementActor(t, taskB, artifactID, carolsEdit,
		"carol's write on the other task, the edit its settlement did not cover")
	requireRecordLastActor(t, taskA, artifactID, alicesEdit)
	if moved := recordCreditSeq(t, taskA, artifactID); moved != creditSeq {
		t.Fatalf("the record of %s stands at credit sequence %d, want %d, the one the close reads its source at: the write below would be refused by the record rather than by the row",
			artifactID, moved, creditSeq)
	}

	close(release)
	requireEnds(t, alice, "the close the gate's refusal started left alice's browser connected")
	waitForRefusedAppendClose(t, taskA)
	requirePendingSettlementActor(t, taskA, artifactID, carolsEdit,
		"the close let go once a settlement on the other task had taken the row it read and the edit after it had written another")
	requireRecordClosed(t, taskA, artifactID)
	requireRecordLastActor(t, taskA, artifactID, alicesEdit)
}

func parkCloseAfterRoomClosed(service *Service, artifactID string) (parked chan struct{}, release chan struct{}) {
	parked, release = make(chan struct{}), make(chan struct{})
	counted := service.srv.afterClose
	var first atomic.Bool
	service.srv.afterClose = func(room string) {
		if counted != nil {
			counted(room)
		}
		if room != artifactID || !first.CompareAndSwap(false, true) {
			return
		}
		close(parked)
		<-release
	}
	return parked, release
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

func holdSettlementsOnceArmed(t *testing.T, service *Service) (arm func()) {
	t.Helper()
	var armed atomic.Bool
	release := make(chan struct{})
	testcleanup.Add(t, func() { close(release) })
	service.beforeSettleStart = func(string) {
		if armed.Load() {
			<-release
		}
	}
	return func() { armed.Store(true) }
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

func recordLastActor(service *Service, artifactID string) *model.Actor {
	state := service.lockExistingState(artifactID)
	if state == nil {
		return nil
	}
	lastActor := state.lastActor
	service.unlockState(artifactID, state)
	return lastActor
}

func recordCreditSeq(t *testing.T, service *Service, artifactID string) uint64 {
	t.Helper()
	state := service.lockExistingState(artifactID)
	if state == nil {
		t.Fatalf("the service holds no record of %s's room, so it stands at no credit sequence", artifactID)
	}
	creditSeq := state.creditSeq.Load()
	service.unlockState(artifactID, state)
	return creditSeq
}

func closeIssueBehindAParkedClose(t *testing.T, service *Service, issueKey, artifactID string) chan struct{} {
	t.Helper()
	writeIssueClosed(t, service.store, issueKey, true)
	handled := make(chan struct{})
	go func() {
		defer close(handled)
		service.issueOpenChanged(poolguard.WithTransactionTracking(context.Background()), issueKey)
	}()
	waitFor(t, roomWait(t), "the notified close of "+issueKey+" to mark the record of "+artifactID+" closed", func() bool {
		return recordReadsClosed(service, artifactID)
	})
	return handled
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

func notifyIssueAgain(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	before := requireRoomCounters(t, service, artifactID).NotifiedIssueCloses
	if _, err := service.store.Pool.Exec(context.Background(), `select pg_notify($1, $2)`, issueOpenChangedChannel, "DOC-1"); err != nil {
		t.Fatalf("repeat the issue wake: %v", err)
	}
	waitFor(t, roomWait(t), "the repeated issue wake to finish", func() bool {
		return requireRoomCounters(t, service, artifactID).NotifiedIssueCloses > before
	})
}

func requireSameIssueRoom(t *testing.T, service *Service, artifactID string, room *crdt.Doc, closes int64, peer *docstest.Peer) {
	t.Helper()
	if current := service.srv.GetDoc(artifactID); current != room {
		t.Fatalf("the wake replaced room %p with %p", room, current)
	}
	if counted := requireRoomCounters(t, service, artifactID).RoomCloses; counted != closes {
		t.Fatalf("the wake moved RoomCloses from %d to %d", closes, counted)
	}
	requireRoomAnswers(t, peer, "the wake keeps a browser whose admission is current")
}

func TestRepeatedIssueWakesKeepReconnectedReadOnlyAndWritableRooms(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newHeldAppendsService(t, database)
	holdRoomsResident(t, service)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	runRoomSync(t, newRoomSync(service))
	writeIssueClosed(t, database, "DOC-1", true)
	requireEnds(t, alice, "the first close must revoke writable admission")
	waitFor(t, roomWait(t), "the first issue wake to finish", func() bool {
		return requireRoomCounters(t, service, artifactID).NotifiedIssueCloses > 0
	})
	alice = connectWithScope(t, server.URL, artifactID, "alice", "readonly", "before\n")
	room := service.srv.GetDoc(artifactID)
	closes := requireRoomCounters(t, service, artifactID).RoomCloses
	notifyIssueAgain(t, service, artifactID)
	requireSameIssueRoom(t, service, artifactID, room, closes, alice)
	requireKeystrokeDropped(t, service, alice, artifactID, storedHead(t, database, artifactID))
	before := requireRoomCounters(t, service, artifactID).NotifiedIssueCloses
	writeIssueClosed(t, database, "DOC-1", false)
	requireEnds(t, alice, "the reopen must revoke read-only admission")
	waitFor(t, roomWait(t), "the reopen wake to finish", func() bool {
		return requireRoomCounters(t, service, artifactID).NotifiedIssueCloses > before
	})
	alice = connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	room = service.srv.GetDoc(artifactID)
	closes = requireRoomCounters(t, service, artifactID).RoomCloses
	notifyIssueAgain(t, service, artifactID)
	requireSameIssueRoom(t, service, artifactID, room, closes, alice)
	typeOver(t, alice, "before", "stored after the repeat")
	waitFor(t, roomWait(t), "the writable reconnect's edit to be stored", func() bool {
		return strings.Contains(storedMarkdown(t, database, artifactID), "stored after the repeat")
	})
}

func TestRepeatedIssueWakeDuringOldSocketTeardownKeepsTheNewRoom(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newHeldAppendsService(t, database)
	holdRoomsResident(t, service)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	parked, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	testcleanup.Add(t, letGo)
	var first atomic.Bool
	depart := service.srv.OnLastPeer
	service.srv.OnLastPeer = func(ctx context.Context, room string) {
		if room == artifactID && first.CompareAndSwap(false, true) {
			close(parked)
			<-release
		}
		depart(ctx, room)
	}
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	runRoomSync(t, newRoomSync(service))
	writeIssueClosed(t, database, "DOC-1", true)
	requireEnds(t, alice, "the close must end the first browser")
	testwait.Receive(t, "the first browser's teardown to stop before removal", parked)
	waitFor(t, roomWait(t), "the first wake to return during teardown", func() bool {
		return requireRoomCounters(t, service, artifactID).NotifiedIssueCloses > 0
	})
	bob := connectWithScope(t, server.URL, artifactID, "bob", "readonly", "before\n")
	if connectedBrowsers(service, artifactID) != 2 {
		t.Fatal("the first browser left the record before the repeat")
	}
	room := service.srv.GetDoc(artifactID)
	closes := requireRoomCounters(t, service, artifactID).RoomCloses
	notifyIssueAgain(t, service, artifactID)
	requireSameIssueRoom(t, service, artifactID, room, closes, bob)
	letGo()
}

func TestAnIssueWakeKeepsASettlementLoadedRoomWithoutBrowsers(t *testing.T) {
	t.Parallel()
	for _, closed := range []bool{true, false} {
		t.Run(fmt.Sprintf("closed=%t", closed), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "before")
			service, server := newHeldAppendsService(t, database)
			holdRoomsResident(t, service)
			seedServiceText(t, service, artifactID, "before")
			waitForLandedAppends(t, service, artifactID)
			if err := service.Evict(context.Background(), artifactID); err != nil {
				t.Fatalf("evict the seeded room: %v", err)
			}
			writeIssueClosed(t, database, "DOC-1", !closed)
			writeIssueClosed(t, database, "DOC-1", closed)
			parked, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			letGo := func() { once.Do(func() { close(release) }) }
			testcleanup.Add(t, letGo)
			var warmed atomic.Bool
			service.afterSettleWarm = func(room string) {
				if room == artifactID && warmed.CompareAndSwap(false, true) {
					close(parked)
					<-release
				}
			}
			state := service.lockState(artifactID)
			generation := state.roomGeneration
			service.unlockState(artifactID, state)
			settled := make(chan settleOutcome, 1)
			go func() {
				settled <- service.settleRoomWithin(withSettlementLoad(context.Background()), artifactID, generation, true)
			}()
			testwait.Receive(t, "the settlement to load the issue's room", parked)
			room := service.srv.GetDoc(artifactID)
			if room == nil || connectedBrowsers(service, artifactID) != 0 {
				t.Fatal("the settlement did not load a room without browsers")
			}
			if closed {
				requireRecordClosed(t, service, artifactID)
			} else {
				requireRecordOpen(t, service, artifactID)
			}
			owed, _, err := readOwedSettlement(context.Background(), database.Pool, artifactID)
			if err != nil || !owed {
				t.Fatalf("the settlement's pending row is absent before the wake: owed=%t, error=%v", owed, err)
			}
			closes := requireRoomCounters(t, service, artifactID).RoomCloses
			service.issueOpenChanged(context.Background(), "DOC-1")
			if service.srv.GetDoc(artifactID) != room || requireRoomCounters(t, service, artifactID).RoomCloses != closes {
				t.Fatal("the first wake closed the settlement room whose record already matched")
			}
			letGo()
			if outcome := testwait.Receive(t, "the pending settlement to finish", settled); outcome.err != nil {
				t.Fatalf("settle the room after the wake: %v", outcome.err)
			}
			requireNoPendingSettlement(t, service, artifactID, "the settlement after the first wake")
			scope := "read-write"
			if closed {
				scope = "readonly"
			}
			connectWithScope(t, server.URL, artifactID, "alice", scope, "before\n")
		})
	}
}

func TestCloseAndReopenBeforeEitherWakeKeepCurrentWritableAdmission(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newHeldAppendsService(t, database)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	room := service.srv.GetDoc(artifactID)
	closes := requireRoomCounters(t, service, artifactID).RoomCloses
	writeIssueClosed(t, database, "DOC-1", true)
	writeIssueClosed(t, database, "DOC-1", false)
	service.issueOpenChanged(context.Background(), "DOC-1")
	service.issueOpenChanged(context.Background(), "DOC-1")
	requireSameIssueRoom(t, service, artifactID, room, closes, alice)
	typeOver(t, alice, "before", "typed after both commits")
	waitFor(t, roomWait(t), "the surviving browser's edit to be stored", func() bool {
		return strings.Contains(storedMarkdown(t, database, artifactID), "typed after both commits")
	})
}

func TestCloseAndReopenBeforeEitherWakeRevokeTheInterveningReadOnlyAdmission(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newHeldAppendsService(t, database)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	writeIssueClosed(t, database, "DOC-1", true)
	bob := connectWithScope(t, server.URL, artifactID, "bob", "readonly", "before\n")
	writeIssueClosed(t, database, "DOC-1", false)
	carol := connectWithScope(t, server.URL, artifactID, "carol", "read-write", "before\n")
	requireRecordOpen(t, service, artifactID)
	service.issueOpenChanged(context.Background(), "DOC-1")
	for _, peer := range []*docstest.Peer{alice, bob, carol} {
		requireEnds(t, peer, "the first wake must revoke the intervening read-only admission")
	}
	for _, login := range []string{"alice", "bob", "carol"} {
		connectWithScope(t, server.URL, artifactID, login, "read-write", "before\n")
	}
}

func TestALateRefusedAppendKeepsANewerOpenAdmissionWritable(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newHeldAppendsService(t, database)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	waitForLandedAppends(t, service, artifactID)
	refusedRoom := service.srv.GetDoc(artifactID)
	head := storedHead(t, database, artifactID)
	closing, releaseClose := parkRefusedAppendClose(service)
	var closeOnce sync.Once
	letClose := func() { closeOnce.Do(func() { close(releaseClose) }) }
	testcleanup.Add(t, letClose)
	writeIssueClosedAgo(t, database, "DOC-1", closeMargin+30*time.Second)
	typeOver(t, alice, "before", "the refused edit")
	awaitRefusedAppendCloseParked(t, closing)
	writeIssueClosed(t, database, "DOC-1", false)
	parked, releaseSocket := parkSocketBeforeIssueRecord(service, artifactID)
	var socketOnce sync.Once
	letSocket := func() { socketOnce.Do(func() { close(releaseSocket) }) }
	testcleanup.Add(t, letSocket)
	dialed := connectBrowserAsync(server.URL, artifactID, "bob")
	awaitSocketParked(t, parked)
	service.issueOpenChanged(context.Background(), "DOC-1")
	service.issueOpenChanged(context.Background(), "DOC-1")
	letClose()
	waitForRefusedAppendClose(t, service)
	if service.srv.GetDoc(artifactID) == refusedRoom {
		t.Fatal("the refused append left its original room resident")
	}
	if storedHead(t, database, artifactID) != head || strings.Contains(storedMarkdown(t, database, artifactID), "the refused edit") {
		t.Fatal("the refused edit reached the store")
	}
	letSocket()
	bob := awaitConnectedBrowser(t, dialed, "bob")
	requireScopeAndText(t, bob, "bob", "read-write", "before\n")
	requireRecordOpen(t, service, artifactID)
	if strings.Contains(residentRoomMarkdown(t, service, artifactID), "the refused edit") {
		t.Fatal("the replacement room holds the refused edit")
	}
	typeOver(t, bob, "before", "stored after the refused edit")
	waitFor(t, roomWait(t), "the new open admission's edit to be stored", func() bool {
		return strings.Contains(storedMarkdown(t, database, artifactID), "stored after the refused edit")
	})
}

func TestAnOldCloseReadKeepsTheNewerOpenRoomAndItsSettlementTimer(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newHeldAppendsService(t, database)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	parked, release := parkCloseBetweenItsSnapshotReads(service, artifactID)
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	testcleanup.Add(t, letGo)
	handled := closeIssueOnItsOwnGoroutine(t, service, "DOC-1")
	awaitCloseParked(t, parked)
	writeIssueClosed(t, database, "DOC-1", false)
	bob := connectWithScope(t, server.URL, artifactID, "bob", "read-write", "before\n")
	service.scheduleSettle(artifactID)
	state := service.lockExistingState(artifactID)
	timer := state.settle
	armed := service.isSettleTimerArmed(timer)
	service.unlockState(artifactID, state)
	if !armed {
		t.Fatal("no settlement timer was armed before the old wake resumed")
	}
	room := service.srv.GetDoc(artifactID)
	closes := requireRoomCounters(t, service, artifactID).RoomCloses
	letGo()
	awaitNotifiedClose(t, handled)
	requireRecordOpen(t, service, artifactID)
	requireSameIssueRoom(t, service, artifactID, room, closes, alice)
	requireRoomAnswers(t, bob, "the old close read keeps the newer browser connected")
	state = service.lockExistingState(artifactID)
	stillArmed := state.settle == timer && service.isSettleTimerArmed(timer)
	service.unlockState(artifactID, state)
	if !stillArmed {
		t.Fatal("the stale close wake stopped or replaced the settlement timer")
	}
}

func parkSocketBeforeIssueRecord(service *Service, artifactID string) (parked chan struct{}, release chan struct{}) {
	parked, release = make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	service.beforeSocketIssueRecord = func(room string) {
		if room == artifactID && first.CompareAndSwap(false, true) {
			close(parked)
			<-release
		}
	}
	return parked, release
}

func TestAnIssueWakeDuringTheFirstSocketReadControlsItsAdmission(t *testing.T) {
	t.Parallel()
	for _, closed := range []bool{true, false} {
		t.Run(fmt.Sprintf("closed=%t", closed), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocuments(t, database, 1)[0]
			service, server := newHeldAppendsService(t, database)
			writeIssueClosed(t, database, "DOC-1", !closed)
			if state := service.lockExistingState(artifactID); state != nil {
				service.unlockState(artifactID, state)
				t.Fatal("a record existed before the first socket's issue read")
			}
			parked, release := parkSocketBeforeIssueRecord(service, artifactID)
			var once sync.Once
			letGo := func() { once.Do(func() { close(release) }) }
			testcleanup.Add(t, letGo)
			dialed := connectBrowserAsync(server.URL, artifactID, "alice")
			awaitSocketParked(t, parked)
			setIssueClosedHere(t, service, "DOC-1", closed)
			letGo()
			scope := "read-write"
			if closed {
				scope = "readonly"
			}
			requireScopeAndText(t, awaitConnectedBrowser(t, dialed, "alice"), "alice", scope, "Room cap probe.\n")
		})
	}
}

func TestAReopenDuringASocketReadOverridesItsOlderClosedRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newHeldAppendsService(t, database)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	writeIssueClosed(t, database, "DOC-1", true)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "readonly", "before\n")
	parked, release := parkSocketBeforeIssueRecord(service, artifactID)
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	testcleanup.Add(t, letGo)
	dialed := connectBrowserAsync(server.URL, artifactID, "bob")
	awaitSocketParked(t, parked)
	setIssueClosedHere(t, service, "DOC-1", false)
	requireEnds(t, alice, "the reopen must end the existing read-only browser")
	letGo()
	requireScopeAndText(t, awaitConnectedBrowser(t, dialed, "bob"), "bob", "read-write", "before\n")
}

func TestAnIssueWakeCancelsARegisteredSocketBeforeItJoinsEvenWhenCloseFails(t *testing.T) {
	t.Parallel()
	for _, closeFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("close-fails=%t", closeFails), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "before")
			service, server := newHeldAppendsService(t, database)
			seedServiceText(t, service, artifactID, "before")
			waitForLandedAppends(t, service, artifactID)
			holdRoomsResident(t, service)
			if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
				t.Fatalf("load the room that the wake closes: %v", err)
			}
			room := service.srv.GetDoc(artifactID)
			if room == nil {
				t.Fatal("the wake has no room to close")
			}
			parked, release := make(chan struct{}), make(chan struct{})
			causes := make(chan context.Context, 1)
			var first atomic.Bool
			var once sync.Once
			letGo := func() { once.Do(func() { close(release) }) }
			testcleanup.Add(t, letGo)
			authorize := service.srv.Authorize
			service.srv.Authorize = func(r *http.Request) (websocket.ConnectionConfig, bool) {
				config, ok := authorize(r)
				if ok && first.CompareAndSwap(false, true) {
					causes <- r.Context()
					close(parked)
					<-release
				}
				return config, ok
			}
			dialed := connectBrowserAsync(server.URL, artifactID, "alice")
			awaitSocketParked(t, parked)
			socket := testwait.Receive(t, "the registered socket's context", causes)
			writeIssueClosed(t, database, "DOC-1", true)
			wake := context.Background()
			if closeFails {
				ctx, cancel := context.WithCancel(wake)
				cancel()
				wake = ctx
			}
			service.setRoomIssueOpen(wake, artifactID, issueRead{open: false, at: time.Now()}, true)
			if left := service.srv.GetDoc(artifactID) == room; left != closeFails {
				t.Fatalf("the wake left its room resident=%t, want %t", left, closeFails)
			}
			select {
			case <-socket.Done():
			default:
				t.Fatal("the wake did not cancel the registered socket before it joined")
			}
			var ended interface{ CloseCode() (int, string) }
			if !errors.As(context.Cause(socket), &ended) {
				t.Fatalf("the admission ended without a reconnect close code: %v", context.Cause(socket))
			}
			if code, _ := ended.CloseCode(); code != contracts.DocumentAdmissionRevokedCloseCode {
				t.Fatalf("the admission ended with close code %d", code)
			}
			letGo()
			result := testwait.Receive(t, "the cancelled dial to return", dialed)
			if result.err == nil {
				testcleanup.Add(t, result.peer.Close)
				requireEnds(t, &docstest.Peer{Peer: result.peer}, "the cancelled pre-join socket must end")
			}
			connectWithScope(t, server.URL, artifactID, "alice", "readonly", "before\n")
		})
	}
}

func TestAnIssueWakeClosesAResidentRoomWithoutARecord(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocuments(t, database, 1)[0]
	service, _ := newHeldAppendsService(t, database)
	loading, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	letLoad := func() { once.Do(func() { close(release) }) }
	testcleanup.Add(t, letLoad)
	service.afterLoadDeletesVerified = func(room string) {
		if room == artifactID {
			close(loading)
			<-release
		}
	}
	loaded := make(chan error, 1)
	go func() { loaded <- service.warmLiveDocument(context.Background(), artifactID) }()
	testwait.Receive(t, "the room load to stop before recording its issue state", loading)
	if state := service.lockExistingState(artifactID); state != nil {
		service.unlockState(artifactID, state)
		t.Fatal("the loading room already has a record")
	}
	closing := make(chan struct{})
	var closeOnce sync.Once
	inject := service.srv.OnInject
	service.srv.OnInject = func(ctx context.Context, info websocket.InjectInfo) error {
		if info.Room == artifactID && isRoomClose(ctx) {
			closeOnce.Do(func() { close(closing) })
		}
		return inject(ctx, info)
	}
	handled := closeIssueOnItsOwnGoroutine(t, service, "DOC-1")
	select {
	case <-closing:
	case <-handled:
		t.Fatal("the wake returned without closing the room that had no record")
	case <-testwait.Context(t).Done():
		t.Fatal("the wake did not reach the room without a record")
	}
	letLoad()
	if err := testwait.Receive(t, "the room load to finish", loaded); err != nil {
		t.Fatalf("load the room before its close: %v", err)
	}
	awaitNotifiedClose(t, handled)
	if service.srv.GetDoc(artifactID) != nil {
		t.Fatal("the wake left the room without a record resident")
	}
}

func TestAListenerReconnectRevokesAnOldWritableAdmissionOnAnAlreadyClosedRecord(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newHeldAppendsService(t, database)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	writeIssueClosed(t, database, "DOC-1", true)
	bob := connectWithScope(t, server.URL, artifactID, "bob", "readonly", "before\n")
	requireRecordClosed(t, service, artifactID)
	runRoomSync(t, newRoomSync(service))
	requireEnds(t, alice, "the listener reconnect must revoke the old writable browser")
	requireEnds(t, bob, "the listener reconnect closes the room holding the old admission")
	connectWithScope(t, server.URL, artifactID, "alice", "readonly", "before\n")
}

type queuedUpdate struct {
	class          *queuedClass
	update         []byte
	seq            uint64
	contentChanged bool
	durable        bool
}

func copyQueuesLocked(state *roomState) (queued []queuedUpdate, parked []parkedBytes) {
	for _, class := range state.updateClasses {
		queued = append(queued, queuedUpdate{
			class: class, update: bytes.Clone(class.update), seq: class.seq,
			contentChanged: class.contentChanged, durable: class.durable,
		})
	}
	parked = slices.Clone(state.parked)
	for i := range parked {
		parked[i].update = bytes.Clone(parked[i].update)
	}
	return queued, parked
}

func TestARepeatedIssueWakeKeepsClosedIssueCreditAndPendingBytes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newHeldAppendsServiceWithCloseMargin(t, database, time.Hour)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	service.recordActor(t, artifactID, model.Actor{Kind: "user", ID: "alice", Proven: true})
	setIssueClosedHere(t, service, "DOC-1", true)
	requireEnds(t, alice, "the first wake must end the writable browser")
	bob := connectWithScope(t, server.URL, artifactID, "bob", "readonly", "before\n")
	room := service.srv.GetDoc(artifactID)
	if err := service.HoldRoomPersistenceUntilFlush(artifactID, time.Hour); err != nil {
		t.Fatalf("hold the pending update before the repeat: %v", err)
	}
	testcleanup.Add(t, func() { service.hooks.releaseFlushHold(artifactID) })
	pendingValues := room.GetMap("repeat-pending")
	room.Transact(func(txn *crdt.Transaction) { pendingValues.Set(txn, "key", "value") })
	other := crdt.New(crdt.WithClientID(811))
	text := other.GetText("pending-repeat")
	other.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, "base", nil) })
	base := other.StateVector()
	other.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 4, " later", nil) })
	if err := crdt.ApplyUpdateV1(room, crdt.EncodeStateAsUpdateV1(other, base), nil); err != nil {
		t.Fatalf("apply the update whose predecessor is absent: %v", err)
	}
	beforePending := room.PendingStats()
	if beforePending.Items+beforePending.Guarded == 0 {
		t.Fatal("the room holds no pending bytes before the repeat")
	}
	state := service.lockExistingState(artifactID)
	var beforeActor *model.Actor
	if state.lastActor != nil {
		beforeActor = new(*state.lastActor)
	}
	beforeSeq := state.creditSeq.Load()
	beforeTimer := state.settle
	beforeArmed := service.isSettleTimerArmed(beforeTimer)
	beforeQueued, beforeParked := copyQueuesLocked(state)
	service.unlockState(artifactID, state)
	if len(beforeQueued) == 0 {
		t.Fatal("the room queued no pending update before the repeat")
	}
	if len(beforeParked) == 0 {
		t.Fatal("the room queued no parked update before the repeat")
	}
	if !beforeArmed {
		t.Fatal("no settlement timer was armed before the repeat")
	}
	beforeRow, err := readSettlementRowFacts(context.Background(), database.Pool, artifactID)
	if err != nil || !beforeRow.present {
		t.Fatalf("read the credit owed on the closed issue: %+v, %v", beforeRow, err)
	}
	closes := requireRoomCounters(t, service, artifactID).RoomCloses
	service.issueOpenChanged(context.Background(), "DOC-1")
	afterRow, err := readSettlementRowFacts(context.Background(), database.Pool, artifactID)
	if err != nil || !reflect.DeepEqual(beforeRow, afterRow) {
		t.Fatalf("the repeat changed the pending settlement row: before=%+v, after=%+v, error=%v", beforeRow, afterRow, err)
	}
	state = service.lockExistingState(artifactID)
	sameCredit := reflect.DeepEqual(state.lastActor, beforeActor) && state.creditSeq.Load() == beforeSeq
	afterQueued, afterParked := copyQueuesLocked(state)
	sameQueues := reflect.DeepEqual(beforeQueued, afterQueued) && reflect.DeepEqual(beforeParked, afterParked)
	sameTimer := state.settle == beforeTimer && service.isSettleTimerArmed(beforeTimer)
	service.unlockState(artifactID, state)
	if !sameCredit || !sameQueues || !sameTimer || !reflect.DeepEqual(beforePending, room.PendingStats()) {
		t.Fatal("the repeat changed the latest edit source, the pending and parked updates, or the armed settlement timer")
	}
	if service.srv.GetDoc(artifactID) != room || requireRoomCounters(t, service, artifactID).RoomCloses != closes {
		t.Fatal("the repeat closed the room holding pending updates")
	}
	select {
	case <-bob.Ended:
		t.Fatal("the repeat ended the correctly admitted browser")
	default:
	}
	writeIssueClosed(t, database, "DOC-1", false)
	service.hooks.releaseFlushHold(artifactID)
	waitForLandedAppends(t, service, artifactID)
	service.handOffParked(artifactID)
	testwait.Returns(t, "the unchanged parked updates to become durable", service.parkedAppends.Wait)
	requireRoomAnswers(t, bob, "the browser remains connected once its pending updates are stored")
}

func TestIssueWakesRevokeSessionsAndReadOnlyCallersAdmittedUnderTheOtherIssueState(t *testing.T) {
	t.Parallel()
	for _, caller := range []SocketCaller{
		{Actor: tokenSession()},
		{Actor: PersonCaller("carol").Actor, ReadOnly: true},
	} {
		t.Run(caller.Actor.Kind, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "before")
			service, ordinary := newHeldAppendsService(t, database)
			seedServiceText(t, service, artifactID, "before")
			waitForLandedAppends(t, service, artifactID)
			server := handedCallerServer(t, service, caller)
			peer := connectWithScope(t, server.URL, artifactID, "alice", "readonly", "before\n")
			writeIssueClosed(t, database, "DOC-1", true)
			bob := connectWithScope(t, ordinary.URL, artifactID, "bob", "readonly", "before\n")
			requireRecordClosed(t, service, artifactID)
			service.issueOpenChanged(context.Background(), "DOC-1")
			requireEnds(t, peer, "the close must revoke every socket admitted under the open issue")
			requireEnds(t, bob, "the first wake closes the room holding the old-state caller")
			peer = connectWithScope(t, server.URL, artifactID, "alice", "readonly", "before\n")
			room := service.srv.GetDoc(artifactID)
			closes := requireRoomCounters(t, service, artifactID).RoomCloses
			service.issueOpenChanged(context.Background(), "DOC-1")
			requireSameIssueRoom(t, service, artifactID, room, closes, peer)
			setIssueClosedHere(t, service, "DOC-1", false)
			requireEnds(t, peer, "the reopen must revoke every socket admitted under the closed issue")
			connectWithScope(t, server.URL, artifactID, "alice", "readonly", "before\n")
		})
	}
}

func TestAFailedRoomHandoverRereadsTheIssueOnEachHeldSuccessor(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocuments(t, database, 1)[0]
	service, _ := newHeldAppendsService(t, database)
	ended := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		service.ServeHTTP(w, r)
		ended <- struct{}{}
	}))
	testcleanup.Add(t, server.Close)
	parked, release := parkSocketAfterItsIssueRead(service, artifactID)
	var firstRelease sync.Once
	letFirst := func() { firstRelease.Do(func() { close(release) }) }
	testcleanup.Add(t, letFirst)
	secondRead, releaseSecond := make(chan struct{}), make(chan struct{})
	var secondRelease sync.Once
	letSecond := func() { secondRelease.Do(func() { close(releaseSecond) }) }
	testcleanup.Add(t, letSecond)
	var reads atomic.Int32
	service.beforeSocketIssueRecord = func(room string) {
		if room == artifactID && reads.Add(1) == 2 {
			close(secondRead)
			<-releaseSecond
		}
	}
	dialed := connectBrowserAsync(server.URL, artifactID, "alice")
	awaitSocketParked(t, parked)
	first := service.lockExistingState(artifactID)
	service.unlockState(artifactID, first)
	service.failRoom(artifactID, errors.New("the admission's first room failed"))
	testwait.Returns(t, "the first failed record to hand over", service.evictions.Wait)
	writeIssueClosed(t, database, "DOC-1", true)
	letFirst()
	testwait.Receive(t, "the admission to reread after holding its successor", secondRead)
	second := service.lockExistingState(artifactID)
	secondHeldAtRead := second.admitting
	service.unlockState(artifactID, second)
	if first == second || secondHeldAtRead != 1 {
		t.Fatal("the admission did not hold a new record before its second read")
	}
	service.failRoom(artifactID, errors.New("the admission's second room failed"))
	testwait.Returns(t, "the second failed record to hand over", service.evictions.Wait)
	writeIssueClosed(t, database, "DOC-1", false)
	letSecond()
	alice := awaitConnectedBrowser(t, dialed, "alice")
	requireScopeAndText(t, alice, "alice", "read-write", "Room cap probe.\n")
	if reads.Load() != 3 {
		t.Fatalf("the admission read the issue %d times across two handovers, want three", reads.Load())
	}
	first.mu.Lock()
	firstHeld := first.admitting
	first.mu.Unlock()
	second.mu.Lock()
	secondHeld := second.admitting
	second.mu.Unlock()
	if firstHeld != 1 || secondHeld != 1 {
		t.Fatalf("the live socket lost its old record holds: first=%d second=%d", firstHeld, secondHeld)
	}
	alice.Close()
	testwait.Receive(t, "the socket handler to release every admission hold", ended)
	first.mu.Lock()
	firstHeld = first.admitting
	first.mu.Unlock()
	second.mu.Lock()
	secondHeld = second.admitting
	second.mu.Unlock()
	if firstHeld != 0 || secondHeld != 0 {
		t.Fatalf("the closed socket retained record holds: first=%d second=%d", firstHeld, secondHeld)
	}
	if current := service.lockExistingState(artifactID); current != nil {
		held := current.admitting
		service.unlockState(artifactID, current)
		if held != 0 {
			t.Fatalf("the closed socket retained %d holds on the current record", held)
		}
	}
}

func TestAnAdmissionReadFailureReleasesItsRecord(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, _ := newHeldAppendsService(t, database)
	const missing = "00000000-0000-0000-0000-000000000001"
	request := httptest.NewRequest(http.MethodGet, "/ws/doc/"+missing, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	answer := httptest.NewRecorder()
	service.ServeHTTP(answer, request)
	if answer.Code != http.StatusNotFound {
		t.Fatalf("a missing document answered %d, want 404", answer.Code)
	}
	if state := service.lockExistingState(missing); state != nil {
		service.unlockState(missing, state)
		t.Fatal("the failed issue read retained its admission record")
	}
	if count := service.connections.Load(); count != 0 {
		t.Fatalf("the failed admission retained %d connections", count)
	}
}

func TestAnIssueStateChangeClosesAResidentRoomWithoutBrowsers(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, _ := newHeldAppendsService(t, database)
	holdRoomsResident(t, service)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room without a browser: %v", err)
	}
	room := service.srv.GetDoc(artifactID)
	if room == nil || connectedBrowsers(service, artifactID) != 0 {
		t.Fatal("the issue has no resident room without browsers")
	}
	setIssueClosedHere(t, service, "DOC-1", true)
	if service.srv.GetDoc(artifactID) == room {
		t.Fatal("the issue's state changed but its empty room stayed resident")
	}
}

func TestARefusedAppendWithoutAnInstanceAlwaysClosesItsNamedRoom(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newHeldAppendsService(t, database)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	writeIssueClosed(t, database, "DOC-1", true)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "readonly", "before\n")
	room := service.srv.GetDoc(artifactID)
	requireRecordClosed(t, service, artifactID)
	service.refuseClosedIssueAppend(artifactID, nil, time.Now())
	waitForRefusedAppendClose(t, service)
	requireEnds(t, alice, "the unknown-instance refusal must close the room by name")
	if service.srv.GetDoc(artifactID) == room {
		t.Fatal("the unknown-instance refusal left its named room resident")
	}
}

func TestRepeatedIssueWakeAndRecheckLeaveOpenRoomCreditInTheStore(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocuments(t, database, 1)[0]
	service, server := newHeldAppendsService(t, database)
	holdRoomsResident(t, service)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "Room cap probe.\n")
	requireRecordOpen(t, service, artifactID)
	if actor := recordLastActor(service, artifactID); actor != nil {
		t.Fatalf("the browser's admission recorded an editor before the other process wrote: %+v", actor)
	}
	otherEditor := model.Actor{Kind: "user", ID: "bob"}
	recordRowEditSource(t, service, artifactID, otherEditor)
	requirePendingSettlementActor(t, service, artifactID, otherEditor, "the other process's edit after the browser connected")
	beforeRow, err := readSettlementRowFacts(context.Background(), database.Pool, artifactID)
	if err != nil {
		t.Fatalf("read the other process's pending credit before the wake: %v", err)
	}
	room := service.srv.GetDoc(artifactID)
	closes := requireRoomCounters(t, service, artifactID).RoomCloses
	for _, step := range []struct {
		name string
		run  func()
	}{
		{"the repeated wake", func() { service.issueOpenChanged(context.Background(), "DOC-1") }},
		{"the listener reconnect recheck", func() { service.recheckResidentIssues(context.Background()) }},
	} {
		step.run()
		if actor := recordLastActor(service, artifactID); actor != nil {
			t.Fatalf("%s copied the other process's credit into the open room: %+v", step.name, actor)
		}
		afterRow, err := readSettlementRowFacts(context.Background(), database.Pool, artifactID)
		if err != nil || !reflect.DeepEqual(beforeRow, afterRow) {
			t.Fatalf("%s changed the stored credit: before=%+v, after=%+v, error=%v", step.name, beforeRow, afterRow, err)
		}
		requireRecordOpen(t, service, artifactID)
		requireSameIssueRoom(t, service, artifactID, room, closes, alice)
	}
}

func TestACloseWakeThatKeepsTheRoomLeavesNewerStoredCredit(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocuments(t, database, 1)[0]
	service, server := newHeldAppendsService(t, database)
	holdRoomsResident(t, service)
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room before recording its editor: %v", err)
	}
	room := service.srv.GetDoc(artifactID)
	if room == nil || connectedBrowsers(service, artifactID) != 0 {
		t.Fatal("the credit setup requires a resident room with no browser")
	}
	recordEditor := model.Actor{Kind: "user", ID: "alice"}
	rowEditor := model.Actor{Kind: "user", ID: "bob"}
	recordRoomEditSource(service, artifactID, recordEditor)
	recordRowEditSource(t, service, artifactID, rowEditor)
	requireRecordLastActor(t, service, artifactID, recordEditor)
	requirePendingSettlementActor(t, service, artifactID, rowEditor, "the other process's credit before the close")
	writeIssueClosed(t, database, "DOC-1", true)
	carol := connectWithScope(t, server.URL, artifactID, "carol", "readonly", "Room cap probe.\n")
	requireRecordClosed(t, service, artifactID)
	requireRecordLastActor(t, service, artifactID, recordEditor)
	requirePendingSettlementActor(t, service, artifactID, rowEditor, "the read-only admission before the first wake")
	beforeRow, err := readSettlementRowFacts(context.Background(), database.Pool, artifactID)
	if err != nil {
		t.Fatalf("read the other process's pending credit before the first wake: %v", err)
	}
	closes := requireRoomCounters(t, service, artifactID).RoomCloses
	for _, step := range []struct {
		name string
		run  func()
	}{
		{"the first close wake that keeps the room open", func() { service.issueOpenChanged(context.Background(), "DOC-1") }},
		{"the repeated close wake", func() { service.issueOpenChanged(context.Background(), "DOC-1") }},
		{"the listener reconnect recheck", func() { service.recheckResidentIssues(context.Background()) }},
	} {
		step.run()
		afterRow, err := readSettlementRowFacts(context.Background(), database.Pool, artifactID)
		if err != nil || !reflect.DeepEqual(beforeRow, afterRow) {
			t.Fatalf("%s changed the newer stored credit: before=%+v, after=%+v, error=%v", step.name, beforeRow, afterRow, err)
		}
		requireRecordLastActor(t, service, artifactID, recordEditor)
		requireRecordClosed(t, service, artifactID)
		requireSameIssueRoom(t, service, artifactID, room, closes, carol)
	}
}

func TestARoomLoadDuringASocketsIssueReadReadsTheIssueItself(t *testing.T) {
	t.Parallel()
	for _, earlierSocket := range []bool{false, true} {
		t.Run(fmt.Sprintf("earlierSocket=%t", earlierSocket), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocuments(t, database, 1)[0]
			service, server := newHeldAppendsService(t, database)
			var alice *docstest.Peer
			if earlierSocket {
				alice = connectWithScope(t, server.URL, artifactID, "alice", "read-write", "Room cap probe.\n")
			} else {
				state := service.lockState(artifactID)
				state.unsettled = true
				state.recordIssueLocked(issueRead{open: true, at: time.Now()})
				service.unlockState(artifactID, state)
			}
			parked, release := parkSocketBeforeIssueRecord(service, artifactID)
			var once sync.Once
			letGo := func() { once.Do(func() { close(release) }) }
			testcleanup.Add(t, letGo)
			if !earlierSocket {
				writeIssueClosed(t, database, "DOC-1", true)
			}
			dialed := connectBrowserAsync(server.URL, artifactID, "bob")
			awaitSocketParked(t, parked)
			if earlierSocket {
				alice.Close()
				waitFor(t, roomWait(t), "the waiting socket to hold the room's record alone", func() bool {
					state := service.lockExistingState(artifactID)
					if state == nil {
						return false
					}
					defer service.unlockState(artifactID, state)
					return state.admitting == 1 && len(state.connected) == 0
				})
				if err := service.Evict(context.Background(), artifactID); err != nil {
					t.Fatalf("evict the room the earlier socket left: %v", err)
				}
				writeIssueClosed(t, database, "DOC-1", true)
			}
			requireRecordOpen(t, service, artifactID)
			if err := service.warmLiveDocument(withOwnerVerified(context.Background()), artifactID); err != nil {
				t.Fatalf("load the room while the socket reads its issue: %v", err)
			}
			if !recordReadsClosed(service, artifactID) {
				t.Fatal("the room load took an issue read older than the waiting socket's admission")
			}
			letGo()
			requireScopeAndText(t, awaitConnectedBrowser(t, dialed, "bob"), "bob", "readonly", "Room cap probe.\n")
		})
	}
}

func TestASocketsRoomLoadIgnoresAnOlderReadOnTheRecordThatReplacedItsOwn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocuments(t, database, 1)[0]
	service, server := newHeldAppendsService(t, database)
	older := time.Now()
	parked, release := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	testcleanup.Add(t, letGo)
	authorize := service.srv.Authorize
	service.srv.Authorize = func(r *http.Request) (websocket.ConnectionConfig, bool) {
		config, ok := authorize(r)
		if ok && first.CompareAndSwap(false, true) {
			close(parked)
			<-release
		}
		return config, ok
	}
	dialed := connectBrowserAsync(server.URL, artifactID, "alice")
	awaitSocketParked(t, parked)
	state := service.lockExistingState(artifactID)
	if state == nil {
		t.Fatal("the registered socket holds no record")
	}
	service.handOverFailedRoomLocked(artifactID, state)
	state.mu.Unlock()
	successor := service.lockExistingState(artifactID)
	if successor == nil || successor == state {
		t.Fatal("the failed room's record was not replaced, so nothing here is tested")
	}
	successor.closed, successor.closedRead = true, older
	service.unlockState(artifactID, successor)
	letGo()
	requireScopeAndText(t, awaitConnectedBrowser(t, dialed, "alice"), "alice", "read-write", "Room cap probe.\n")
	if recordReadsClosed(service, artifactID) {
		t.Fatal("the socket's room load took a read older than the socket's own from the record that replaced its record")
	}
}

func parkRegisteredSocket(t *testing.T, service *Service) (parked chan struct{}, sockets chan context.Context, letGo func()) {
	t.Helper()
	parked, sockets = make(chan struct{}), make(chan context.Context, 1)
	release := make(chan struct{})
	var once sync.Once
	letGo = func() { once.Do(func() { close(release) }) }
	testcleanup.Add(t, letGo)
	var first atomic.Bool
	authorize := service.srv.Authorize
	service.srv.Authorize = func(r *http.Request) (websocket.ConnectionConfig, bool) {
		config, ok := authorize(r)
		if ok && first.CompareAndSwap(false, true) {
			sockets <- r.Context()
			close(parked)
			<-release
		}
		return config, ok
	}
	return parked, sockets, letGo
}

func requireAdmissionRevoked(t *testing.T, socket context.Context, what string) {
	t.Helper()
	select {
	case <-socket.Done():
	default:
		t.Fatalf("%s did not cancel the registered socket before it joined", what)
	}
	var ended interface{ CloseCode() (int, string) }
	if !errors.As(context.Cause(socket), &ended) {
		t.Fatalf("%s ended the socket without a close code: %v", what, context.Cause(socket))
	}
	if code, _ := ended.CloseCode(); code != contracts.DocumentAdmissionRevokedCloseCode {
		t.Fatalf("%s ended the socket with close code %d", what, code)
	}
}

func TestAnIssueWakeCancelsASocketRegisteredOnARecordThatAFailedRoomReplaced(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newHeldAppendsService(t, database)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	parked, sockets, letGo := parkRegisteredSocket(t, service)
	dialed := connectBrowserAsync(server.URL, artifactID, "alice")
	awaitSocketParked(t, parked)
	socket := testwait.Receive(t, "the registered socket's context", sockets)
	state := service.lockExistingState(artifactID)
	if state == nil {
		t.Fatal("the registered socket holds no record")
	}
	service.handOverFailedRoomLocked(artifactID, state)
	state.mu.Unlock()
	successor := service.lockExistingState(artifactID)
	if successor == nil || successor == state {
		t.Fatal("the failed room's record was not replaced, so nothing here is tested")
	}
	service.unlockState(artifactID, successor)
	setIssueClosedHere(t, service, "DOC-1", true)
	requireAdmissionRevoked(t, socket, "the close's wake")
	letGo()
	if result := testwait.Receive(t, "the cancelled dial to return", dialed); result.err == nil {
		testcleanup.Add(t, result.peer.Close)
	}
	connectWithScope(t, server.URL, artifactID, "alice", "readonly", "before\n")
}

func TestARefusedAppendCancelsASocketRegisteredUnderTheOpenIssue(t *testing.T) {
	t.Parallel()
	for _, named := range []bool{true, false} {
		t.Run(fmt.Sprintf("instance=%t", named), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "before")
			service, server := newHeldAppendsService(t, database)
			holdRoomsResident(t, service)
			seedServiceText(t, service, artifactID, "before")
			waitForLandedAppends(t, service, artifactID)
			if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
				t.Fatalf("load the room: %v", err)
			}
			parked, sockets, letGo := parkRegisteredSocket(t, service)
			dialed := connectBrowserAsync(server.URL, artifactID, "alice")
			awaitSocketParked(t, parked)
			socket := testwait.Receive(t, "the registered socket's context", sockets)
			writeIssueClosed(t, database, "DOC-1", true)
			var instance *roomInstance
			if named {
				if instance = service.liveInstance(artifactID); instance == nil {
					t.Fatal("the document has no resident room instance")
				}
			}
			service.refuseClosedIssueAppend(artifactID, instance, time.Now())
			waitForRefusedAppendClose(t, service)
			requireAdmissionRevoked(t, socket, "the refused append's close")
			letGo()
			if result := testwait.Receive(t, "the cancelled dial to return", dialed); result.err == nil {
				testcleanup.Add(t, result.peer.Close)
			}
			connectWithScope(t, server.URL, artifactID, "alice", "readonly", "before\n")
		})
	}
}

func TestAListenerReconnectDuringTheFirstSocketsIssueReadControlsItsAdmission(t *testing.T) {
	t.Parallel()
	for _, closed := range []bool{true, false} {
		t.Run(fmt.Sprintf("closed=%t", closed), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocuments(t, database, 1)[0]
			service, server := newHeldAppendsService(t, database)
			writeIssueClosed(t, database, "DOC-1", !closed)
			parked, release := parkSocketBeforeIssueRecord(service, artifactID)
			var once sync.Once
			letGo := func() { once.Do(func() { close(release) }) }
			testcleanup.Add(t, letGo)
			dialed := connectBrowserAsync(server.URL, artifactID, "alice")
			awaitSocketParked(t, parked)
			if service.srv.GetDoc(artifactID) != nil {
				t.Fatal("the document has a resident room, so the reconnect reaches it without the socket's record")
			}
			writeIssueClosed(t, database, "DOC-1", closed)
			service.recheckResidentIssues(poolguard.WithTransactionTracking(context.Background()))
			letGo()
			scope := "read-write"
			if closed {
				scope = "readonly"
			}
			requireScopeAndText(t, awaitConnectedBrowser(t, dialed, "alice"), "alice", scope, "Room cap probe.\n")
		})
	}
}

func TestAListenerReconnectCancelsARegisteredSocketBeforeItsRoomIsReady(t *testing.T) {
	t.Parallel()
	for _, loading := range []bool{false, true} {
		for _, closed := range []bool{true, false} {
			t.Run(fmt.Sprintf("loading=%t/closed=%t", loading, closed), func(t *testing.T) {
				t.Parallel()
				database := storetest.Open(t)
				artifactID := createDocuments(t, database, 1)[0]
				service, server := newHeldAppendsService(t, database)
				writeIssueClosed(t, database, "DOC-1", !closed)
				loaded, releaseLoad := make(chan struct{}), make(chan struct{})
				loadResult := make(chan error, 1)
				var loadOnce sync.Once
				letLoad := func() { loadOnce.Do(func() { close(releaseLoad) }) }
				testcleanup.Add(t, letLoad)
				var firstLoad atomic.Bool
				service.afterLoadDeletesVerified = func(room string) {
					if loading && room == artifactID && firstLoad.CompareAndSwap(false, true) {
						close(loaded)
						<-releaseLoad
					}
				}
				closing := make(chan struct{})
				var closeOnce sync.Once
				inject := service.srv.OnInject
				service.srv.OnInject = func(ctx context.Context, info websocket.InjectInfo) error {
					if info.Room == artifactID && isRoomClose(ctx) {
						closeOnce.Do(func() { close(closing) })
					}
					return inject(ctx, info)
				}
				parked, sockets, letGo := parkRegisteredSocket(t, service)
				dialed := connectBrowserAsync(server.URL, artifactID, "alice")
				awaitSocketParked(t, parked)
				socket := testwait.Receive(t, "the registered socket's context", sockets)
				if loading {
					go func() {
						loadResult <- service.warmLiveDocument(withOwnerVerified(context.Background()), artifactID)
					}()
					testwait.Receive(t, "the room load beside the registered socket to pause", loaded)
				}
				if service.srv.GetDoc(artifactID) != nil {
					t.Fatal("the registered socket already has a ready room")
				}
				if _, held := service.roomLoads.Load(artifactID); held != loading {
					t.Fatalf("the room has a load record=%t, want %t", held, loading)
				}
				writeIssueClosed(t, database, "DOC-1", closed)
				rechecked := make(chan struct{})
				go func() {
					defer close(rechecked)
					service.recheckResidentIssues(poolguard.WithTransactionTracking(context.Background()))
				}()
				if loading {
					select {
					case <-closing:
					case <-rechecked:
						t.Fatal("the reconnect skipped the registered socket whose room was not ready")
					case <-testwait.Context(t).Done():
						t.Fatal("the reconnect did not reach the registered socket's room")
					}
				}
				letLoad()
				if loading {
					if err := testwait.Receive(t, "the room load beside the registered socket to finish", loadResult); err != nil {
						t.Fatalf("load the registered socket's room: %v", err)
					}
				}
				testwait.Receive(t, "the listener reconnect recheck to finish", rechecked)
				requireAdmissionRevoked(t, socket, "the listener reconnect")
				letGo()
				if result := testwait.Receive(t, "the cancelled dial to return", dialed); result.err == nil {
					testcleanup.Add(t, result.peer.Close)
					requireEnds(t, &docstest.Peer{Peer: result.peer}, "the listener reconnect revoked the registered socket")
				}
				scope := "read-write"
				if closed {
					scope = "readonly"
				}
				alice := connectWithScope(t, server.URL, artifactID, "alice", scope, "Room cap probe.\n")
				requireRoomAnswers(t, alice, "the fresh socket after the listener reconnect")
			})
		}
	}
}

func TestARefusedAppendPinsItsEmptyRoomUntilTheIdentityAwareClose(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocuments(t, database, 1)[0]
	service, server := newHeldAppendsService(t, database)
	holdRoomsResident(t, service)
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the empty room: %v", err)
	}
	original := service.srv.GetDoc(artifactID)
	instance := service.instanceOf(original)
	if original == nil || instance == nil || connectedBrowsers(service, artifactID) != 0 {
		t.Fatal("the refusal has no original empty room")
	}
	closes := requireRoomCounters(t, service, artifactID).RoomCloses
	parked, release := parkCloseBetweenItsSnapshotReads(service, artifactID)
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	testcleanup.Add(t, letGo)
	writeIssueClosed(t, database, "DOC-1", true)
	started := time.Now()
	service.refuseClosedIssueAppend(artifactID, instance, started)
	awaitCloseParked(t, parked)
	sweepIdleRoomsNow(service)
	if service.srv.GetDoc(artifactID) != original {
		t.Error("the idle sweep removed the original room while its refused close read the snapshot")
		bob := connectWithScope(t, server.URL, artifactID, "bob", "readonly", "Room cap probe.\n")
		replacement := service.srv.GetDoc(artifactID)
		if replacement == nil || replacement == original {
			t.Fatal("the browser did not load a replacement while the refused close was parked")
		}
		letGo()
		waitForRefusedAppendClose(t, service)
		if service.srv.GetDoc(artifactID) != replacement {
			t.Fatal("the refused append closed the replacement room created after its instance check")
		}
		requireRoomAnswers(t, bob, "the replacement created while the refused close read its snapshot")
		return
	}
	letGo()
	waitForRefusedAppendClose(t, service)
	if service.srv.GetDoc(artifactID) != nil {
		t.Fatal("the refused append left its original room resident")
	}
	if got := requireRoomCounters(t, service, artifactID).RoomCloses; got != closes+1 {
		t.Fatalf("the refused append counted %d room closes, want %d", got, closes+1)
	}
	service.closeRefusedAppendRoom(poolguard.WithTransactionTracking(context.Background()), artifactID, instance, started)
	if service.srv.GetDoc(artifactID) != nil {
		t.Fatal("the close of the departed instance loaded another room")
	}
	bob := connectWithScope(t, server.URL, artifactID, "bob", "readonly", "Room cap probe.\n")
	replacement := service.srv.GetDoc(artifactID)
	if replacement == nil || replacement == original || service.instanceOf(replacement) == instance {
		t.Fatal("the fresh browser did not load a distinct replacement room")
	}
	service.closeRefusedAppendRoom(poolguard.WithTransactionTracking(context.Background()), artifactID, instance, started)
	requireSameIssueRoom(t, service, artifactID, replacement, closes+1, bob)
}

func TestARefusedAppendRetriesItsPinnedRoomWithoutRepeatingTheSnapshot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocuments(t, database, 1)[0]
	service, server := newHeldAppendsService(t, database)
	holdRoomsResident(t, service)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "Room cap probe.\n")
	original := service.srv.GetDoc(artifactID)
	instance := service.instanceOf(original)
	if original == nil || instance == nil {
		t.Fatal("the refusal has no original room")
	}
	parked, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	testcleanup.Add(t, letGo)
	applied := make(chan error, 1)
	go func() {
		applied <- service.srv.Apply(withOwnerVerified(context.Background()), artifactID, func(*crdt.Doc, func(func(*crdt.Transaction))) {
			close(parked)
			<-release
		})
	}()
	testwait.Receive(t, "another caller to pin the original room", parked)
	var snapshots atomic.Int32
	service.betweenCloseSnapshotReads = func(room string) {
		if room == artifactID {
			snapshots.Add(1)
		}
	}
	retried := make(chan struct{})
	var attempts atomic.Int32
	beforeClose := service.srv.beforeClose
	service.srv.beforeClose = func(room string) {
		if beforeClose != nil {
			beforeClose(room)
		}
		if room == artifactID && attempts.Add(1) == 2 {
			close(retried)
		}
	}
	closes := requireRoomCounters(t, service, artifactID).RoomCloses
	writeIssueClosed(t, database, "DOC-1", true)
	service.refuseClosedIssueAppend(artifactID, instance, time.Now())
	finished := make(chan struct{})
	go func() {
		service.evictions.Wait()
		close(finished)
	}()
	select {
	case <-retried:
	case <-finished:
		t.Fatal("the refused close returned without retrying the pinned room")
	case <-testwait.Context(t).Done():
		t.Fatal("the refused close did not retry the pinned room")
	}
	if got := snapshots.Load(); got != 1 {
		t.Fatalf("the refused close read its snapshot %d times before its retry, want one", got)
	}
	if service.srv.GetDoc(artifactID) != original {
		t.Fatal("the refused close removed a room another caller still pinned")
	}
	letGo()
	if err := testwait.Receive(t, "the other caller to release the room", applied); err != nil && !errors.Is(err, websocket.ErrNoChanges) {
		t.Fatalf("release the other caller's pin: %v", err)
	}
	waitForRefusedAppendClose(t, service)
	requireEnds(t, alice, "the refused close must finish after the other caller releases its pin")
	if got := snapshots.Load(); got != 1 {
		t.Fatalf("the refused close read its snapshot %d times, want one across every retry", got)
	}
	if service.srv.GetDoc(artifactID) != nil {
		t.Fatal("the retried refusal left its original room resident")
	}
	if got := requireRoomCounters(t, service, artifactID).RoomCloses; got != closes+1 {
		t.Fatalf("the retried refusal counted %d room closes, want %d", got, closes+1)
	}
}

func TestAListenerReconnectRechecksARecordHeldOnlyByPendingWork(t *testing.T) {
	t.Parallel()
	for _, closed := range []bool{true, false} {
		t.Run(fmt.Sprintf("closed=%t", closed), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocuments(t, database, 1)[0]
			service, server := newHeldAppendsService(t, database)
			writeIssueClosed(t, database, "DOC-1", !closed)
			state := service.lockState(artifactID)
			state.unsettled = true
			state.recordIssueLocked(issueRead{open: closed, at: time.Now()})
			service.unlockState(artifactID, state)
			writeIssueClosed(t, database, "DOC-1", closed)
			service.recheckResidentIssues(poolguard.WithTransactionTracking(context.Background()))
			state.mu.Lock()
			recorded := state.closed
			state.mu.Unlock()
			if recorded != closed {
				t.Fatalf("the reconnect left the pending work's record closed=%t, want %t", recorded, closed)
			}
			if service.srv.GetDoc(artifactID) != nil {
				t.Fatal("the reconnect loaded a room only to recheck its record")
			}
			scope := "read-write"
			if closed {
				scope = "readonly"
			}
			connectWithScope(t, server.URL, artifactID, "alice", scope, "Room cap probe.\n")
		})
	}
}

func TestAClosingRoomDoesNotWaitForARebuild(t *testing.T) {
	t.Parallel()
	for _, refused := range []bool{true, false} {
		t.Run(fmt.Sprintf("refusedAppend=%t", refused), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocuments(t, database, 1)[0]
			service, server := newHeldAppendsService(t, database)
			holdRoomsResident(t, service)
			alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "Room cap probe.\n")
			instance := service.instanceOf(service.srv.GetDoc(artifactID))
			if instance == nil {
				t.Fatal("the browser loaded no room")
			}
			closes := requireRoomCounters(t, service, artifactID).RoomCloses
			testcleanup.Add(t, func() { service.rebuilding.Delete(artifactID) })
			service.rebuilding.Store(artifactID, struct{}{})
			writeIssueClosed(t, database, "DOC-1", true)
			if refused {
				service.refuseClosedIssueAppend(artifactID, instance, time.Now())
				waitForRefusedAppendClose(t, service)
			} else {
				service.issueOpenChanged(poolguard.WithTransactionTracking(context.Background()), "DOC-1")
			}
			if service.srv.GetDoc(artifactID) != nil {
				t.Fatal("the close left its room resident while a rebuild marker stood")
			}
			requireEnds(t, alice, "the close must end the writable browser while a rebuild marker stands")
			if got := requireRoomCounters(t, service, artifactID).RoomCloses; got != closes+1 {
				t.Fatalf("the close counted %d room closes, want %d", got, closes+1)
			}
			if _, stands := service.rebuilding.Load(artifactID); !stands {
				t.Fatal("the rebuild marker left before the close ended, so nothing here is tested")
			}
		})
	}
}

func TestAFailedRoomsReplacementRecordKeepsItsIssueReadAgainstAnOlderWake(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocuments(t, database, 1)[0]
	service, server := newHeldAppendsService(t, database)
	older := time.Now()
	parked, sockets, letGo := parkRegisteredSocket(t, service)
	dialed := connectBrowserAsync(server.URL, artifactID, "alice")
	awaitSocketParked(t, parked)
	socket := testwait.Receive(t, "the registered socket's context", sockets)
	state := service.lockExistingState(artifactID)
	if state == nil {
		t.Fatal("the registered socket holds no record")
	}
	service.unlockState(artifactID, state)
	service.failRoom(artifactID, errors.New("the registered socket's room failed"))
	testwait.Returns(t, "the failed record to hand over", service.evictions.Wait)
	successor := service.lockExistingState(artifactID)
	if successor == nil || successor == state {
		t.Fatal("the failed room's record was not replaced, so nothing here is tested")
	}
	service.unlockState(artifactID, successor)
	service.setRoomIssueOpen(poolguard.WithTransactionTracking(context.Background()), artifactID, issueRead{open: false, at: older}, true)
	if err := context.Cause(socket); err != nil {
		t.Fatalf("a wake that read the issue before the socket did revoked it after its room failed: %v", err)
	}
	if recordReadsClosed(service, artifactID) {
		t.Fatal("the replacement record took a read older than the one the failed record held")
	}
	letGo()
	requireScopeAndText(t, awaitConnectedBrowser(t, dialed, "alice"), "alice", "read-write", "Room cap probe.\n")
}

func TestARefusedAppendsCloseStopsRetryingOnceTheServiceStops(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocuments(t, database, 1)[0]
	service, _ := newHeldAppendsService(t, database)
	holdRoomsResident(t, service)
	pinned, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	testcleanup.Add(t, letGo)
	applied := make(chan error, 1)
	go func() {
		applied <- service.srv.Apply(withOwnerVerified(context.Background()), artifactID, func(*crdt.Doc, func(func(*crdt.Transaction))) {
			close(pinned)
			<-release
		})
	}()
	testwait.Receive(t, "another caller to load and pin the room", pinned)
	instance := service.instanceOf(service.srv.GetDoc(artifactID))
	if instance == nil {
		t.Fatal("the refusal has no room")
	}
	tried, goesOn := make(chan struct{}), make(chan struct{})
	var tries, triesAfterStop atomic.Int32
	beforeClose := service.srv.beforeClose
	service.srv.beforeClose = func(room string) {
		if beforeClose != nil {
			beforeClose(room)
		}
		if room != artifactID {
			return
		}
		if tries.Add(1) == 1 {
			close(tried)
		}
		if service.stopping.Load() && triesAfterStop.Add(1) == 3 {
			close(goesOn)
		}
	}
	service.refuseClosedIssueAppend(artifactID, instance, time.Now())
	testwait.Receive(t, "the refused append's close to find its room in use", tried)
	service.stopAccepting()
	ended := make(chan struct{})
	go func() {
		service.evictions.Wait()
		close(ended)
	}()
	select {
	case <-ended:
	case <-goesOn:
		t.Fatal("the refused append's close goes on after the service stopped")
	case <-testwait.Context(t).Done():
		t.Fatal("the refused append's close did not end after the service stopped")
	}
	letGo()
	if err := testwait.Receive(t, "the other caller to release the room", applied); err != nil && !errors.Is(err, websocket.ErrNoChanges) {
		t.Fatalf("release the other caller's pin: %v", err)
	}
}

func TestAnIssueWakeThatFoundItsRoomInUseLeavesTheReplacementOpen(t *testing.T) {
	t.Parallel()
	for _, loading := range []bool{false, true} {
		t.Run(fmt.Sprintf("loadingWhenRecorded=%t", loading), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocuments(t, database, 1)[0]
			service, server := newHeldAppendsService(t, database)
			holdRoomsResident(t, service)
			loaded, releaseLoad := make(chan struct{}), make(chan struct{})
			var firstLoad atomic.Bool
			var loadOnce sync.Once
			letLoad := func() { loadOnce.Do(func() { close(releaseLoad) }) }
			testcleanup.Add(t, letLoad)
			service.afterLoadDeletesVerified = func(room string) {
				if loading && room == artifactID && firstLoad.CompareAndSwap(false, true) {
					close(loaded)
					<-releaseLoad
				}
			}
			var alice *docstest.Peer
			if !loading {
				alice = connectWithScope(t, server.URL, artifactID, "alice", "read-write", "Room cap probe.\n")
			}
			var original *crdt.Doc
			pinned, replace := make(chan struct{}), make(chan struct{})
			var once sync.Once
			letReplace := func() { once.Do(func() { close(replace) }) }
			testcleanup.Add(t, letReplace)
			var closeErr error
			applied := make(chan error, 1)
			go func() {
				applied <- service.srv.Apply(withOwnerVerified(context.Background()), artifactID, func(held *crdt.Doc, _ func(func(*crdt.Transaction))) {
					original = held
					close(pinned)
					<-replace
					closeErr = service.srv.Server.CloseRoomWithin(artifactID, held, true)
				})
			}()
			if loading {
				testwait.Receive(t, "the room's load to pause", loaded)
				if service.srv.GetDoc(artifactID) != nil {
					t.Fatal("the room is ready, so the wake does not find it loading")
				}
			} else {
				testwait.Receive(t, "another caller to pin the original room", pinned)
			}
			asked, retrying, releaseRetry := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var retryOnce sync.Once
			letRetry := func() { retryOnce.Do(func() { close(releaseRetry) }) }
			testcleanup.Add(t, letRetry)
			var asks, tries atomic.Int32
			inject := service.srv.OnInject
			service.srv.OnInject = func(ctx context.Context, info websocket.InjectInfo) error {
				if info.Room == artifactID && isRoomClose(ctx) {
					switch asks.Add(1) {
					case 1:
						close(asked)
					case 2:
						close(retrying)
						<-releaseRetry
					}
				}
				return inject(ctx, info)
			}
			beforeClose := service.srv.beforeClose
			service.srv.beforeClose = func(room string) {
				if beforeClose != nil {
					beforeClose(room)
				}
				if room == artifactID {
					tries.Add(1)
				}
			}
			writeIssueClosed(t, database, "DOC-1", true)
			woken := make(chan struct{})
			go func() {
				defer close(woken)
				service.issueOpenChanged(poolguard.WithTransactionTracking(context.Background()), "DOC-1")
			}()
			testwait.Receive(t, "the wake to ask for the room", asked)
			letLoad()
			testwait.Receive(t, "another caller to pin the original room", pinned)
			testwait.Receive(t, "the wake to find the original room in use and ask again", retrying)
			if tries.Load() != 1 {
				t.Fatalf("the wake tried its close %d times before it asked again, want once", tries.Load())
			}
			letReplace()
			if err := testwait.Receive(t, "the other caller to close the original room", applied); err != nil && !errors.Is(err, websocket.ErrNoChanges) {
				t.Fatalf("release the original room: %v", err)
			}
			if closeErr != nil {
				t.Fatalf("close the original room: %v", closeErr)
			}
			if alice != nil {
				requireEnds(t, alice, "the original room closed")
			}
			bob := connectWithScope(t, server.URL, artifactID, "bob", "readonly", "Room cap probe.\n")
			replacement := service.srv.GetDoc(artifactID)
			if replacement == nil || replacement == original {
				t.Fatal("the fresh browser did not load a replacement room")
			}
			closes := requireRoomCounters(t, service, artifactID).RoomCloses
			letRetry()
			testwait.Receive(t, "the wake to finish", woken)
			if service.srv.GetDoc(artifactID) != replacement {
				t.Fatal("the wake closed a room that loaded after it recorded the issue's change")
			}
			if tries.Load() != 1 {
				t.Fatal("the wake removed the cursors of a room that loaded after it recorded the issue's change")
			}
			requireSameIssueRoom(t, service, artifactID, replacement, closes, bob)
		})
	}
}

func TestAnIssueWakeLeavesOpenARoomThatLoadsWhileItsCloseBegins(t *testing.T) {
	t.Parallel()
	for _, repeated := range []bool{true, false} {
		t.Run(fmt.Sprintf("repeated=%t", repeated), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocuments(t, database, 1)[0]
			service, server := newHeldAppendsService(t, database)
			holdRoomsResident(t, service)
			if repeated {
				alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "Room cap probe.\n")
				setIssueClosedHere(t, service, "DOC-1", true)
				requireEnds(t, alice, "the first wake must end the writable browser")
				waitFor(t, roomWait(t), "the first wake to leave neither a room nor its record", func() bool {
					state := service.lockExistingState(artifactID)
					if state != nil {
						service.unlockState(artifactID, state)
					}
					return state == nil && !service.roomHeld(artifactID)
				})
				loads := service.currentLoad(artifactID)
				setIssueClosedHere(t, service, "DOC-1", true)
				if service.roomHeld(artifactID) || service.currentLoad(artifactID) != loads && service.currentLoad(artifactID) != nil {
					t.Fatal("the repeated wake loaded a room though none was there to close")
				}
			} else {
				if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
					t.Fatalf("load the room: %v", err)
				}
				writeIssueClosed(t, database, "DOC-1", true)
			}
			original := service.srv.GetDoc(artifactID)
			parked, release := make(chan struct{}), make(chan struct{})
			var first atomic.Bool
			var once sync.Once
			letClose := func() { once.Do(func() { close(release) }) }
			testcleanup.Add(t, letClose)
			inject := service.srv.OnInject
			service.srv.OnInject = func(ctx context.Context, info websocket.InjectInfo) error {
				if info.Room == artifactID && isRoomClose(ctx) && first.CompareAndSwap(false, true) {
					close(parked)
					<-release
				}
				return inject(ctx, info)
			}
			woken := make(chan struct{})
			go func() {
				defer close(woken)
				service.issueOpenChanged(poolguard.WithTransactionTracking(context.Background()), "DOC-1")
			}()
			testwait.Receive(t, "the wake to begin its close", parked)
			sweepIdleRoomsNow(service)
			if service.roomHeld(artifactID) {
				t.Fatal("the original room is still held, so nothing here is tested")
			}
			bob := connectWithScope(t, server.URL, artifactID, "bob", "readonly", "Room cap probe.\n")
			replacement := service.srv.GetDoc(artifactID)
			if replacement == nil || replacement == original {
				t.Fatal("the fresh browser did not load a room of its own")
			}
			closes := requireRoomCounters(t, service, artifactID).RoomCloses
			letClose()
			testwait.Receive(t, "the wake to finish", woken)
			if service.srv.GetDoc(artifactID) != replacement {
				t.Fatal("the wake closed a room that loaded while its close began")
			}
			requireSameIssueRoom(t, service, artifactID, replacement, closes, bob)
		})
	}
}

func TestAnIssueWakeHoldsItsRoomFromTheComparisonToTheClose(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocuments(t, database, 1)[0]
	service, _ := newHeldAppendsService(t, database)
	holdRoomsResident(t, service)
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	original := service.srv.GetDoc(artifactID)
	var closing, swept atomic.Bool
	beforeClose := service.srv.beforeClose
	service.srv.beforeClose = func(room string) {
		if beforeClose != nil {
			beforeClose(room)
		}
		if room == artifactID && closing.CompareAndSwap(false, true) {
			sweepIdleRoomsNow(service)
			swept.Store(service.srv.GetDoc(artifactID) != original)
		}
	}
	writeIssueClosed(t, database, "DOC-1", true)
	service.issueOpenChanged(poolguard.WithTransactionTracking(context.Background()), "DOC-1")
	if !closing.Load() {
		t.Fatal("the wake did not close the room it found")
	}
	if swept.Load() {
		t.Fatal("an idle unload took the room between the wake's comparison and its close")
	}
	if service.srv.GetDoc(artifactID) != nil {
		t.Fatal("the wake left the room it found resident")
	}
}

func TestAnIssueWakeClosesTheRoomThatWasLoadingWhenItRecordedTheChange(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocuments(t, database, 1)[0]
	service, server := newHeldAppendsService(t, database)
	holdRoomsResident(t, service)
	loading, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	letLoad := func() { once.Do(func() { close(release) }) }
	testcleanup.Add(t, letLoad)
	var first atomic.Bool
	service.afterLoadDeletesVerified = func(room string) {
		if room == artifactID && first.CompareAndSwap(false, true) {
			close(loading)
			<-release
		}
	}
	parked, sockets, letGo := parkRegisteredSocket(t, service)
	dialed := connectBrowserAsync(server.URL, artifactID, "alice")
	awaitSocketParked(t, parked)
	socket := testwait.Receive(t, "the registered socket's context", sockets)
	loaded := make(chan error, 1)
	go func() { loaded <- service.warmLiveDocument(withOwnerVerified(context.Background()), artifactID) }()
	testwait.Receive(t, "the room's load to pause", loading)
	state := service.lockExistingState(artifactID)
	if state == nil {
		t.Fatal("the registered socket holds no record, so the wake takes the branch without one")
	}
	service.unlockState(artifactID, state)
	if service.srv.GetDoc(artifactID) != nil || service.currentLoad(artifactID) == nil {
		t.Fatal("the room is not loading, so nothing here is tested")
	}
	asked := make(chan struct{})
	var askOnce sync.Once
	inject := service.srv.OnInject
	service.srv.OnInject = func(ctx context.Context, info websocket.InjectInfo) error {
		if info.Room == artifactID && isRoomClose(ctx) {
			askOnce.Do(func() { close(asked) })
		}
		return inject(ctx, info)
	}
	handled := closeIssueOnItsOwnGoroutine(t, service, "DOC-1")
	select {
	case <-asked:
	case <-handled:
		t.Fatal("the wake returned without asking for the room that was loading")
	case <-testwait.Context(t).Done():
		t.Fatal("the wake did not reach the room that was loading")
	}
	letLoad()
	if err := testwait.Receive(t, "the room's load to finish", loaded); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	awaitNotifiedClose(t, handled)
	if service.srv.GetDoc(artifactID) != nil {
		t.Fatal("the wake left resident the room that was loading when it recorded the close")
	}
	requireAdmissionRevoked(t, socket, "the wake")
	letGo()
	if result := testwait.Receive(t, "the cancelled dial to return", dialed); result.err == nil {
		testcleanup.Add(t, result.peer.Close)
	}
	connectWithScope(t, server.URL, artifactID, "alice", "readonly", "Room cap probe.\n")
}

func TestAnIssueWakeThatWaitsToStoreItsCreditLeavesTheReplacementOpen(t *testing.T) {
	t.Parallel()
	for _, loaded := range []bool{true, false} {
		t.Run(fmt.Sprintf("loadedWhenRecorded=%t", loaded), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			artifactID := createDocuments(t, database, 1)[0]
			service, server := newHeldAppendsService(t, database)
			holdRoomsResident(t, service)
			if err := service.warmLiveDocument(ctx, artifactID); err != nil {
				t.Fatalf("load the room: %v", err)
			}
			original := service.srv.GetDoc(artifactID)
			if original == nil || connectedBrowsers(service, artifactID) != 0 {
				t.Fatal("the wake has no original room without browsers")
			}
			recordRowEditSource(t, service, artifactID, model.Actor{Kind: "user", ID: "bob"})
			recordRoomEditSource(service, artifactID, model.Actor{Kind: "user", ID: "alice"})
			unload := func() {
				t.Helper()
				sweepIdleRoomsNow(service)
				if service.srv.GetDoc(artifactID) != nil {
					t.Fatal("the original room is still resident, so nothing here is tested")
				}
			}
			if !loaded {
				unload()
			}
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction that holds the document: %v", err)
			}
			defer holder.Rollback(ctx)
			if err := lockDocumentRoom(ctx, holder, artifactID); err != nil {
				t.Fatalf("hold the document as an append does: %v", err)
			}
			handled := closeIssueOnItsOwnGoroutine(t, service, "DOC-1")
			storetest.WaitForLockWaiters(t, holder, 1)
			requireRecordClosed(t, service, artifactID)
			if loaded {
				unload()
			}
			carol := connectWithScope(t, server.URL, artifactID, "carol", "readonly", "Room cap probe.\n")
			replacement := service.srv.GetDoc(artifactID)
			if replacement == nil || replacement == original {
				t.Fatal("the browser did not load a replacement while the wake waited for the document")
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("release the document: %v", err)
			}
			awaitNotifiedClose(t, handled)
			if service.srv.GetDoc(artifactID) != replacement {
				t.Fatal("the wake closed a room that loaded while it waited to store its credit")
			}
			requireRoomAnswers(t, carol, "the replacement that loaded while the wake waited")
		})
	}
}

func TestARefusedAppendWithoutAnInstanceClosesTheRoomThatLoadedWhileItReadTheRow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocuments(t, database, 1)[0]
	service, server := newHeldAppendsService(t, database)
	holdRoomsResident(t, service)
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the first room: %v", err)
	}
	parked, release := parkCloseBetweenItsSnapshotReads(service, artifactID)
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	testcleanup.Add(t, letGo)
	writeIssueClosed(t, database, "DOC-1", true)
	service.refuseClosedIssueAppend(artifactID, nil, time.Now())
	awaitCloseParked(t, parked)
	sweepIdleRoomsNow(service)
	if service.srv.GetDoc(artifactID) != nil {
		t.Fatal("the first room is still resident, so nothing here is tested")
	}
	bob := connectWithScope(t, server.URL, artifactID, "bob", "readonly", "Room cap probe.\n")
	letGo()
	waitForRefusedAppendClose(t, service)
	if service.srv.GetDoc(artifactID) != nil {
		t.Fatal("the refusal left the room that loaded while it read the row")
	}
	requireEnds(t, bob, "the refusal with no known instance closes the room by its name")
}
