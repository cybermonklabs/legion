//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomwork"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func lostChangeNamed(t *testing.T, name string) lostChange {
	t.Helper()
	at := slices.IndexFunc(lostChanges, func(change lostChange) bool { return change.name == name })
	if at < 0 {
		t.Fatalf("no change of a document's stored state is named %q", name)
	}
	return lostChanges[at]
}

func refuseCommits(t *testing.T, database *store.Store) (refused func() (int64, bool), allow func()) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		create sequence refused_commits;
		create function refuse_commit() returns trigger language plpgsql as $$
		begin
			perform nextval('refused_commits');
			raise exception 'the test refuses this commit';
		end $$;
		create constraint trigger refuse_commit after insert or update of generation, head, removed on doc_room_state
			deferrable initially deferred for each row execute function refuse_commit();
		create constraint trigger refuse_commit after insert on artifact_retirements
			deferrable initially deferred for each row execute function refuse_commit();
		create constraint trigger refuse_commit after update of closed_at on issues
			deferrable initially deferred for each row execute function refuse_commit()
	`); err != nil {
		t.Fatalf("refuse every commit of a room's stored state: %v", err)
	}
	refused = func() (count int64, some bool) {
		if err := database.Pool.QueryRow(testwait.Context(t),
			`select case when is_called then last_value else 0 end from refused_commits`).Scan(&count); err != nil {
			t.Fatalf("count the refused commits: %v", err)
		}
		return count, count > 0
	}
	return refused, func() {
		if _, err := database.Pool.Exec(context.Background(), `drop function refuse_commit() cascade`); err != nil {
			t.Errorf("accept commits again: %v", err)
		}
	}
}

func ownerReading(t *testing.T, rig *lostSignalRig, want string) func() (string, bool) {
	return func() (string, bool) {
		standing, err := roomowner.Read(testwait.Context(t), rig.database.Pool, rig.artifactID)
		if err != nil {
			t.Fatalf("read the document's owner: %v", err)
		}
		return fmt.Sprintf("the document's owner is %q, want %q", standing.Owner, want), standing.Owner == want
	}
}

func takeFromOwner(t *testing.T, owner *Service, artifactID string) {
	t.Helper()
	testwait.Eventually(t, "the process to own the document whose room it holds", func() bool {
		return owner.roomOwners.Owns(artifactID)
	})
	if _, err := owner.store.Pool.Exec(testwait.Context(t), `
		update doc_room_state set owner = null, owner_fence = owner_fence + 1 where artifact_id = $1
	`, artifactID); err != nil {
		t.Fatalf("take the document from its owner: %v", err)
	}
}

func setRoomFaults(t *testing.T, service *Service, settings roombus.FaultSettings) {
	t.Helper()
	if service.roomFaults == nil {
		faults, err := roombus.NewFaults(roombus.FaultSettings{})
		if err != nil {
			t.Fatalf("give the process room faults: %v", err)
		}
		service.roomFaults = faults
	}
	if err := service.SetRoomFaults(settings); err != nil {
		t.Fatalf("set the room faults %+v: %v", settings, err)
	}
}

func (rig *lostSignalRig) switchRereadOn(t *testing.T) {
	t.Helper()
	setRoomFaults(t, rig.taskA, roombus.FaultSettings{DropReceived: []roombus.Kind{roombus.KindSignal}})
}

func newLostSignalRig(t *testing.T, prepare ...func(rig *lostSignalRig)) *lostSignalRig {
	t.Helper()
	rig := &lostSignalRig{clock: clocktest.New(time.Now())}
	rig.processPair = seededProcessPair(t, "First.\n\nSecond.\n", nil, rig.clock, true)
	setRoomFaults(t, rig.taskA, roombus.FaultSettings{RereadOff: true, DropReceived: []roombus.Kind{roombus.KindSignal}})
	settleCurrentGeneration(t, rig.taskA, rig.artifactID)
	rig.notes = watchCatchUps(t, rig.taskA)
	for _, change := range prepare {
		change(rig)
	}
	rig.runTaskARoomSync(t)
	return rig
}

func newLiveSignalRig(t *testing.T) *lostSignalRig {
	t.Helper()
	rig := &lostSignalRig{processPair: newBusProcessPair(t, func(pair processPair) {
		setRoomFaults(t, pair.taskA, roombus.FaultSettings{RereadOff: true, DropReceived: []roombus.Kind{roombus.KindRelay}})
		setRoomFaults(t, pair.taskB, roombus.FaultSettings{RereadOff: true})
	})}
	return rig
}

func TestALostSignalIsReread(t *testing.T) {
	t.Parallel()
	for _, change := range lostChanges {
		t.Run(change.name, func(t *testing.T) {
			t.Parallel()
			rig := newLostSignalRig(t)
			watched, committed := rig.lose(t, change)
			rig.switchRereadOn(t)
			head := storedHead(t, rig.database, rig.artifactID)
			passBoundUntil(t, rig.clock, committed, "task A to reach the stored state", watched.reached)
			t.Logf("lost %s reached the stored state %s after commit", change.name, rig.clock.Now().Sub(committed))
			rig.requireOneDial(t)
			rig.requireStoredState(t, change, watched)
			if after := storedHead(t, rig.database, rig.artifactID); after != head {
				t.Fatalf("the stored head moved from %d to %d: another write, not the reread, may have reached the room", head, after)
			}
		})
		t.Run(change.name+" with the reread off", func(t *testing.T) {
			t.Parallel()
			rig := newLostSignalRig(t)
			watched, committed := rig.lose(t, change)
			next := committed.Add(2 * roomRereadInterval)
			passBoundUntil(t, rig.clock, committed, "task A to end one interval of its reread", func() (string, bool) {
				armed := rig.clock.Armed()
				return fmt.Sprintf("task A's timers are due at %v", armed), slices.ContainsFunc(armed, next.Equal)
			})
			observedAt := lostSignalBound + time.Second
			rig.clock.Set(committed.Add(observedAt))
			awaitCatchUpLane(t, rig.taskA)
			if reading, reached := watched.reached(); reached {
				t.Fatalf("%s after the commit with the reread off, %s: something else reached the stored state", observedAt, reading)
			}
			rig.requireOneDial(t)
			t.Logf("lost %s stayed stale with reread off for %s after commit", change.name, observedAt)
		})
		t.Run(change.name+" live", func(t *testing.T) {
			t.Parallel()
			rig := newLiveSignalRig(t)
			watched := rig.watchRoom(t, change)
			committed := time.Now()
			rig.apply(t, change)
			testwait.Until(t, "the signal alone to bring task A to the stored state", watched.reached)
			rig.requireStoredState(t, change, watched)
			t.Logf("live %s reached the stored state %s after the change", change.name, time.Since(committed))
		})
	}
	t.Run("close with the bus cut", func(t *testing.T) {
		t.Parallel()
		change := lostChangeNamed(t, "close")
		busServer, url := testnats.Start(t)
		rooms := newBusRooms(t, url, "process-a")
		rig := newLostSignalRig(t, func(rig *lostSignalRig) {
			rig.taskA.roomBus = roombus.New(roombus.Over(rooms), rig.taskA.processID, roombus.Options{Faults: rig.taskA.roomFaults})
		})
		other := roombus.New(roombus.Over(rooms), "another process", roombus.Options{})
		testwait.Eventually(t, "task A to receive on its room bus", func() bool {
			return other.Probe(testwait.Context(t), rig.taskA.processID) == nil
		})
		busServer.Stop(t)
		testwait.Eventually(t, "task A to lose its room bus", func() bool { return !rooms.Connected() })

		watched, _ := rig.lose(t, change)
		rig.switchRereadOn(t)
		busServer.Start(t)
		testwait.Until(t, "task A to reach the stored state once its bus is back, with no interval passed", watched.reached)
		rig.requireOneDial(t)
		rig.requireStoredState(t, change, watched)
	})
}

func TestAChangeThatRollsBackReachesNoRoom(t *testing.T) {
	t.Parallel()
	for _, change := range lostChanges {
		t.Run(change.name, func(t *testing.T) {
			t.Parallel()
			rig := newLiveSignalRig(t)
			published := rig.tapTaskB(t)
			watched := rig.watchRoom(t, change)
			published()
			head := storedHead(t, rig.database, rig.artifactID)
			refused, allow := refuseCommits(t, rig.database)
			defer allow()

			err := change.commit(t, rig)
			testwait.Until(t, "the database to refuse the change's commit", refused)
			if change.lands {
				_ = rig.taskB.waitForDurableAppends(testwait.Context(t), rig.artifactID)
			}
			if signals := published(); len(signals) != 0 {
				t.Fatalf("the change that rolled back (%v) published %+v, want nothing", err, signals)
			}
			if after := storedHead(t, rig.database, rig.artifactID); after != head {
				t.Fatalf("the stored head moved from %d to %d, so the change did not roll back", head, after)
			}
			if rig.taskA.srv.GetDoc(rig.artifactID) != watched.room {
				t.Fatal("task A closed its room for a change that rolled back")
			}
			if reading, ended := socketReading(watched.alice)(); ended {
				t.Fatalf("after a change that rolled back %s", reading)
			}
			if err := watched.alice.AwaitText(t, peerMarkdown, storedMarkdown(t, rig.database, rig.artifactID)); err != nil {
				t.Fatalf("alice's browser no longer shows the stored text: %v", err)
			}
		})
	}
}

func TestARestoredDocumentWhoseRowStillSaysRemovedIsReread(t *testing.T) {
	t.Parallel()
	rig := newLostSignalRig(t)
	marked, err := rig.database.Pool.Exec(testwait.Context(t), `
		update doc_room_state set removed = true, removed_at = now() where artifact_id = $1
	`, rig.artifactID)
	if err != nil || marked.RowsAffected() != 1 {
		t.Fatalf("mark the standing document's row removed: %v (%d rows)", err, marked.RowsAffected())
	}
	if err := rig.taskA.Evict(testwait.Context(t), rig.artifactID); err != nil {
		t.Fatalf("close task A's room: %v", err)
	}
	change := lostChangeNamed(t, "close")
	watched, committed := rig.lose(t, change)
	rig.switchRereadOn(t)
	passBoundUntil(t, rig.clock, committed, "task A to reach the stored state of a document that stands", watched.reached)
	rig.requireStoredState(t, change, watched)
}

func TestTheRereadOwnsTheDocumentsOfOpenRooms(t *testing.T) {
	t.Parallel()
	rig := newLostSignalRig(t)
	agentWritesParagraph(t, rig, rig.taskA)
	rig.taskA.compactions.pause(testwait.Context(t))()
	if reading, free := ownerReading(t, rig, "")(); !free {
		t.Fatalf("before any reread %s", reading)
	}

	rig.switchRereadOn(t)
	passBoundUntil(t, rig.clock, rig.clock.Now(), "task A to own the document whose room it holds", ownerReading(t, rig, rig.taskA.processID))
	testwait.Eventually(t, "task A to queue a compaction of the document it took", func() bool {
		queue := rig.taskA.compactions
		queue.mu.Lock()
		defer queue.mu.Unlock()
		return queue.rooms[rig.artifactID] != nil
	})

	takeFromOwner(t, rig.taskA, rig.artifactID)
	passBoundUntil(t, rig.clock, rig.clock.Now(), "task A to take the document again", ownerReading(t, rig, rig.taskA.processID))

	if err := rig.taskA.Evict(testwait.Context(t), rig.artifactID); err != nil {
		t.Fatalf("close task A's room: %v", err)
	}
	passBoundUntil(t, rig.clock, rig.clock.Now(), "task A to give up the document with no room", ownerReading(t, rig, ""))
}

func TestARoomsLoadTakesItsDocumentAlone(t *testing.T) {
	t.Parallel()
	rig := newLostSignalRig(t)
	other := createIssueDocument(t, rig.database, 2, "# Second")
	seedServiceText(t, rig.taskA, other, "Another document.\n")
	if err := rig.taskA.Evict(testwait.Context(t), rig.artifactID); err != nil {
		t.Fatalf("close task A's room: %v", err)
	}
	for _, room := range []string{rig.artifactID, other} {
		if err := rig.taskA.warmLiveDocument(testwait.Context(t), room); err != nil {
			t.Fatalf("load task A's room of %s: %v", room, err)
		}
		testwait.Eventually(t, "task A to take the document whose room it loaded, with the reread off", func() bool {
			return rig.taskA.roomOwners.Owns(room)
		})
	}
	if reading, kept := ownerReading(t, rig, rig.taskA.processID)(); !kept {
		t.Fatalf("after another room's load %s", reading)
	}
}

func TestASocketAdmittedBeforeItsRoomsLoadSawTheCloseEnds(t *testing.T) {
	t.Parallel()
	rig := newLostSignalRig(t)
	closed := duringTheNextLoad(t, rig.taskA, rig.artifactID, func() { writeIssueClosed(t, rig.database, "DOC-1", true) })
	dialed := testwait.Receive(t, "alice's dial to return", connectBrowserAsync(rig.serverA.URL, rig.artifactID, "alice"))
	if dialed.err == nil {
		testcleanup.Add(t, dialed.peer.Close)
		requireEnds(t, &docstest.Peer{Peer: dialed.peer}, "the issue closed as her room loaded, with the signal lost and the reread off")
	}
	if !closed.Load() {
		t.Fatal("the load never passed its own read of the issue, so nothing here is tested")
	}
	connectWithScope(t, rig.serverA.URL, rig.artifactID, "alice", "readonly", storedMarkdown(t, rig.database, rig.artifactID))
}

func TestASocketWhoseDocumentGoesDuringItsRoomsLoadIsRefused(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"removal", "deletion", "retirement"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			change := lostChangeNamed(t, name)
			rig := newLostSignalRig(t)
			gone := duringTheNextLoad(t, rig.taskA, rig.artifactID, func() {
				if err := change.commit(t, rig); err != nil {
					t.Errorf("commit the %s on task B: %v", name, err)
				}
			})
			dialed := testwait.Receive(t, "alice's dial to return", connectBrowserAsync(rig.serverA.URL, rig.artifactID, "alice"))
			if !gone.Load() {
				t.Fatal("the load never passed its own checks of the document, so nothing here is tested")
			}
			if dialed.err == nil {
				testcleanup.Add(t, dialed.peer.Close)
				t.Fatalf("task A admitted alice's browser to a document whose %s its room's load could read", name)
			}
			if rig.taskA.srv.GetDoc(rig.artifactID) != nil {
				t.Fatal("task A holds a room of the document once it refused the browser")
			}
		})
	}
}

func TestARoomThatNoSocketLoadsAsItsDocumentRetiresCloses(t *testing.T) {
	t.Parallel()
	rig := newLostSignalRig(t)
	retired := duringTheNextLoad(t, rig.taskA, rig.artifactID, func() {
		if err := rig.retireOnTaskB(); err != nil {
			t.Errorf("retire the document on task B: %v", err)
		}
	})
	if err := rig.taskA.warmLiveDocument(testwait.Context(t), rig.artifactID); err != nil {
		t.Fatalf("load the room of a document that retires during it: %v", err)
	}
	if !retired.Load() {
		t.Fatal("the load never passed its own checks of the document, so nothing here is tested")
	}
	testwait.Eventually(t, "task A to close the room it loaded, with the signal lost and the reread off", func() bool {
		return rig.taskA.srv.GetDoc(rig.artifactID) == nil
	})
}

func TestASilentOwnerHoldsUpNoReread(t *testing.T) {
	t.Parallel()
	asked := make(chan struct{}, 1)
	rig := newLostSignalRig(t, func(rig *lostSignalRig) {
		rig.taskA.roomOwners = roomowner.New(rig.taskA.processID, func(ctx context.Context, _ string) error {
			select {
			case asked <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return ctx.Err()
		})
	})
	if _, err := rig.database.Pool.Exec(testwait.Context(t), `
		update doc_room_state set owner = $2::uuid, owner_fence = owner_fence + 1 where artifact_id = $1
	`, rig.artifactID, uuid.NewString()); err != nil {
		t.Fatalf("give the document to another process: %v", err)
	}
	alice := rig.openReader(t, rig.serverA, "alice")
	rig.switchRereadOn(t)
	passBoundUntil(t, rig.clock, rig.clock.Now(), "task A to ask the silent owner", func() (string, bool) {
		return fmt.Sprintf("task A asked: %t", len(asked) > 0), len(asked) > 0
	})

	committed := rig.clock.Now()
	writeIssueClosed(t, rig.database, "DOC-1", true)
	passBoundUntil(t, rig.clock, committed, "alice's writing socket to end while the owner stays silent", socketReading(alice))
}

func TestARereadOfUnchangedRoomsQueuesNothing(t *testing.T) {
	t.Parallel()
	rig := newLostSignalRig(t)
	rig.openReader(t, rig.serverA, "alice")
	requireDue := func(want bool, when string) {
		t.Helper()
		started := time.Now()
		rooms, err := rig.taskA.readCurrentRooms(testwait.Context(t), rig.database.Pool, rig.taskA.currentRoomNames())
		if err != nil || len(rooms) != 1 {
			t.Fatalf("%s: read %d rooms: %v, want task A's one room", when, len(rooms), err)
		}
		if work, due := rig.taskA.roomWorkOf(rooms[0], started); due != want {
			t.Fatalf("%s: the reread queues %+v: %t, want %t", when, work, due, want)
		}
	}
	requireDue(false, "with the room at the stored head and its issue open")
	agentWritesParagraph(t, rig, rig.taskB)
	requireDue(true, "after another process's write")
	rig.taskA.catchUps.catchUp(context.Background(), rig.artifactID)
	requireDue(false, "after the catch-up")
	writeIssueClosed(t, rig.database, "DOC-1", true)
	requireDue(true, "after the issue closed")
}

func TestOneRereadServesEveryRoomWhileEightLongSettlementsRun(t *testing.T) {
	t.Parallel()
	const settlements = 8
	for _, test := range []struct {
		name   string
		behind int
		hold   func(t *testing.T, service *Service, settlement pgx.Tx, rooms []string) roomWork
	}{
		{name: "eight read-only changes wait and more rooms are behind than the queue holds", behind: roomWorkLimit + 128,
			hold: func(t *testing.T, service *Service, settlement pgx.Tx, rooms []string) roomWork {
				t.Helper()
				writeIssueClosed(t, service.store, "DOC-2", true)
				for _, room := range rooms {
					state := service.lockState(room)
					state.settling++
					service.unlockState(room, state)
					testcleanup.Add(t, func() {
						state.mu.Lock()
						state.settling--
						service.unlockState(room, state)
					})
					if err := lockDocumentRoom(context.Background(), settlement, room); err != nil {
						t.Fatalf("hold document %s as its settlement does: %v", room, err)
					}
				}
				return roomWork{read: issueRead{at: time.Now()}}
			}},
		{name: "eight removals wait", behind: 1,
			hold: func(t *testing.T, service *Service, settlement pgx.Tx, rooms []string) roomWork {
				t.Helper()
				for _, room := range rooms {
					markDocumentDeleted(t, service.store, "DOC-2", room)
				}
				if err := store.LockOwner(context.Background(), settlement, store.IssueOwner("DOC-2")); err != nil {
					t.Fatalf("hold the documents' issue as a settlement does: %v", err)
				}
				return roomWork{removed: true}
			}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			fake := clocktest.New(time.Now())
			database := storetest.Open(t)
			ids := createDocuments(t, database, settlements+2+test.behind)
			held, closed, removed, behind := ids[:settlements], ids[settlements], ids[settlements+1], ids[settlements+2:]
			createIssueDocument(t, database, 2, "")
			createIssueDocument(t, database, 3, "")
			if _, err := database.Pool.Exec(ctx, `
				update artifacts set issue_key = case when id = $2::uuid then 'DOC-3' else 'DOC-2' end
				where id = any($1::uuid[]) or id = $2::uuid
			`, held, closed); err != nil {
				t.Fatalf("move the held and the closing documents to issues of their own: %v", err)
			}
			statements := &storetest.StatementRecorder{}
			deps := testServiceDeps(storetest.TracedStore(t, database, statements))
			deps.TestHooks, deps.Settle, deps.Clock = true, time.Hour, fake
			service := newSeamService(t, deps)
			server := newTestServer(t, service)
			service.roomCap = 2 * roomWorkLimit
			service.roomReread.work = roomwork.New(roomWorkLimit, mergeRoomWork, service.roomReread.perform)
			holdRoomsResident(t, service)
			setRoomFaults(t, service, roombus.FaultSettings{RereadOff: true})
			alice := connectWithScope(t, server.URL, closed, "alice", "read-write", "Room cap probe.\n")
			var loading sync.WaitGroup
			for rooms := range slices.Chunk(ids, len(ids)/16+1) {
				loading.Go(func() {
					for _, room := range rooms {
						if err := service.warmLiveDocument(ctx, room); err != nil {
							t.Errorf("load the room of document %s: %v", room, err)
						}
					}
				})
			}
			testwait.Returns(t, "the rooms to load", loading.Wait)
			if t.Failed() {
				t.FailNow()
			}
			runRoomSync(t, newRoomSync(service))
			awaitRereadIdle(t, service)

			settlement, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the settlements' transaction: %v", err)
			}
			testcleanup.Add(t, func() { _ = settlement.Rollback(ctx) })
			if err := storetest.LetSitIdle(ctx, settlement); err != nil {
				t.Fatal(err)
			}
			waiting := test.hold(t, service, settlement, held)
			for _, room := range held {
				service.roomReread.put(roomWorkKey{room: room}, waiting)
			}
			storetest.WaitForLockWaiters(t, settlement, 6)

			committed, before := fake.Now(), len(statements.Statements())
			if _, err := database.Pool.Exec(ctx, `
				insert into doc_updates (artifact_id, version, update, content_changed)
				select id, 2, $2, true from unnest($1::uuid[]) id
			`, behind, paragraphUpdate()); err != nil {
				t.Fatalf("store an update past each room behind: %v", err)
			}
			storeIssueClosed(t, database, "DOC-3", true)
			markDocumentDeleted(t, database, "DOC-1", removed)
			setRoomFaults(t, service, roombus.FaultSettings{})
			aliceEnded := socketReading(alice)
			passBoundUntil(t, fake, committed, "every room no settlement holds to reach its stored state", func() (string, bool) {
				left := 0
				for _, room := range behind {
					if live := service.srv.GetDoc(room); live == nil || service.cursorOf(live).heldThrough() != 2 {
						left++
					}
				}
				socket, ended := aliceEnded()
				resident := service.srv.GetDoc(removed) != nil
				return fmt.Sprintf("%d rooms behind, %s, the removed document's room is resident: %t", left, socket, resident),
					left == 0 && ended && !resident
			})

			reads := 0
			for _, statement := range statements.Statements()[before:] {
				if statement == currentRoomsStatement {
					reads++
				}
			}
			if reads != 1 {
				t.Errorf("the process read its rooms' stored state %d times to serve them, want once", reads)
			}
			for _, room := range held {
				if service.srv.GetDoc(room) == nil {
					t.Errorf("the room of document %s closed under its settlement", room)
				}
			}
			if err := settlement.Rollback(ctx); err != nil {
				t.Fatalf("end the settlements: %v", err)
			}
			testwait.Eventually(t, "the held rooms to close once their settlements ended", func() bool {
				return !slices.ContainsFunc(held, func(room string) bool { return service.srv.GetDoc(room) != nil })
			})
		})
	}
}

func TestAWakeWhoseReadFailedIsReread(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	failed := make(chan struct{})
	var done atomic.Bool
	failing := failingReads(func(statement string) bool {
		if statement != issueDocumentsStatement || done.Swap(true) {
			return false
		}
		close(failed)
		return true
	})
	deps := testServiceDeps(storetest.TracedStore(t, database, failing))
	deps.TestHooks, deps.Settle, deps.Clock = true, time.Hour, fake
	service := newSeamService(t, deps)
	server := newTestServer(t, service)
	setRoomFaults(t, service, roombus.FaultSettings{RereadOff: true})
	seedServiceText(t, service, artifactID, "before\n")
	runRoomSync(t, newRoomSync(service))
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	awaitRereadIdle(t, service)

	committed := fake.Now()
	writeIssueClosed(t, database, "DOC-1", true)
	testwait.Receive(t, "the wake's read of the closed issue to fail", failed)
	setRoomFaults(t, service, roombus.FaultSettings{})
	passBoundUntil(t, fake, committed, "alice's writing socket to end", socketReading(alice))
	connectWithScope(t, server.URL, artifactID, "alice", "readonly", "before\n")
}

func TestAnIssueCloseIsRereadWhileMoreRemovalsThanTheLeastQueueWaitForOneLock(t *testing.T) {
	t.Parallel()
	const removals = roomWorkLimit + 8
	ctx := context.Background()
	fake := clocktest.New(time.Now())
	database := storetest.Open(t)
	ids := createDocuments(t, database, removals+1)
	removed, closing := ids[:removals], ids[removals]
	createIssueDocument(t, database, 2, "")
	if _, err := database.Pool.Exec(ctx, `update artifacts set issue_key = 'DOC-2' where id = $1`, closing); err != nil {
		t.Fatalf("move the closing document to an issue of its own: %v", err)
	}
	deps := testServiceDeps(database)
	deps.TestHooks, deps.Settle, deps.Clock, deps.MaxLiveRooms = true, time.Hour, fake, len(ids)
	service := newSeamService(t, deps)
	server := newTestServer(t, service)
	holdRoomsResident(t, service)
	setRoomFaults(t, service, roombus.FaultSettings{RereadOff: true})
	alice := connectWithScope(t, server.URL, closing, "alice", "read-write", "Room cap probe.\n")
	var loading sync.WaitGroup
	for rooms := range slices.Chunk(removed, len(removed)/16+1) {
		loading.Go(func() {
			for _, room := range rooms {
				if err := service.warmLiveDocument(ctx, room); err != nil {
					t.Errorf("load the room of document %s: %v", room, err)
				}
			}
		})
	}
	testwait.Returns(t, "the rooms to load", loading.Wait)
	if t.Failed() {
		t.FailNow()
	}
	runRoomSync(t, newRoomSync(service))
	awaitRereadIdle(t, service)

	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		select id, now(), '{"kind":"user","id":"alice"}', 1 from unnest($1::uuid[]) id
	`, removed); err != nil {
		t.Fatalf("mark the documents deleted: %v", err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the deleted documents' issue: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(ctx) })
	if err := storetest.LetSitIdle(ctx, holder); err != nil {
		t.Fatal(err)
	}
	if err := store.LockOwner(ctx, holder, store.IssueOwner("DOC-1")); err != nil {
		t.Fatalf("hold the deleted documents' issue: %v", err)
	}
	setRoomFaults(t, service, roombus.FaultSettings{})
	service.Reread()
	storetest.WaitForLockWaiters(t, holder, 6)

	committed := fake.Now()
	storeIssueClosed(t, database, "DOC-2", true)
	passBoundUntil(t, fake, committed, "alice's writing socket to end while every removal waits", socketReading(alice))
	resident := func() (rooms int) {
		for _, room := range removed {
			if service.srv.GetDoc(room) != nil {
				rooms++
			}
		}
		return rooms
	}
	if rooms := resident(); rooms != removals {
		t.Fatalf("%d of %d deleted documents' rooms are resident while their issue is held, so not every removal waited", rooms, removals)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the deleted documents' issue: %v", err)
	}
	testwait.Until(t, "every deleted document's room to close once their issue is free", func() (int, bool) {
		rooms := resident()
		return rooms, rooms == 0
	})
}
