//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	gws "github.com/gorilla/websocket"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAnEarlierRoomsLateUnloadLeavesTheResidentRoomsBytesResident(t *testing.T) {
	t.Parallel()
	r := unloadAcrossAReload(t)
	r.releaseFirstRoom()
	if got := r.service.residentBytes.Load(); got != r.second {
		t.Errorf("the resident bytes after the first room's late unload = %d, want the %d the second room counted with its write: that unload takes back the bytes of the load that ended", got, r.second)
	}

	r.departLate()
	r.requireLateSettlementLoadedARoom()
	r.requireNothingCounted("once the late departure's settlement has ended")
}

// If this test fails because it is brittle, delete it.
func TestARoomALateSettlementLoadedStaysForABrowserThatJoinedIt(t *testing.T) {
	t.Parallel()
	r := unloadAcrossAReload(t)
	settlementRoom, letSettle := r.holdLateSettlementInItsRoom()
	browser := admitSocket(t, r.url, r.room, "the browser that opens the document while the settlement runs")
	letSettle()
	r.awaitSocketEnd("the second room's browser")

	if got := r.service.srv.GetDoc(r.room); got != settlementRoom {
		t.Errorf("the room the late settlement loaded is %p once that settlement has ended, want it resident (%p): a browser joined it", got, settlementRoom)
	}
	if loads, bytes := r.counted(); loads != 1 || bytes <= 0 {
		t.Errorf("the document counts %d loads and %d resident bytes with the browser in the room, want that room's one load and its bytes", loads, bytes)
	}
	if browsers := registeredConnections(r.service); browsers != 1 {
		t.Errorf("the room records %d browsers once the settlement has ended, want the one that joined it", browsers)
	}

	_ = browser.Close()
	r.awaitSocketEnd("the browser that joined the room")
	if got := r.service.srv.GetDoc(r.room); got != settlementRoom {
		t.Errorf("the room the late settlement loaded is %p once the browser that joined it has left, want it resident (%p): the browser took it up, so it idles out as any room a browser left", got, settlementRoom)
	}
	if loads, _ := r.counted(); loads != 1 {
		t.Errorf("the document counts %d loads once the browser that joined the room has left, want the room's one", loads)
	}
}

// If this test fails because it is brittle, delete it.
func TestARoomALateSettlementLoadedStaysForAWriterThatTookItUp(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	r := unloadAcrossAReloadOnClock(t, fake)
	settlementRoom, letSettle := r.holdLateSettlementInItsRoom()
	forkedFrom := make(chan *roomCursor, 1)
	r.service.beforePublish = func(write *liveWrite) {
		if write.artifactID == r.room {
			select {
			case forkedFrom <- write.point.cursor:
			default:
			}
		}
	}
	if _, err := joinedReplaceText(r.service, r.room, "A write that takes the settlement's room up.\n", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("write while the late settlement holds its room: %v", err)
	}
	wantCursor := r.service.cursorOf(settlementRoom)
	select {
	case from := <-forkedFrom:
		if from == nil || from != wantCursor {
			t.Fatalf("the write forked from room cursor %p, want the room the late settlement loaded (%p); nothing here is tested", from, wantCursor)
		}
	default:
		t.Fatal("the write published nothing, so nothing here is tested")
	}
	letSettle()
	r.awaitSocketEnd("the second room's browser")
	fake.AwaitArmedAt(t, "the write's own settlement", fake.Now().Add(r.service.settle))
	fake.Advance(r.service.settle)
	testwait.Until(t, "the write and every settlement of the document to end", func() (string, bool) {
		owed, err := settlementPending(t.Context(), r.service.store.Pool, r.room)
		if err != nil || owed {
			return fmt.Sprintf("settlement owed=%t (read error: %v)", owed, err), false
		}
		if settlementUnderway(r.service, r.room) {
			return "settlement still underway", false
		}
		state := r.service.lockExistingState(r.room)
		if state == nil {
			return "no room record", true
		}
		defer r.service.unlockState(r.room, state)
		if state.liveWriter != nil {
			return "writer still holds the room's record", false
		}
		return "no writer or settlement holds the room's record", true
	})
	r.service.retireSettlementRoom(r.room)
	if got := r.service.srv.GetDoc(r.room); got != settlementRoom {
		t.Errorf("the room the late settlement loaded is %p once the writer that took it up and every settlement have ended, want it resident (%p): the writer took it up, so it idles out as any room a write loaded", got, settlementRoom)
	}
}

func TestARoomALateSettlementLoadedStaysForAWriterThatTookItUpWhileItLoaded(t *testing.T) {
	t.Parallel()
	t.Run("the load ends before the write commits", func(t *testing.T) {
		writerTakesUpALoadingSettlementRoom(t, false)
	})
	t.Run("the write commits before the load ends", func(t *testing.T) {
		writerTakesUpALoadingSettlementRoom(t, true)
	})
}

func writerTakesUpALoadingSettlementRoom(t *testing.T, writeFirst bool) {
	fake := clocktest.New(time.Now())
	r := unloadAcrossAReloadOnClock(t, fake)
	r.releaseFirstRoom()

	var settlementDoc atomic.Pointer[crdt.Doc]
	load := r.service.srv.OnLoadDocument
	r.service.srv.OnLoadDocument = func(ctx context.Context, room string, doc *crdt.Doc) error {
		if room == r.room && isSettlementLoad(ctx) {
			settlementDoc.CompareAndSwap(nil, doc)
		}
		return load(ctx, room, doc)
	}
	loading, letLoad := make(chan struct{}), make(chan struct{})
	var loadOnce sync.Once
	releaseLoad := func() { loadOnce.Do(func() { close(letLoad) }) }
	testcleanup.Add(t, releaseLoad)
	var loadHeld atomic.Bool
	countLoad := r.service.bootstrapping
	r.service.bootstrapping = func(room string, state []byte) {
		countLoad(room, state)
		if room == r.room && settlementDoc.Load() != nil && !loadHeld.Swap(true) {
			close(loading)
			<-letLoad
		}
	}
	forked, letWrite := make(chan struct{}), make(chan struct{})
	var writeOnce sync.Once
	releaseWrite := func() { writeOnce.Do(func() { close(letWrite) }) }
	testcleanup.Add(t, releaseWrite)
	var writeHeld atomic.Bool
	r.service.afterForkRead = func(room string) {
		if room == r.room && !writeHeld.Swap(true) {
			close(forked)
			<-letWrite
		}
	}
	type publish struct {
		cold bool
		held *crdt.Doc
	}
	publishes := make(chan publish, 1)
	r.service.beforePublish = func(write *liveWrite) {
		if write.artifactID == r.room {
			select {
			case publishes <- publish{cold: write.cold, held: r.service.srv.GetDoc(r.room)}:
			default:
			}
		}
	}
	var refused atomic.Bool
	r.service.afterPublishRefused = func(room string) {
		if room == r.room {
			refused.Store(true)
		}
	}

	r.closeUnderHeldDeparture()()
	testwait.Receive(t, "the late departure's settlement to load a room", loading)
	if loads := r.loads.Load(); loads != 3 {
		t.Fatalf("the late departure's settlement's load is the document's load %d, want the third; nothing here is tested", loads)
	}
	wrote := make(chan error, 1)
	go func() {
		_, err := joinedReplaceText(r.service, r.room, "A write that takes the settlement's room up while it loads.\n", model.Actor{Kind: "user", ID: "alice"})
		wrote <- err
	}()
	testwait.Until(t, "the write to read its fork while the settlement's room loads", func() (string, bool) {
		select {
		case <-forked:
			return "fork read held", true
		case err := <-wrote:
			t.Fatalf("the write returned before its fork read was held: %v; nothing here is tested", err)
		default:
		}
		return "neither fork read nor write return reported", false
	})
	var published publish
	if writeFirst {
		releaseWrite()
		published = testwait.Receive(t, "the write to reach its publish while the settlement's room loads", publishes)
		if published.held != nil {
			t.Fatalf("the write reached its publish with room %p resident, want the settlement's room still loading; nothing here is tested", published.held)
		}
		releaseLoad()
	} else {
		releaseLoad()
		testwait.Until(t, "the settlement's room to finish loading", func() (*crdt.Doc, bool) {
			doc := r.service.srv.GetDoc(r.room)
			return doc, doc != nil
		})
		releaseWrite()
	}
	if err := testwait.Receive(t, "the write that took the slot while the room loaded to return", wrote); err != nil {
		t.Fatalf("write while the late settlement's room loads: %v", err)
	}
	if !writeFirst {
		select {
		case published = <-publishes:
		default:
			t.Fatal("the write published nothing, so nothing here is tested")
		}
	}
	settlementRoom := settlementDoc.Load()
	if loads := r.loads.Load(); loads != 3 || !published.cold || refused.Load() {
		t.Fatalf("after the write the document was loaded %d times, and the write forked cold: %v and had its publish refused: %v; want the settlement's room, the third load, published into by a cold write; nothing here is tested", loads, published.cold, refused.Load())
	}
	if !writeFirst && published.held != settlementRoom {
		t.Fatalf("the write published into room %p, want the room the late settlement loaded (%p); nothing here is tested", published.held, settlementRoom)
	}

	r.awaitSocketEnd("the second room's browser")
	fake.AwaitArmedAt(t, "the write's own settlement", fake.Now().Add(r.service.settle))
	fake.Advance(r.service.settle)
	testwait.Until(t, "the write and every settlement of the document to end, and nothing else to hold the room's record", func() (string, bool) {
		owed, err := settlementPending(t.Context(), r.service.store.Pool, r.room)
		if err != nil || owed {
			return fmt.Sprintf("settlement owed=%t (read error: %v)", owed, err), false
		}
		state := r.service.lockExistingState(r.room)
		if state == nil {
			return "no room record", true
		}
		defer r.service.unlockState(r.room, state)
		if !r.service.unusedLocked(state) {
			return "the room's record is still in use", false
		}
		return "nothing holds the room's record", true
	})
	if got := docMarkdown(settlementRoom); !strings.Contains(got, "up while it loads.") {
		t.Fatalf("the room the late settlement loaded holds %q, want the write's text: the write did not publish into it, so nothing here is tested", got)
	}
	if state := r.service.lockExistingState(r.room); state != nil {
		marked := state.warmed != nil
		r.service.unlockState(r.room, state)
		if marked {
			t.Errorf("the room's record holds the late settlement's mark once the writer that took the room up while it loaded has ended, want none: a retirement closes a marked room")
		}
	}
	r.service.retireSettlementRoom(r.room)
	if got := r.service.srv.GetDoc(r.room); got != settlementRoom {
		t.Errorf("the room the late settlement loaded is %p once the writer that took it up while it loaded and every settlement have ended, want it resident (%p): the writer took it up, so it idles out as any room a write loaded", got, settlementRoom)
	}
	if loads, _ := r.counted(); loads != 1 {
		t.Errorf("the document counts %d loads once the write and every settlement have ended, want the settlement room's one", loads)
	}
}

func TestAnEarlierRoomsUnloadLeavesTheMarkOfASettlementRoomStillLoading(t *testing.T) {
	t.Parallel()
	r := unloadAcrossAReload(t)
	held, letDeparture := r.holdDeparture()
	_ = r.socket.Close()
	r.awaitHeld(held, "the second room's browser")
	if err := r.awaitSecondClose(r.service.srv.Server.CloseRoom); err != nil {
		t.Fatalf("close the second room: %v", err)
	}
	r.awaitUnload("the second room")

	letReady := r.awaitSettlementLoadHeld(letDeparture)
	r.releaseFirstRoom()
	letReady()
	r.awaitSocketEnd("the second room's browser")
	r.requireLateSettlementLoadedARoom()
	r.requireNothingCounted("once the late departure's settlement has ended")
}

func TestARetirementLeavesTheMarkOfASettlementRoomStillLoading(t *testing.T) {
	t.Parallel()
	r := unloadAcrossAReload(t)
	r.releaseFirstRoom()
	letDeparture := r.closeUnderHeldDeparture()

	letReady := r.awaitSettlementLoadHeld(letDeparture)
	r.service.retireSettlementRoom(r.room)
	letReady()
	r.awaitSocketEnd("the second room's browser")
	r.requireLateSettlementLoadedARoom()
	r.requireNothingCounted("once the late departure's settlement has ended")
}

func TestTwoRetirementsInsideASettlementRoomAtOnceRetireIt(t *testing.T) {
	t.Parallel()
	r := unloadAcrossAReload(t)
	r.releaseFirstRoom()
	waits := testwait.Context(t)

	var entered atomic.Int32
	secondIn, firstReserved := make(chan struct{}), make(chan struct{})
	var reserveOnce sync.Once
	letSecond := func() { reserveOnce.Do(func() { close(firstReserved) }) }
	testcleanup.Add(t, letSecond)
	secondDone, secondWaits := make(chan struct{}), make(chan struct{}, 1)
	r.service.retireEntered = func(room string) {
		if room != r.room {
			return
		}
		switch entered.Add(1) {
		case 1:
			go func() {
				defer close(secondDone)
				r.service.retireSettlementRoom(r.room)
			}()
			select {
			case <-secondIn:
			case <-waits.Done():
				t.Error("the second retirement never entered the room, so nothing here is tested")
			}
		case 2:
			close(secondIn)
			select {
			case <-firstReserved:
			case <-waits.Done():
				t.Error("the first retirement never reserved the room's record")
			}
		}
	}
	var reservations atomic.Int32
	r.service.afterRetireReserved = func(room string) {
		if room == r.room && reservations.Add(1) == 1 {
			letSecond()
		}
	}
	r.service.awaitingRetirement = func(room string) {
		if room == r.room {
			signal(secondWaits)
		}
	}
	var lefts atomic.Int32
	r.service.afterRetireLeft = func(room string) {
		if room != r.room || lefts.Add(1) != 1 {
			return
		}
		select {
		case <-secondWaits:
		case <-secondDone:
		case <-waits.Done():
			t.Error("the second retirement neither met the first's reservation nor returned")
		}
	}
	r.departLate()
	testwait.Receive(t, "the second retirement to return", secondDone)
	if got := entered.Load(); got != 2 {
		t.Fatalf("%d retirements entered the room, want the two this test runs at once; nothing here is tested", got)
	}
	r.requireLateSettlementLoadedARoom()
	r.requireNothingCounted("once both retirements have returned")
}

// If this test fails because it is brittle, delete it.
func TestAWriterOpeningAsASettlementRoomRetiresTakesUpNoRoomTheCloseTakesAway(t *testing.T) {
	t.Parallel()
	r := unloadAcrossAReload(t)
	r.releaseFirstRoom()
	waits := testwait.Context(t)

	forked, waiting := make(chan struct{}, 1), make(chan struct{}, 1)
	var waited atomic.Bool
	r.service.afterForkRead = func(room string) {
		if room == r.room {
			signal(forked)
		}
	}
	r.service.awaitingRetirement = func(room string) {
		if room == r.room {
			waited.Store(true)
			signal(waiting)
		}
	}
	type publish struct {
		cold             bool
		forkedFrom, held *roomCursor
	}
	publishes := make(chan publish, 1)
	r.service.beforePublish = func(write *liveWrite) {
		if write.artifactID == r.room {
			select {
			case publishes <- publish{cold: write.cold, forkedFrom: write.point.cursor, held: r.service.cursorOf(r.service.srv.GetDoc(r.room))}:
			default:
			}
		}
	}
	wrote := make(chan error, 1)
	var reserved atomic.Bool
	r.service.afterRetireReserved = func(room string) {
		if room != r.room || reserved.Swap(true) {
			return
		}
		go func() {
			_, err := joinedReplaceText(r.service, r.room, "A write that opens as the settlement's room retires.\n", model.Actor{Kind: "user", ID: "alice"})
			wrote <- err
		}()
		select {
		case <-forked:
		case <-waiting:
		case <-waits.Done():
			t.Error("the writer neither forked from the retiring room nor waited for its retirement")
		}
	}
	var left atomic.Bool
	r.service.afterRetireLeft = func(room string) {
		if room != r.room || !reserved.Load() || left.Swap(true) {
			return
		}
		state := r.service.lockExistingState(r.room)
		writing := state != nil && state.liveWriter != nil
		if state != nil {
			r.service.unlockState(r.room, state)
		}
		if !waited.Load() || writing {
			t.Errorf("once ygo's close of the retiring room has returned, the writer that opened as it retired waited for the retirement: %v, and holds the writer slot: %v; want it waiting, with no slot, until the retirement ends its reservation", waited.Load(), writing)
		}
	}
	r.departLate()
	if !reserved.Load() {
		t.Fatal("no retirement reserved the room the late departure's settlement loaded, so nothing here is tested")
	}
	if !left.Load() {
		t.Fatal("the retirement that reserved the room's record ended its reservation before it left the room (afterRetireLeft never ran): a writer can take up the room before ygo's close of it returns")
	}
	if err := testwait.Receive(t, "the write that opened as the room retired to return", wrote); err != nil {
		t.Fatalf("the write that opened as the room retired: %v", err)
	}
	select {
	case got := <-publishes:
		if !got.cold && (got.forkedFrom == nil || got.held != got.forkedFrom) {
			t.Errorf("the write forked from room cursor %p and found room cursor %p under the name to publish into, want the room it forked from: the retirement closed the room under the writer holding it", got.forkedFrom, got.held)
		}
	default:
		t.Fatal("the write that opened as the room retired published nothing, so nothing here is tested")
	}
}

// If this test fails because it is brittle, delete it.
func TestASettlementStartingAsASettlementRoomRetiresTakesUpNoRoomTheCloseTakesAway(t *testing.T) {
	t.Parallel()
	r := unloadAcrossAReload(t)
	r.releaseFirstRoom()
	waits := testwait.Context(t)

	locked, waiting := make(chan struct{}, 1), make(chan struct{}, 1)
	var started, reachedLock, waited atomic.Bool
	var settledOn, committedOn atomic.Pointer[crdt.Doc]
	r.service.afterSettleLock = func(room string) {
		if room == r.room && started.Load() {
			reachedLock.Store(true)
			settledOn.CompareAndSwap(nil, r.service.srv.GetDoc(room))
			signal(locked)
		}
	}
	r.service.beforeSettleCommit = func(room string) {
		if room == r.room && started.Load() {
			committedOn.Store(r.service.srv.GetDoc(room))
		}
	}
	r.service.awaitingRetirement = func(room string) {
		if room == r.room {
			waited.Store(true)
			signal(waiting)
		}
	}
	settled := make(chan error, 1)
	var reserved atomic.Bool
	r.service.afterRetireReserved = func(room string) {
		if room != r.room || reserved.Swap(true) {
			return
		}
		if _, err := r.service.store.Pool.Exec(context.Background(), `insert into doc_settlements_pending (artifact_id) values ($1)`, r.room); err != nil {
			t.Errorf("owe the document's settlement: %v", err)
			return
		}
		started.Store(true)
		go func() { settled <- r.service.settleOwedNow(waits, r.room, lateUnloadSettleDeadline) }()
		select {
		case <-locked:
		case <-waiting:
		case <-waits.Done():
			t.Error("the settlement neither took the retiring room nor waited for its retirement")
		}
	}
	var left atomic.Bool
	r.service.afterRetireLeft = func(room string) {
		if room != r.room || !reserved.Load() || left.Swap(true) {
			return
		}
		if !waited.Load() || reachedLock.Load() {
			t.Errorf("once ygo's close of the retiring room has returned, the settlement that started as it retired waited for the retirement: %v, and has taken its room and the document's lock (afterSettleLock): %v; want it waiting, with no room, until the retirement ends its reservation", waited.Load(), reachedLock.Load())
		}
	}
	r.departLate()
	if !reserved.Load() {
		t.Fatal("no retirement reserved the room the late departure's settlement loaded, so nothing here is tested")
	}
	if !left.Load() {
		t.Fatal("the retirement that reserved the room's record ended its reservation before it left the room (afterRetireLeft never ran): a settlement can take up the room before ygo's close of it returns")
	}
	settleErr := testwait.Receive(t, "the settlement that started as the room retired to end", settled)
	room := settledOn.Load()
	if room == nil {
		t.Fatalf("the settlement that started as the room retired took no room (it ended: %v), so nothing here is tested", settleErr)
	}
	if got := committedOn.Load(); got != room {
		t.Errorf("the settlement that started as the room retired settled on room %p, and ygo held %p as it committed: the retirement closed the room under the settlement holding it", room, got)
	}
	owed, err := settlementPending(context.Background(), r.service.store.Pool, r.room)
	if settleErr != nil || err != nil || owed {
		t.Errorf("the settlement that started as the room retired ended with %v, and the document still owes a settlement: %v (%v); want the debt settled", settleErr, owed, err)
	}
}

var errLateSettlementStopsShort = errors.New("the test stops the late departure's settlement short once")

func TestARoomALateSettlementLoadedIsRetiredAsTheTimersRetryOfThatSettlementEnds(t *testing.T) {
	t.Parallel()
	t.Run("the retry armed when the socket ends", func(t *testing.T) {
		fake := clocktest.New(time.Now())
		r := unloadAcrossAReloadOnClock(t, fake)
		r.releaseFirstRoom()

		var versionWrites atomic.Int32
		r.service.afterSettleVersionWrite = func(room string) error {
			if room == r.room && versionWrites.Add(1) == 1 {
				return errLateSettlementStopsShort
			}
			return nil
		}
		r.departLate()
		if got := versionWrites.Load(); got < 1 {
			t.Fatal("the late departure's settlement never reached its version write, so nothing here is tested")
		}
		if r.service.srv.GetDoc(r.room) == nil {
			t.Fatal("no room of the document is resident once the departing browser's socket has ended, want the one the late settlement loaded: its retry holds the room's record")
		}

		fake.AwaitArmedAt(t, "the late settlement's retry", fake.Now().Add(r.service.settle))
		fake.Advance(r.service.settle)
		r.awaitUnload("the room the late settlement loaded, which the timer's retry of that settlement retires as it ends,")
		if got := versionWrites.Load(); got != 2 {
			t.Fatalf("the document's settlements reached %d version writes, want 2: the late settlement's, stopped short, and its retry's", got)
		}
		r.requireLateSettlementLoadedARoom()
		r.requireNothingCounted("once the timer's retry of the late departure's settlement has ended")
	})

	t.Run("the retry running when the socket ends", func(t *testing.T) {
		fake := clocktest.New(time.Now())
		r := unloadAcrossAReloadOnClock(t, fake)
		r.releaseFirstRoom()

		retryEntered, releaseRetry := make(chan struct{}), make(chan struct{})
		letRetry := sync.OnceFunc(func() { close(releaseRetry) })
		testcleanup.Add(t, letRetry)
		var versionWrites atomic.Int32
		r.service.afterSettleVersionWrite = func(room string) error {
			if room != r.room {
				return nil
			}
			switch versionWrites.Add(1) {
			case 1:
				return errLateSettlementStopsShort
			case 2:
				close(retryEntered)
				<-releaseRetry
			}
			return nil
		}

		heldEnd, letEnd := r.holdDepartureEnd()
		letDeparture := r.closeUnderHeldDeparture()
		letDeparture()
		r.awaitHeld(heldEnd, "the second room's browser")
		if got := versionWrites.Load(); got != 1 {
			t.Fatalf("the late departure's settlement reached %d version writes, want the one it stopped short at", got)
		}

		retryAt := fake.Now().Add(r.service.settle)
		fake.AwaitArmedAt(t, "the late settlement's retry", retryAt)
		join := fake.StartMove("the move that fires the late settlement's retry", retryAt)
		testcleanup.Add(t, func() { letRetry(); join(t) })
		testwait.Receive(t, "the retry to reach its version write", retryEntered)
		letEnd()
		r.awaitSocketEnd("the second room's browser")
		if r.service.srv.GetDoc(r.room) == nil {
			t.Fatal("the departing browser's socket end retired the room while the retry ran, though the running retry holds the room's record")
		}

		letRetry()
		join(t)
		r.awaitUnload("the room the late settlement loaded, which the timer's retry of that settlement retires as it ends,")
		if got := versionWrites.Load(); got != 2 {
			t.Fatalf("the document's settlements reached %d version writes, want 2: the late settlement's, stopped short, and its retry's", got)
		}
		r.requireLateSettlementLoadedARoom()
		r.requireNothingCounted("once the timer's retry of the late departure's settlement has ended")
	})
}

func TestARoomALateSettlementLoadedIsRetiredAsTheSynchronousSettlementThatTakesItsRetryOverEnds(t *testing.T) {
	t.Parallel()
	r := unloadAcrossAReload(t)
	r.releaseFirstRoom()

	var versionWrites atomic.Int32
	r.service.afterSettleVersionWrite = func(room string) error {
		if room == r.room && versionWrites.Add(1) == 1 {
			return errLateSettlementStopsShort
		}
		return nil
	}
	r.departLate()
	if got := versionWrites.Load(); got != 1 {
		t.Fatalf("the late departure's settlement reached %d version writes, want the one it stopped short at; nothing here is tested", got)
	}
	state := r.service.lockExistingState(r.room)
	armed := state != nil && r.service.isSettleTimerArmed(state.settle)
	if state != nil {
		r.service.unlockState(r.room, state)
	}
	if !armed {
		t.Fatal("no retry of the late departure's settlement is armed once its browser's socket has ended, so nothing here is tested")
	}
	if r.service.srv.GetDoc(r.room) == nil {
		t.Fatal("no room of the document is resident once the departing browser's socket has ended, want the one the late settlement loaded: its armed retry holds the room's record")
	}

	if err := r.service.settleOwedNow(testwait.Context(t), r.room, lateUnloadSettleDeadline); err != nil {
		t.Fatalf("the synchronous settlement that takes the retry over: %v", err)
	}
	if got := versionWrites.Load(); got != 2 {
		t.Fatalf("the document's settlements reached %d version writes, want 2: the late settlement's, stopped short, and the synchronous one's", got)
	}
	r.requireLateSettlementLoadedARoom()
	r.requireNothingCounted("once the synchronous settlement that took the retry over has ended")
}

var lateUnloadSettleDeadline = time.Date(2100, time.January, 1, 0, 0, 0, 0, time.UTC)

func TestADocumentThatClosedWithItsSettlementDueClosesAgainOnceItHasSettled(t *testing.T) {
	t.Parallel()
	for _, use := range []struct {
		name string
		page bool
	}{
		{name: "nobody uses it"},
		{name: "a page joins it while it settles", page: true},
	} {
		t.Run(use.name, func(t *testing.T) {
			t.Parallel()
			service, server := newTestServiceInstance(t, storetest.Open(t))
			room := createDocuments(t, service.store, 1)[0]
			holdRoomsResident(t, service)
			opened, resume := make(chan struct{}, 1), make(chan struct{})
			letSettle := sync.OnceFunc(func() { close(resume) })
			testcleanup.Add(t, letSettle)
			service.afterSettleWarm = func(settling string) {
				if settling == room {
					signal(opened)
					<-resume
				}
			}
			seedServiceText(t, service, room, "before")
			editLiveTree(t, service, room, replaceRun("before", "after"))
			waitForLandedAppends(t, service, room)
			closeDocumentRoom(t, service, room)

			armSettlement(service, room)
			testwait.Receive(t, "the settlement to open the closed document", opened)
			reopened := service.srv.GetDoc(room)
			if reopened == nil {
				t.Fatal("the settlement opened no document, so nothing here is tested")
			}
			var page *docstest.Peer
			if use.page {
				page = connectWriter(t, server.URL, room, "alice")
			}
			letSettle()
			testwait.Returns(t, "the settlement to end", func() { service.waitSettles(context.Background()) })
			if version := latestVersionMarkdown(t, service, room); !strings.Contains(version, "after") {
				t.Errorf("the latest version reads %q once the settlement has ended, want the edit that it was due for", version)
			}

			open := service.srv.GetDoc(room)
			if !use.page {
				if open != nil {
					t.Error("the document stays open after the settlement that opened it again, want it closed: nobody uses it, and it takes its part of the limit on open documents")
				}
				return
			}
			if open != reopened {
				t.Fatalf("the open document is %p after the settlement, want the %p that the page joined", open, reopened)
			}
			const typed = "An edit of the page that joined."
			if _, err := page.Send(limitParagraph(typed)); err != nil {
				t.Fatalf("edit as the page that joined: %v", err)
			}
			waitForRoomToHold(t, service, room, page.Doc)
			waitForLandedAppends(t, service, room)
			if stored := storedMarkdown(t, service.store, room); !strings.Contains(stored, typed) {
				t.Errorf("the stored document reads %q, want the edit of the page that joined", stored)
			}
		})
	}
}

//nolint:paralleltest // it forces collections of the whole process (runtime.GC, in its wait for the failed room's document to be collected).
func TestTheRecordOfAFailedRoomKeepsNoDocumentForAnEditThatWaitedForItsStore(t *testing.T) {
	service, room, writer, _, history, _ := openGuardedPageRoom(t, false)
	storing, resume := make(chan struct{}, 1), make(chan struct{})
	storeIt := sync.OnceFunc(func() { close(resume) })
	testcleanup.Add(t, storeIt)
	service.beforeParkedAppend = func(string) {
		signal(storing)
		<-resume
	}
	writer.sendSync(ygsync.EncodeUpdate(history.update))
	testwait.Receive(t, "the first waiting edit to be on its way to its row", storing)
	writer.sendSync(ygsync.EncodeUpdate(history.later))
	record := service.room(room)
	waiting := func() int {
		record.mu.Lock()
		defer record.mu.Unlock()
		return len(record.parked)
	}
	testwait.Until(t, "the second waiting edit to wait for its store", func() (int, bool) { return waiting(), waiting() > 0 })
	closed := weak.Make(service.srv.GetDoc(room))

	service.failRoom(room, errors.New("injected room failure"))
	testwait.Until(t, "the failed room's record to be let go", func() (bool, bool) {
		record.mu.Lock()
		defer record.mu.Unlock()
		return record.released, record.released
	})
	storeIt()
	testwait.Returns(t, "the stores of the waiting edits to end", service.parkedAppends.Wait)
	testwait.Until(t, "the failed room's document to be collected while its record is still held, as a page's context holds it", func() (bool, bool) {
		runtime.GC()
		return closed.Value() != nil, closed.Value() == nil
	})
	runtime.KeepAlive(record)
}

func TestUnloadsOfTwoRoomsInEitherOrderLeaveNoResidentBytes(t *testing.T) {
	t.Parallel()
	r := unloadAcrossAReload(t)
	waiting := make(chan struct{})
	proceed := make(chan struct{})
	var proceedOnce sync.Once
	letProceed := func() { proceedOnce.Do(func() { close(proceed) }) }
	testcleanup.Add(t, letProceed)
	var held atomic.Bool
	r.service.beforeUnloadEndsLoad = func(room string) {
		if room != r.room || held.Swap(true) {
			return
		}
		close(waiting)
		<-proceed
	}
	r.letFirstUnload()
	testwait.Receive(t, "the first room to begin its unload", waiting)

	_ = r.socket.Close()
	r.awaitSocketEnd("the second room's browser")
	if err := r.awaitSecondClose(r.service.srv.Server.CloseRoom); err != nil {
		t.Fatalf("close the second room: %v", err)
	}
	r.awaitUnload("the second room")

	letProceed()
	r.awaitFirstClose()
	r.requireNothingCounted("once both rooms have unloaded")
}

type reloadedRoom struct {
	t              *testing.T
	service        *Service
	url            string
	room           string
	socket         *gws.Conn
	first, second  int64
	letFirstUnload func()
	closed         chan error
	unloaded       chan struct{}
	ended          chan struct{}
	hold           atomic.Pointer[departureHold]
	holdAfter      atomic.Pointer[departureHold]
	loads          atomic.Int32
}

type departureHold struct {
	held, release chan struct{}
}

func unloadAcrossAReload(t *testing.T) *reloadedRoom {
	t.Helper()
	return unloadAcrossAReloadOnClock(t, nil)
}

func unloadAcrossAReloadOnClock(t *testing.T, serviceClock clock.Clock) *reloadedRoom {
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
	holdRoomsResident(t, service)
	stop := testwait.Context(t)
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := docstest.Shutdown(t, stop, service); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	room := createDocuments(t, database, 1)[0]
	ended := make(chan struct{}, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		service.ServeHTTP(w, req)
		if socketRoom(req) == room {
			ended <- struct{}{}
		}
	}))
	testcleanup.Add(t, server.Close)
	r := &reloadedRoom{t: t, service: service, url: server.URL, room: room, closed: make(chan error, 1), unloaded: make(chan struct{}, 3), ended: ended}
	service.bootstrapping = func(room string, _ []byte) {
		if room == r.room {
			r.loads.Add(1)
		}
	}
	settleLastPeer := service.srv.OnLastPeer
	service.srv.OnLastPeer = func(ctx context.Context, room string) {
		if room == r.room {
			if hold := r.hold.Swap(nil); hold != nil {
				close(hold.held)
				<-hold.release
			}
		}
		settleLastPeer(ctx, room)
		if room == r.room {
			if hold := r.holdAfter.Swap(nil); hold != nil {
				close(hold.held)
				<-hold.release
			}
		}
	}
	admitSocket(t, server.URL, r.room, "the socket that loads the first room").Close()
	r.awaitSocketEnd("the first room's browser")
	if r.first = service.residentBytes.Load(); r.first <= 0 {
		t.Fatalf("the first room's load counted %d resident bytes, want the history it decoded; nothing here is tested", r.first)
	}

	entering := make(chan struct{})
	enter := make(chan struct{})
	var enterOnce sync.Once
	r.letFirstUnload = func() { enterOnce.Do(func() { close(enter) }) }
	testcleanup.Add(t, r.letFirstUnload)
	var entered atomic.Bool
	unload := service.srv.OnUnloadDocument
	service.srv.OnUnloadDocument = func(ctx context.Context, room string) {
		if room == r.room && !entered.Swap(true) {
			close(entering)
			<-enter
		}
		unload(ctx, room)
		if room == r.room {
			r.unloaded <- struct{}{}
		}
	}
	go func() { r.closed <- service.srv.closeRoom(context.Background(), r.room, true) }()
	testwait.Receive(t, "the first room to reach its unload", entering)

	r.socket = admitSocket(t, server.URL, r.room, "the socket that loads the second room")
	if _, err := joinedReplaceText(service, r.room, "A write the second room takes, longer than the seed.\n", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("write to the second room: %v", err)
	}
	if r.second = service.residentBytes.Load() - r.first; r.second <= r.first {
		t.Fatalf("the second room counted %d resident bytes against the first room's %d, want more; nothing here is tested", r.second, r.first)
	}
	return r
}

func (r *reloadedRoom) holdDeparture() (held <-chan struct{}, letGo func()) {
	hold := &departureHold{held: make(chan struct{}), release: make(chan struct{})}
	var once sync.Once
	letGo = func() { once.Do(func() { close(hold.release) }) }
	testcleanup.Add(r.t, letGo)
	r.hold.Store(hold)
	return hold.held, letGo
}

func (r *reloadedRoom) holdDepartureEnd() (held <-chan struct{}, letGo func()) {
	hold := &departureHold{held: make(chan struct{}), release: make(chan struct{})}
	letGo = sync.OnceFunc(func() { close(hold.release) })
	testcleanup.Add(r.t, letGo)
	r.holdAfter.Store(hold)
	return hold.held, letGo
}

func (r *reloadedRoom) awaitHeld(held <-chan struct{}, who string) {
	r.t.Helper()
	testwait.Receive(r.t, who+" to reach its departure hold", held)
}

func (r *reloadedRoom) releaseFirstRoom() {
	r.t.Helper()
	r.letFirstUnload()
	r.awaitFirstClose()
	r.awaitUnload("the first room")
}

func (r *reloadedRoom) closeUnderHeldDeparture() func() {
	r.t.Helper()
	held, letDeparture := r.holdDeparture()
	_ = r.socket.Close()
	r.awaitHeld(held, "the second room's browser")
	closeRoom := func(room string, force bool) error {
		return r.service.srv.closeRoom(context.Background(), room, force)
	}
	if err := r.awaitSecondClose(closeRoom); err != nil {
		r.t.Fatalf("close the second room: %v", err)
	}
	r.awaitUnload("the second room")
	return letDeparture
}

func (r *reloadedRoom) awaitSecondClose(closeRoom func(string, bool) error) error {
	r.t.Helper()
	var err error
	testwait.Returns(r.t, "the second room's close to return", func() {
		err = closeRoom(r.room, true)
	})
	return err
}

func (r *reloadedRoom) departLate() {
	r.t.Helper()
	r.closeUnderHeldDeparture()()
	r.awaitSocketEnd("the second room's browser")
}

func (r *reloadedRoom) holdLateSettlementInItsRoom() (settlementRoom *crdt.Doc, letSettle func()) {
	r.t.Helper()
	r.releaseFirstRoom()
	warmed, goOn := make(chan struct{}), make(chan struct{})
	var goOnce sync.Once
	letSettle = func() { goOnce.Do(func() { close(goOn) }) }
	testcleanup.Add(r.t, letSettle)
	var settling atomic.Bool
	r.service.afterSettleWarm = func(room string) {
		if room != r.room || settling.Swap(true) {
			return
		}
		close(warmed)
		<-goOn
	}
	letDeparture := r.closeUnderHeldDeparture()
	letDeparture()
	testwait.Receive(r.t, "the late departure's settlement to reach its room", warmed)
	settlementRoom = r.service.srv.GetDoc(r.room)
	if loads := r.loads.Load(); settlementRoom == nil || loads != 3 {
		r.t.Fatalf("the late departure's settlement holds room %p after %d loads of the document, want a room it loaded itself, the third; nothing here is tested", settlementRoom, loads)
	}
	return settlementRoom, letSettle
}

func (r *reloadedRoom) counted() (loads int, bytes int64) {
	r.service.roomSlots.mu.Lock()
	loads = len(r.service.roomSlots.rooms[r.room].loads)
	r.service.roomSlots.mu.Unlock()
	return loads, r.service.residentBytes.Load()
}

func (r *reloadedRoom) requireLateSettlementLoadedARoom() {
	r.t.Helper()
	owed, err := settlementPending(context.Background(), r.service.store.Pool, r.room)
	if loads := r.loads.Load(); err != nil || owed || loads != 3 {
		r.t.Fatalf("after the late departure the document was loaded %d times and still owes a settlement: %v (%v); want the settlement to have loaded a room of its own, the third, and committed; nothing here is tested", loads, owed, err)
	}
}

func (r *reloadedRoom) awaitSettlementLoadHeld(letDeparture func()) (letReady func()) {
	r.t.Helper()
	reached, ready := make(chan struct{}), make(chan struct{})
	var once sync.Once
	letReady = func() { once.Do(func() { close(ready) }) }
	testcleanup.Add(r.t, letReady)
	var holding atomic.Bool
	load := r.service.srv.OnLoadDocument
	r.service.srv.OnLoadDocument = func(ctx context.Context, room string, doc *crdt.Doc) error {
		err := load(ctx, room, doc)
		if err == nil && room == r.room && isSettlementLoad(ctx) && !holding.Swap(true) {
			close(reached)
			<-ready
		}
		return err
	}
	letDeparture()
	testwait.Receive(r.t, "the late departure's settlement to load a room", reached)
	state := r.service.lockExistingState(r.room)
	marked := state != nil && state.warmed != nil
	if state != nil {
		r.service.unlockState(r.room, state)
	}
	if !marked || r.service.srv.GetDoc(r.room) != nil {
		r.t.Fatalf("the settlement's room, held before ygo hands it out, is recorded as the settlement's: %v, and handed out by GetDoc: %v; want recorded and not handed out, or nothing here is tested", marked, r.service.srv.GetDoc(r.room) != nil)
	}
	return letReady
}

func (r *reloadedRoom) awaitUnload(what string) {
	r.t.Helper()
	testwait.Receive(r.t, what+" to report its unload", r.unloaded)
}

func (r *reloadedRoom) awaitSocketEnd(who string) {
	r.t.Helper()
	testwait.Receive(r.t, who+"'s socket to end", r.ended)
}

func (r *reloadedRoom) awaitFirstClose() {
	r.t.Helper()
	if err := testwait.Receive(r.t, "the first room's close to return", r.closed); err != nil {
		r.t.Fatalf("close the first room: %v", err)
	}
}

func (r *reloadedRoom) requireNothingCounted(when string) {
	r.t.Helper()
	if got := r.service.residentBytes.Load(); got != 0 {
		r.t.Errorf("the resident bytes %s = %d, want 0: a load whose bytes no unload took back stays counted for good", when, got)
	}
	r.service.roomSlots.mu.Lock()
	slot := r.service.roomSlots.rooms[r.room]
	r.service.roomSlots.mu.Unlock()
	if len(slot.loads) != 0 {
		r.t.Errorf("the document still counts %d loads %s, want none", len(slot.loads), when)
	}
}

func TestAWriteReturnsWhereItsIssuesCloseTakesTheRoomBeforeItPublishes(t *testing.T) {
	t.Parallel()
	service, database := newRetiringRoomService(t, nil)
	loads := watchRoomLoads(service)
	artifactID := createDocument(t, database, "# First")
	seedServiceText(t, service, artifactID, "before")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	publish := holdPublish(t, service, artifactID)
	written := make(chan error, 1)
	go func() {
		_, err := joinedReplaceText(service, artifactID, "after", model.Actor{Kind: "user", ID: "alice"})
		written <- err
	}()
	testwait.Receive(t, "the write to commit", publish.committed)
	if service.srv.GetDoc(artifactID) == nil {
		t.Fatal("the document has no room before its issue closes, so nothing here is tested")
	}
	closed := make(chan error, 1)
	go func() {
		_, err := database.Pool.Exec(context.Background(), `update issues set closed_at = now() where key = 'DOC-1'`)
		if err == nil {
			service.issueOpenChanged(context.Background(), "DOC-1")
		}
		closed <- err
	}()
	if err := testwait.Receive(t, "the close to return while the write has not published", closed); err != nil {
		t.Fatalf("close the issue: %v", err)
	}
	if service.srv.GetDoc(artifactID) != nil {
		t.Fatal("the close returned with the document's room still resident")
	}
	loadsBeforePublish := loads.count()
	publish.release()
	if err := testwait.Receive(t, "the write to return once its room is gone", written); err != nil {
		t.Fatalf("write: %v", err)
	}
	if again := loads.count() - loadsBeforePublish; again != 0 {
		t.Errorf("the write loaded its closed room %d times as it published, want 0", again)
	}
	if text := strings.TrimSpace(storedMarkdown(t, database, artifactID)); text != "after" {
		t.Fatalf("the store holds %q once the write returned, want its text", text)
	}
	testwait.Until(t, "the document's persistence-suppression slots to empty once its write returned", func() (int, bool) {
		service.suppressMu.Lock()
		defer service.suppressMu.Unlock()
		queued := len(service.suppressed[artifactID])
		return queued, queued == 0
	})
}
