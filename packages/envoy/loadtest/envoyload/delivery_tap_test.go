package envoyload

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheDeliveryTapGivesEachPulledDeliveryItsListenerAndGeneration reads each server's capture
// of the spike's observer on the raw requester's prefix (inbox-copies.wire, every message taken
// under _INBOX.capture) with the consumer advisories (consumer-advisories.wire). The pulled
// deliveries go to the capture-accepted generation, each consumer at its generation 1, with
// their stream sequence and delivery count read from their reply subjects: capture_pull's,
// capture_term's and capture_maxdeliver's first, and on nats-1 and nats-2 also the next stored
// message, which the second max-deliver pull got where nats-0's got only a status. Each is the
// delivery its requester's own capture holds (pull-delivery.wire, pull-term.wire,
// pull-maxdeliver-first.wire, pull-maxdeliver-second.wire), and the consumer create and delete
// answers (consumer-create*.wire, consumer-delete*.wire) are messages the tap took that are no
// deliveries. A capture keeps no time each message came, so each delivery is given the time
// commands.trace recorded for the start of the pull-ack.py command that pulled it, the last host
// clock reading before it. With a margin wider than the two seconds between each consumer's
// create and its first pull, each delivery is still its consumer's generation 1, the one generation
// that lives in its window; one with no time at all is refused.
//
// Live, two listener generations with disjoint prefixes each pull from s-ses_a, then the consumer
// is deleted, created again and pulled from again: the deliveries carry their listener and
// consumer generations 1 and 2. With a margin that holds the delete and the create again, in
// whose window both generations live, a delivery stays between both unless one already holds its
// consumer sequence or its stored sequence and delivery count. A map whose prefixes nest is
// refused.
func TestTheDeliveryTapGivesEachPulledDeliveryItsListenerAndGeneration(t *testing.T) {
	t.Parallel()
	type delivery struct {
		listener, consumer   string
		generations          []int
		streamSeq, delivered uint64
	}
	lifetimes := captureLifetimes(t)
	for _, row := range []struct {
		dir  string
		want []delivery
	}{
		{"server-0", []delivery{
			{"capture-accepted", "capture_pull", []int{1}, 1, 1}, {"capture-accepted", "capture_term", []int{1}, 1, 1}, {"capture-accepted", "capture_maxdeliver", []int{1}, 1, 1},
		}},
		{"server-1", []delivery{
			{"capture-accepted", "capture_pull", []int{1}, 1, 1}, {"capture-accepted", "capture_term", []int{1}, 1, 1}, {"capture-accepted", "capture_maxdeliver", []int{1}, 1, 1}, {"capture-accepted", "capture_maxdeliver", []int{1}, 2, 1},
		}},
		{"server-2", []delivery{
			{"capture-accepted", "capture_pull", []int{1}, 1, 1}, {"capture-accepted", "capture_term", []int{1}, 1, 1}, {"capture-accepted", "capture_maxdeliver", []int{1}, 1, 1}, {"capture-accepted", "capture_maxdeliver", []int{1}, 2, 1},
		}},
	} {
		replies := capturedInboxReplies(t, row.dir)
		_, advisories := readAckCaptures(t, row.dir, "consumer-advisories.wire")
		deliveries, err := ObservePulledDeliveries(lifetimes, replies, advisories, time.Second)
		if err != nil {
			t.Fatalf("%s: %v", row.dir, err)
		}
		var got []delivery
		for _, d := range deliveries {
			got = append(got, delivery{d.Listener.InstanceID, d.Consumer, d.Generations, d.StreamSeq, d.Delivered})
			if d.Reply.Via != capturePrefix || d.Stream != bus.Stream {
				t.Errorf("%s: the delivery at offset %d was taken under %q from %s, want %s and %s", row.dir, d.Reply.Offset, d.Reply.Via, d.Stream, capturePrefix, bus.Stream)
			}
		}
		if !reflect.DeepEqual(got, row.want) {
			t.Fatalf("%s: the pulled deliveries are\n%+v\nwant\n%+v", row.dir, got, row.want)
		}
		// Each is the delivery its requester's own capture holds.
		files := []string{"pull-delivery.wire", "pull-term.wire", "pull-maxdeliver-first.wire", "pull-maxdeliver-second.wire"}
		for i, file := range files {
			own := capturedDeliveries(t, row.dir, file)
			if i >= len(deliveries) {
				if len(own) != 0 {
					t.Errorf("%s/%s holds %d deliveries the tap did not give", row.dir, file, len(own))
				}
				continue
			}
			if len(own) != 1 || deliveries[i].Reply.Reply != own[0].Reply || !bytes.Equal(deliveries[i].Reply.Payload, own[0].Payload) {
				t.Errorf("%s: the delivery %s is not the one %s holds (%d deliveries)", row.dir, deliveries[i].Reply.Reply, file, len(own))
			}
		}
		// The consumer create and delete answers are messages the tap took, never deliveries.
		for _, answer := range []struct{ file, subject string }{
			{"consumer-create.wire", "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.capture_pull"},
			{"consumer-create-term.wire", "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.capture_term"},
			{"consumer-create-maxdeliver.wire", "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.capture_maxdeliver"},
			{"consumer-delete.wire", "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.capture_pull"},
			{"consumer-delete-term.wire", "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.capture_term"},
			{"consumer-delete-maxdeliver.wire", "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.capture_maxdeliver"},
		} {
			raw := rawReply(t, row.dir, answer.file, answer.subject)
			taken := slices.ContainsFunc(replies, func(r ReplyObservation) bool { return bytes.Equal(r.Payload, raw.Payload) })
			delivered := slices.ContainsFunc(deliveries, func(d PulledDelivery) bool { return bytes.Equal(d.Reply.Payload, raw.Payload) })
			if !taken || delivered {
				t.Errorf("%s/%s: its answer was taken %v and delivered %v, want taken and no delivery", row.dir, answer.file, taken, delivered)
			}
		}
		// Within the margin of its consumer's create, and no other generation's, a delivery is still
		// certain of its generation.
		if wide, err := ObservePulledDeliveries(lifetimes, replies, advisories, 3*time.Second); err != nil || !reflect.DeepEqual(wide, deliveries) {
			t.Errorf("%s: with a margin of 3s the deliveries were placed as %+v (%v), want as with 1s", row.dir, wide, err)
		}
		untimed := slices.Clone(replies)
		for i := range untimed {
			untimed[i].Taken = time.Time{}
		}
		if _, err := ObservePulledDeliveries(lifetimes, untimed, advisories, time.Second); !errors.Is(err, ErrDeliveryUnplaced) || !strings.Contains(err.Error(), "no time it was taken") {
			t.Errorf("%s: the deliveries with no time were placed with %v, want each refused", row.dir, err)
		}
		// Thousands of refusals name the first few and count the rest, so the error each record
		// cites stays one size however many deliveries the tap could not place.
		if _, err := ObservePulledDeliveries(lifetimes, slices.Repeat(untimed, 50), advisories, time.Second); !errors.Is(err, ErrDeliveryUnplaced) ||
			strings.Count(err.Error(), "no time it was taken") != 8 || !strings.Contains(err.Error(), fmt.Sprintf("and %d more", 50*len(deliveries)-8)) {
			t.Errorf("%s: %d deliveries with no time were placed with %v, want the first 8 named and the rest counted", row.dir, 50*len(deliveries), err)
		}
	}

	nested, err := NewProgramLifetimes([]ProgramLifetime{
		{ProgramGeneration: ProgramGeneration{Program: ProgramListener}, InstanceID: "l0.g0", NATSUser: "outer", InboxPrefixes: []string{"_INBOX.l0"}},
		{ProgramGeneration: ProgramGeneration{Program: ProgramEdge}, InstanceID: "e0.g0", NATSUser: "inner", InboxPrefixes: []string{"_INBOX.l0.edge"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ObservePulledDeliveries(nested, nil, nil, 0); err == nil || !strings.Contains(err.Error(), `"_INBOX.l0" and "_INBOX.l0.edge" nest`) {
		t.Errorf("the map with nested prefixes read as %v, want it refused", err)
	}

	// Live: the taps start before any listener pulls.
	harnessSeed, harnessUser := testnats.User(t)
	firstSeed, firstUser := testnats.User(t)
	secondSeed, secondUser := testnats.User(t)
	all := []string{">"}
	_, uri := testnats.StartConfig(t, testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: harnessUser, Publish: all, Subscribe: all},
		testnats.StaticUser{NKey: firstUser, Publish: all, Subscribe: all},
		testnats.StaticUser{NKey: secondUser, Publish: all, Subscribe: all},
	), []string{"-js"}, false)
	live, err := NewProgramLifetimes([]ProgramLifetime{
		{ProgramGeneration: ProgramGeneration{Program: ProgramListener}, MachineID: "m-taps", InstanceID: "l0.g0", NATSUser: firstUser, InboxPrefixes: []string{"_INBOX.l0g0"}, ConnectionNames: []string{"envoy-listener l0.g0"}},
		{ProgramGeneration: ProgramGeneration{Program: ProgramListener, Generation: 1}, MachineID: "m-taps", InstanceID: "l0.g1", NATSUser: secondUser, InboxPrefixes: []string{"_INBOX.l0g1"}, ConnectionNames: []string{"envoy-listener l0.g1"}},
	}, []HarnessObserverIdentity{{Name: "harness", NATSUser: harnessUser, InboxPrefixes: []string{"_INBOX.harness"}}})
	if err != nil {
		t.Fatal(err)
	}
	harness := tapClient(t, uri, harnessSeed, "harness", "_INBOX.harness")
	replyTap, err := StartReplyTap(harness, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := replyTap.Close(); err != nil {
			t.Error(err)
		}
	})
	ackTap, err := StartAckTap(harness)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := ackTap.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx := testwait.Context(t)
	js, err := jetstream.New(harness)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: jetstream.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	// The hour's acknowledgement window is far above this whole row, so no delivery falls due on
	// its own and each pull takes the next stored message.
	session := jetstream.ConsumerConfig{Durable: "s-ses_a", AckPolicy: jetstream.AckExplicitPolicy, AckWait: time.Hour}
	if _, err := js.CreateOrUpdateConsumer(ctx, bus.Stream, session); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"one", "two"} {
		if _, err := js.Publish(ctx, "notifications.session.a", []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	first := tapClient(t, uri, firstSeed, "envoy-listener l0.g0", "_INBOX.l0g0")
	second := tapClient(t, uri, secondSeed, "envoy-listener l0.g1", "_INBOX.l0g1")
	pull := func(conn *nats.Conn, what string) {
		t.Helper()
		listener, err := jetstream.New(conn)
		if err != nil {
			t.Fatal(err)
		}
		consumer, err := listener.Consumer(ctx, bus.Stream, "s-ses_a")
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if err := fetchOne(ctx, t, consumer, what).Ack(); err != nil {
			t.Fatal(err)
		}
		if err := conn.FlushWithContext(ctx); err != nil {
			t.Fatal(err)
		}
	}
	pull(first, "the first generation's pull")
	pull(second, "the second generation's pull")
	// The reply tap holds both deliveries before the delete, so each was taken before it; the
	// in-process server stamps its advisories on the same clock, its create's before it answers
	// the create, so the margin can be none.
	if err := replyTap.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if err := js.DeleteConsumer(ctx, bus.Stream, "s-ses_a"); err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateOrUpdateConsumer(ctx, bus.Stream, session); err != nil {
		t.Fatal(err)
	}
	pull(second, "the second generation's pull from the consumer created again")
	if err := replyTap.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	// The server sends its advisories apart from the API answers, which the taps' flushes order.
	obs := testwait.Until(t, "the acknowledgement tap to take s-ses_a's two creates and its delete", func() (AckTapObservation, bool) {
		if err := ackTap.Flush(ctx); err != nil {
			t.Fatal(err)
		}
		obs, err := ackTap.Observe()
		if err != nil {
			t.Fatal(err)
		}
		events := map[string]int{}
		for _, a := range obs.Advisories {
			if a.Consumer == "s-ses_a" {
				events[a.Event]++
			}
		}
		return obs, events[AdvisoryCreated] == 2 && events[AdvisoryDeleted] == 1
	})
	replies, err := replyTap.Replies()
	if err != nil {
		t.Fatal(err)
	}
	deliveries, err := ObservePulledDeliveries(live, replies, obs.Advisories, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []delivery
	for _, d := range deliveries {
		got = append(got, delivery{d.Listener.InstanceID, d.Consumer, d.Generations, d.StreamSeq, d.Delivered})
		if !slices.Contains(d.Listener.InboxPrefixes, d.Reply.Via) || d.Reply.Source != liveReplySource || d.Reply.Taken.IsZero() {
			t.Errorf("the delivery %s was taken under %q at %s by %s, want under %s's prefix by the live tap", d.Reply.Reply, d.Reply.Via, d.Reply.Taken, d.Reply.Source, d.Listener.InstanceID)
		}
	}
	want := []delivery{
		{"l0.g0", "s-ses_a", []int{1}, 1, 1},
		{"l0.g1", "s-ses_a", []int{1}, 2, 1},
		{"l0.g1", "s-ses_a", []int{2}, 1, 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the live deliveries are\n%+v\nwant\n%+v", got, want)
	}
	// With a margin of a minute both generations live in each delivery's window and none holds a
	// delivery yet, so each stays between both.
	wide, err := ObservePulledDeliveries(live, replies, obs.Advisories, time.Minute)
	got = nil
	for _, d := range wide {
		got = append(got, delivery{d.Listener.InstanceID, d.Consumer, d.Generations, d.StreamSeq, d.Delivered})
	}
	between := []delivery{{"l0.g0", "s-ses_a", []int{1, 2}, 1, 1}, {"l0.g1", "s-ses_a", []int{1, 2}, 2, 1}, {"l0.g1", "s-ses_a", []int{1, 2}, 1, 1}}
	if err != nil || !reflect.DeepEqual(got, between) {
		t.Errorf("with a margin of a minute the live deliveries were placed as\n%+v (%v)\nwant each between both generations\n%+v", got, err, between)
	}
	// Moved two minutes earlier with its consumer's first create, the first generation's first
	// delivery is that generation's alone. The delivery of the consumer created again repeats its
	// consumer sequence 1 and its stored sequence 1 with delivery count 1, so it is the second
	// generation's; the first generation's second delivery repeats neither generation's, so it
	// stays between both.
	early, moved := slices.Clone(replies), slices.Clone(obs.Advisories)
	firstDelivery := slices.IndexFunc(early, func(r ReplyObservation) bool { return r.Reply == deliveries[0].Reply.Reply })
	early[firstDelivery].Taken = early[firstDelivery].Taken.Add(-2 * time.Minute)
	firstCreate := slices.IndexFunc(moved, func(a AdvisoryObservation) bool { return a.Consumer == "s-ses_a" && a.Event == AdvisoryCreated })
	moved[firstCreate].Timestamp = moved[firstCreate].Timestamp.Add(-2 * time.Minute)
	placed, err := ObservePulledDeliveries(live, early, moved, time.Minute)
	got = nil
	for _, d := range placed {
		got = append(got, delivery{d.Listener.InstanceID, d.Consumer, d.Generations, d.StreamSeq, d.Delivered})
	}
	ruled := []delivery{{"l0.g0", "s-ses_a", []int{1}, 1, 1}, {"l0.g1", "s-ses_a", []int{1, 2}, 2, 1}, {"l0.g1", "s-ses_a", []int{2}, 1, 1}}
	if err != nil || !reflect.DeepEqual(got, ruled) {
		t.Errorf("with the window holding both generations, the deliveries were placed as\n%+v (%v)\nwant\n%+v", got, err, ruled)
	}
}

// TestTheDeliveryTapRulesOutOnlyAGenerationThatHoldsARepeat reads deliveries of s-x, whose first
// generation is created at 0 s and deleted at 10 s and whose second is created at 10.5 s, with a
// margin of 1 s, so that a delivery taken from 9 s to 11.5 s may be of either. A generation that
// already holds the delivery's consumer sequence, or its stored sequence with its delivery count,
// is ruled out, whatever order the tap took them in, and one the other generation then holds can
// rule out more. A delivery neither holds a repeat of stays between both; one both hold a repeat
// of, and one no generation lives near, are refused.
func TestTheDeliveryTapRulesOutOnlyAGenerationThatHoldsARepeat(t *testing.T) {
	t.Parallel()
	lifetimes, err := NewProgramLifetimes([]ProgramLifetime{
		{ProgramGeneration: ProgramGeneration{Program: ProgramListener}, InstanceID: "l0.g0", NATSUser: "listener", InboxPrefixes: []string{"_INBOX.l0"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	at := func(s float64) time.Time { return base.Add(time.Duration(s * float64(time.Second))) }
	advisory := func(event string, s float64) AdvisoryObservation {
		return AdvisoryObservation{Event: event, ConsumerAdvisory: ConsumerAdvisory{Timestamp: at(s), Stream: bus.Stream, Consumer: "s-x"}}
	}
	twice := []AdvisoryObservation{advisory(AdvisoryCreated, 0), advisory(AdvisoryDeleted, 10), advisory(AdvisoryCreated, 10.5)}
	// delivery is taken at s with its acknowledgement subject's delivery count, stored sequence and
	// consumer sequence.
	delivery := func(s float64, delivered, streamSeq, consumerSeq uint64) ReplyObservation {
		return ReplyObservation{Source: liveReplySource, Via: "_INBOX.l0", Taken: at(s), Subject: "notifications.session.x",
			Reply: fmt.Sprintf("%s%s.s-x.%d.%d.%d.%d.0", ackSubjectPrefix, bus.Stream, delivered, streamSeq, consumerSeq, at(s).UnixNano())}
	}
	for _, row := range []struct {
		name    string
		replies []ReplyObservation
		want    [][]int
	}{
		{"a delivery only the first generation lives near is its", []ReplyObservation{delivery(5, 1, 1, 1)}, [][]int{{1}}},
		{"a consumer sequence the first generation holds rules it out", []ReplyObservation{delivery(5, 1, 1, 1), delivery(10.2, 1, 7, 1)}, [][]int{{1}, {2}}},
		{"a stored sequence and delivery count the first generation holds rules it out", []ReplyObservation{delivery(5, 1, 7, 1), delivery(10.2, 1, 7, 2)}, [][]int{{1}, {2}}},
		{"a consumer sequence the second generation holds, taken later, rules it out", []ReplyObservation{delivery(10.2, 1, 8, 2), delivery(15, 1, 9, 2)}, [][]int{{1}, {2}}},
		{"a delivery placed so rules out more, whatever order the tap took them in", []ReplyObservation{delivery(5, 1, 1, 1), delivery(10.1, 1, 9, 5), delivery(10.2, 1, 9, 1)}, [][]int{{1}, {1}, {2}}},
		{"a delivery neither generation holds a repeat of stays between both", []ReplyObservation{delivery(5, 1, 1, 1), delivery(10.2, 1, 8, 2)}, [][]int{{1}, {1, 2}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			deliveries, err := ObservePulledDeliveries(lifetimes, row.replies, twice, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			var got [][]int
			for _, d := range deliveries {
				got = append(got, d.Generations)
			}
			if !reflect.DeepEqual(got, row.want) {
				t.Errorf("the deliveries can be of the generations %v, want %v", got, row.want)
			}
		})
	}
	t.Run("a delivery both generations hold a repeat of is refused", func(t *testing.T) {
		t.Parallel()
		replies := []ReplyObservation{delivery(5, 1, 1, 1), delivery(15, 1, 9, 1), delivery(10.2, 1, 4, 1)}
		if _, err := ObservePulledDeliveries(lifetimes, replies, twice, time.Second); !errors.Is(err, ErrDeliveryUnplaced) || !strings.Contains(err.Error(), "repeats a delivery each generation within the margin of its time holds") {
			t.Errorf("the deliveries were placed with %v, want the repeat refused", err)
		}
	})
	t.Run("a delivery no generation lives near is refused", func(t *testing.T) {
		t.Parallel()
		once := []AdvisoryObservation{advisory(AdvisoryCreated, 0), advisory(AdvisoryDeleted, 10)}
		if _, err := ObservePulledDeliveries(lifetimes, []ReplyObservation{delivery(12, 1, 1, 1)}, once, time.Second); !errors.Is(err, ErrDeliveryUnplaced) || !strings.Contains(err.Error(), "no generation of its consumer lives within the margin") {
			t.Errorf("the delivery taken 2 s after the only generation's delete was placed with %v, want it refused", err)
		}
	})
}

// TestTheRecordListsEachDeliveryTakenWhileItsListenerHeldNoPull reads relay r1 of ses-a at m0a,
// which forgets at 10 s and writes consumer_recreated at 12 s, forgets again at 20 s and keeps its
// consumer, and ends at 30 s, and relay r2, which starts there at 40 s. A delivery taken between
// the first forget and the recreation, or between the end and r2's start, is listed with what it
// came after; one inside a relay, one after the forget that a kept consumer follows, and one
// another listener's prefix took are not.
func TestTheRecordListsEachDeliveryTakenWhileItsListenerHeldNoPull(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	at := func(s float64) time.Time { return base.Add(time.Duration(s * float64(time.Second))) }
	record := func(event, relay string, s float64) RelayRecord {
		return RelayRecord{At: at(s), Event: event, Instance: "m0a", SessionID: "ses-a", RelayID: relay}
	}
	records := []RelayRecord{
		record(relayEventStart, "r1", 0), record(relayEventForget, "r1", 10), record(relayEventConsumerRecreated, "r1", 12),
		record(relayEventForget, "r1", 20), record(relayEventEnd, "r1", 30), record(relayEventStart, "r2", 40),
	}
	delivery := func(listener string, s float64, consumerSeq uint64) PulledDelivery {
		return PulledDelivery{Reply: ReplyObservation{Taken: at(s)}, Listener: ProgramLifetime{InstanceID: listener}, Generations: []int{1},
			AckSubject: AckSubject{Stream: bus.Stream, Consumer: "s-ses-a", Delivered: 1, StreamSeq: 100 + consumerSeq, ConsumerSeq: consumerSeq}}
	}
	deliveries := []PulledDelivery{delivery("m0a", 5, 1), delivery("m0a", 11, 2), delivery("m0a", 25, 3), delivery("m0a", 35, 4), delivery("m1a", 35, 5), delivery("m0a", 45, 6)}
	want := []DeliveryAfterRelay{
		{SessionID: "ses-a", Listener: "m0a", RelayID: "r1", After: relayEventForget, AfterAt: at(10), StreamSeq: 102, ConsumerSeq: 2, Delivered: 1, Taken: at(11)},
		{SessionID: "ses-a", Listener: "m0a", RelayID: "r1", After: relayEventEnd, AfterAt: at(30), StreamSeq: 104, ConsumerSeq: 4, Delivered: 1, Taken: at(35)},
	}
	if got := DeliveriesAfterRelay(records, deliveries); !reflect.DeepEqual(got, want) {
		t.Errorf("the deliveries after a relay are\n%+v\nwant\n%+v", got, want)
	}
}

// capturedInboxReplies is every message of testdata/captured/taps/<dir>/inbox-copies.wire as the
// reply tap takes it, under the raw requester's prefix, each delivery given the time
// commands.trace recorded for the start of the pull-ack.py command that pulled it: the k-th
// delivery of a consumer, the k-th such command naming that consumer.
func capturedInboxReplies(t *testing.T, dir string) []ReplyObservation {
	t.Helper()
	pulls := map[string][]time.Time{}
	for _, line := range strings.Split(string(tapCapture(t, dir, "commands.trace")), "\n") {
		// + <time> python3 <path>/pull-ack.py <port> <user> <consumer> <answer>
		fields := strings.Fields(line)
		if len(fields) != 8 || fields[0] != "+" || fields[2] != "python3" || !strings.HasSuffix(fields[3], "/pull-ack.py") {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, fields[1])
		if err != nil {
			t.Fatalf("%s/commands.trace: %q: %v", dir, line, err)
		}
		pulls[fields[6]] = append(pulls[fields[6]], at)
	}
	source := filepath.Join("testdata", "captured", "taps", dir, "inbox-copies.wire")
	var replies []ReplyObservation
	for _, f := range capturedMessages(t, dir, "inbox-copies.wire") {
		reply, err := ReplyFromFrame(source, capturePrefix, f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(reply.Reply, ackSubjectPrefix) {
			ack, err := ParseAckSubject(reply.Reply)
			if err != nil {
				t.Fatal(err)
			}
			if len(pulls[ack.Consumer]) == 0 {
				t.Fatalf("%s: commands.trace records no pull of %s left for the delivery at offset %d", dir, ack.Consumer, reply.Offset)
			}
			reply.Taken, pulls[ack.Consumer] = pulls[ack.Consumer][0], pulls[ack.Consumer][1:]
		}
		replies = append(replies, reply)
	}
	return replies
}
