//go:build testhooks

package docs

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type overflowOwnerSubscription struct {
	sub   *envoybus.RoomSubscription
	bound envoybus.QueueBound
}

type overflowOwnerRooms struct {
	roombus.Transport
	rooms                       *envoybus.Rooms
	ctx                         context.Context
	process                     string
	subscribed                  chan overflowOwnerSubscription
	entered, dropping           chan struct{}
	handleRelease, dropRelease  chan struct{}
	releaseHandler, releaseDrop func()
	seen                        sync.Map
}

func (r *overflowOwnerRooms) Subscribe(pattern string, bound envoybus.QueueBound, handle, dropped func(envoybus.RoomMessage)) (roombus.Subscription, error) {
	if !strings.HasSuffix(pattern, ".owner") {
		return r.Transport.Subscribe(pattern, bound, handle, dropped)
	}
	wait := func(release <-chan struct{}) {
		select {
		case <-release:
		case <-r.ctx.Done():
		}
	}
	sub, err := r.rooms.Subscribe(pattern, bound, func(message envoybus.RoomMessage) {
		var query roombus.Query
		if json.Unmarshal(message.Data, &query) == nil {
			if query.ID == "hold-query-worker" {
				close(r.entered)
				wait(r.handleRelease)
				return
			}
			if query.Room != "" && query.Sender != r.process {
				r.seen.Store(query.ID, "handled")
			}
		}
		handle(message)
	}, func(message envoybus.RoomMessage) {
		var query roombus.Query
		if json.Unmarshal(message.Data, &query) == nil {
			if query.ID == "hold-query-forwarder" {
				close(r.dropping)
				wait(r.dropRelease)
			}
			if query.Room != "" && query.Sender != r.process {
				r.seen.Store(query.ID, "refused")
			}
		}
		dropped(message)
	})
	if err == nil {
		r.subscribed <- overflowOwnerSubscription{sub: sub, bound: bound}
	}
	return sub, err
}

type overflowRequestEnd struct {
	query   roombus.Query
	answer  ownerAnswer
	replies envoybus.Replies
	err     error
}

type overflowAskerRooms struct {
	roombus.Transport
	ctx          context.Context
	peer         string
	share        chan struct{}
	shareOnce    sync.Once
	waitForShare bool
	started      chan context.Context
	ended        chan overflowRequestEnd
}

func (r *overflowAskerRooms) Request(ctx context.Context, subject string, body []byte, bound envoybus.QueueBound, each func(envoybus.RoomMessage) bool) (envoybus.Replies, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(r.ctx, cancel)
	defer stop()
	shown, release := clock.WithShownDeadline(ctx)
	defer release()
	var query roombus.Query
	_ = json.Unmarshal(body, &query)
	owner := strings.HasSuffix(subject, ".owner") && query.Room != ""
	if owner && r.waitForShare {
		select {
		case <-r.share:
		case <-ctx.Done():
			return envoybus.Replies{}, ctx.Err()
		}
	}
	if owner {
		r.started <- ctx
	}
	var answer ownerAnswer
	replies, err := r.Transport.Request(shown, subject, body, bound, func(message envoybus.RoomMessage) bool {
		done := each(message)
		var heard ownerAnswer
		if json.Unmarshal(message.Data, &heard) == nil && heard.ID == query.ID {
			if owner {
				answer = heard
			} else if heard.Process == r.peer && !heard.Refused && len(heard.Updates) > 0 {
				r.shareOnce.Do(func() { close(r.share) })
			}
		}
		return done
	})
	if owner {
		r.ended <- overflowRequestEnd{query: query, answer: answer, replies: replies, err: err}
	}
	return replies, err
}

func TestRoomQueryOverflowKeepsRebuildsAndLossVerdictsSafe(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		lostBelow bool
		lostWrite bool
	}{
		{name: "upload refused by the subscription"},
		{name: "upload lost in nats.go", lostBelow: true},
		{name: "lost write refused by the subscription", lostWrite: true},
		{name: "lost write lost in nats.go", lostBelow: true, lostWrite: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := storetest.Open(t)
			room := createDocument(t, database, "# First")
			_, url := testnats.Start(t)
			roomsA, roomsB, roomsC := newBusRooms(t, url, "asker"), newBusRooms(t, url, "peer"), newBusRooms(t, url, "owner")
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			fake := clocktest.New(time.Now())
			asking := &overflowAskerRooms{Transport: roombus.Over(roomsA), ctx: ctx, share: make(chan struct{}), waitForShare: row.lostWrite, started: make(chan context.Context, 1), ended: make(chan overflowRequestEnd, 1)}
			deps := testServiceDeps(database)
			deps.Rooms, deps.Clock, deps.TestHooks, deps.Settle = asking, fake, true, time.Hour
			asker := newSeamService(t, deps)
			asker.roomAnswerWait = func() time.Duration { return roomQueryWait }
			second := storetest.SecondProcess(t, database)
			gate := newGatedAppends(second, nil)
			deps = testServiceDeps(second)
			deps.Persistence, deps.Rooms, deps.TestHooks, deps.Settle = gate, roombus.Over(roomsB), true, time.Hour
			deps.RoomFaults = roombus.FaultSettings{RereadOff: true}
			peer := newSeamService(t, deps)
			testcleanup.Add(t, gate.release)
			asking.peer = peer.processID
			ownerRooms := &overflowOwnerRooms{
				Transport: roombus.Over(roomsC), rooms: roomsC, ctx: ctx,
				subscribed: make(chan overflowOwnerSubscription, 1), entered: make(chan struct{}), dropping: make(chan struct{}),
				handleRelease: make(chan struct{}), dropRelease: make(chan struct{}),
			}
			ownerRooms.releaseHandler = sync.OnceFunc(func() { close(ownerRooms.handleRelease) })
			ownerRooms.releaseDrop = sync.OnceFunc(func() { close(ownerRooms.dropRelease) })
			deps = testServiceDeps(storetest.SecondProcess(t, database))
			deps.Rooms, deps.TestHooks, deps.Settle = ownerRooms, true, time.Hour
			owner := newSeamService(t, deps)
			ownerRooms.process = owner.processID
			pair := processPair{database: database, artifactID: room, taskA: asker, taskB: peer, gateB: gate}
			seedServiceText(t, asker, room, lostEditDocument)
			settleCurrentGeneration(t, asker, room)
			if err := asker.Evict(ctx, room); err != nil {
				t.Fatal(err)
			}
			runRoomSync(t, newRoomSync(peer))
			ownerRun := make(chan error, 1)
			go func() { ownerRun <- owner.roomBus.Run(ctx, owner) }()
			testcleanup.Add(t, func() {
				cancel()
				ownerRooms.releaseDrop()
				ownerRooms.releaseHandler()
				if err := testwait.Receive(t, "the overflowed owner's bus to stop", ownerRun); err != nil {
					t.Errorf("stop the overflowed owner: %v", err)
				}
			})
			receive := testwait.Receive(t, "the real owner subscription", ownerRooms.subscribed)
			subject, err := envoybus.RoomSubject(owner.processID, "owner")
			if err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the owner subscription to answer", func() bool {
				return asker.roomBus.Probe(ctx, owner.processID) == nil
			})
			takeQueryOwner(t, owner, room)
			var edit *editInFlight
			bob := model.Actor{Kind: "user", ID: "bob"}
			if row.lostWrite {
				if err := peer.warmLiveDocument(ctx, room); err != nil {
					t.Fatal(err)
				}
				edit = startEditInFlight(t, asker, room, model.EditOp{Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph edited."})
				pair.heldEditOnB(t, 4, bob, withoutTopLevelBlock("Alpha paragraph."))
			}
			publish := func(id string, n int) {
				t.Helper()
				body, err := json.Marshal(roombus.Query{ID: id, Sender: owner.processID, Room: room, Kind: roombus.QueryHolds, Owner: owner.processID})
				if err != nil {
					t.Fatal(err)
				}
				for range n {
					if err := roomsA.Publish(subject, body); err != nil {
						t.Fatal(err)
					}
				}
			}
			publish("hold-query-worker", 1)
			testwait.Receive(t, "the actual subscription worker to stop", ownerRooms.entered)
			publish("queue-filler", receive.bound.Messages)
			testwait.Eventually(t, "the actual subscription queue to fill", func() bool {
				return receive.sub.Retained().QueueMessages == receive.bound.Messages
			})
			if row.lostBelow {
				publish("hold-query-forwarder", 1)
				testwait.Receive(t, "a queue overflow to stop the actual forwarder", ownerRooms.dropping)
				publish("channel-filler", receive.bound.Messages)
				testwait.Eventually(t, "nats.go's actual subscription channel to fill", func() bool {
					return receive.sub.Retained().ChannelMessages == receive.bound.Messages
				})
			}
			if drops := receive.sub.Dropped(); drops.Channel != 0 || drops.Unverified != 0 {
				t.Fatalf("loss before the caller's query = %+v", drops)
			}
			observed := make(chan roombus.Query, 1)
			tap, err := roomsC.Subscribe(subject, envoybus.QueueBound{Messages: 8, Bytes: 64 << 10}, func(message envoybus.RoomMessage) {
				var query roombus.Query
				if json.Unmarshal(message.Data, &query) == nil && query.Sender == asker.processID && query.Room == room {
					observed <- query
				}
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tap.Close()
			const markerSubject = "dispatch.rooms.query-overflow.marker"
			markers := make(chan struct{}, 1)
			marker, err := roomsC.Subscribe(markerSubject, envoybus.QueueBound{Messages: 1, Bytes: 1024}, func(envoybus.RoomMessage) { markers <- struct{}{} }, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer marker.Close()
			mark := func() {
				t.Helper()
				if err := roomsC.Publish(markerSubject, []byte("ready")); err != nil {
					t.Fatal(err)
				}
				testwait.Receive(t, "the marker behind the owner's subscriptions", markers)
			}
			mark()
			history := historyCountOf(t, asker, room)
			stored := storetest.DocumentStorage(t, database)
			result, done := make(chan error, 1), make(chan struct{})
			testcleanup.Add(t, func() {
				cancel()
				ownerRooms.releaseDrop()
				ownerRooms.releaseHandler()
				testwait.ReceiveInCleanup(t, "the overflowed query's caller to stop", done)
			})
			due := fake.Now().Add(roomQueryWait)
			go func() {
				defer close(done)
				if row.lostWrite {
					_, err := asker.NamedVersion(edit.ctx, room, "the agent's version", lostEditAgent)
					result <- err
					return
				}
				_, err := attemptRebuild(asker, room, capRebuildUpload, func() {})
				result <- err
			}()
			question := testwait.Receive(t, "the caller's real NATS owner query", observed)
			requestContext := testwait.Receive(t, "the real owner's request context", asking.started)
			if question.Owner != owner.processID || question.Fence == 0 || question.Kind != map[bool]roombus.QueryKind{false: roombus.QueryHolds, true: roombus.QueryShare}[row.lostWrite] {
				t.Fatalf("caller owner query = %+v", question)
			}
			mark()
			if row.lostBelow {
				requireDueAt(t, fake, "the caller's unanswered owner query", due)
				if err := requestContext.Err(); err != nil {
					t.Fatalf("the actual owner request ended before its query deadline: %v", err)
				}
				select {
				case err := <-result:
					t.Fatalf("caller ended before its query deadline: %v", err)
				default:
				}
				fake.Advance(time.Nanosecond)
				testwait.Eventually(t, "the actual owner request to reach its deadline", func() bool {
					return errors.Is(requestContext.Err(), context.DeadlineExceeded)
				})
			}
			got := testwait.Receive(t, "the real caller's overflow verdict", result)
			end := testwait.Receive(t, "the real owner request's ending", asking.ended)
			if end.query.ID != question.ID {
				t.Fatalf("request ending = %+v, want query %s", end, question.ID)
			}
			if row.lostBelow {
				if !errors.Is(end.err, context.DeadlineExceeded) || end.replies.Read != 0 {
					t.Fatalf("query lost in nats.go ended with %d replies, %v; want none at its deadline", end.replies.Read, end.err)
				}
				ownerRooms.releaseDrop()
				testwait.Eventually(t, "the actual nats.go loss to be counted after forwarding resumes", func() bool {
					return receive.sub.Dropped().Channel == 1 && receive.sub.Retained().ChannelMessages == 0
				})
				if seen, ok := ownerRooms.seen.Load(question.ID); ok {
					t.Fatalf("nats.go's lost query reached the production receiver as %v", seen)
				}
			} else {
				if end.err != nil || end.replies.Read != 1 || !end.answer.Refused || end.answer.Process != owner.processID {
					t.Fatalf("query past the subscription queue ended with %+v, %v; want the owner's explicit refusal", end, end.err)
				}
				if drops := receive.sub.Dropped(); drops.Queue != 1 || drops.Channel != 0 || drops.Unverified != 0 {
					t.Fatalf("explicit refusal's actual subscription drops = %+v, want one queue drop", drops)
				}
			}
			if row.lostWrite {
				var lost *ErrEditLost
				if !errors.As(got, &lost) || !reflect.DeepEqual(lost.Ops, []int{0}) || !reflect.DeepEqual(lost.Participants, []model.Actor{bob}) {
					t.Fatalf("lost-write judgement = %v, want operation 0 lost to bob's actual shared delete", got)
				}
				edit.ledger.Discard()
				if err := edit.tx.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(got, ErrDocumentLive) {
				t.Fatalf("upload rebuild = %v, want DOCUMENT_LIVE", got)
			}
			if after := historyCountOf(t, asker, room); after != history {
				t.Fatalf("refused caller changed stored history from %+v to %+v", history, after)
			}
			storetest.RequireDocumentStorageAsStored(t, database, stored, row.name)
			ownerRooms.releaseHandler()
			gate.release()
			if row.lostWrite {
				waitForLandedAppends(t, peer, room)
				storedText := storedMarkdown(t, database, room)
				if strings.Contains(storedText, "Alpha paragraph.") || strings.Contains(storedText, "Alpha paragraph edited.") {
					t.Fatalf("the lost write or Bob's deleted paragraph survived in the stored text: %q", storedText)
				}
			}
		})
	}
}
