package delivery

import (
	"fmt"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// A take-over's start, row by row, with no server: each row is a durable as ConsumerInfo reports
// it, or the start a hold's token recorded for a durable that does not exist (0 for none), the
// stream's ends, and the stream sequence the take-over creates the durable at (takeOverStart for
// the first, createStart for the second, which say why each row starts where it does). The two
// tests after it take the durable over on a server, through the take-over's one read of the
// stream's ends (readStreamEnds).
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
			// The generation-1 events durable at DeliverAll, created once the stream's first 49
			// messages had aged out, which no process bound: the server reports the sequence
			// before its start as delivered and acked, and its own counts are 0.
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
			// The jobs durable as main and the build before holds create it when it is absent: at
			// DeliverNew, with no start of its own, created when the stream's last message was 41,
			// and never delivered a message. The job events stored since its create are its own.
			name: "a DeliverNew durable with no start of its own that was never delivered a message starts after its floor",
			deployed: &natsgo.ConsumerInfo{
				Config:   natsgo.ConsumerConfig{DeliverPolicy: natsgo.DeliverNewPolicy},
				AckFloor: natsgo.SequenceInfo{Stream: 41}, Delivered: natsgo.SequenceInfo{Stream: 41},
			},
			ends: streamEnds{first: 1, last: 100},
			want: startPlan{start: 42},
		},
		{
			// nats-server v2.15.1's fresh durable: delivered and acked up to the sequence before
			// its start, its own counts 0.
			name: "a durable created at start 42 that was never delivered a message starts at 42",
			deployed: &natsgo.ConsumerInfo{
				Config:   natsgo.ConsumerConfig{OptStartSeq: 42},
				AckFloor: natsgo.SequenceInfo{Stream: 41}, Delivered: natsgo.SequenceInfo{Stream: 41},
			},
			ends: streamEnds{first: 1, last: 100},
			want: startPlan{start: 42},
		},
		{
			// nats-server v2.10.29's fresh durable: both ack floors 0, delivered the sequence
			// before its start.
			name: "a durable that reports no ack floor and was delivered up to the sequence before its start 42 starts at 42",
			deployed: &natsgo.ConsumerInfo{
				Config:    natsgo.ConsumerConfig{OptStartSeq: 42},
				Delivered: natsgo.SequenceInfo{Stream: 41},
			},
			ends: streamEnds{first: 1, last: 100},
			want: startPlan{start: 42},
		},
		{
			// A durable this build created on a stream that was empty at the first bind: what the
			// stream stored since is its own.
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
			// A one-copy stream that lost data: the server reports the floor at the stream's last
			// sequence, below the durable's start, and the messages it stores next are the durable's.
			name: "a durable whose stream lost data starts right after the floor it reports, below its start",
			deployed: &natsgo.ConsumerInfo{
				Config:   natsgo.ConsumerConfig{OptStartSeq: 42},
				AckFloor: natsgo.SequenceInfo{Stream: 20, Consumer: 5}, Delivered: natsgo.SequenceInfo{Stream: 20, Consumer: 5},
			},
			ends: streamEnds{first: 1, last: 20},
			want: startPlan{start: 21},
		},
		{
			// A one-copy stream that lost every message, with a durable that had delivered nothing:
			// nats-server v2.15.1 leaves it at the floor it had before the loss, past the stream's
			// end, where the stream stores its next messages at 1 and 2.
			name: "a durable whose floor lies past the stream's end starts at the first message the stream holds",
			deployed: &natsgo.ConsumerInfo{
				Config:   natsgo.ConsumerConfig{OptStartSeq: 21},
				AckFloor: natsgo.SequenceInfo{Stream: 20}, Delivered: natsgo.SequenceInfo{Stream: 20},
			},
			ends: streamEnds{first: 1, last: 2},
			want: startPlan{start: 1, pastEnd: 21},
		},
		{
			// A durable lost while its intake read its floor at 500 (check), on a stream created
			// again since, which now holds 20 messages.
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

// A take-over of a durable that records no start of its own and was never delivered a message --
// the generation-1 events durable at DeliverAll that no process bound -- starts after the stream's
// last message, as the take-over read it (readStreamEnds). The stream's first message has aged out
// (a purge) before the durable is created, so the server reports the durable as delivered and
// acknowledged up to the sequence before the stream's first, not 0, and only its own counts say it
// was delivered nothing. The two envelopes the stream holds, one published before the durable was
// created and one after, get no head row, and one published after the take-over does. The table
// above passes the stream's ends itself; this test fails when the take-over reads them wrong.
func TestATakeOverOfADurableThatDeliveredNothingStartsAfterTheStreamsLastMessage(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	key := seedHeadIssue(t, ctx, pool, 62)
	natsClient := intakeTestClient(t)

	const agedOut, beforeCreate, afterCreate, afterTakeOver = 6200, 6201, 6202, 6203
	purged := publishPullRequestEnvelope(t, natsClient, "acme", "widgets", agedOut, openedForKey(agedOut, key, "6200620062006200620062006200620062006200"))
	if err := natsClient.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: purged + 1}); err != nil {
		t.Fatalf("purge the stream's first message: %v", err)
	}
	first := publishPullRequestEnvelope(t, natsClient, "acme", "widgets", beforeCreate, openedForKey(beforeCreate, key, "6201620162016201620162016201620162016201"))
	old, err := natsClient.JS().AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable:        bus.DispatchDeliveryDurable,
		DeliverSubject: natsgo.NewInbox(),
		FilterSubject:  githubIntakeSubject,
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

// A take-over of a durable whose floor lies past the stream's end creates it at the first message
// the stream holds, and says so at ERROR. The intake creates the durable at 21 on a one-copy stream
// of 20 messages and stops, the durable having delivered nothing. The stream's whole first message
// block is then cut (testnats CutStream), so the restarted server holds no message and, by
// nats-server v2.15.1's reconcile, leaves the durable at its floor of 20, past the stream's end. Two
// pull requests are opened after the cut, at 1 and 2. A second intake takes the durable over at 1,
// so both get their head rows; created at its floor plus one, 21, it would deliver nothing until the
// stream passed 20. The publisher, the client the row reads the stream through once the server is
// back, redials at once after the cut (bus.WithPromptReconnect), where a bus client otherwise waits
// a second (ReconnectWait).
func TestATakeOverOfADurableWhoseFloorLiesPastTheStreamsEndStartsAtItsFirstMessage(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	key := seedHeadIssue(t, ctx, pool, 63)
	srv, uri := testnats.Start(t)
	bustest.ProvisionStream(t, []string{uri}, testnatsstream.Settings{})
	connect := func(options ...bus.ConnectOption) *bus.Client {
		client, err := bus.Connect([]string{uri}, options...)
		if err != nil {
			t.Fatalf("connect NATS: %v", err)
		}
		t.Cleanup(client.Close)
		return client
	}
	publisher := connect(bus.WithPromptReconnect())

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

	srv.CutStream(t, bus.Stream, func(int64) int64 { return 0 })
	testwait.Eventually(t, "the publisher to reconnect", publisher.Connected)
	var stored uint64
	testwait.Until(t, "the stream to answer a state read after the cut and the restart", func() (string, bool) {
		stream, err := publisher.JS().StreamInfo(bus.Stream)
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
	cut, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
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
		if record["level"] == "ERROR" && record["name"] == bus.DispatchDeliveryDurable && record["created_at"] == float64(1) {
			said = true
		}
	}
	if !said {
		t.Fatalf("the take-over said nothing at ERROR of the start it moved back from past the stream's end: %v", logs())
	}
}

// The fresh take-over reads a consumer's floor by the fixed take-over's rule (bus.AckFloor,
// takeOverStart), row by row, with no server: each row is a current as the jetstream package's
// ConsumerInfo reports it, which consumernames reads, and the floor freshFloor reads of it. A
// replace with no start of its own starts at the sequence after that floor (consumernames'
// saveReplaceStart), and one the hold token gives a start below that sequence starts at the
// token's (replaceStart), so each row also holds a token one below that sequence, kept, and one
// at it, left to the floor. Read as the server reports it, the first row's floor of 0 would
// replace the current with a generation at the stream's first message and hand the new holder the
// whole retained stream.
func TestAFreshTakeOverReadsTheFloorByTheFixedTakeOversRule(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		current *jetstream.ConsumerInfo
		want    uint64
	}{
		{
			// nats-server v2.10.29's fresh consumer: both ack floors 0 until its first ack,
			// delivered the sequence before its start, nothing awaiting an ack.
			name: "a current created at 21 that reports no ack floor and was delivered up to 20 has acked up to 20",
			current: &jetstream.ConsumerInfo{
				Config:    jetstream.ConsumerConfig{OptStartSeq: 21},
				Delivered: jetstream.SequenceInfo{Stream: 20},
			},
			want: 20,
		},
		{
			name: "a current with nothing awaiting an ack has acked up to the last sequence it delivered, past the ack floor it reports",
			current: &jetstream.ConsumerInfo{
				Config:   jetstream.ConsumerConfig{OptStartSeq: 2},
				AckFloor: jetstream.SequenceInfo{Stream: 30, Consumer: 10}, Delivered: jetstream.SequenceInfo{Stream: 35, Consumer: 15},
			},
			want: 35,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if floor := freshFloor(row.current); floor != row.want {
				t.Errorf("the fresh take-over reads the current's floor as %d, want %d, the fixed take-over's", floor, row.want)
			}
			if start := replaceStart(row.want, row.current); start != row.want {
				t.Errorf("the hold token's start %d, below %d, the sequence after the floor, gives the replace the start %d, want the token's", row.want, row.want+1, start)
			}
			if start := replaceStart(row.want+1, row.current); start != 0 {
				t.Errorf("the hold token's start %d, the sequence after the floor, gives the replace the start %d, want 0, which starts it after the floor", row.want+1, start)
			}
		})
	}
}

// The fresh check records a current's floor by the fixed check's rule (check), row by row, with
// no server: each row is a current as nats.go's ConsumerInfo reports it, which checkFresh reads,
// and the last floor recordLastFloor writes of it (lastFloor): none for a current delivered
// nothing (deliveredNothing), which teaches nothing beyond the start it was created at, the start
// the record saves, and otherwise the floor rule's (bus.AckFloor). Read as the server reports it,
// the first row's floor is 0, and a lost current's safe start (consumernames' lastFloorStart)
// would then be 1, the stream's first message.
func TestAFreshCheckRecordsTheFloorRulesFloorAndNoneForACurrentDeliveredNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		current  *natsgo.ConsumerInfo
		want     uint64
		recorded bool
	}{
		{
			// nats-server v2.10.29's fresh consumer: both ack floors 0 until its first ack.
			name: "a current created at 21 that reports no ack floor and was delivered nothing records no floor",
			current: &natsgo.ConsumerInfo{
				Config:    natsgo.ConsumerConfig{OptStartSeq: 21},
				Delivered: natsgo.SequenceInfo{Stream: 20},
			},
		},
		{
			// nats-server v2.15.1's fresh consumer: delivered and acked up to the sequence before
			// its start, its own counts 0.
			name: "a current created at 21 that reports the floor 20 and was delivered nothing records no floor",
			current: &natsgo.ConsumerInfo{
				Config:   natsgo.ConsumerConfig{OptStartSeq: 21},
				AckFloor: natsgo.SequenceInfo{Stream: 20}, Delivered: natsgo.SequenceInfo{Stream: 20},
			},
		},
		{
			// nats-server v2.10.29's consumer before its first ack.
			name: "a current created at 21 that reports no ack floor and holds its first two deliveries unacked records 20",
			current: &natsgo.ConsumerInfo{
				Config:    natsgo.ConsumerConfig{OptStartSeq: 21},
				Delivered: natsgo.SequenceInfo{Stream: 22, Consumer: 2}, NumAckPending: 2,
			},
			want: 20, recorded: true,
		},
		{
			name: "a current with nothing awaiting an ack records the last sequence it delivered, past the ack floor it reports",
			current: &natsgo.ConsumerInfo{
				Config:   natsgo.ConsumerConfig{OptStartSeq: 2},
				AckFloor: natsgo.SequenceInfo{Stream: 30, Consumer: 10}, Delivered: natsgo.SequenceInfo{Stream: 35, Consumer: 15},
			},
			want: 35, recorded: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			floor, recorded := lastFloor(row.current)
			switch {
			case !row.recorded && recorded:
				t.Errorf("the check records the last floor %d, want none: the start the record saves stands", floor)
			case row.recorded && (!recorded || floor != row.want):
				t.Errorf("the check records the last floor %d (recorded %t), want %d, the fixed check's", floor, recorded, row.want)
			}
		})
	}
}
