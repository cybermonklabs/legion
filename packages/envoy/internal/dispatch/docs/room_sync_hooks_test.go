//go:build testhooks

package docs

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestNoRoomNotificationIsSentWhileTheBusIsUp(t *testing.T) {
	t.Parallel()
	for _, change := range lostChanges {
		t.Run(change.name, func(t *testing.T) {
			t.Parallel()
			rig := &lostSignalRig{processPair: newBusProcessPair(t)}
			requireSilence := hearRoomNotifications(t, rig.database)
			watched := rig.watchRoom(t, change)
			rig.apply(t, change)
			testwait.Until(t, "the bus to bring task A to the stored state", watched.reached)
			rig.requireStoredState(t, change, watched)
			requireSilence("the " + change.name)
		})
	}
	t.Run("awareness and an owner query", func(t *testing.T) {
		t.Parallel()
		pair := newBusProcessPair(t)
		requireSilence := hearRoomNotifications(t, pair.database)
		alice := pair.openReader(t, pair.serverA, "alice")
		bob := pair.openReader(t, pair.serverB, "bob")
		for at := range 2 {
			setAwareness(t, alice, aliceClient, cursorOf("alice", at))
			requireAwareness(t, bob, holdsAwareness(aliceClient, cursorOf("alice", at)), "alice's cursor on task A reaching bob on task B")
		}
		answers, err := pair.taskB.askRoomOwner(testwait.Context(t), queryStanding(t, pair), roombus.QueryHolds)
		if err != nil || len(answers) != 1 || !answers[0].Holds {
			t.Fatalf("task A answered task B's query with %+v, %v, want that it holds a room", answers, err)
		}
		requireSilence("a cursor and a query")
	})
	t.Run("close and reopen by SQL alone", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		pair, _ := newCutProcessPair(t, fake)
		requireSilence := hearRoomNotifications(t, pair.database)
		alice := pair.openReader(t, pair.serverA, "alice")
		for _, turn := range []struct {
			closed bool
			grants string
		}{{true, "readonly"}, {false, "read-write"}} {
			waitForCatchUpsIdle(t, pair.taskA, pair.artifactID)
			awaitRereadIdle(t, pair.taskA)
			committed := fake.Now()
			storeIssueClosed(t, pair.database, "DOC-1", turn.closed)
			passBoundUntil(t, fake, committed, "alice's idle room to end her socket", socketReading(alice))
			alice = connectWithScope(t, pair.serverA.URL, pair.artifactID, "alice", turn.grants, storedMarkdown(t, pair.database, pair.artifactID))
		}
		requireSilence("a close and a reopen by SQL alone")
	})
}
