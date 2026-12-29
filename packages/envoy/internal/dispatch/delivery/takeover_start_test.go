package delivery

import (
	"fmt"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func TestATakeOverStartsAtTheFloorRuleOrTheTip(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		deployed *natsgo.ConsumerInfo
		recorded uint64
		ends     streamEnds
		want     startPlan
	}{
		{
			name: "a durable with no start of its own whose own counts are 0, created after the stream's first messages aged out, starts after the stream's last",
			deployed: &natsgo.ConsumerInfo{
				AckFloor: natsgo.SequenceInfo{Stream: 49}, Delivered: natsgo.SequenceInfo{Stream: 49},
			},
			ends: streamEnds{first: 50, last: 100},
			want: startPlan{start: 101},
		},
		{
			name:     "a durable with no start of its own whose own counts are 0, on an empty stream, starts at 1",
			deployed: &natsgo.ConsumerInfo{},
			want:     startPlan{start: 1},
		},
		{
			name: "a DeliverNew durable with no start of its own that was never delivered a message starts after its floor",
			deployed: &natsgo.ConsumerInfo{
				Config:   natsgo.ConsumerConfig{DeliverPolicy: natsgo.DeliverNewPolicy},
				AckFloor: natsgo.SequenceInfo{Stream: 41}, Delivered: natsgo.SequenceInfo{Stream: 41},
			},
			ends: streamEnds{first: 1, last: 100},
			want: startPlan{start: 42},
		},
		{
			name: "a durable created at start 42 that was never delivered a message starts at 42",
			deployed: &natsgo.ConsumerInfo{
				Config:   natsgo.ConsumerConfig{OptStartSeq: 42},
				AckFloor: natsgo.SequenceInfo{Stream: 41}, Delivered: natsgo.SequenceInfo{Stream: 41},
			},
			ends: streamEnds{first: 1, last: 100},
			want: startPlan{start: 42},
		},
		{
			name: "a durable that reports no ack floor and was delivered up to the sequence before its start 42 starts at 42",
			deployed: &natsgo.ConsumerInfo{
				Config:    natsgo.ConsumerConfig{OptStartSeq: 42},
				Delivered: natsgo.SequenceInfo{Stream: 41},
			},
			ends: streamEnds{first: 1, last: 100},
			want: startPlan{start: 42},
		},
		{
			name:     "a durable created at start 1 that was never delivered a message starts at 1",
			deployed: &natsgo.ConsumerInfo{Config: natsgo.ConsumerConfig{OptStartSeq: 1}},
			ends:     streamEnds{first: 1, last: 12},
			want:     startPlan{start: 1},
		},
		{
			name: "a durable with no start of its own that was delivered messages it did not acknowledge starts at the first of them",
			deployed: &natsgo.ConsumerInfo{
				Delivered: natsgo.SequenceInfo{Stream: 3, Consumer: 3}, NumAckPending: 3,
			},
			ends: streamEnds{first: 1, last: 12},
			want: startPlan{start: 1},
		},
		{
			name: "a durable with an ack floor and messages awaiting an ack starts right after the floor",
			deployed: &natsgo.ConsumerInfo{
				Config:   natsgo.ConsumerConfig{OptStartSeq: 2},
				AckFloor: natsgo.SequenceInfo{Stream: 30, Consumer: 10}, Delivered: natsgo.SequenceInfo{Stream: 33, Consumer: 13},
				NumAckPending: 3,
			},
			ends: streamEnds{first: 1, last: 100},
			want: startPlan{start: 31},
		},
		{
			name: "a durable whose stream lost data starts right after the floor it reports, below its start",
			deployed: &natsgo.ConsumerInfo{
				Config:   natsgo.ConsumerConfig{OptStartSeq: 42},
				AckFloor: natsgo.SequenceInfo{Stream: 20, Consumer: 5}, Delivered: natsgo.SequenceInfo{Stream: 20, Consumer: 5},
			},
			ends: streamEnds{first: 1, last: 20},
			want: startPlan{start: 21},
		},
		{
			name: "a durable whose floor lies past the stream's end starts at the first message the stream holds",
			deployed: &natsgo.ConsumerInfo{
				Config:   natsgo.ConsumerConfig{OptStartSeq: 21},
				AckFloor: natsgo.SequenceInfo{Stream: 20}, Delivered: natsgo.SequenceInfo{Stream: 20},
			},
			ends: streamEnds{first: 1, last: 2},
			want: startPlan{start: 1, pastEnd: 21},
		},
		{
			name:     "a recorded start past the stream's end moves back to the first message the stream holds",
			recorded: 501,
			ends:     streamEnds{first: 1, last: 20},
			want:     startPlan{start: 1, pastEnd: 501},
		},
		{
			name:     "a recorded start within the stream is kept",
			recorded: 7,
			ends:     streamEnds{first: 1, last: 20},
			want:     startPlan{start: 7},
		},
		{
			name: "a durable that does not exist, with no recorded start, is created after the stream's last message",
			ends: streamEnds{first: 1, last: 20},
			want: startPlan{start: 21},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var got startPlan
			if row.deployed != nil {
				got = takeOverStart(row.deployed, row.ends)
				created := takeOverConfig(row.deployed, deliveryConsumerConfig(tuningFor(t)), got.start)
				if created.DeliverPolicy != natsgo.DeliverByStartSequencePolicy || created.OptStartSeq != got.start {
					t.Fatalf("the take-over creates the durable with deliver policy %v at start %d, want an explicit start at %d",
						created.DeliverPolicy, created.OptStartSeq, got.start)
				}
			} else {
				got = createStart(row.recorded, row.ends)
			}
			if got != row.want {
				t.Fatalf("the take-over starts the durable at %d (moved back from %d), want %d (moved back from %d)",
					got.start, got.pastEnd, row.want.start, row.want.pastEnd)
			}
		})
	}
}

func TestATakeOverOfADurableThatDeliveredNothingStartsAfterTheStreamsLastMessage(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	key := seedHeadIssue(t, ctx, pool, 62)
	natsClient := intakeTestClient(t)

	const agedOut, beforeCreate, afterCreate, afterTakeOver = 6200, 6201, 6202, 6203
	purged := publishPullRequestEnvelope(t, natsClient, "acme", "widgets", agedOut, openedForKey(agedOut, key, "6200620062006200620062006200620062006200"))
	if err := natsClient.JS().PurgeStream(testnatsstream.NotificationsStream, &natsgo.StreamPurgeRequest{Sequence: purged + 1}); err != nil {
		t.Fatalf("purge the stream's first message: %v", err)
	}
	first := publishPullRequestEnvelope(t, natsClient, "acme", "widgets", beforeCreate, openedForKey(beforeCreate, key, "6201620162016201620162016201620162016201"))
	old, err := natsClient.JS().AddConsumer(testnatsstream.NotificationsStream, &natsgo.ConsumerConfig{
		Durable:        consumernames.DispatchDeliveryDurable,
		DeliverSubject: natsgo.NewInbox(),
		FilterSubject:  previousGitHubIntakeSubject,
		AckPolicy:      natsgo.AckExplicitPolicy,
	})
	if err != nil {
		t.Fatalf("create the generation-1 durable at DeliverAll: %v", err)
	}
	if old.Delivered.Stream != first-1 || old.Delivered.Consumer != 0 || old.AckFloor.Consumer != 0 {
		t.Fatalf("control: the server reports the generation-1 durable as delivered stream %d consumer %d, ack floor consumer %d; want stream %d, the sequence before the stream's first, and both own counts 0",
			old.Delivered.Stream, old.Delivered.Consumer, old.AckFloor.Consumer, first-1)
	}
	last := publishPullRequestEnvelope(t, natsClient, "acme", "widgets", afterCreate, openedForKey(afterCreate, key, "6202620262026202620262026202620262026202"))

	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	taken := awaitPushBound(t, natsClient, old.Config.DeliverSubject, "the intake never took the generation-1 durable over")
	if taken.Config.OptStartSeq != last+1 {
		t.Fatalf("the take-over created the durable at %d, want %d, the sequence after the stream's last", taken.Config.OptStartSeq, last+1)
	}
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", afterTakeOver, openedForKey(afterTakeOver, key, "6203620362036203620362036203620362036203"))
	awaitAcknowledged(t, natsClient)
	if rows := headRows(t, ctx, pool, afterTakeOver); rows != 1 {
		t.Fatalf("%s#%d, opened after the take-over, has %d head rows, want 1", deliveryRepo, afterTakeOver, rows)
	}
	for _, number := range []int{agedOut, beforeCreate, afterCreate} {
		if rows := headRows(t, ctx, pool, number); rows != 0 {
			t.Fatalf("%s#%d, which the stream held before the take-over, has %d head rows, want 0: the take-over replayed what the durable never delivered", deliveryRepo, number, rows)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestATakeOverOfADurableWhoseFloorLiesPastTheStreamsEndStartsAtItsFirstMessage(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	key := seedHeadIssue(t, ctx, pool, 63)
	srv, uri := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{uri}, testnatsstream.Settings{})
	connect := func(options ...envoybustest.ConnectOption) *envoybustest.Client {
		client, err := envoybustest.Connect([]string{uri}, options...)
		if err != nil {
			t.Fatalf("connect NATS: %v", err)
		}
		t.Cleanup(client.Close)
		return client
	}
	publisher := connect(envoybustest.WithPromptReconnect())

	const before = 20
	for i := range before {
		publishGitHubEnvelope(t, publisher, fmt.Sprintf("notifications.github.acme.widgets.pr.%d.comment", 6300+i), `{"kind":"comment"}`)
	}
	stopFirst := runIntake(t, newIntake(tuningFor(t), connect(), pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	first := awaitPushBound(t, publisher, "", "the first intake never bound its durable")
	if first.Config.OptStartSeq != before+1 {
		t.Fatalf("the first intake created the durable at %d, want %d", first.Config.OptStartSeq, before+1)
	}
	stopFirst()

	srv.CutStream(t, testnatsstream.NotificationsStream, func(int64) int64 { return 0 })
	testwait.Eventually(t, "the publisher to reconnect", publisher.Connected)
	var stored uint64
	testwait.Until(t, "the stream to answer a state read after the cut and the restart", func() (string, bool) {
		stream, err := publisher.JS().StreamInfo(testnatsstream.NotificationsStream)
		if err == nil {
			stored = stream.State.LastSeq
		}
		return fmt.Sprint(err), err == nil
	})
	if stored != 0 {
		t.Fatalf("the stream's last sequence after the whole block was cut is %d, want 0", stored)
	}
	const firstAfter, secondAfter = 6321, 6322
	publishPullRequestEnvelope(t, publisher, "acme", "widgets", firstAfter, openedForKey(firstAfter, key, "6321632163216321632163216321632163216321"))
	publishPullRequestEnvelope(t, publisher, "acme", "widgets", secondAfter, openedForKey(secondAfter, key, "6322632263226322632263226322632263226322"))
	cut, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("read the durable after the cut: %v", err)
	}
	if cut.AckFloor.Stream <= 2 {
		t.Fatalf("control: after the cut the server reports the durable's ack floor as %d, want it above the stream's last sequence 2: the durable this case is for is the one nats-server v2.15.1 leaves at its floor of %d", cut.AckFloor.Stream, before)
	}

	startIntake(t, newIntake(tuningFor(t), connect(), pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	taken := awaitPushBound(t, publisher, first.Config.DeliverSubject, "the second intake never took the durable over")
	for _, number := range []int{firstAfter, secondAfter} {
		waitFor(t, func() bool { return headRows(t, ctx, pool, number) == 1 }, func() string {
			return fmt.Sprintf("%s#%d, opened after the cut, has %d head rows after the take-over created the durable at %d, want 1",
				deliveryRepo, number, headRows(t, ctx, pool, number), taken.Config.OptStartSeq)
		})
	}
	if taken.Config.OptStartSeq != 1 {
		t.Fatalf("the take-over created the durable at %d, want 1, the first message the stream holds", taken.Config.OptStartSeq)
	}
	said := false
	for _, record := range logs() {
		if record["level"] == "ERROR" && record["name"] == consumernames.DispatchDeliveryDurable && record["created_at"] == float64(1) {
			said = true
		}
	}
	if !said {
		t.Fatalf("the take-over said nothing at ERROR of the start it moved back from past the stream's end: %v", logs())
	}
}
