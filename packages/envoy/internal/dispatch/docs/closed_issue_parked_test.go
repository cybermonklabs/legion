//go:build testhooks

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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// the room stores them on their own once the update is applied (onPeerUpdate, storeParkedEntry,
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
	other := crdt.New(crdt.WithClientID(8))
	otherText := other.GetText("t")
	other.Transact(func(txn *crdt.Transaction) { otherText.Insert(txn, 0, "base", nil) })
	atBase := other.StateVector()
	other.Transact(func(txn *crdt.Transaction) { otherText.Insert(txn, 4, " later", nil) })
	waits := crdt.EncodeStateAsUpdateV1(other, atBase)
	mixed, err := crdt.MergeUpdatesV1(paragraph, waits)
	if err != nil {
		t.Fatalf("merge the paragraph with the edit that waits for its predecessor: %v", err)
	}
	closeOnCredit.Store(true)
	if err := alice.Write(ygsync.EncodeUpdate(mixed)); err != nil {
		t.Fatalf("send alice's update that types a paragraph and parks: %v", err)
	}
	if err := testwait.Receive(t, "the room's observer of alice's update to close the issue", closed); err != nil {
		t.Fatalf("close issue DOC-1 in the database: %v", err)
	}
	if pending := live.PendingStats(); pending.Items+pending.Guarded == 0 {
		t.Fatalf("the room parked nothing of alice's update (%+v), so no parked bytes meet the gate and nothing here is tested", pending)
	}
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
	if t.Failed() {
		t.FailNow()
	}
	connectWithScope(t, server.URL, artifactID, "alice", "readonly", stored)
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

func (s *failingParkedStore) AppendGuardedUpdate(ctx context.Context, room string, update []byte) (persistence.Version, [][2]uint64, error) {
	version, err := s.AppendParkedUpdate(ctx, room, update)
	return version, nil, err
}

// as the test above holds; every other error of that append still fails the room (storeParkedEntry,
// untaken (refusedAppendClose). A storeParkedEntry that answered every error as the closed issue's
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
	var creditArmed atomic.Bool
	credited := make(chan struct{})
	service.afterCreditUpdate = func(room string) {
		if room == artifactID && creditArmed.CompareAndSwap(true, false) {
			close(credited)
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

	_, paragraph := peerEdit(t, live, appendBlocks(t, "typed while open\n"))
	other := crdt.New(crdt.WithClientID(8))
	otherText := other.GetText("t")
	other.Transact(func(txn *crdt.Transaction) { otherText.Insert(txn, 0, "base", nil) })
	atBase := other.StateVector()
	other.Transact(func(txn *crdt.Transaction) { otherText.Insert(txn, 4, " later", nil) })
	waits := crdt.EncodeStateAsUpdateV1(other, atBase)
	mixed, err := crdt.MergeUpdatesV1(paragraph, waits)
	if err != nil {
		t.Fatalf("merge the paragraph with the edit that waits for its predecessor: %v", err)
	}
	creditArmed.Store(true)
	if err := alice.Write(ygsync.EncodeUpdate(mixed)); err != nil {
		t.Fatalf("send alice's update that types a paragraph and parks: %v", err)
	}
	testwait.Receive(t, "the room's observer of alice's update", credited)
	if pending := live.PendingStats(); pending.Items+pending.Guarded == 0 {
		t.Fatalf("the room parked nothing of alice's update (%+v), so no parked bytes meet the store and nothing here is tested", pending)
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
