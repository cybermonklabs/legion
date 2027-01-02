package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestATakeOverStartsAtTheFloorRuleOrTheTip(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		deployed *jetstream.ConsumerInfo
		recorded uint64
		last     uint64
		want     startPlan
	}{
		{
			name: "a durable with no start of its own whose own counts are 0, created after the stream's first messages aged out, starts after the stream's last",
			deployed: &jetstream.ConsumerInfo{
				AckFloor: jetstream.SequenceInfo{Stream: 49}, Delivered: jetstream.SequenceInfo{Stream: 49},
			},
			last: 100,
			want: startPlan{start: 101, handed: 100},
		},
		{
			name:     "a durable with no start of its own whose own counts are 0, on an empty stream, starts at 1",
			deployed: &jetstream.ConsumerInfo{},
			want:     startPlan{start: 1},
		},
		{
			name: "a DeliverNew durable with no start of its own that was never delivered a message starts after its floor",
			deployed: &jetstream.ConsumerInfo{
				Config:   jetstream.ConsumerConfig{DeliverPolicy: jetstream.DeliverNewPolicy},
				AckFloor: jetstream.SequenceInfo{Stream: 41}, Delivered: jetstream.SequenceInfo{Stream: 41},
			},
			last: 100,
			want: startPlan{start: 42, handed: 41},
		},
		{
			name: "a durable created at start 42 that was never delivered a message starts at 42",
			deployed: &jetstream.ConsumerInfo{
				Config:   jetstream.ConsumerConfig{OptStartSeq: 42},
				AckFloor: jetstream.SequenceInfo{Stream: 41}, Delivered: jetstream.SequenceInfo{Stream: 41},
			},
			last: 100,
			want: startPlan{start: 42, handed: 41},
		},
		{
			name: "a durable that reports no ack floor and was delivered up to the sequence before its start 42 starts at 42",
			deployed: &jetstream.ConsumerInfo{
				Config:    jetstream.ConsumerConfig{OptStartSeq: 42},
				Delivered: jetstream.SequenceInfo{Stream: 41},
			},
			last: 100,
			want: startPlan{start: 42, handed: 41},
		},
		{
			name:     "a durable created at start 1 that was never delivered a message starts at 1",
			deployed: &jetstream.ConsumerInfo{Config: jetstream.ConsumerConfig{OptStartSeq: 1}},
			last:     12,
			want:     startPlan{start: 1},
		},
		{
			name: "a durable with no start of its own that was delivered messages it did not acknowledge starts at the first of them",
			deployed: &jetstream.ConsumerInfo{
				Delivered: jetstream.SequenceInfo{Stream: 3, Consumer: 3}, NumAckPending: 3,
			},
			last: 12,
			want: startPlan{start: 1, handed: 3},
		},
		{
			name: "a durable with an ack floor and messages awaiting an ack starts right after the floor",
			deployed: &jetstream.ConsumerInfo{
				Config:   jetstream.ConsumerConfig{OptStartSeq: 2},
				AckFloor: jetstream.SequenceInfo{Stream: 30, Consumer: 10}, Delivered: jetstream.SequenceInfo{Stream: 33, Consumer: 13},
				NumAckPending: 3,
			},
			last: 100,
			want: startPlan{start: 31, handed: 33},
		},
		{
			name: "a durable whose stream lost data starts right after the floor it reports, below its start",
			deployed: &jetstream.ConsumerInfo{
				Config:   jetstream.ConsumerConfig{OptStartSeq: 42},
				AckFloor: jetstream.SequenceInfo{Stream: 20, Consumer: 5}, Delivered: jetstream.SequenceInfo{Stream: 20, Consumer: 5},
			},
			last: 20,
			want: startPlan{start: 21, handed: 20},
		},
		{
			name:     "a durable whose answer shows its start and no delivery yet, neither in its delivered count nor in its floor, starts at its start",
			deployed: &jetstream.ConsumerInfo{Config: jetstream.ConsumerConfig{OptStartSeq: 42}},
			last:     100,
			want:     startPlan{start: 42, handed: 41},
		},
		{
			name: "a durable with more messages handed out past its open one than the window holds is kept",
			deployed: &jetstream.ConsumerInfo{
				Config:   jetstream.ConsumerConfig{OptStartSeq: 2},
				AckFloor: jetstream.SequenceInfo{Stream: 30, Consumer: 10}, Delivered: jetstream.SequenceInfo{Stream: 31 + intakeMaxAckPending, Consumer: 16},
				NumAckPending: 1,
			},
			last: 100,
			want: startPlan{start: 31, handed: 31 + intakeMaxAckPending, keep: true},
		},
		{
			name: "a durable that stands with a start after the recorded one, whose delete never landed, starts at the recorded one",
			deployed: &jetstream.ConsumerInfo{
				Config:   jetstream.ConsumerConfig{OptStartSeq: 42},
				AckFloor: jetstream.SequenceInfo{Stream: 60, Consumer: 19}, Delivered: jetstream.SequenceInfo{Stream: 60, Consumer: 19},
			},
			recorded: 1,
			last:     100,
			want:     startPlan{start: 1},
		},
		{
			name: "a durable that stands with the recorded start as its own starts right after its floor",
			deployed: &jetstream.ConsumerInfo{
				Config:   jetstream.ConsumerConfig{OptStartSeq: 42},
				AckFloor: jetstream.SequenceInfo{Stream: 60, Consumer: 19}, Delivered: jetstream.SequenceInfo{Stream: 60, Consumer: 19},
			},
			recorded: 42,
			last:     100,
			want:     startPlan{start: 61, handed: 60},
		},
		{
			name:     "a recorded start is kept",
			recorded: 7,
			last:     20,
			want:     startPlan{start: 7, handed: 6},
		},
		{
			name: "a durable that does not exist, with no recorded start, is created after the stream's last message",
			last: 20,
			want: startPlan{start: 21, handed: 20},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var got startPlan
			if row.deployed != nil {
				got = takeOverStart(row.deployed, row.recorded, row.last)
				created := takeOverConfig(row.deployed, deliveryConsumerConfig(tuningFor(t)), got.start)
				if created.DeliverPolicy != jetstream.DeliverByStartSequencePolicy || created.OptStartSeq != got.start {
					t.Fatalf("the take-over creates the durable with deliver policy %v at start %d, want an explicit start at %d",
						created.DeliverPolicy, created.OptStartSeq, got.start)
				}
			} else {
				got = createStart(row.recorded, row.last)
			}
			if got != row.want {
				t.Fatalf("the take-over plans %+v, want %+v", got, row.want)
			}
		})
	}
}

// TestATakeOverDoesNotReplayBelowTheOldFloorAfterStreamReplacement reads the durable's stale
// answer from before its stream was replaced, with an ack floor inside the new stream: the take-over
// starts after that floor, so the push below it is not handed over again.
func TestATakeOverDoesNotReplayBelowTheOldFloorAfterStreamReplacement(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	publisher := intakeTestClient(t, bus.WithStreamSubjectsRefresh(time.Hour))
	publish := func(branch string) {
		t.Helper()
		if _, err := publisher.PublishAckWithin(testwait.Context(t), pushEnvelope(t, "acme", "widgets", "refs/heads/"+branch)); err != nil {
			t.Fatalf("publish a push of %s: %v", branch, err)
		}
	}
	const below = "below-the-floor"
	publish(below)
	for range 11 {
		publish("main")
	}
	stream := testwait.Until(t, "the replacement stream to hold sequences 1 through 12", func() (*natsgo.StreamInfo, bool) {
		info, err := publisher.JS().StreamInfo(bus.Stream)
		return info, err == nil && info.State.FirstSeq == 1 && info.State.LastSeq == 12
	})

	tuning := tuningFor(t)
	wanted := startingAt(deliveryConsumerConfig(tuning), 1)
	stale := struct {
		jetstream.ConsumerInfo
		Type string `json:"type"`
	}{
		ConsumerInfo: jetstream.ConsumerInfo{
			Stream: bus.Stream, Name: wanted.Durable, Created: stream.Created.Add(-time.Minute), Config: wanted,
			AckFloor: jetstream.SequenceInfo{Stream: 2, Consumer: 2}, Delivered: jetstream.SequenceInfo{Stream: 2, Consumer: 2},
		},
		Type: "io.nats.jetstream.api.v1.consumer_info_response",
	}
	answer, err := json.Marshal(stale)
	if err != nil {
		t.Fatal(err)
	}
	url := testnats.URL(t)
	relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+wanted.Durable)
	responder := testnats.Connect(t, url)
	t.Cleanup(responder.Close)
	subject := responder.NewInbox()
	testnats.RespondOn(t, responder, subject, string(answer))
	relay.Misdirect(0, 1, subject)
	reader := reconnectTestClient(t, relay.URL(), bus.WithStreamSubjectsRefresh(time.Hour))
	pushes := &recordingPushes{}
	in := &Intake{pool: pool, events: events.NewBroker(), settings: loadedSettingsCache(t, ctx, pool), attributor: NewAttributor(), pushes: pushes}
	handled := make(chan uint64, 13)
	in.heldDurable = newHeldDurable(tuning, reader, deliveryTestLeases(t, pool), deliveryConsumerConfig,
		func(*natsgo.Msg) (string, *contracts.Envelope, bool) {
			return "one key, so each message is handled in turn", nil, true
		},
		func(delivery *intakeDelivery, message intakeMessage) {
			in.deliver(delivery, message)
			if meta, err := message.msg.Metadata(); err == nil {
				handled <- meta.Sequence.Stream
			}
		})
	durable := &in.heldDurable
	t.Cleanup(func() {
		stopping, cancel := context.WithTimeout(context.Background(), intakeStopBudget)
		defer cancel()
		durable.stop(stopping)
	})
	if durable.takeHold(ctx); !durable.holds() {
		t.Fatal("control: the intake did not take its hold")
	}
	durable.takeOver(ctx)
	created, err := publisher.JS().ConsumerInfo(bus.Stream, wanted.Durable)
	if err != nil {
		t.Fatalf("read the new durable: %v", err)
	}
	if relay.Sent() == 0 {
		t.Fatal("control: no consumer read reached the relay with the stale response")
	}
	if created.Config.OptStartSeq != 3 {
		t.Errorf("the replacement starts at %d, want 3, the stale ack floor plus one", created.Config.OptStartSeq)
	}
	awaitHandled := func(want uint64) {
		t.Helper()
		for {
			if got := testwait.Receive(t, "the next handled push", handled); got >= want {
				if got != want {
					t.Fatalf("handled sequence %d before %d", got, want)
				}
				return
			}
		}
	}
	branches := func() (handed []string) {
		for _, push := range pushes.recorded() {
			handed = append(handed, push.branch)
		}
		return handed
	}
	awaitHandled(12)
	if handed := branches(); slices.Contains(handed, below) || len(handed) != 10 {
		t.Errorf("the take-over handed over %q, want the ten pushes of main above the old floor", handed)
	}
	publish(below)
	awaitHandled(13)
	if handed := branches(); !slices.Contains(handed, below) {
		t.Fatalf("control: publishing another push of %s handed over %q, want it among them", below, handed)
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
		if record["level"] == "ERROR" && record["name"] == consumernames.DispatchDeliveryDurable && record["start_seq"] == float64(before+1) && record["created_at"] == float64(1) {
			said = true
		}
	}
	if !said {
		t.Fatalf("the take-over said nothing at ERROR of the start it moved back from past the stream's end: %v", logs())
	}
}

// If this test fails because it is brittle, delete it.
//
// A storage cut leaves the durable at its floor of 20, the stream's sequences begin again from 1
// and keep the stream's creation time, and the stream then loses its first new message, so the one
// read of the stream the take-over takes names 2 to 4. The test stores up to 30 right after the
// answer to that read. The durable that still exists says nothing of the messages the stream holds
// now: it delivered none while its floor lay past the stream's end. So the take-over starts at the
// first message that read named, 2, though the stream holds the sequence after the floor by the
// time it creates the durable, and hands each of 2 to 30.
// The test's stream is kept in one copy, so that one read shows that the stream lost what the
// durable was handed (INFRA-7368); for a stream kept in more copies the take-over asks again first.
//
// Fails at ce210272, where a start past the read's end makes the take-over read the stream's ends
// again for up to a second, and a later read that reaches the start keeps it: the test has stored
// up to 30 by then (26 publishes, while the reads come 50 ms after the first and then up to 200 ms
// apart), the stream's creation time shows nothing, so the durable is created at 21 and 2 to 20 are
// skipped. That failure rests on the publishes ending within the second.
func TestATakeOverOfADurableACutLeftPastTheEndOfItsOneReadOfTheStreamStartsAtTheFirstMessageThatReadNamesThoughTheStreamThenReachesTheFloor(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	key := seedHeadIssue(t, ctx, pool, 63)
	srv, uri := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{uri}, testnatsstream.Settings{})
	connect := func(server string, options ...bus.ConnectOption) *bus.Client {
		client, err := bus.Connect([]string{server}, options...)
		if err != nil {
			t.Fatalf("connect NATS: %v", err)
		}
		t.Cleanup(client.Close)
		return client
	}
	publisher := connect(uri, bus.WithPromptReconnect())

	const before = 20
	for i := range before {
		publishGitHubEnvelope(t, publisher, fmt.Sprintf("notifications.github.acme.widgets.pr.%d.comment", 6300+i), `{"kind":"comment"}`)
	}
	stopFirst := runIntake(t, newIntake(tuningFor(t), connect(uri), pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	first := awaitPushBound(t, publisher, "", "the first intake never bound its durable")
	if first.Config.OptStartSeq != before+1 {
		t.Fatalf("the first intake created the durable at %d, want %d", first.Config.OptStartSeq, before+1)
	}
	stopFirst()
	beforeTheCut, err := publisher.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream before the cut: %v", err)
	}

	srv.CutStream(t, bus.Stream, func(int64) int64 { return 0 })
	testwait.Eventually(t, "the publisher to reconnect", publisher.Connected)
	testwait.Until(t, "the stream to answer a state read after the cut and the restart", func() (string, bool) {
		_, err := publisher.JS().StreamInfo(bus.Stream)
		return fmt.Sprint(err), err == nil
	})
	const firstAfter, beforeTheRead, storedTo = 6331, 4, 30
	var stored []uint64
	publish := func() {
		number := firstAfter + len(stored)
		stored = append(stored, publishPullRequestEnvelope(t, publisher, "acme", "widgets", number, openedForKey(number, key, strings.Repeat(fmt.Sprint(number), 10))))
	}
	for range beforeTheRead {
		publish()
	}
	if stored[0] != 1 {
		t.Fatalf("control: the first message stored after the cut has sequence %d, want 1: the cut did not begin the stream's sequences again", stored[0])
	}
	if err := publisher.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: stored[1]}); err != nil {
		t.Fatalf("purge the stream's first message after the cut: %v", err)
	}
	stream, err := publisher.JS().StreamInfo(bus.Stream)
	if err != nil || stream.State.FirstSeq != stored[1] || stream.State.LastSeq != stored[beforeTheRead-1] {
		t.Fatalf("control: the stream after the purge reads %+v (%v), want it to hold %d to %d", stream, err, stored[1], stored[beforeTheRead-1])
	}
	push, err := bus.JetStreamRequest(testwait.Context(t), publisher, func(ctx context.Context, js jetstream.JetStream) (jetstream.PushConsumer, error) {
		return js.PushConsumer(ctx, bus.Stream, bus.DispatchDeliveryDurable)
	})
	if err != nil {
		t.Fatalf("read the durable after the cut: %v", err)
	}
	cut := push.CachedInfo()
	floor := bus.AckFloor(consumerPosition(cut))
	if floor+1 <= stream.State.LastSeq+1 || floor+1 > storedTo {
		t.Fatalf("control: after the cut and the restart the durable's floor is %d, want the sequence after it past the stream's next sequence %d and at most %d, the last the test stores",
			floor, stream.State.LastSeq+1, storedTo)
	}
	if !stream.Created.Equal(beforeTheCut.Created) || stream.Created.After(cut.Created) {
		t.Fatalf("control: the stream reads created at %s after the cut and %s before it, and the durable at %s; want the cut to keep the stream's creation time, before the durable's, so that it shows nothing",
			stream.Created, beforeTheCut.Created, cut.Created)
	}

	replies := testnats.StartReplyHold(t, uri)
	client := connect(replies.URL(), bus.WithStreamSubjectsRefresh(time.Hour))
	answered := replies.WatchReply("$JS.API.STREAM.INFO." + bus.Stream)
	startIntake(t, newIntake(tuningFor(t), client, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	testwait.Receive(t, "the answer to the take-over's read of the stream's ends", answered)
	for stored[len(stored)-1] < storedTo {
		publish()
	}
	taken := awaitPushBound(t, publisher, first.Config.DeliverSubject, "the second intake never took the durable over")
	if taken.Config.OptStartSeq != stored[1] {
		t.Fatalf("the take-over created the durable at %d, want %d, the first message its read of the stream named, not %d after the floor the stream held right after",
			taken.Config.OptStartSeq, stored[1], floor+1)
	}
	for i := 1; i < len(stored); i++ {
		number := firstAfter + i
		waitFor(t, func() bool { return headRows(t, ctx, pool, number) == 1 }, func() string {
			return fmt.Sprintf("%s#%d, stored after the cut, has %d head rows after the take-over created the durable at %d, want 1",
				deliveryRepo, number, headRows(t, ctx, pool, number), taken.Config.OptStartSeq)
		})
	}
	awaitAcknowledged(t, publisher)
	info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
	if err != nil || info.Delivered.Consumer != uint64(len(stored)-1) {
		t.Fatalf("the durable the take-over created made deliveries %+v (%v), want %d: one for each message from the first its read named", info, err, len(stored)-1)
	}
	said := false
	for _, record := range logs() {
		if record["level"] == "ERROR" && record["name"] == bus.DispatchDeliveryDurable && record["start_seq"] == float64(floor+1) && record["created_at"] == float64(stored[1]) {
			said = true
		}
	}
	if !said {
		t.Fatalf("the take-over said nothing at ERROR of the start it moved to the first message its read named: %v", logs())
	}
}

// If this test fails because it is brittle, delete it.
//
// A take-over that creates a durable that is gone, at a start its hold recorded past the end of the
// one read of the stream it takes, creates it at the first message that read names, though the
// stream holds the recorded start right after: here the hold recorded 21, the read names a stream
// that holds 2 to 4, and the test stores up to 30 right after the answer to that read. With the
// durable gone, the stream that read names may be one created again, whose messages no durable
// delivered, so the take-over hands each of 2 to 30.
// The test's stream is kept in one copy, so that one read shows that the stream lost what was
// handed (INFRA-7368); for a stream kept in more copies the take-over asks again first.
//
// Fails at ce210272, where a start past the read's end makes the take-over read the stream's ends
// again for up to a second, and a later read that reaches the start keeps it: the test has stored
// up to 30 by then (26 publishes, while the reads come 50 ms after the first and then up to 200 ms
// apart), so the durable is created at 21 and 2 to 20 are skipped. That failure rests on the
// publishes ending within the second.
func TestATakeOverOfADurableThatIsGoneWhoseRecordedStartLayPastItsOneReadOfTheStreamStartsAtTheFirstMessageThatReadNames(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	key := seedHeadIssue(t, ctx, pool, 65)
	publisher := intakeTestClient(t)

	const firstNumber, beforeTheRead, recordedPastTheFirst, storedPastTheRecorded = 6500, 4, 20, 9
	var stored []uint64
	publish := func() {
		number := firstNumber + len(stored)
		stored = append(stored, publishPullRequestEnvelope(t, publisher, "acme", "widgets", number, openedForKey(number, key, strings.Repeat(fmt.Sprint(number), 10))))
	}
	for range beforeTheRead {
		publish()
	}
	if err := publisher.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: stored[1]}); err != nil {
		t.Fatalf("purge the stream's first message: %v", err)
	}
	recorded := stored[0] + recordedPastTheFirst
	stream, err := publisher.JS().StreamInfo(bus.Stream)
	if err != nil || stream.State.FirstSeq != stored[1] || stream.State.LastSeq != stored[beforeTheRead-1] || recorded <= stream.State.LastSeq+1 {
		t.Fatalf("control: the stream after the purge reads %+v (%v), want it to hold %d to %d, below the recorded start %d",
			stream, err, stored[1], stored[beforeTheRead-1], recorded)
	}
	if _, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable); !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("control: the read of the durable before the take-over answers %v, want %v: this case is a durable that is gone", err, natsgo.ErrConsumerNotFound)
	}
	if _, err := pool.Exec(ctx, `insert into duty_holds (name, holder, token, expires_at) values ($1, gen_random_uuid(), $2, now())`,
		intakeHoldName(bus.DispatchDeliveryDurable), intakeHoldToken{start: recorded}.String()); err != nil {
		t.Fatalf("record start %d in a lapsed hold of another process: %v", recorded, err)
	}

	replies := testnats.StartReplyHold(t, testnats.URL(t))
	client := reconnectTestClient(t, replies.URL(), bus.WithStreamSubjectsRefresh(time.Hour))
	answered := replies.WatchReply("$JS.API.STREAM.INFO." + bus.Stream)
	startIntake(t, newIntake(tuningFor(t), client, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	testwait.Receive(t, "the answer to the take-over's read of the stream's ends", answered)
	for stored[len(stored)-1] < recorded+storedPastTheRecorded {
		publish()
	}
	taken := awaitPushBound(t, publisher, "", "the intake never created the durable that was gone")
	if taken.Config.OptStartSeq != stored[1] {
		t.Fatalf("the take-over created the durable at %d, want %d, the first message its read of the stream named, not the recorded start %d the stream held right after",
			taken.Config.OptStartSeq, stored[1], recorded)
	}
	for i := 1; i < len(stored); i++ {
		number := firstNumber + i
		waitFor(t, func() bool { return headRows(t, ctx, pool, number) == 1 }, func() string {
			return fmt.Sprintf("%s#%d has %d head rows after the take-over created the durable at %d, want 1",
				deliveryRepo, number, headRows(t, ctx, pool, number), taken.Config.OptStartSeq)
		})
	}
	awaitAcknowledged(t, publisher)
	info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
	if err != nil || info.Delivered.Consumer != uint64(len(stored)-1) {
		t.Fatalf("the durable the take-over created made deliveries %+v (%v), want %d: one for each message from the first its read named", info, err, len(stored)-1)
	}
	said := false
	for _, record := range logs() {
		if record["level"] == "ERROR" && record["name"] == bus.DispatchDeliveryDurable && record["start_seq"] == float64(recorded) && record["created_at"] == float64(stored[1]) {
			said = true
		}
	}
	if !said {
		t.Fatalf("the take-over said nothing at ERROR of the recorded start it moved to the first message its read named: %v", logs())
	}
}

// A start recorded for a durable that is gone stays where it was recorded when the stream holds it
// or holds nothing past it. A start past the stream's end moves to the stream's first message only
// where the stream lost what was handed: a stream kept in one copy shows that at the first read.
// A stream kept in more copies may have answered with an old end, so the take-over changes nothing
// and asks again (INFRA-7368).
func TestAStartRecordedBelowTheStreamsFirstMessageOrAtItsNextOneStaysAndOnlyOneTheStreamLostMoves(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                  string
		recorded, first, last uint64
		copies                int
		start                 uint64
		wentBack, old         bool
	}{
		{
			name:     "a start recorded below the first message the stream holds stays where it was recorded",
			recorded: 3, first: 10, last: 20, copies: 1,
			start: 3,
		},
		{
			name:     "a start recorded at the sequence after the stream's last message stays, and is not past the end",
			recorded: 21, first: 10, last: 20, copies: 1,
			start: 21,
		},
		{
			name:     "a start recorded past the end of a one-copy stream that no longer holds sequence 1 moves to the stream's first message",
			recorded: 30, first: 10, last: 20, copies: 1,
			start: 10, wentBack: true,
		},
		{
			name:     "a start recorded past the end of a one-copy stream that holds sequence 1 moves to the stream's first message",
			recorded: 30, first: 1, last: 20, copies: 1,
			start: 1, wentBack: true,
		},
		{
			name:     "a start recorded past the end of a stream kept in three copies changes nothing on the first read",
			recorded: 30, first: 10, last: 20, copies: 3,
			old: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			plan := createStart(row.recorded, row.last)
			var ends oldEnd
			stream := bus.NotificationStreamState{FirstSeq: row.first, LastSeq: row.last, Epoch: 7, Now: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC), Replicas: row.copies}
			start, wentBack, err := ends.StartAt(context.Background(), bus.StreamPlace{Start: plan.start, Handed: plan.handed}, stream,
				func(context.Context, uint64) (time.Time, error) {
					t.Fatal("the first read of the stream asked when a message was stored")
					return time.Time{}, nil
				})
			if row.old {
				if !errors.Is(err, bus.ErrOldStreamEnd) {
					t.Fatalf("a start recorded at %d on a stream of %d copies that holds %d to %d is answered %d (went back %t, %v), want %v",
						row.recorded, row.copies, row.first, row.last, start, wentBack, err, bus.ErrOldStreamEnd)
				}
				return
			}
			if err != nil || start != row.start || wentBack != row.wentBack {
				t.Fatalf("a start recorded at %d on a stream of %d copies that holds %d to %d is answered %d (went back %t, %v), want %d (went back %t)",
					row.recorded, row.copies, row.first, row.last, start, wentBack, err, row.start, row.wentBack)
			}
		})
	}
}

// gitHubReadingPushes stands for the architecture importer, which reads from GitHub the sources of
// each branch it is handed: each hand-off is recorded, and the start it answers reads GitHub once,
// the installation of the push's repository, as the import does.
type gitHubReadingPushes struct {
	recordingPushes
	github *githubapp.Client
}

func (p *gitHubReadingPushes) Pushed(ctx context.Context, tx pgx.Tx, repo, branch string) (func(), error) {
	recorded, err := p.recordingPushes.Pushed(ctx, tx, repo, branch)
	if err != nil {
		return nil, err
	}
	return func() {
		owner, name, _ := strings.Cut(repo, "/")
		_, _ = p.github.Installation(ctx, owner, name)
		recorded()
	}, nil
}

// A take-over of a durable whose floor lies past the end of the one read of the stream it takes, as
// a read that trails what the stream holds shows a floor: here the durable was created at a start
// past the stream's end and delivered nothing. The test's stream is kept in one copy, so that one
// read shows that the stream lost what the durable was handed (INFRA-7368). The take-over reads the
// stream's ends once and starts at the first message that read names: it hands again each message
// the stream holds, then what is stored after, says so at ERROR, and counts the start at the first
// message.
//
// The messages are pushes of a branch, and an intake handed each push but one to the importer
// before the take-over, which claims its delivery. The replay hands none of those over again, so it
// makes no GitHub call for them. The one push no intake handed over before is handed over once, and
// its hand-off reads GitHub once, as the importer does: the counts of hand-offs and of GitHub
// requests can see a call.
//
// Fails where the take-over reads the stream's ends a second time before it creates the durable:
// the watcher counts two reads, not one. Fails where the intake hands a push over without reading
// whether its delivery was handed over before (eventApply.push without its effectPushHandOff
// check): the first assertion to fail is the list of hand-offs, each push handed over again, and
// the replay also reads GitHub for each. Fails where a start past the end moves to the tip, after
// the stream's last message: the take-over creates the durable there and hands nothing again.
func TestATakeOverWhoseFloorLiesPastTheOneReadOfTheStreamReplaysFromTheFirstMessageAndHandsNoAppliedPushOverAgain(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	client := intakeTestClient(t, bus.WithStreamSubjectsRefresh(time.Hour))
	tuning := tuningFor(t)
	registry := metrics.New()
	WithMetrics(registry)(tuning)

	const held, purged, notHandedOver = 12, 4, 6
	handedBefore := &recordingPushes{}
	earlier := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), pushes: handedBefore, heldDurable: heldDurable{tuning: tuning}}
	var stored []uint64
	for i := range held {
		push := pushEnvelope(t, "acme", "widgets", "refs/heads/main")
		if i == notHandedOver {
			push = pushEnvelope(t, "acme", "widgets", "refs/heads/release")
		} else if _, err := earlier.route(ctx, nil, &push); err != nil {
			t.Fatalf("hand push %d over before the take-over: %v", i, err)
		}
		published, err := client.PublishAckWithin(testwait.Context(t), push)
		if err != nil {
			t.Fatalf("publish push %d: %v", i, err)
		}
		stored = append(stored, published.Sequence)
	}
	if handed := len(handedBefore.recorded()); handed != held-1 {
		t.Fatalf("control: the intake before the take-over handed %d pushes over, want %d, each push but one", handed, held-1)
	}
	if err := client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: stored[purged]}); err != nil {
		t.Fatalf("purge the stream's first messages: %v", err)
	}
	last := stored[held-1]
	future := startingAt(deliveryConsumerConfig(tuning), last+5)
	old, err := addDurable(testwait.Context(t), client, future)
	if err != nil {
		t.Fatalf("create the durable at a start past the stream's end: %v", err)
	}
	floor := bus.AckFloor(consumerPosition(old))
	if old.Config.OptStartSeq != future.OptStartSeq || old.PushBound || floor+1 <= last+1 {
		t.Fatalf("control: the server keeps the durable at start %d (bound %t) with floor %d, want the start %d it was created at, unbound, past the stream's next sequence %d",
			old.Config.OptStartSeq, old.PushBound, floor, future.OptStartSeq, last+1)
	}
	first := stored[purged]

	var asked atomic.Int64
	gitHub := newAppClient(t, githubtest.Spec{Record: func(*http.Request) { asked.Add(1) }, Handle: newFakeGitHub(t).mux.ServeHTTP})
	importer := &gitHubReadingPushes{github: gitHub}
	in := &Intake{pool: pool, github: gitHub, events: events.NewBroker(), settings: loadedSettingsCache(t, ctx, pool), attributor: NewAttributor(), pushes: importer}
	handed := make(chan uint64, 2*held)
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
	if durable.takeHold(ctx); !durable.holds() {
		t.Fatal("control: the durable did not take its hold, though the test's database is its own")
	}
	if calls := asked.Load(); calls != 0 {
		t.Fatalf("control: %d GitHub requests before the take-over, want none", calls)
	}
	reads := streamStateReads(t, client.Connection())
	durable.takeOver(ctx)
	if durable.subject == "" {
		t.Fatalf("the take-over bound nothing: %v", logs())
	}
	if n := reads(); n != 1 {
		t.Fatalf("the take-over read the stream's ends %d times, want once", n)
	}
	created, err := client.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("read the durable the take-over created: %v", err)
	}
	if created.Config.OptStartSeq != first {
		t.Fatalf("the take-over created the durable at %d, want %d, the first message its read named (floor %d, the stream's last message %d)",
			created.Config.OptStartSeq, first, floor, last)
	}

	after := publishPullRequestEnvelope(t, client, "acme", "widgets", 6700, map[string]string{"kind": "comment"})
	want := append(slices.Clone(stored[purged:]), after)
	var got []uint64
	for range want {
		got = append(got, testwait.Receive(t, "the durable the take-over created to hand the next message", handed))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the durable the take-over created handed stream sequences %v, want %v: again each message the stream held up to the floor, then the one stored after",
			got, want)
	}
	var info *natsgo.ConsumerInfo
	waitFor(t, func() bool {
		info, err = client.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && info.AckFloor.Stream >= after && info.NumAckPending == 0
	}, func() string {
		return fmt.Sprintf("the durable has not acknowledged through %d: %+v, %v", after, info, err)
	})
	if info.Delivered.Consumer != uint64(len(want)) {
		t.Fatalf("the durable made %d deliveries, want %d, one for each message it handed", info.Delivered.Consumer, len(want))
	}
	wantHandedOver := []recordedPush{{repo: "acme/widgets", branch: "release"}}
	if got := importer.recorded(); !slices.Equal(got, wantHandedOver) {
		t.Fatalf("the replay handed the importer %+v, want %+v: once the push no intake handed over before, and no push an intake handed over before",
			got, wantHandedOver)
	}
	if calls := asked.Load(); calls != int64(len(wantHandedOver)) {
		t.Fatalf("the replay made %d GitHub requests, want %d, the read of its one hand-off: a push handed over before reads nothing", calls, len(wantHandedOver))
	}
	appliedBefore := 0
	for _, record := range logs() {
		if record["msg"] == "dispatch delivery: a push's delivery was applied before" {
			appliedBefore++
		}
	}
	if replayed := len(stored[purged:]) - 1; appliedBefore != replayed {
		t.Fatalf("the replay logged %d pushes applied before, want %d, one for each push it handed again that an intake handed over before", appliedBefore, replayed)
	}
	said := false
	for _, record := range logs() {
		if record["level"] == "ERROR" && record["name"] == bus.DispatchDeliveryDurable &&
			record["start_seq"] == float64(floor+1) && record["created_at"] == float64(first) {
			said = true
		}
	}
	if !said {
		t.Fatalf("the take-over said nothing at ERROR of the start it moved to the first message: %v", logs())
	}
	if counted := registryValue(registry, "dispatch_delivery_start_past_end_total", `name="`+bus.DispatchDeliveryDurable+`"`, `moved_to="first"`); counted != "1" {
		t.Fatalf("dispatch_delivery_start_past_end_total for %s moved to the first message reads %q, want 1", bus.DispatchDeliveryDurable, counted)
	}
}

// A durable created at a start past the end of a stream that lost its first messages, which never
// delivered a message: no read of the stream reaches its start, and nothing shows that the messages
// the stream holds were handled. The take-over starts at the first message the stream holds, hands
// each message once, says so at ERROR, and counts the start it moved to the first message.
// The test's stream is kept in one copy, so the take-over's read shows that loss at once
// (INFRA-7368).
//
// Fails at e2d631e0, where a floor past the end of a stream that no longer holds sequence 1 moves
// to the tip whatever the server reports of the durable's last delivery: the take-over skips every
// message the stream holds and counts the start at the tip.
func TestATakeOverOfADurableThatNeverDeliveredWhoseFloorLiesPastTheEndOfAStreamThatLostItsFirstMessagesStartsAtItsFirstMessage(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	registry := metrics.New()
	WithMetrics(registry)(tuningFor(t))
	pool, ctx := deliveryTestPool(t)
	key := seedHeadIssue(t, ctx, pool, 64)
	natsClient := intakeTestClient(t)
	sha := func(number int) string { return strings.Repeat(fmt.Sprint(number), 10) }

	const firstNumber, published, purged = 6400, 25, 5
	var stored []uint64
	for i := range published {
		number := firstNumber + i
		stored = append(stored, publishPullRequestEnvelope(t, natsClient, "acme", "widgets", number, openedForKey(number, key, sha(number))))
	}
	if err := natsClient.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: stored[purged]}); err != nil {
		t.Fatalf("purge the stream's first messages: %v", err)
	}
	last := stored[published-1]
	stream, err := natsClient.JS().StreamInfo(bus.Stream)
	if err != nil || stream.State.FirstSeq != stored[purged] || stream.State.FirstSeq <= 1 || stream.State.LastSeq != last {
		t.Fatalf("control: the stream after the purge reads %+v (%v), want its first message at %d and its last at %d", stream, err, stored[purged], last)
	}
	future := startingAt(deliveryConsumerConfig(tuningFor(t)), last+5)
	old, err := addDurable(testwait.Context(t), natsClient, future)
	if err != nil {
		t.Fatalf("create the durable at a start past the stream's end: %v", err)
	}
	if floor := bus.AckFloor(consumerPosition(old)); old.Config.OptStartSeq != future.OptStartSeq || floor+1 <= last+1 {
		t.Fatalf("control: the server keeps the durable at start %d with floor %d, want the start %d it was created at, past the stream's next sequence %d",
			old.Config.OptStartSeq, floor, future.OptStartSeq, last+1)
	}

	var requests atomic.Int64
	gitHub := newAppClient(t, githubtest.Spec{Record: func(*http.Request) { requests.Add(1) }, Handle: newFakeGitHub(t).mux.ServeHTTP})
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), gitHub, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	taken := awaitPushBound(t, natsClient, old.Config.DeliverSubject, "the intake never took the durable over")
	if taken.Config.OptStartSeq != stored[purged] {
		t.Fatalf("the take-over created the durable at %d, want %d, the first message the stream holds", taken.Config.OptStartSeq, stored[purged])
	}
	for i := purged; i < published; i++ {
		number := firstNumber + i
		waitFor(t, func() bool { return headRows(t, ctx, pool, number) == 1 }, func() string {
			return fmt.Sprintf("%s#%d, which the stream held at the take-over, has %d head rows, want 1", deliveryRepo, number, headRows(t, ctx, pool, number))
		})
	}
	awaitAcknowledged(t, natsClient)
	if got := requests.Load(); got != 0 {
		t.Errorf("replaying the retained pull request events made %d GitHub requests, want zero", got)
	}
	info, err := natsClient.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
	if err != nil || info.Delivered.Consumer != published-purged {
		t.Fatalf("the durable the take-over created made deliveries %+v (%v), want %d: one for each message the stream held", info, err, published-purged)
	}
	said := false
	for _, record := range logs() {
		if record["level"] == "ERROR" && record["name"] == bus.DispatchDeliveryDurable && record["start_seq"] == float64(future.OptStartSeq) && record["created_at"] == float64(stored[purged]) {
			said = true
		}
	}
	if !said {
		t.Fatalf("the take-over said nothing at ERROR of the start it moved to the stream's first message: %v", logs())
	}
	if counted := registryValue(registry, "dispatch_delivery_start_past_end_total", `name="`+bus.DispatchDeliveryDurable+`"`, `moved_to="first"`); counted != "1" {
		t.Fatalf("dispatch_delivery_start_past_end_total for %s moved to the first message reads %q, want 1", bus.DispatchDeliveryDurable, counted)
	}
}

func streamStateReads(t *testing.T, conn *natsgo.Conn) func() int {
	t.Helper()
	watcher := testnats.Connect(t, testnats.URL(t))
	reads, err := watcher.SubscribeSync("$JS.API.STREAM.INFO." + testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatalf("watch the reads of the stream's state: %v", err)
	}
	marker := natsgo.NewInbox()
	markers, err := watcher.SubscribeSync(marker)
	if err != nil {
		t.Fatalf("subscribe the count's marker: %v", err)
	}
	if err := watcher.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the watcher's subscriptions: %v", err)
	}
	return func() int {
		t.Helper()
		if err := conn.Publish(marker, nil); err != nil {
			t.Fatalf("send the count's marker on the take-over's connection: %v", err)
		}
		if _, err := markers.NextMsgWithContext(testwait.Context(t)); err != nil {
			t.Fatalf("the count's marker at the watcher: %v", err)
		}
		counted, _, err := reads.Pending()
		if err != nil {
			t.Fatalf("count the reads of the stream's state: %v", err)
		}
		return counted
	}
}
