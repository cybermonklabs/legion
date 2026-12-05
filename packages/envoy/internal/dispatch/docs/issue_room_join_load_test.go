package docs

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// A load of an issue room that read the room's layout before a join's transaction committed is
// published only after that commit has looked for a resident instance to close: ygo answers no
// room for a room still loading (GetDoc), so the commit's close (closeJoinedRooms) finds none,
// closes nothing, and the commit answers its writer. The room is then resident over the layout
// without the joined document. The settlement whose warm-up made that load finds the layout stale
// under its lock and closes the room itself, holding the issue's owner lock until that close has
// returned (errRoomLayoutMoved, reloadMovedLayout), so the writer's next write waits for a close
// the commit owed and left undone.
//
// The race is held open with the service's own hooks, not hoped for: the warm-up load is held
// right after it read the room's layout (admissionRendered, which onLoadDocument runs after its
// issue read and before ygo publishes the room) while the join commits, and a close the
// settlement reserves is held (afterRoomCloseReserved), so one it reserves once the commit has
// answered is seen before anything waits for it. No catch-up moves the room's generation in
// between: this service registers no room sync, so no follower runs.
func TestAJoinsCommitClosesAnIssueRoomLoadedAcrossIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	service, _ := newTestServiceInstance(t, database)
	room := createIssueRoom(t, database, 1)
	if service.srv.GetDoc(room.tree) != nil {
		t.Fatal("the issue room is resident before any load")
	}

	loading, letLoad := make(chan struct{}), make(chan struct{})
	var loadHeld atomic.Bool
	service.admissionRendered = func(loaded string) {
		if loaded != room.tree || loadHeld.Swap(true) {
			return
		}
		close(loading)
		<-letLoad
	}
	reserved, letClose := make(chan struct{}), make(chan struct{})
	var reservedOnce sync.Once
	service.afterRoomCloseReserved = func(closing string) {
		if closing != room.tree {
			return
		}
		reservedOnce.Do(func() { close(reserved) })
		<-letClose
	}
	releaseLoad := sync.OnceFunc(func() { close(letLoad) })
	releaseClose := sync.OnceFunc(func() { close(letClose) })
	testcleanup.Add(t, releaseLoad)
	testcleanup.Add(t, releaseClose)

	// The room's settlement, as its timer runs it: the room is not resident, so its warm-up loads it.
	state := service.lockState(room.tree)
	generation := state.roomGeneration
	service.unlockState(room.tree, state)
	settled := make(chan struct{})
	go func() {
		defer close(settled)
		service.settleRoom(room.tree, generation)
	}()
	select {
	case <-loading:
	case <-time.After(roomWait(t)):
		t.Fatal("the settlement's warm-up never loaded the issue room")
	}

	// The join commits while that load holds the layout it read before the join. A commit that
	// waits for the load in flight is not held for it: the load goes on after a moment either way.
	joined, ledger := seedJoinedDocument(t, service, room, "notes", "Joined words.\n")
	committed := make(chan error, 1)
	go func() { committed <- ledger.Commit(ctx) }()
	var commitErr error
	answered, waitedOut := false, false
	select {
	case commitErr = <-committed:
		answered = true
	case <-time.After(200 * time.Millisecond):
	}
	releaseLoad()
	if !answered {
		select {
		case commitErr = <-committed:
		case <-reserved:
			// A close reserved before the commit answered is one the commit waits out
			// (awaitReservedClose), so it is let go here and the commit's answer awaited.
			releaseClose()
			waitedOut = true
			select {
			case commitErr = <-committed:
			case <-time.After(roomWait(t)):
				t.Fatal("the join's commit did not answer once the close reserved on its room returned")
			}
		case <-time.After(roomWait(t)):
			t.Fatal("the join's commit never answered")
		}
	}
	if commitErr != nil {
		t.Fatalf("commit the join: %v", commitErr)
	}

	// The commit has answered its writer. The settlement goes on until it reserves a close or ends:
	// a close it reserves from here, rather than the one the commit waited out, is that of a room
	// the commit left loaded over the layout from before the join.
	select {
	case <-reserved:
		if !waitedOut {
			releaseClose()
			t.Fatal("the join's commit answered and left its settlement to close the issue room loaded over the layout from before the join")
		}
	case <-settled:
	case <-time.After(roomWait(t)):
		t.Fatal("the settlement neither reserved a close nor ended")
	}
	_, writeErr := joinedReplaceText(service, joined, "Joined words, written again.\n", model.Actor{Kind: "user", ID: "alice"})
	select {
	case <-settled:
	case <-time.After(roomWait(t)):
		t.Fatal("the settlement did not end")
	}
	if writeErr != nil {
		t.Fatalf("the writer's next write after the join's commit: %v", writeErr)
	}
}

// A document socket's admission reads the issue with its room's layout, records that read on the
// room's record and holds the record (holdForAdmission), and the room's load takes that read
// rather than reading the issue again (admittedIssueRead). An admission whose read began before a
// join's transaction committed holds a layout without the joined document, and a load that begins
// after the commit looked for a load under way (awaitRoomLoad) is no load the commit waits for or
// closes. Were it to take that read, it would publish the room over the layout from before the
// join, the room's settlement would find that layout stale and close the room itself, holding the
// issue's owner lock until that close returned (errRoomLayoutMoved, reloadMovedLayout), and the
// writer's next write would wait for it. So a load that begins after the commit reads the layout
// itself, and the room it publishes holds the joined document. That holds whether the admission
// recorded its read before the commit or after it: ServeHTTP reads the issue some statements
// before it records the read.
//
// The load is the room's settlement's warm-up: whatever loads the room takes the read an admission
// holds on its record. The room's layout is read the moment the warm-up has published it
// (afterSettleWarm), and a close the settlement reserves is held (afterRoomCloseReserved), as in
// TestAJoinsCommitClosesAnIssueRoomLoadedAcrossIt.
func TestAnIssueRoomLoadedAfterAJoinOnAnAdmissionsEarlierReadHoldsTheJoinedDocument(t *testing.T) {
	t.Parallel()
	for _, order := range []struct {
		name          string
		holdsBeforeIt bool
	}{
		{name: "the admission records its read before the join commits", holdsBeforeIt: true},
		{name: "the admission records its read after the join commits", holdsBeforeIt: false},
	} {
		t.Run(order.name, func(t *testing.T) {
			ctx := context.Background()
			database := storetest.Open(t)
			service, _ := newTestServiceInstance(t, database)
			room := createIssueRoom(t, database, 1)

			var published atomic.Pointer[roomLayout]
			service.afterSettleWarm = func(warmed string) {
				if warmed != room.tree {
					return
				}
				if live := service.srv.GetDoc(room.tree); live != nil {
					layout := service.layoutOf(live)
					published.CompareAndSwap(nil, &layout)
				}
			}
			reserved, letClose := make(chan struct{}), make(chan struct{})
			var reservedOnce sync.Once
			service.afterRoomCloseReserved = func(closing string) {
				if closing != room.tree {
					return
				}
				reservedOnce.Do(func() { close(reserved) })
				<-letClose
			}
			releaseClose := sync.OnceFunc(func() { close(letClose) })
			testcleanup.Add(t, releaseClose)

			// The admission's read of the issue, as ServeHTTP makes it, before the join commits.
			read, err := service.readIssue(ctx, service.queryFrom(ctx), room.tree)
			if err != nil {
				t.Fatalf("read the issue as a socket's admission reads it: %v", err)
			}
			hold := func() {
				held := service.holdForAdmission(room.tree, read)
				testcleanup.Add(t, func() { service.releaseAdmission(room.tree, held) })
			}
			if order.holdsBeforeIt {
				hold()
			}
			joined, ledger := seedJoinedDocument(t, service, room, "notes", "Joined words.\n")
			if slices.Contains(read.layout, joined) {
				t.Fatalf("the admission's read %v already holds the joined document, so this test would say nothing", read.layout)
			}
			if err := ledger.Commit(ctx); err != nil {
				t.Fatalf("commit the join: %v", err)
			}
			if !order.holdsBeforeIt {
				hold()
			}
			if service.srv.GetDoc(room.tree) != nil {
				t.Fatal("the issue room is resident before its load, so this test would say nothing")
			}

			// The room's settlement, as its timer runs it: the room is not resident, so its warm-up
			// loads it, after the join's commit.
			state := service.lockState(room.tree)
			generation := state.roomGeneration
			service.unlockState(room.tree, state)
			settled := make(chan struct{})
			go func() {
				defer close(settled)
				service.settleRoom(room.tree, generation)
			}()
			select {
			case <-reserved:
				// The close of a room published over the layout from before the join, which the
				// published layout below names too: it is let go, so the write after it waits for
				// nothing held here.
				releaseClose()
				t.Error("the room's settlement reserved the close of the issue room it found loaded over the layout from before the join")
			case <-settled:
			case <-time.After(roomWait(t)):
				t.Fatal("the settlement neither reserved a close nor ended")
			}
			_, writeErr := joinedReplaceText(service, joined, "Joined words, written again.\n", model.Actor{Kind: "user", ID: "alice"})
			select {
			case <-settled:
			case <-time.After(roomWait(t)):
				t.Fatal("the settlement did not end")
			}
			if writeErr != nil {
				t.Errorf("the writer's next write after the join's commit: %v", writeErr)
			}
			switch layout := published.Load(); {
			case layout == nil:
				t.Error("the settlement's warm-up published no room of the issue")
			case !slices.Contains(*layout, joined):
				t.Errorf("the room loaded after the join's commit was published over %v, without the joined document %s", *layout, joined)
			}
		})
	}
}

// A join's commit closes the room it joined a document into even where its caller goes away right
// after the commit: the transaction is durable, so the close is owed whatever the caller's context
// says (closeJoinedRooms). The race is TestAJoinsCommitClosesAnIssueRoomLoadedAcrossIt's - the
// settlement's warm-up load of the room is held right after it read the layout from before the
// join, while the join commits, and a close the settlement reserves is held - and the caller's
// context ends once the join's document_rooms row is durable, while the commit waits for that load.
// Were that wait to end with the caller's context, the commit would find no room to close (ygo
// answers none for a room still loading), the load would publish the room over the layout without
// the joined document, and its settlement would close the room itself, holding the issue's owner
// lock until that close returned (errRoomLayoutMoved, reloadMovedLayout), so the writer's next
// write would wait for it.
//
// Every settlement of the room is also held right after its warm-up (afterSettleWarm) until the
// commit has answered, so no close of a settlement's own (reloadReplacedRoom) can close the room
// before the commit does, whichever of the commit's look and the settlement comes first once the
// load is let go. When the commit answers, the room is read: one still resident over the layout
// from before the join is one the commit left open, as a commit that closes nothing once its
// caller has gone would leave it.
func TestAJoinsCommitClosesItsRoomAfterItsCallerGoesAway(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	service, _ := newTestServiceInstance(t, database)
	room := createIssueRoom(t, database, 1)
	if service.srv.GetDoc(room.tree) != nil {
		t.Fatal("the issue room is resident before any load")
	}

	loading, letLoad := make(chan struct{}), make(chan struct{})
	var loadHeld atomic.Bool
	service.admissionRendered = func(loaded string) {
		if loaded != room.tree || loadHeld.Swap(true) {
			return
		}
		close(loading)
		<-letLoad
	}
	reserved, letClose := make(chan struct{}), make(chan struct{})
	var reservedOnce sync.Once
	service.afterRoomCloseReserved = func(closing string) {
		if closing != room.tree {
			return
		}
		reservedOnce.Do(func() { close(reserved) })
		<-letClose
	}
	letSettle := make(chan struct{})
	service.afterSettleWarm = func(warmed string) {
		if warmed == room.tree {
			<-letSettle
		}
	}
	releaseLoad := sync.OnceFunc(func() { close(letLoad) })
	releaseClose := sync.OnceFunc(func() { close(letClose) })
	testcleanup.Add(t, releaseLoad)
	testcleanup.Add(t, releaseClose)
	releaseSettle := sync.OnceFunc(func() { close(letSettle) })
	testcleanup.Add(t, releaseSettle)

	state := service.lockState(room.tree)
	generation := state.roomGeneration
	service.unlockState(room.tree, state)
	settled := make(chan struct{})
	go func() {
		defer close(settled)
		service.settleRoom(room.tree, generation)
	}()
	select {
	case <-loading:
	case <-time.After(roomWait(t)):
		t.Fatal("the settlement's warm-up never loaded the issue room")
	}

	joined, ledger := seedJoinedDocument(t, service, room, "notes", "Joined words.\n")
	caller, leave := context.WithCancel(ctx)
	defer leave()
	committed := make(chan error, 1)
	go func() { committed <- ledger.Commit(caller) }()
	// The caller goes away once the join is durable, a moment after, so the commit has read its own
	// answer, while the commit waits for the load.
	for deadline := time.Now().Add(roomWait(t)); ; time.Sleep(5 * time.Millisecond) {
		var durable bool
		if err := database.Pool.QueryRow(ctx,
			`select exists (select 1 from document_rooms where artifact_id = $1::uuid)`, joined).Scan(&durable); err != nil {
			t.Fatalf("read whether the join committed: %v", err)
		}
		if durable {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the join's commit never made its document_rooms row durable")
		}
	}
	time.Sleep(50 * time.Millisecond)
	leave()
	var commitErr error
	answered := false
	select {
	case commitErr = <-committed:
		answered = true
	case <-time.After(200 * time.Millisecond):
	}
	if !answered {
		releaseLoad()
		select {
		case commitErr = <-committed:
		case <-time.After(roomWait(t)):
			t.Fatal("the join's commit never answered")
		}
	}
	if commitErr != nil {
		t.Fatalf("commit the join: %v", commitErr)
	}
	// No settlement has passed its warm-up yet, so no close but the commit's has run on the room.
	if live := service.srv.GetDoc(room.tree); live != nil && !slices.Contains(service.layoutOf(live), joined) {
		t.Fatalf("the join's commit answered after its caller went away and left the issue room resident over the layout from before the join, %v, which lacks the joined document %s", service.layoutOf(live), joined)
	}
	releaseLoad()
	releaseSettle()

	select {
	case <-reserved:
		releaseClose()
		t.Fatal("the join's commit answered after its caller went away and left its settlement to close the issue room loaded over the layout from before the join")
	case <-settled:
	case <-time.After(roomWait(t)):
		t.Fatal("the settlement neither reserved a close nor ended")
	}
	_, writeErr := joinedReplaceText(service, joined, "Joined words, written again.\n", model.Actor{Kind: "user", ID: "alice"})
	select {
	case <-settled:
	case <-time.After(roomWait(t)):
		t.Fatal("the settlement did not end")
	}
	if writeErr != nil {
		t.Fatalf("the writer's next write after a join whose caller went away right after its commit: %v", writeErr)
	}
}
