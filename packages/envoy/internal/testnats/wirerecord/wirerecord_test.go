//go:build unix

package wirerecord_test

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/wirerecord"
)

// The recorder keeps a program's operations in the order its proxy handed them over, on the one
// connection that sent them, each with its direction, verb, subject, header lines and payload: a
// subscription, a publish and its delivery, a publish with a header and its delivery, and the
// unsubscribe. The CONNECT keeps its fields but for its credentials.
func TestTheRecorderKeepsEachOperationInOrder(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	recorder := wirerecord.NewRecorder()
	proxy := testnats.StartProxy(t, uri, recorder.Record("program"))
	conn, err := natsgo.Connect(proxy.URL(), natsgo.UserInfo("wire-user", "wire-secret"), natsgo.Name("wire-recorder"), natsgo.NoReconnect())
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(conn.Close)
	ctx := testnats.Context(t)
	subscription, err := conn.SubscribeSync("wire.recorded")
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := conn.Publish("wire.recorded", []byte("first")); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if _, err := subscription.NextMsgWithContext(ctx); err != nil {
		t.Fatalf("receive the publish: %v", err)
	}
	withHeader := natsgo.NewMsg("wire.recorded")
	withHeader.Header.Set("Wire-Probe", "two")
	withHeader.Data = []byte("second")
	if err := conn.PublishMsg(withHeader); err != nil {
		t.Fatalf("publish with a header: %v", err)
	}
	if _, err := subscription.NextMsgWithContext(ctx); err != nil {
		t.Fatalf("receive the publish with a header: %v", err)
	}
	if err := subscription.Unsubscribe(); err != nil {
		t.Fatalf("unsubscribe: %v", err)
	}
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the unsubscribe: %v", err)
	}

	got := recorder.Capture().Programs["program"]
	if len(got) == 0 || got[0].Verb != "CONNECT" || got[0].Direction != "client" {
		t.Fatalf("the program's first operation is not its CONNECT: %+v", got)
	}
	connect := got[0].Payload
	if strings.Contains(connect, "wire-user") || strings.Contains(connect, "wire-secret") || !strings.Contains(connect, `"name":"wire-recorder"`) {
		t.Fatalf("the CONNECT is recorded as %s, want its name without its user or password", connect)
	}
	header := []string{"NATS/1.0", "Wire-Probe: two"}
	want := []wirerecord.Operation{
		got[0],
		{Connection: 1, Direction: "client", Verb: "SUB", Subject: "wire.recorded", SID: "1"},
		{Connection: 1, Direction: "client", Verb: "PUB", Subject: "wire.recorded", Payload: "first"},
		{Connection: 1, Direction: "server", Verb: "MSG", Subject: "wire.recorded", SID: "1", Payload: "first"},
		{Connection: 1, Direction: "client", Verb: "HPUB", Subject: "wire.recorded", Header: header, Payload: "second"},
		{Connection: 1, Direction: "server", Verb: "HMSG", Subject: "wire.recorded", SID: "1", Header: header, Payload: "second"},
		{Connection: 1, Direction: "client", Verb: "UNSUB", SID: "1"},
	}
	if got[0].Connection != 1 || !reflect.DeepEqual(got, want) {
		t.Fatalf("the recorder kept\n%+v\nwant\n%+v", got, want)
	}
}

// One token keeps one placeholder everywhere it appears in a capture, in any program, field or
// payload, and each token of a kind takes the next number in order of first appearance: the
// inbox a SUB, a request's reply and its answer share, the request's own reply token, an id and a
// deliver subject inside payloads, and two times.
func TestNormalizeGivesOneTokenOnePlaceholder(t *testing.T) {
	t.Parallel()
	const (
		inbox = "_INBOX.AbCdEfGhIjKlMnOpQrSt12"
		other = "_INBOX.ZyXwVuTsRqPoNmLkJiHg98"
		id    = "0123456789abcdef0123456789abcdef"
	)
	capture := wirerecord.Capture{Programs: map[string][]wirerecord.Operation{
		"beta": {
			{Direction: "client", Verb: "PUB", Subject: "notifications.team.wire", Payload: `{"id":"` + id + `","deliver":"` + other + `","at":"2026-12-12T18:00:01Z"}`},
		},
		"alpha": {
			{Direction: "client", Verb: "SUB", Subject: inbox + ".*", SID: "1"},
			{Direction: "client", Verb: "PUB", Subject: "$JS.API.STREAM.INFO.WIRE", Reply: inbox + ".a1B2c3D4"},
			{Direction: "server", Verb: "MSG", Subject: inbox + ".a1B2c3D4", SID: "1", Payload: `{"id":"` + id + `","at":"2026-12-12T18:00:00.5Z"}`},
		},
	}}
	got := wirerecord.Normalize(capture)
	want := wirerecord.Capture{Programs: map[string][]wirerecord.Operation{
		"alpha": {
			{Direction: "client", Verb: "SUB", Subject: "_INBOX.<inbox#1>.*", SID: "1"},
			{Direction: "client", Verb: "PUB", Subject: "$JS.API.STREAM.INFO.WIRE", Reply: "_INBOX.<inbox#1>.<reply#1>"},
			{Direction: "server", Verb: "MSG", Subject: "_INBOX.<inbox#1>.<reply#1>", SID: "1", Payload: `{"id":"<id#1>","at":"<time#1>"}`},
		},
		"beta": {
			{Direction: "client", Verb: "PUB", Subject: "notifications.team.wire", Payload: `{"id":"<id#1>","deliver":"_INBOX.<inbox#2>","at":"<time#2>"}`},
		},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Normalize wrote\n%+v\nwant\n%+v", got, want)
	}
}

// Normalize writes a header block's lines in one order whatever order a publish sent them in, the
// NATS/1.0 line first, so two runs whose map order differs compare equal; a header whose name
// changes, by its case alone, stays a difference.
func TestNormalizeOrdersHeaderLinesAndKeepsARenamedHeaderDifferent(t *testing.T) {
	t.Parallel()
	publish := func(header ...string) wirerecord.Capture {
		return wirerecord.Capture{Programs: map[string][]wirerecord.Operation{"envoy-listener": {
			{Direction: "client", Verb: "HPUB", Subject: "notifications.team.wire", Header: append([]string{"NATS/1.0"}, header...), Payload: "{}"},
		}}}
	}
	one := publish("Nats-Msg-Id: wire-1", "Envoy-Kind: send")
	two := publish("Envoy-Kind: send", "Nats-Msg-Id: wire-1")
	renamed := publish("Envoy-Kind: send", "Nats-Msg-ID: wire-1")

	ordered := []string{"NATS/1.0", "Envoy-Kind: send", "Nats-Msg-Id: wire-1"}
	for name, capture := range map[string]wirerecord.Capture{"one": one, "two": two} {
		if got := wirerecord.Normalize(capture).Programs["envoy-listener"][0].Header; !slices.Equal(got, ordered) {
			t.Errorf("Normalize wrote %s's header as %q, want %q", name, got, ordered)
		}
	}
	if differences := wirerecord.Compare(one, two, wirerecord.Deltas{}); len(differences) != 0 {
		t.Errorf("two orders of one header block differ: %v", differences)
	}
	differences := wirerecord.Compare(one, renamed, wirerecord.Deltas{})
	if len(differences) != 2 || !strings.Contains(differences[1].What, "Nats-Msg-ID") {
		t.Fatalf("a renamed header compared as %v, want the base and the head form apart", differences)
	}
}

// A header the head adds to a publish, which no delta declares, is a difference that names it.
func TestCompareFailsOnAnUndeclaredHeader(t *testing.T) {
	t.Parallel()
	publish := func(header ...string) wirerecord.Capture {
		return wirerecord.Capture{Programs: map[string][]wirerecord.Operation{"envoy-dispatch": {
			{Direction: "client", Verb: "HPUB", Subject: "notifications.dispatch.issue.updated", Header: append([]string{"NATS/1.0"}, header...), Payload: `{"topic":"notifications.dispatch.issue.updated"}`},
		}}}
	}
	base := publish("Nats-Msg-Id: dispatch-1")
	head := publish("Nats-Msg-Id: dispatch-1", "Nats-Expected-Stream: ENVOY_NOTIFICATIONS")
	if differences := wirerecord.Compare(base, base, wirerecord.Deltas{}); len(differences) != 0 {
		t.Fatalf("a capture differs from itself: %v", differences)
	}
	differences := wirerecord.Compare(base, head, wirerecord.Deltas{})
	if !slices.ContainsFunc(differences, func(d wirerecord.Difference) bool {
		return strings.HasPrefix(d.What, "only in head:") && strings.Contains(d.What, "Nats-Expected-Stream")
	}) {
		t.Fatalf("an undeclared header compared as %v, want the head's publish naming it", differences)
	}
}

// A field of a recorded payload that the head renames is a difference.
func TestCompareFailsOnARenamedField(t *testing.T) {
	t.Parallel()
	publish := func(payload string) wirerecord.Capture {
		return wirerecord.Capture{Programs: map[string][]wirerecord.Operation{"envoy-listener": {
			{Direction: "client", Verb: "PUB", Subject: "notifications.agent.ses_wire", Payload: payload},
		}}}
	}
	base := publish(`{"topic":"notifications.agent.ses_wire","event_id":"wire-1"}`)
	head := publish(`{"topic":"notifications.agent.ses_wire","eventId":"wire-1"}`)
	differences := wirerecord.Compare(base, head, wirerecord.Deltas{})
	if len(differences) != 2 || !strings.Contains(differences[0].What, "event_id") || !strings.Contains(differences[1].What, "eventId") {
		t.Fatalf("a renamed payload field compared as %v, want the base's and the head's payloads apart", differences)
	}
}

// A delta declares one header on the subjects it names and nothing else: with it, the head's added
// publication id on those subjects is no difference, and a delivery of that publish to another
// program is none either where the delta names no program; the same header on a subject it does
// not name, any other change, and a delta no operation carries each still are.
func TestCompareAllowsOnlyADeclaredDelta(t *testing.T) {
	t.Parallel()
	capture := func(publications ...wirerecord.Operation) wirerecord.Capture {
		return wirerecord.Capture{Programs: map[string][]wirerecord.Operation{"envoy-listener": publications}}
	}
	plain := func(subject, payload string) wirerecord.Operation {
		return wirerecord.Operation{Direction: "client", Verb: "PUB", Subject: subject, Payload: payload}
	}
	withID := func(subject, payload string) wirerecord.Operation {
		return wirerecord.Operation{Direction: "client", Verb: "HPUB", Subject: subject, Header: []string{"NATS/1.0", "Nats-Msg-Id: wire-1"}, Payload: payload}
	}
	declared := wirerecord.Deltas{Deltas: []wirerecord.Delta{{Subject: "notifications.team.>", Header: "Nats-Msg-Id", Why: "a formerly id-less publish gains its id"}}}
	base := capture(plain("notifications.team.wire", "one"), plain("notifications.agent.ses_wire", "two"))

	if differences := wirerecord.Compare(base, capture(withID("notifications.team.wire", "one"), plain("notifications.agent.ses_wire", "two")), declared); len(differences) != 0 {
		t.Fatalf("the declared header compared as %v, want no difference", differences)
	}
	delivered := func(verb string, header []string) wirerecord.Capture {
		return wirerecord.Capture{Programs: map[string][]wirerecord.Operation{
			"envoy-listener": {withID("notifications.team.wire", "one")},
			"envoy-dispatch": {{Direction: "server", Verb: verb, Subject: "notifications.team.wire", SID: "1", Header: header, Payload: "one"}},
		}}
	}
	baseDelivered := delivered("MSG", nil)
	baseDelivered.Programs["envoy-listener"] = []wirerecord.Operation{plain("notifications.team.wire", "one")}
	if differences := wirerecord.Compare(baseDelivered, delivered("HMSG", []string{"NATS/1.0", "Nats-Msg-Id: wire-1"}), declared); len(differences) != 0 {
		t.Fatalf("the declared header's delivery compared as %v, want no difference", differences)
	}

	undeclared := wirerecord.Compare(base, capture(withID("notifications.team.wire", "one"), withID("notifications.agent.ses_wire", "two")), declared)
	if len(undeclared) != 2 || !strings.Contains(undeclared[0].What, "notifications.agent.ses_wire") || !strings.Contains(undeclared[1].What, "Nats-Msg-Id") {
		t.Fatalf("the header on a subject the delta does not name compared as %v, want that publish apart", undeclared)
	}
	changed := wirerecord.Compare(base, capture(withID("notifications.team.wire", "one"), plain("notifications.agent.ses_wire", "changed")), declared)
	if len(changed) != 2 || !strings.Contains(changed[0].What, `"two"`) || !strings.Contains(changed[1].What, `"changed"`) {
		t.Fatalf("a changed payload beside the declared header compared as %v, want that payload apart", changed)
	}
	unused := wirerecord.Compare(base, base, declared)
	if len(unused) != 1 || unused[0].Where != "deltas" {
		t.Fatalf("a delta no operation carries compared as %v, want it named", unused)
	}
}

// Dispatch's delayed hand-back writes -NAK with the delay to the delivered message's reply
// subject: a head whose delay differs is a difference, while one whose acknowledgement subject
// differs only in the stream's sequences, the time and the pending count is none.
func TestCompareFailsOnAChangedNakDelay(t *testing.T) {
	t.Parallel()
	handBack := func(subject, payload string) wirerecord.Capture {
		return wirerecord.Capture{Programs: map[string][]wirerecord.Operation{"envoy-dispatch": {
			{Direction: "client", Verb: "PUB", Subject: subject, Payload: payload},
		}}}
	}
	base := handBack("$JS.ACK.ENVOY_NOTIFICATIONS.dispatch-intake.1.17.3.1797000000000000000.0", `-NAK {"delay": 10000000000}`)
	moved := handBack("$JS.ACK.ENVOY_NOTIFICATIONS.dispatch-intake.1.19.4.1797000000123456789.2", `-NAK {"delay": 10000000000}`)
	if differences := wirerecord.Compare(base, moved, wirerecord.Deltas{}); len(differences) != 0 {
		t.Fatalf("a hand-back at other positions compared as %v, want no difference", differences)
	}
	delayed := handBack("$JS.ACK.ENVOY_NOTIFICATIONS.dispatch-intake.1.17.3.1797000000000000000.0", `-NAK {"delay": 20000000000}`)
	differences := wirerecord.Compare(base, delayed, wirerecord.Deltas{})
	if len(differences) != 2 || !strings.Contains(differences[0].What, "10000000000") || !strings.Contains(differences[1].What, "20000000000") {
		t.Fatalf("a changed delay compared as %v, want the two hand-backs apart", differences)
	}
}

// A durable made again under its name starts its floor over: two reads of the store before it
// agree, and the read after it differs in the durable's delivered sequence and ack floor.
func TestSnapshotCompareFailsOnAResetFloor(t *testing.T) {
	t.Parallel()
	ctx, conn, js := snapshotStore(t)
	config := jetstream.ConsumerConfig{Durable: "wire-intake", FilterSubject: "wire.>", AckPolicy: jetstream.AckExplicitPolicy}
	consumer, err := js.CreateConsumer(ctx, "WIRE", config)
	if err != nil {
		t.Fatalf("create the durable: %v", err)
	}
	batch, err := consumer.FetchNoWait(3)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	acked := 0
	for msg := range batch.Messages() {
		if err := msg.DoubleAck(ctx); err != nil {
			t.Fatalf("acknowledge: %v", err)
		}
		acked++
	}
	if acked != 3 {
		t.Fatalf("acknowledged %d messages, want 3", acked)
	}
	before := snapshot(t, ctx, conn)
	if differences := wirerecord.CompareSnapshots(before, snapshot(t, ctx, conn)); len(differences) != 0 {
		t.Fatalf("two reads of an unchanged store differ: %v", differences)
	}

	if err := js.DeleteConsumer(ctx, "WIRE", "wire-intake"); err != nil {
		t.Fatalf("delete the durable: %v", err)
	}
	if _, err := js.CreateConsumer(ctx, "WIRE", config); err != nil {
		t.Fatalf("create the durable again: %v", err)
	}
	differences := wirerecord.CompareSnapshots(before, snapshot(t, ctx, conn))
	want := []wirerecord.Difference{
		{Where: "consumer WIRE/wire-intake", What: "delivered sequence 3 went back to 0"},
		{Where: "consumer WIRE/wire-intake", What: "ack floor 3 went back to 0"},
	}
	if !reflect.DeepEqual(differences, want) {
		t.Fatalf("a reset floor compared as %v, want %v", differences, want)
	}
}

// A durable whose floor moved forward, as a program's start delivers what its predecessor left
// pending, and a stream whose last sequence moved on, as a program's start records, compare equal:
// only a position that went back is a difference.
func TestSnapshotCompareAllowsAFloorThatMovedForward(t *testing.T) {
	t.Parallel()
	ctx, conn, js := snapshotStore(t)
	consumer, err := js.CreateConsumer(ctx, "WIRE", jetstream.ConsumerConfig{Durable: "wire-intake", FilterSubject: "wire.>", AckPolicy: jetstream.AckExplicitPolicy})
	if err != nil {
		t.Fatalf("create the durable: %v", err)
	}
	acknowledge := func(count int) {
		t.Helper()
		batch, err := consumer.FetchNoWait(count)
		if err != nil {
			t.Fatalf("fetch: %v", err)
		}
		acked := 0
		for msg := range batch.Messages() {
			if err := msg.DoubleAck(ctx); err != nil {
				t.Fatalf("acknowledge: %v", err)
			}
			acked++
		}
		if acked != count {
			t.Fatalf("acknowledged %d messages, want %d", acked, count)
		}
	}
	acknowledge(1)
	before := snapshot(t, ctx, conn)
	if _, err := js.Publish(ctx, "wire.four", []byte("wire.four")); err != nil {
		t.Fatalf("publish: %v", err)
	}
	acknowledge(3)
	after := snapshot(t, ctx, conn)
	if moved := after.Streams[0].Consumers[0]; moved.AckFloor != 4 || after.Streams[0].LastSeq != 4 {
		t.Fatalf("the later read holds the floor %d and the last sequence %d, want both moved to 4", moved.AckFloor, after.Streams[0].LastSeq)
	}
	if differences := wirerecord.CompareSnapshots(before, after); len(differences) != 0 {
		t.Fatalf("a floor that moved forward compared as %v, want no difference", differences)
	}
}

// A durable made under another name, with every setting the same, is the old name gone and a new
// one, not the same consumer.
func TestSnapshotCompareFailsOnARenamedDurable(t *testing.T) {
	t.Parallel()
	ctx, conn, js := snapshotStore(t)
	config := jetstream.ConsumerConfig{Durable: "wire-intake", FilterSubject: "wire.>", AckPolicy: jetstream.AckExplicitPolicy}
	if _, err := js.CreateConsumer(ctx, "WIRE", config); err != nil {
		t.Fatalf("create the durable: %v", err)
	}
	before := snapshot(t, ctx, conn)
	if err := js.DeleteConsumer(ctx, "WIRE", "wire-intake"); err != nil {
		t.Fatalf("delete the durable: %v", err)
	}
	config.Durable = "wire-intake-v2"
	if _, err := js.CreateConsumer(ctx, "WIRE", config); err != nil {
		t.Fatalf("create the renamed durable: %v", err)
	}
	differences := wirerecord.CompareSnapshots(before, snapshot(t, ctx, conn))
	want := []wirerecord.Difference{
		{Where: "consumer WIRE/wire-intake", What: "is gone"},
		{Where: "consumer WIRE/wire-intake-v2", What: "is new"},
	}
	if !reflect.DeepEqual(differences, want) {
		t.Fatalf("a renamed durable compared as %v, want %v", differences, want)
	}
}

// snapshotStore is a server of the test's own with the stream WIRE holding three messages on
// wire.>, and a connection to it and its JetStream.
func snapshotStore(t *testing.T) (context.Context, *natsgo.Conn, jetstream.JetStream) {
	t.Helper()
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	ctx := testnats.Context(t)
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: "WIRE", Subjects: []string{"wire.>"}, Metadata: map[string]string{"envoy_stream_id": "wire-stream"}}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	for _, subject := range []string{"wire.one", "wire.two", "wire.three"} {
		if _, err := js.Publish(ctx, subject, []byte(subject)); err != nil {
			t.Fatalf("publish %s: %v", subject, err)
		}
	}
	return ctx, conn, js
}

func snapshot(t *testing.T, ctx context.Context, conn *natsgo.Conn) wirerecord.StoreSnapshot {
	t.Helper()
	read, err := wirerecord.Snapshot(ctx, conn)
	if err != nil {
		t.Fatalf("read the store: %v", err)
	}
	if len(read.Streams) != 1 || read.Streams[0].ID != "wire-stream" || read.Streams[0].LastSeq < 3 {
		t.Fatalf("the store reads as %+v, want the stream WIRE with its identity and its messages", read)
	}
	return read
}
