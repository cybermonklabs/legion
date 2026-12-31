package docs

import (
	"context"
	"math"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roomowner"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAKeeperFullPassRetainsAnActiveRebuildsOwnership(t *testing.T) {
	t.Parallel()
	for _, snapshot := range []string{"includes the rebuilding document", "omits the rebuilding document"} {
		t.Run(snapshot, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := storetest.Open(t)
			room := createDocument(t, database, "First.\n")
			_, url := testnats.Start(t)
			service := newBusServiceOnClock(t, database, newBusRooms(t, url, "rebuild-keeper"), nil)
			claim, err := service.roomOwners.Judge(ctx, database.Pool, room)
			if err != nil {
				t.Fatalf("judge the document's ownership: %v", err)
			}
			if _, err := service.roomOwners.Take(ctx, database.Pool, claim); err != nil {
				t.Fatalf("take the document before its rebuild: %v", err)
			}
			before, err := roomowner.Read(ctx, database.Pool, room)
			if err != nil {
				t.Fatalf("read the ownership before the rebuild: %v", err)
			}
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the rebuild: %v", err)
			}
			defer tx.Rollback(context.Background())
			if err := storetest.LetSitIdle(ctx, tx); err != nil {
				t.Fatalf("keep the rebuild transaction idle: %v", err)
			}
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			if _, cause, err := service.holdRoomForRebuild(joined, tx, room, func(room string) bool { return service.srv.GetDoc(room) != nil }); err != nil || cause != "" {
				t.Fatalf("reserve the document for its rebuild: %q (%v)", cause, err)
			}
			if service.srv.GetDoc(room) != nil || service.roomLoadedHere(room) {
				t.Fatal("the rebuilding document has a resident room, so the missing-room case is not exercised")
			}
			rooms, err := service.readCurrentRooms(ctx, database.Pool, []string{room})
			if err != nil || len(rooms) != 1 {
				t.Fatalf("read the keeper's snapshot: %d rooms (%v)", len(rooms), err)
			}
			if snapshot == "omits the rebuilding document" {
				rooms = nil
			}
			service.roomReread.keeper.keepResident(ctx, rooms)
			during, err := roomowner.Read(ctx, database.Pool, room)
			if err != nil || during != before || !service.roomOwners.Owns(room) {
				t.Fatalf("the keeper changed an active rebuild's ownership from %+v to %+v (%v)", before, during, err)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatalf("end the rebuild transaction: %v", err)
			}
			ledger.Discard()
			if _, rebuilding := service.rebuilding.Load(room); rebuilding {
				t.Fatal("the ended rebuild retained its reservation")
			}
			service.roomReread.keeper.keepResident(ctx, rooms)
			after, err := roomowner.Read(ctx, database.Pool, room)
			if err != nil || after.Owner != "" || after.Fence != before.Fence || service.roomOwners.Owns(room) {
				t.Fatalf("the keeper retained ownership after the rebuild ended: %+v (%v)", after, err)
			}
		})
	}
}

func TestAKeeperFullPassLeavesARebuildsUntakenClaimValid(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	room := createDocument(t, database, "First.\n")
	service, _ := newTestServiceInstance(t, database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the rebuild: %v", err)
	}
	defer tx.Rollback(context.Background())
	if err := storetest.LetSitIdle(ctx, tx); err != nil {
		t.Fatalf("keep the rebuild transaction idle: %v", err)
	}
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	claim, cause, err := service.holdRoomForRebuild(joined, tx, room, func(room string) bool { return service.srv.GetDoc(room) != nil })
	if err != nil || cause != "" {
		t.Fatalf("reserve the document for its rebuild: %q (%v)", cause, err)
	}
	rooms, err := service.readCurrentRooms(ctx, database.Pool, []string{room})
	if err != nil || len(rooms) != 1 || rooms[0].Owner != "" {
		t.Fatalf("read the untaken document's snapshot: %+v (%v)", rooms, err)
	}
	service.roomReread.keeper.keepResident(ctx, rooms)
	held, err := service.roomOwners.Take(ctx, tx, claim)
	defer service.roomOwners.ForgetTake(held)
	defer tx.Rollback(context.Background())
	if err != nil {
		t.Fatalf("the keeper invalidated the rebuild's untaken claim: %v", err)
	}
}

func TestARereadWithTheLargestRoomCapKeepsMoreThanTheMinimumQueue(t *testing.T) {
	t.Parallel()
	for _, roomCap := range []int{math.MaxInt - issueWorkPlaces, math.MaxInt - issueWorkPlaces + 1, math.MaxInt} {
		t.Run(strconv.Itoa(roomCap), func(t *testing.T) {
			t.Parallel()
			reread := newRoomReread(&Service{store: &store.Store{}, roomCap: roomCap})
			for index := range roomWorkLimit + 1 {
				if !reread.work.Put(roomWorkKey{room: strconv.Itoa(index)}, roomWork{}) {
					t.Fatalf("a room cap of %d refused room %d; its queue must hold more than the minimum", roomCap, index+1)
				}
			}
		})
	}
}
