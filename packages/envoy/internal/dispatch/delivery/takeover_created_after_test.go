package delivery

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// A take-over of a durable whose stream one read shows created after it starts no later than the
// floor rule alone starts for that read: after the floor, or after the stream's last message for a
// durable that delivered nothing. It starts lower, at the first message the stream holds, where
// that message lies below the floor rule's start, and only then does the plan name the start it
// moved (pastEnd), which the take-over logs at ERROR and counts.
//
// The first row is the read the red team named: a durable with floor 2, and a stream created after
// it that holds 10 to 12. Fails at 12dce21d, where a stream created after the durable moves the
// start to the first message the stream holds whatever the floor: the take-over plans 10 and names
// 3 as moved, so a stream created again before the create, holding 1 to 12, loses 3 to 9. The
// rows that name no moved start fail there too: the plan names the floor rule's start as moved
// though the take-over starts there.
func TestATakeOverOfADurableWhoseStreamWasCreatedAfterItStartsNoLaterThanTheFloorRuleForTheSameRead(t *testing.T) {
	t.Parallel()
	durableCreated := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	floorTwo := &natsgo.ConsumerInfo{
		Config:   natsgo.ConsumerConfig{OptStartSeq: 3},
		Created:  durableCreated,
		AckFloor: natsgo.SequenceInfo{Stream: 2, Consumer: 2}, Delivered: natsgo.SequenceInfo{Stream: 2, Consumer: 2},
	}
	tip := &natsgo.ConsumerInfo{Created: durableCreated}
	for _, row := range []struct {
		name     string
		deployed *natsgo.ConsumerInfo
		ends     streamEnds
		want     startPlan
	}{
		{
			name:     "a durable with floor 2 on a stream that holds 10 to 12 starts at 3, the sequence after its floor, below the stream's first message",
			deployed: floorTwo,
			ends:     streamEnds{first: 10, last: 12},
			want:     startPlan{start: 3},
		},
		{
			name:     "a durable with floor 2 on a stream that holds 3 to 12 starts at 3 and names no moved start",
			deployed: floorTwo,
			ends:     streamEnds{first: 3, last: 12},
			want:     startPlan{start: 3},
		},
		{
			name:     "a durable with floor 2 on a stream that holds 1 to 12 starts at 1, the stream's first message, below the sequence after its floor",
			deployed: floorTwo,
			ends:     streamEnds{first: 1, last: 12},
			want:     startPlan{start: 1, pastEnd: 3},
		},
		{
			name:     "a durable that delivered nothing, on a stream that never stored a message, starts at 1 and names no moved start",
			deployed: tip,
			want:     startPlan{start: 1},
		},
		{
			name:     "a durable that delivered nothing, on a stream whose messages up to 5 were all removed, starts at 6 and names no moved start",
			deployed: tip,
			ends:     streamEnds{first: 6, last: 5},
			want:     startPlan{start: 6},
		},
		{
			name:     "a durable that delivered nothing, on a stream that holds 4 to 12, starts at 4, the stream's first message, not after its last",
			deployed: tip,
			ends:     streamEnds{first: 4, last: 12},
			want:     startPlan{start: 4, pastEnd: 13},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ends := row.ends
			ends.created = durableCreated.Add(time.Minute)
			if !streamCreatedAfter(row.deployed, ends) {
				t.Fatalf("control: the read of a stream created at %s does not show it created after the durable, created at %s", ends.created, row.deployed.Created)
			}
			if got := takeOverStart(row.deployed, ends); got != row.want {
				t.Fatalf("the take-over plans %+v, want %+v", got, row.want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
//
// The stream is created again twice around a take-over. The durable has floor 2 on the first
// stream. Between the take-over's read of the durable and its one read of the stream's ends (held
// at a relay until then), the stream is created again and left holding 10 to 12, so that read
// shows a stream created after the durable. Between that read and the create of the durable (held
// in the create until then), the stream is created again holding 1 to 12. The take-over creates
// the durable at 3, the sequence after its floor, as the floor rule alone does, and hands each of
// 3 to 12. It says nothing at ERROR of a moved start, as it moved none.
//
// Fails at 12dce21d, where a read that shows a stream created after the durable moves the start
// to the first message that read names whatever the floor: the take-over creates the durable at
// 10, and 3 to 9, which the last stream holds and no durable delivered, are skipped.
func TestATakeOverAcrossTwoCreationsOfTheStreamStartsAfterItsFloorAndHandsWhatTheLastStreamHoldsFromThere(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	_, uri := testnats.Start(t)
	bustest.ProvisionStream(t, []string{uri}, testnatsstream.Settings{})
	publisher, err := bus.Connect([]string{uri})
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	tuning := tuningFor(t)
	published := 0
	publish := func(count int) []uint64 {
		t.Helper()
		var stored []uint64
		for range count {
			published++
			stored = append(stored, publishPullRequestEnvelope(t, publisher, "acme", "widgets", 6900+published, map[string]string{"kind": "comment"}))
		}
		return stored
	}
	createAgain := func() {
		t.Helper()
		bustest.RemoveStream(t, publisher.JS())
		bustest.ProvisionStream(t, []string{uri}, testnatsstream.Settings{})
	}

	first := publish(2)
	future := startingAt(deliveryConsumerConfig(tuning), first[1]+1)
	old, err := publisher.JS().AddConsumer(bus.Stream, &future)
	if err != nil {
		t.Fatalf("create the durable after the first stream's messages: %v", err)
	}
	floor := bus.AckFloor(consumerPosition(old))
	if floor != first[1] || old.PushBound {
		t.Fatalf("control: the durable on the first stream has floor %d (bound %t), want %d, the stream's last message, unbound", floor, old.PushBound, first[1])
	}

	relay := testnats.StartUnansweredRelayOn(t, uri, "$JS.API.STREAM.INFO."+bus.Stream)
	client, err := bus.Connect([]string{relay.URL()}, bus.WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatalf("connect the take-over's client through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	reached, proceed := make(chan struct{}), make(chan struct{})
	var held atomic.Bool
	create := tuning.createDurable
	tuning.createDurable = func(js natsgo.JetStreamContext, config *natsgo.ConsumerConfig, opts ...natsgo.JSOpt) (*natsgo.ConsumerInfo, error) {
		if held.CompareAndSwap(false, true) {
			close(reached)
		}
		<-proceed
		return create(js, config, opts...)
	}
	in := &Intake{pool: pool, github: newFakeGitHub(t).newTestClient(), events: events.NewBroker(), settings: loadedSettingsCache(t, ctx, pool), attributor: NewAttributor()}
	handed := make(chan uint64, 64)
	in.heldDurable = newHeldDurable(tuning, client, deliveryTestLeases(t, pool), deliveryConsumerConfig,
		func(*natsgo.Msg) (string, *contracts.Envelope, bool) {
			return "one key, so each message is handled in turn", nil, true
		},
		func(delivery *intakeDelivery, message intakeMessage) {
			in.deliver(delivery, message)
			if meta, err := message.msg.Metadata(); err == nil {
				handed <- meta.Sequence.Stream
			}
		})
	durable := &in.heldDurable
	t.Cleanup(func() {
		stopping, cancel := context.WithTimeout(context.Background(), intakeStopBudget)
		defer cancel()
		durable.stop(stopping)
	})
	release := make(chan struct{})
	releaseRead, letCreate := sync.OnceFunc(func() { close(release) }), sync.OnceFunc(func() { close(proceed) })
	t.Cleanup(func() {
		releaseRead()
		letCreate()
	})
	if durable.takeHold(ctx); !durable.holds() {
		t.Fatal("control: the durable did not take its hold, though the test's database is its own")
	}

	relay.HoldNext(release)
	done := make(chan struct{})
	go func() {
		defer close(done)
		durable.takeOver(ctx)
	}()
	testwait.Until(t, "the take-over's read of the stream's ends to reach the relay and be held there", func() (int, bool) {
		sent := relay.Sent()
		return sent, sent >= 1
	})
	createAgain()
	second := publish(12)
	if second[0] != 1 {
		t.Fatalf("control: the stream created again stored its first message at %d, want 1", second[0])
	}
	if err := publisher.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: second[9]}); err != nil {
		t.Fatalf("purge the messages of the stream created again below %d: %v", second[9], err)
	}
	replaced, err := publisher.JS().StreamInfo(bus.Stream)
	if err != nil || replaced.State.FirstSeq != second[9] || replaced.State.LastSeq != second[11] || !replaced.Created.After(old.Created) {
		t.Fatalf("control: the stream created again reads %+v (%v), want it to hold %d to %d and to be created after the durable, created at %s",
			replaced, err, second[9], second[11], old.Created)
	}
	releaseRead()
	testwait.Receive(t, "the take-over to reach its create of the durable", reached)
	createAgain()
	last := publish(12)
	if last[0] != 1 || last[11] != 12 {
		t.Fatalf("control: the stream created again before the create stored %v, want 1 to 12", last)
	}
	letCreate()
	testwait.Receive(t, "the take-over to end", done)
	if durable.subject == "" {
		t.Fatalf("the take-over bound nothing: %v", logs())
	}

	created, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("read the durable the take-over created: %v", err)
	}
	if created.Config.OptStartSeq != floor+1 {
		t.Fatalf("the take-over created the durable at %d, want %d, the sequence after its floor %d: its one read of the stream named %d to %d of a stream created after the durable, and the stream created again before the create holds 1 to %d",
			created.Config.OptStartSeq, floor+1, floor, second[9], second[11], last[11])
	}
	want := slices.Clone(last[int(floor):])
	var got []uint64
	for range want {
		got = append(got, testwait.Receive(t, "the durable the take-over created to hand the next message", handed))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the durable the take-over created handed stream sequences %v, want %v: each message the last stream holds after the floor", got, want)
	}
	for _, record := range logs() {
		if record["level"] == "ERROR" && record["name"] == bus.DispatchDeliveryDurable && record["created_at"] != nil {
			t.Fatalf("the take-over said at ERROR that it moved its start, though it started where the floor rule alone starts: %v", record)
		}
	}
}
