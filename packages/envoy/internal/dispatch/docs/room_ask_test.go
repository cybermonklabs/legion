package docs

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func takeQueryOwner(t *testing.T, service *Service, room string) {
	t.Helper()
	if _, err := service.store.Pool.Exec(testwait.Context(t), `update doc_room_state set owner = null, owner_fence = owner_fence + 1 where artifact_id = $1 and owner is distinct from $2::uuid`, room, service.processID); err != nil {
		t.Fatal(err)
	}
	claim, err := service.roomOwners.Judge(testwait.Context(t), service.store.Pool, room)
	if err != nil {
		t.Fatalf("judge the test owner: %v", err)
	}
	if _, err := service.roomOwners.Take(testwait.Context(t), service.store.Pool, claim); err != nil {
		t.Fatalf("take the test ownership: %v", err)
	}
}

func TestAnUploadsRebuildAsksTheOwner(t *testing.T) {
	t.Run("no owner ignores a silent listener", func(t *testing.T) {
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "Text.\n")
		if _, err := service.store.Pool.Exec(testwait.Context(t), `update doc_room_state set owner = null, owner_fence = owner_fence + 1 where artifact_id = $1`, artifactID); err != nil {
			t.Fatalf("clear the seeded document's owner: %v", err)
		}
		setRoomFaults(t, service, roombus.FaultSettings{RereadOff: true})
		runRoomSync(t, newRoomSync(service))
		leave := silentMember(t, service)
		defer leave()
		history := historyCountOf(t, service, artifactID)
		if _, err := attemptRebuild(service, artifactID, capRebuildUpload, func() {}); err != nil {
			t.Fatalf("rebuild with no owner and a silent listener: %v; want the upload stored", err)
		}
		if after := historyCountOf(t, service, artifactID); after.rows != 1 || after.head != history.head+1 {
			t.Fatalf("rebuilt history = %+v, want one update at head %d", after, history.head+1)
		}
	})
	for _, name := range []string{"live room", "silent owner", "refusing owner", "owner releases", "gone owner"} {
		t.Run(name, func(t *testing.T) {
			pair := newBusProcessPair(t, func(pair processPair) {
				setRoomFaults(t, pair.taskA, roombus.FaultSettings{RereadOff: true})
				setRoomFaults(t, pair.taskB, roombus.FaultSettings{RereadOff: true})
			})
			room := pair.artifactID
			if err := pair.taskA.Evict(testwait.Context(t), room); err != nil {
				t.Fatal(err)
			}
			takeQueryOwner(t, pair.taskA, room)
			if name == "silent owner" {
				pair.taskB.roomAnswerWait = func() time.Duration { return roomQueryWait }
			}
			if name == "live room" {
				if err := pair.taskA.warmLiveDocument(testwait.Context(t), room); err != nil {
					t.Fatal(err)
				}
			}
			if name == "silent owner" {
				if err := pair.taskA.roomFaults.Set(roombus.FaultSettings{RereadOff: true, DropReceived: []roombus.Kind{roombus.KindOwner}}); err != nil {
					t.Fatal(err)
				}
			}
			if name == "refusing owner" || name == "gone owner" {
				if err := pair.taskA.roomFaults.Set(roombus.FaultSettings{RereadOff: true, OwnerClosed: true}); err != nil {
					t.Fatal(err)
				}
				testwait.Eventually(t, "A's owner subscription to close", func() bool {
					ctx, cancel := context.WithTimeout(testwait.Context(t), roomQueryWait)
					defer cancel()
					return errors.Is(pair.taskB.roomBus.Probe(ctx, pair.taskA.processID), roombus.ErrOwnerGone)
				})
				if name == "refusing owner" {
					subject, err := envoybus.RoomSubject(pair.taskA.processID, "owner")
					if err != nil {
						t.Fatal(err)
					}
					sub, err := pair.roomsA.Subscribe(subject, envoybus.QueueBound{Messages: 256, Bytes: 4 << 20}, func(message envoybus.RoomMessage) {
						var query roombus.Query
						if err := json.Unmarshal(message.Data, &query); err != nil {
							t.Error(err)
							return
						}
						body, err := json.Marshal(struct {
							roombus.Answer
							Refused bool `json:"refused"`
						}{roombus.Answer{ID: query.ID, Process: pair.taskA.processID}, true})
						if err == nil {
							err = pair.roomsA.Reply(message, body)
						}
						if err != nil {
							t.Error(err)
						}
					}, nil)
					if err != nil {
						t.Fatal(err)
					}
					defer sub.Close()
				}
			}
			history := historyCountOf(t, pair.taskB, room)
			started := time.Now()
			_, err := attemptRebuild(pair.taskB, room, capRebuildUpload, func() {})
			switch name {
			case "live room":
				rebuildRefused(t, pair.taskB, room, name, err, roomOpenElsewhere, closeThenUpload, history)
			case "silent owner", "refusing owner":
				if !errors.Is(err, ErrDocumentLive) {
					t.Fatalf("rebuild with %s: %v, want DOCUMENT_LIVE", name, err)
				}
				if after := historyCountOf(t, pair.taskB, room); after != history {
					t.Fatalf("refused rebuild changed history from %+v to %+v", history, after)
				}
			default:
				if err != nil {
					t.Fatalf("rebuild with %s: %v", name, err)
				}
				if elapsed := time.Since(started); elapsed >= pair.taskB.roomAnswerWait() {
					t.Fatalf("rebuild with %s took %v, want less than the query deadline of %v", name, elapsed, pair.taskB.roomAnswerWait())
				}
				standing, err := roomowner.Read(context.Background(), pair.database.Pool, room)
				if err != nil || standing.Owner != pair.taskB.processID {
					t.Fatalf("rebuilt owner = %+v, %v; want B", standing, err)
				}
			}
		})
	}
	t.Run("only browser is on non-owner C", func(t *testing.T) {
		pair := newBusProcessPair(t, func(pair processPair) {
			setRoomFaults(t, pair.taskA, roombus.FaultSettings{RereadOff: true})
			setRoomFaults(t, pair.taskB, roombus.FaultSettings{RereadOff: true})
		})
		room := pair.artifactID
		if err := pair.taskA.Evict(testwait.Context(t), room); err != nil {
			t.Fatal(err)
		}
		rooms := newBusRooms(t, pair.busServer.URL(), "process-c")
		c := newBusServiceOnClock(t, storetest.SecondProcess(t, pair.database), rooms, nil)
		setRoomFaults(t, c, roombus.FaultSettings{RereadOff: true})
		runRoomSync(t, newRoomSync(c))
		reader := pair.openReader(t, newTestServer(t, c), "carol")
		if err := reader.SetAwareness(301, map[string]any{"name": "carol"}); err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, "A to hear C's only browser", func() bool { return pair.taskA.awarenessRelay.hearsRemote(room) })
		takeQueryOwner(t, pair.taskA, room)
		if err := c.roomFaults.Set(roombus.FaultSettings{RereadOff: true, DropReceived: []roombus.Kind{roombus.KindQuery}}); err != nil {
			t.Fatal(err)
		}
		history := historyCountOf(t, pair.taskB, room)
		_, err := attemptRebuild(pair.taskB, room, capRebuildUpload, func() {})
		rebuildRefused(t, pair.taskB, room, "only browser on non-owner C", err, roomOpenElsewhere, closeThenUpload, history)
	})
}
