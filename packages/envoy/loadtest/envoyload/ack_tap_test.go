package envoyload

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheAckTapCountsEachAckAndTerminalEndByDurable reads each server's captures of the spike's
// observers on $JS.ACK.> (ack-copies.wire) and $JS.EVENT.ADVISORY.CONSUMER.>
// (consumer-advisories.wire): capture_pull's +ACK and capture_term's +TERM, once each by durable,
// capture_term's one MSG_TERMINATED and capture_maxdeliver's MAX_DELIVERIES, one on nats-0, where
// the second max-deliver pull got only a status, and two on nats-1 and nats-2, where it got the
// next stored message. Each acknowledgement's subject is the reply subject of the delivery its
// requester's own capture holds (pull-delivery.wire, pull-term.wire), and its delivery count and
// stream sequence are read from it; the MSG_TERMINATED's sequences and count are the term's
// delivery's, and the MAX_DELIVERIES advisories name the deliveries the two max-deliver pulls got
// (pull-maxdeliver-first.wire, pull-maxdeliver-second.wire). The subject reader takes the v1 and
// v2 forms and refuses any other shape.
//
// Live, on a JetStream server, a real nats.go client fetches a message of the session consumer
// s-ses_a, reports it in progress, naks it, fetches its redelivery and acknowledges that, and
// acknowledges a message of the service durable listener-m0 and terminates one of
// delivery-events: the tap gives the session's +WPI, -NAK (stream sequence 1, delivered 1) and
// +ACK (delivered 2) in order, and the durable counts listener-m0's +ACK and delivery-events's
// +TERM, with its MSG_TERMINATED, and nothing of s-ses_a. A payload the server reads as no
// acknowledgement fails the observation. A tap whose connection reconnected, or closed, fails as
// incomplete, and so does one whose subscription dropped messages, read through TapHealth.
func TestTheAckTapCountsEachAckAndTerminalEndByDurable(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		dir, server   string
		maxDeliveries int
	}{
		{"server-0", "nats-0", 1},
		{"server-1", "nats-1", 2},
		{"server-2", "nats-2", 2},
	} {
		acks, advisories := readAckCaptures(t, row.dir, "ack-copies.wire", "consumer-advisories.wire")
		obs, err := ObserveAcks(acks, advisories)
		if err != nil {
			t.Fatalf("%s: %v", row.dir, err)
		}
		wantAcks := map[DurableAckKey]int{
			{Stream: bus.Stream, Consumer: "capture_pull", Kind: AckPositive}:  1,
			{Stream: bus.Stream, Consumer: "capture_term", Kind: AckTerminate}: 1,
		}
		if !reflect.DeepEqual(obs.DurableAcks, wantAcks) {
			t.Errorf("%s: the durable acknowledgements are %v, want %v", row.dir, obs.DurableAcks, wantAcks)
		}
		wantEnds := map[TerminalEndKey]int{
			{Stream: bus.Stream, Consumer: "capture_term", Event: AdvisoryMsgTerminated}:       1,
			{Stream: bus.Stream, Consumer: "capture_maxdeliver", Event: AdvisoryMaxDeliveries}: row.maxDeliveries,
		}
		if !reflect.DeepEqual(obs.TerminalEnds, wantEnds) {
			t.Errorf("%s: the terminal ends are %v, want %v", row.dir, obs.TerminalEnds, wantEnds)
		}
		if len(obs.SessionAcks) != 0 {
			t.Errorf("%s: the captures gave session acknowledgements %+v, want none", row.dir, obs.SessionAcks)
		}
		for _, a := range obs.Acks {
			if a.Server != row.server {
				t.Errorf("%s: %s came from server %q, want %q", row.dir, a.label(), a.Server, row.server)
			}
		}
		for _, a := range obs.Advisories {
			if a.Server != row.server {
				t.Errorf("%s: %s came from server %q, want %q", row.dir, a.label(), a.Server, row.server)
			}
		}
		// Each acknowledgement answers the delivery its requester's own capture holds.
		if len(obs.Acks) != 2 {
			t.Fatalf("%s: ack-copies.wire holds %d acknowledgements, want capture_pull's and capture_term's", row.dir, len(obs.Acks))
		}
		for i, file := range []string{"pull-delivery.wire", "pull-term.wire"} {
			own := capturedDeliveries(t, row.dir, file)
			if len(own) != 1 {
				t.Fatalf("%s/%s holds %d deliveries, want 1", row.dir, file, len(own))
			}
			a := obs.Acks[i]
			if a.Subject != own[0].Reply || a.Delivered != 1 || a.StreamSeq != 1 || a.Stream != bus.Stream {
				t.Errorf("%s: %s reads as delivery %d of stream sequence %d of %s, want delivery 1 of sequence 1, the reply subject %s of %s", row.dir, a.label(), a.Delivered, a.StreamSeq, a.Stream, own[0].Reply, file)
			}
		}
		term, err := ParseAckSubject(capturedDeliveries(t, row.dir, "pull-term.wire")[0].Reply)
		if err != nil {
			t.Fatal(err)
		}
		var maxDelivered, maxAdvised [][2]uint64
		for _, file := range []string{"pull-maxdeliver-first.wire", "pull-maxdeliver-second.wire"} {
			for _, f := range capturedDeliveries(t, row.dir, file) {
				ack, err := ParseAckSubject(f.Reply)
				if err != nil {
					t.Fatal(err)
				}
				maxDelivered = append(maxDelivered, [2]uint64{ack.StreamSeq, ack.Delivered})
			}
		}
		for _, a := range obs.Advisories {
			switch a.Event {
			case AdvisoryMsgTerminated:
				if a.StreamSeq != term.StreamSeq || a.ConsumerSeq != term.ConsumerSeq || a.Deliveries != term.Delivered {
					t.Errorf("%s: %s names stream sequence %d, consumer sequence %d and %d deliveries, want the term's delivery's %d, %d and %d", row.dir, a.label(), a.StreamSeq, a.ConsumerSeq, a.Deliveries, term.StreamSeq, term.ConsumerSeq, term.Delivered)
				}
			case AdvisoryMaxDeliveries:
				maxAdvised = append(maxAdvised, [2]uint64{a.StreamSeq, a.Deliveries})
			}
		}
		if len(maxAdvised) != row.maxDeliveries || !reflect.DeepEqual(maxAdvised, maxDelivered) {
			t.Errorf("%s: the MAX_DELIVERIES advisories name (stream sequence, deliveries) %v, want the max-deliver pulls' deliveries %v", row.dir, maxAdvised, maxDelivered)
		}
	}

	for _, row := range []struct {
		subject string
		want    AckSubject
		refused string
	}{
		{subject: "$JS.ACK.ENVOY_NOTIFICATIONS.capture_maxdeliver.1.2.2.1796859992033493483.1", want: AckSubject{Stream: bus.Stream, Consumer: "capture_maxdeliver", Delivered: 1, StreamSeq: 2, ConsumerSeq: 2, Stored: time.Unix(0, 1796859992033493483).UTC(), Pending: 1}},
		{subject: "$JS.ACK.hub.ACCHASH.ENVOY_NOTIFICATIONS.s-ses_a.2.5.7.1796859971333115883.3.tok", want: AckSubject{Domain: "hub", AccountHash: "ACCHASH", Stream: bus.Stream, Consumer: "s-ses_a", Delivered: 2, StreamSeq: 5, ConsumerSeq: 7, Stored: time.Unix(0, 1796859971333115883).UTC(), Pending: 3}},
		{subject: "$JS.ACK._.ACCHASH.ENVOY_NOTIFICATIONS.s-ses_a.2.5.7.1796859971333115883.3", want: AckSubject{AccountHash: "ACCHASH", Stream: bus.Stream, Consumer: "s-ses_a", Delivered: 2, StreamSeq: 5, ConsumerSeq: 7, Stored: time.Unix(0, 1796859971333115883).UTC(), Pending: 3}},
		{subject: "$JS.ACK.ENVOY_NOTIFICATIONS.s-ses_a.1.1.1.0", refused: "has 6 tokens"},
		{subject: "$JS.ACK.a.ENVOY_NOTIFICATIONS.s-ses_a.1.1.1.0.0", refused: "has 8 tokens"},
		{subject: "$JS.ACK.hub.ACCHASH.ENVOY_NOTIFICATIONS.s-ses_a.2.5.7.1.3.tok.more", refused: "has 11 tokens"},
		{subject: "$JS.ACK.ENVOY_NOTIFICATIONS.s-ses_a.x.1.1.0.0", refused: "delivery count"},
		{subject: "$JS.ACK.ENVOY_NOTIFICATIONS.s-ses_a.1.0.1.0.0", refused: "stream sequence"},
		{subject: "$JS.ACK.ENVOY_NOTIFICATIONS..1.1.1.0.0", refused: "empty token"},
		{subject: "$JS.API.ENVOY_NOTIFICATIONS.s-ses_a.1.1.1.0.0", refused: "does not begin with"},
	} {
		got, err := ParseAckSubject(row.subject)
		switch {
		case row.refused != "" && (err == nil || !strings.Contains(err.Error(), row.refused)):
			t.Errorf("%s read as %+v, %v, want it refused naming %q", row.subject, got, err, row.refused)
		case row.refused == "" && (err != nil || got != row.want):
			t.Errorf("%s read as %+v, %v, want %+v", row.subject, got, err, row.want)
		}
	}

	// Live: the tap starts before any client acknowledges.
	harnessSeed, harnessUser := testnats.User(t)
	clientSeed, clientUser := testnats.User(t)
	all := []string{">"}
	_, uri := testnats.StartConfig(t, testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: harnessUser, Publish: all, Subscribe: all},
		testnats.StaticUser{NKey: clientUser, Publish: all, Subscribe: all},
	), []string{"-js"}, false)
	harness := tapClient(t, uri, harnessSeed, "harness", "_INBOX.harness")
	tapStarted := time.Now()
	tap, err := StartAckTap(harness)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tap.Close(); err != nil {
			t.Error(err)
		}
	})
	client := tapClient(t, uri, clientSeed, "client", "_INBOX.client")
	ctx := testwait.Context(t)
	js, err := jetstream.New(client)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: jetstream.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	// Each subject is stored in this order, the session's at stream sequence 1.
	subjects := []struct{ durable, subject string }{
		{"s-ses_a", "notifications.session.a"},
		{"listener-m0", "notifications.listener.m0"},
		{"delivery-events", "notifications.delivery.events"},
	}
	consumers := map[string]jetstream.Consumer{}
	for _, s := range subjects {
		// The hour's acknowledgement window is far above this whole row, so no delivery falls due
		// on its own: the one redelivery the row reads is the -NAK's.
		consumer, err := js.CreateOrUpdateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{Durable: s.durable, FilterSubject: s.subject, AckPolicy: jetstream.AckExplicitPolicy, AckWait: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		consumers[s.durable] = consumer
	}
	for _, s := range subjects {
		if _, err := js.Publish(ctx, s.subject, []byte(s.durable)); err != nil {
			t.Fatal(err)
		}
	}
	first := fetchOne(ctx, t, consumers["s-ses_a"], "the session's first fetch")
	if err := first.InProgress(); err != nil {
		t.Fatal(err)
	}
	if err := first.Nak(); err != nil {
		t.Fatal(err)
	}
	if err := fetchOne(ctx, t, consumers["s-ses_a"], "the session's fetch of the redelivery").Ack(); err != nil {
		t.Fatal(err)
	}
	if err := fetchOne(ctx, t, consumers["listener-m0"], "listener-m0's fetch").Ack(); err != nil {
		t.Fatal(err)
	}
	if err := fetchOne(ctx, t, consumers["delivery-events"], "delivery-events's fetch").Term(); err != nil {
		t.Fatal(err)
	}
	if err := client.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	terminated := TerminalEndKey{Stream: bus.Stream, Consumer: "delivery-events", Event: AdvisoryMsgTerminated}
	// The server sends MSG_TERMINATED after it works the +TERM, apart from the client's own
	// acknowledgements, which the marker flush orders.
	obs := testwait.Until(t, "the tap to take delivery-events's MSG_TERMINATED", func() (AckTapObservation, bool) {
		if err := tap.Flush(ctx); err != nil {
			t.Fatal(err)
		}
		obs, err := tap.Observe()
		if err != nil {
			t.Fatal(err)
		}
		return obs, obs.TerminalEnds[terminated] > 0
	})
	// Each acknowledgement keeps the time the live tap took it, in the order taken, which the open
	// receipts class it by.
	previous := tapStarted
	for _, a := range obs.Acks {
		if a.Taken.Before(previous) || a.Taken.After(time.Now()) {
			t.Errorf("the %s acknowledgement on %s was taken at %s, not after the tap's start or the one before it at %s", a.Kind, a.Subject, a.Taken, previous)
		}
		previous = a.Taken
	}
	type sessionAck struct {
		session                       string
		kind                          AckKind
		streamSeq, delivered, consSeq uint64
	}
	var gotSession []sessionAck
	for _, a := range obs.SessionAcks {
		s := sessionAck{a.SessionID, a.Kind, a.StreamSeq, a.Delivered, a.ConsumerSeq}
		if a.Kind == AckPositive {
			s.consSeq = 0 // a redelivery's consumer sequence is the server's to choose; the row reads its count
		}
		gotSession = append(gotSession, s)
	}
	wantSession := []sessionAck{
		{"ses_a", AckInProgress, 1, 1, 1},
		{"ses_a", AckNegative, 1, 1, 1},
		{"ses_a", AckPositive, 1, 2, 0},
	}
	if !reflect.DeepEqual(gotSession, wantSession) {
		t.Errorf("the session acknowledgements are %+v, want %+v", gotSession, wantSession)
	}
	wantAcks := map[DurableAckKey]int{
		{Stream: bus.Stream, Consumer: "listener-m0", Kind: AckPositive}:      1,
		{Stream: bus.Stream, Consumer: "delivery-events", Kind: AckTerminate}: 1,
	}
	if !reflect.DeepEqual(obs.DurableAcks, wantAcks) {
		t.Errorf("the durable acknowledgements are %v, want %v, none of s-ses_a", obs.DurableAcks, wantAcks)
	}
	if want := map[TerminalEndKey]int{terminated: 1}; !reflect.DeepEqual(obs.TerminalEnds, want) {
		t.Errorf("the terminal ends are %v, want %v", obs.TerminalEnds, want)
	}
	for _, a := range obs.Acks {
		if a.Source != liveAckSource || a.Server != harness.ConnectedServerName() || a.Server == "" {
			t.Errorf("%s came from %q, want the tap's server %q", a.label(), a.Server, harness.ConnectedServerName())
		}
	}

	// A payload the server reads as no acknowledgement is kept and fails the observation.
	unknown := ackSubjectPrefix + bus.Stream + ".s-ses_a.1.9.9.1.0"
	for _, payload := range []string{"+ACK please", "ack"} {
		if err := harness.Publish(unknown, []byte(payload)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tap.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := tap.Observe(); !errors.Is(err, ErrUnknownAckPayload) || errors.Is(err, ErrTapIncomplete) || !strings.Contains(err.Error(), `"+ACK please"`) || !strings.Contains(err.Error(), `"ack"`) {
		t.Errorf("the tap with two unknown payloads observed %v, want each refused as no acknowledgement", err)
	}

	// A tap whose connection reconnects, then closes, fails as incomplete.
	reconnected := make(chan struct{}, 1)
	allowReconnect := func(o *nats.Options) error {
		o.AllowReconnect = true
		return nil
	}
	moving, err := testnats.ConnectSeed(t, uri, harnessSeed, nats.Name("reconnecting harness"), allowReconnect, nats.ReconnectHandler(func(*nats.Conn) {
		select {
		case reconnected <- struct{}{}:
		default:
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(moving.Close)
	movingTap, err := StartAckTap(moving)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := movingTap.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := movingTap.Observe(); err != nil {
		t.Fatalf("the tap before its connection moved observed %v, want nothing lost", err)
	}
	if err := moving.ForceReconnect(); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the tap's connection to reconnect", reconnected)
	if _, err := movingTap.Observe(); !errors.Is(err, ErrTapIncomplete) || !strings.Contains(err.Error(), "reconnect count went from 0 to 1") {
		t.Errorf("the tap whose connection reconnected observed %v, want it incomplete", err)
	}
	moving.Close()
	if _, err := movingTap.Observe(); !errors.Is(err, ErrTapIncomplete) || !strings.Contains(err.Error(), "closed during its life") {
		t.Errorf("the tap whose connection closed observed %v, want it incomplete", err)
	}

	// A subscription that dropped messages cannot be made to drop here, its pending limit being
	// none, so its rule is read through TapHealth, which both live taps read.
	for _, row := range []struct {
		what   string
		health TapHealth
		want   string
	}{
		{"a tap that lost nothing", TapHealth{Dropped: map[string]int{"$JS.ACK.ENVOY_NOTIFICATIONS.>": 0}, StartReconnects: 2, Reconnects: 2}, ""},
		{"a subscription that dropped messages", TapHealth{Dropped: map[string]int{"$JS.ACK.ENVOY_NOTIFICATIONS.>": 3}}, "its subscription to $JS.ACK.ENVOY_NOTIFICATIONS.> dropped 3 messages"},
		{"a dropped count that does not read", TapHealth{Dropped: map[string]int{"$JS.EVENT.ADVISORY.CONSUMER.>": -1}}, "does not read"},
		{"a connection that reconnected", TapHealth{StartReconnects: 1, Reconnects: 2}, "went from 1 to 2"},
		{"a connection that closed", TapHealth{Closed: true}, "closed during its life"},
	} {
		err := row.health.Check(liveAckSource)
		switch {
		case row.want == "" && err != nil:
			t.Errorf("%s: %v, want nothing lost", row.what, err)
		case row.want != "" && (!errors.Is(err, ErrTapIncomplete) || !strings.Contains(err.Error(), row.want)):
			t.Errorf("%s: %v, want it incomplete naming %q", row.what, err, row.want)
		}
	}
}

// readAckCaptures is every acknowledgement and advisory of the files of
// testdata/captured/taps/<dir>, file by file.
func readAckCaptures(t *testing.T, dir string, files ...string) ([]AckObservation, []AdvisoryObservation) {
	t.Helper()
	var acks []AckObservation
	var advisories []AdvisoryObservation
	for _, file := range files {
		a, v, err := ReadAckCapture(filepath.Join("testdata", "captured", "taps", dir, file), tapCapture(t, dir, file))
		if err != nil {
			t.Fatal(err)
		}
		acks = append(acks, a...)
		advisories = append(advisories, v...)
	}
	return acks, advisories
}

// capturedDeliveries is every message of a capture of testdata/captured/taps/<dir> whose reply
// is an acknowledgement subject: the deliveries a consumer sent.
func capturedDeliveries(t *testing.T, dir, file string) []WireFrame {
	t.Helper()
	var out []WireFrame
	for _, f := range capturedMessages(t, dir, file) {
		if strings.HasPrefix(f.Reply, ackSubjectPrefix) {
			out = append(out, f)
		}
	}
	return out
}

// fetchOne fetches one message of consumer with a waiting pull bounded by ctx, the test's own
// deadline, and fails t without one.
func fetchOne(ctx context.Context, t *testing.T, consumer jetstream.Consumer, what string) jetstream.Msg {
	t.Helper()
	batch, err := consumer.Fetch(1, jetstream.FetchContext(ctx))
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	var got jetstream.Msg
	for m := range batch.Messages() {
		got = m
	}
	if got == nil {
		t.Fatalf("%s fetched no message: %v", what, batch.Error())
	}
	return got
}
