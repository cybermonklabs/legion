package docs

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const waitingPartClient crdt.ClientID = 8

// waitingPart is an edit that waits for one which the room never gets.
func waitingPart() []byte {
	other := crdt.New(crdt.WithClientID(waitingPartClient))
	text := other.GetText("t")
	other.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, "base", nil) })
	base := other.StateVector()
	other.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 4, " later", nil) })
	return crdt.EncodeStateAsUpdateV1(other, base)
}

// An edit of which nothing lands is stored on its own, without the time at which the room took it, so
// the gate of a closed issue always refuses it.
func TestParkedBytesTheClosedIssuesGateRefusesCloseTheirRoomForItsIssue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, held := closedIssueRoomService(t, database, artifactID)
	server := newTestServer(t, service)

	var failed atomic.Bool
	decided := make(chan struct{})
	var decide sync.Once
	service.beforeFailedEviction = func(room string) {
		if room == artifactID {
			failed.Store(true)
			decide.Do(func() { close(decided) })
		}
	}
	service.beforeRefusedAppendClose = func(room string) {
		if room == artifactID {
			decide.Do(func() { close(decided) })
		}
	}
	atAppend, letBytes := make(chan struct{}), make(chan struct{})
	releaseBytes := sync.OnceFunc(func() { close(letBytes) })
	testcleanup.Add(t, releaseBytes)
	var holdBytes sync.Once
	service.beforeParkedAppend = func(room string) {
		if room == artifactID {
			holdBytes.Do(func() {
				close(atAppend)
				<-letBytes
			})
		}
	}
	var closeOnCredit atomic.Bool
	closed := make(chan error, 1)
	service.afterCreditUpdate = func(room string) {
		if room != artifactID || !closeOnCredit.CompareAndSwap(true, false) {
			return
		}
		_, err := database.Pool.Exec(context.Background(), `update issues set closed_at = now() where key = $1`, "DOC-1")
		closed <- err
	}

	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	waitForLandedAppends(t, service, artifactID)
	live := service.srv.GetDoc(artifactID)
	instance := service.instanceOf(live)
	if instance == nil {
		t.Fatalf("alice's browser loaded no room of %s that lists an instance, so nothing below is typed into one", artifactID)
	}

	holdOneRoomUpdate(t, held, func() { typeOver(t, alice, "before", "typed first") })

	_, paragraph := peerEdit(t, live, appendBlocks(t, "typed while open\n"))
	if err := alice.Write(ygsync.EncodeUpdate(waitingPart())); err != nil {
		t.Fatalf("send alice's update that parks: %v", err)
	}
	testwait.Receive(t, "the parked bytes to be held before their append", atAppend)
	closeOnCredit.Store(true)
	if err := alice.Write(ygsync.EncodeUpdate(paragraph)); err != nil {
		t.Fatalf("send alice's update that types a paragraph: %v", err)
	}
	if err := testwait.Receive(t, "the room's observer of alice's paragraph to close the issue", closed); err != nil {
		t.Fatalf("close issue DOC-1 in the database: %v", err)
	}
	if pending := live.PendingStats(); pending.Items+pending.Guarded == 0 {
		t.Fatalf("the room parked nothing of alice's update (%+v), so no parked bytes meet the gate and nothing here is tested", pending)
	}
	releaseBytes()
	testwait.Receive(t, "the room to fail or begin its close for its issue once the gate refused the parked bytes", decided)
	held.let()
	requireEnds(t, alice, "the gate refused the parked bytes on the closed issue and left alice's browser connected")
	waitForRoomGone(t, service, artifactID, "DOC-1", live)
	waitForRefusedAppendClose(t, service)

	stored := storedMarkdown(t, database, artifactID)
	if failed.Load() {
		t.Error("the gate's refusal of the parked bytes on the closed issue failed the room rather than closing it for its issue")
	}
	if instance.refusedAppendClose.Load() != appendCloseIssue {
		t.Error("the gate's refusal of the parked bytes did not close the room for its issue: refuseClosedIssueAppend never ran for the instance that parked them")
	}
	if !strings.Contains(stored, "typed while open") {
		t.Errorf("the store reads %q, without the paragraph the room took while the issue was open, whose append was queued when the gate refused the parked bytes", stored)
	}
	if rows := storedRowsOf(t, database, artifactID, waitingPartClient); rows != 0 {
		t.Errorf("%d stored updates hold the parked bytes that the gate refused", rows)
	}
	if t.Failed() {
		t.FailNow()
	}
	connectWithScope(t, server.URL, artifactID, "alice", "readonly", stored)
}

// The part of an edit that waits is stored with the part that lands, under the time at which the room
// took the edit. TestADroppedUpdateGetsNoReceiptAndItsSocketIsClosedWith4412 has the edit that the room
// takes after the close, of which neither part is stored.
func TestAnEditThatWaitsInPartTakenBeforeTheIssueClosedIsStoredWhole(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, held := closedIssueRoomService(t, database, artifactID)
	server := newTestServer(t, service)
	var ended atomic.Bool
	service.beforeFailedEviction = func(string) { ended.Store(true) }
	service.beforeRefusedAppendClose = func(string) { ended.Store(true) }
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	waitForLandedAppends(t, service, artifactID)

	_, paragraph := peerEdit(t, service.srv.GetDoc(artifactID), appendBlocks(t, "typed while open\n"))
	holdOneRoomUpdate(t, held, func() {
		if err := alice.Write(ygsync.EncodeUpdate(mergedEdits(t, paragraph, waitingPart()))); err != nil {
			t.Fatalf("send alice's update that types a paragraph and parks: %v", err)
		}
	})
	writeIssueClosed(t, database, "DOC-1", true)
	waitPastCloseMargin(t, database, "DOC-1")
	if rows := storedRowsOf(t, database, artifactID, waitingPartClient); rows != 0 {
		t.Errorf("%d stored updates hold the part that waits while the paragraph's write is held, so the two are not one write", rows)
	}
	held.let()
	waitForLandedAppends(t, service, artifactID)

	if stored := storedMarkdown(t, database, artifactID); !strings.Contains(stored, "typed while open") {
		t.Errorf("the store reads %q, without the paragraph that the room took while the issue was open", stored)
	}
	if rows := storedRowsOf(t, database, artifactID, waitingPartClient); rows != 1 {
		t.Errorf("%d stored updates hold the part that waits, want the one that holds the paragraph", rows)
	}
	if ended.Load() {
		t.Error("the edit that the room took while the issue was open ended the room")
	}
}

var errParkedAppendBroke = errors.New("the store broke while appending the parked bytes")

type failingParkedStore struct {
	VersionedStore
	appends atomic.Int64
}

func (s *failingParkedStore) AppendParkedUpdate(context.Context, string, []byte) (persistence.Version, error) {
	s.appends.Add(1)
	return 0, errParkedAppendBroke
}

func (s *failingParkedStore) AppendGuardedUpdate(ctx context.Context, room string, update []byte, _ *messageRecord) (persistence.Version, [][2]uint64, error) {
	version, err := s.AppendParkedUpdate(ctx, room, update)
	return version, nil, err
}

// Only the refusal of a closed issue closes the room for its issue. Every other error of that append
// fails the room.
func TestParkedBytesAStoreErrorOtherThanTheCloseFailsTheRoom(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	failing := &failingParkedStore{VersionedStore: NewPgVersioned(database)}
	service := New(Deps{
		Store: database, Persistence: failing, Events: events.NewBroker(),
		Identity: headerIdentity(database), Settle: time.Hour,
	})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	server := newTestServer(t, service)

	failure := make(chan error, 1)
	var refused atomic.Bool
	decided := make(chan struct{})
	var decide sync.Once
	service.beforeFailedEviction = func(room string) {
		if room == artifactID {
			select {
			case failure <- service.roomFailure(room):
			default:
			}
			decide.Do(func() { close(decided) })
		}
	}
	service.beforeRefusedAppendClose = func(room string) {
		if room == artifactID {
			refused.Store(true)
			decide.Do(func() { close(decided) })
		}
	}

	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	waitForLandedAppends(t, service, artifactID)
	live := service.srv.GetDoc(artifactID)
	instance := service.instanceOf(live)
	if instance == nil {
		t.Fatalf("alice's browser loaded no room of %s that lists an instance, so nothing below is typed into one", artifactID)
	}

	if err := alice.Write(ygsync.EncodeUpdate(waitingPart())); err != nil {
		t.Fatalf("send alice's update that parks: %v", err)
	}
	testwait.Receive(t, "the room to fail or begin its close for its issue once the store failed the parked bytes' append", decided)
	requireEnds(t, alice, "the store failed the parked bytes' append and left alice's browser connected")

	if failing.appends.Load() == 0 {
		t.Error("the store was never asked to append the parked bytes, so the room's end came from elsewhere")
	}
	select {
	case cause := <-failure:
		if !errors.Is(cause, errParkedAppendBroke) {
			t.Errorf("the room failed for %v, not for the store's error on the parked bytes' append", cause)
		}
	default:
		t.Error("the store's error on the parked bytes' append, which is not the closed issue's refusal, did not fail the room")
	}
	if refused.Load() {
		t.Error("the store's error on the parked bytes' append began a close of the room for its issue (beforeRefusedAppendClose), although the issue is open and the error is not ErrIssueClosed")
	}
	if instance.refusedAppendClose.Load() != appendCloseNone {
		t.Error("a refused-append close started for the instance that parked the bytes on a generic store error")
	}
}
