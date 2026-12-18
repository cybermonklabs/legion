//go:build unix

package wirerecord_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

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
// differs only in its time is none.
func TestCompareFailsOnAChangedNakDelay(t *testing.T) {
	t.Parallel()
	handBack := func(subject, payload string) wirerecord.Capture {
		return wirerecord.Capture{Programs: map[string][]wirerecord.Operation{"envoy-dispatch": {
			{Direction: "client", Verb: "PUB", Subject: subject, Payload: payload},
		}}}
	}
	base := handBack("$JS.ACK.ENVOY_NOTIFICATIONS.dispatch-intake.1.17.3.1797000000000000000.0", `-NAK {"delay": 10000000000}`)
	later := handBack("$JS.ACK.ENVOY_NOTIFICATIONS.dispatch-intake.1.17.3.1797000000123456789.0", `-NAK {"delay": 10000000000}`)
	if differences := wirerecord.Compare(base, later, wirerecord.Deltas{}); len(differences) != 0 {
		t.Fatalf("a hand-back at another time compared as %v, want no difference", differences)
	}
	delayed := handBack("$JS.ACK.ENVOY_NOTIFICATIONS.dispatch-intake.1.17.3.1797000000000000000.0", `-NAK {"delay": 20000000000}`)
	differences := wirerecord.Compare(base, delayed, wirerecord.Deltas{})
	if len(differences) != 2 || !strings.Contains(differences[0].What, "10000000000") || !strings.Contains(differences[1].What, "20000000000") {
		t.Fatalf("a changed delay compared as %v, want the two hand-backs apart", differences)
	}
}

func TestCompareStoreFailsOnAResetFloor(t *testing.T) {
	t.Parallel()
	ctx, conn, js := snapshotStore(t)
	config := jetstream.ConsumerConfig{Durable: "wire-intake", FilterSubject: "wire.>", AckPolicy: jetstream.AckExplicitPolicy}
	consumer, err := js.CreateConsumer(ctx, "WIRE", config)
	if err != nil {
		t.Fatalf("create the durable: %v", err)
	}
	acknowledge(t, ctx, consumer, 3)
	before := snapshot(t, ctx, conn)
	base := snapshot(t, ctx, conn)
	if err := js.DeleteConsumer(ctx, "WIRE", "wire-intake"); err != nil {
		t.Fatalf("delete the durable: %v", err)
	}
	if _, err := js.CreateConsumer(ctx, "WIRE", config); err != nil {
		t.Fatalf("create the durable again: %v", err)
	}
	differences := wirerecord.CompareStore(before, base, snapshot(t, ctx, conn), wirerecord.StoreStarts{})
	for _, want := range []string{"created again by the head", "delivered sequence 3 went back to 0", "ack floor 3 went back to 0"} {
		if !hasDifference(differences, "consumer WIRE/wire-intake", want) {
			t.Fatalf("a reset floor compared as %v, want %q", differences, want)
		}
	}
}

func TestCompareStoreAllowsStartTrafficAboveTheFloors(t *testing.T) {
	t.Parallel()
	ctx, conn, js := snapshotStore(t)
	consumer, err := js.CreateConsumer(ctx, "WIRE", jetstream.ConsumerConfig{Durable: "wire-intake", FilterSubject: "wire.>", AckPolicy: jetstream.AckExplicitPolicy})
	if err != nil {
		t.Fatalf("create the durable: %v", err)
	}
	acknowledge(t, ctx, consumer, 3)
	before := snapshot(t, ctx, conn)
	if _, err := js.Publish(ctx, "wire.four", []byte("wire.four")); err != nil {
		t.Fatalf("publish: %v", err)
	}
	base, head := snapshot(t, ctx, conn), snapshot(t, ctx, conn)
	if differences := wirerecord.CompareStore(before, base, head, wirerecord.StoreStarts{}); len(differences) != 0 {
		t.Fatalf("start traffic above the floors compared as %v, want no difference", differences)
	}
}

func TestCompareStoreFailsOnARenamedDurable(t *testing.T) {
	t.Parallel()
	ctx, conn, js := snapshotStore(t)
	config := jetstream.ConsumerConfig{Durable: "wire-intake", FilterSubject: "wire.>", AckPolicy: jetstream.AckExplicitPolicy}
	if _, err := js.CreateConsumer(ctx, "WIRE", config); err != nil {
		t.Fatalf("create the durable: %v", err)
	}
	before := snapshot(t, ctx, conn)
	base := snapshot(t, ctx, conn)
	if err := js.DeleteConsumer(ctx, "WIRE", "wire-intake"); err != nil {
		t.Fatalf("delete the durable: %v", err)
	}
	config.Durable = "wire-intake-v2"
	if _, err := js.CreateConsumer(ctx, "WIRE", config); err != nil {
		t.Fatalf("create the renamed durable: %v", err)
	}
	differences := wirerecord.CompareStore(before, base, snapshot(t, ctx, conn), wirerecord.StoreStarts{})
	if !hasDifference(differences, "consumer WIRE/wire-intake", "is in xb and not in x1") || !hasDifference(differences, "consumer WIRE/wire-intake-v2", "is in x1 and not in xb") {
		t.Fatalf("a renamed durable compared as %v, want the old name gone and the new one new", differences)
	}
}

func TestCompareStorePassesADurableBothBuildsCreateAgainAlike(t *testing.T) {
	t.Parallel()
	before := syntheticStore(syntheticConsumer("delivery-events", time.Unix(10, 0), 2, "_INBOX.Before", 13, 13))
	base := syntheticStore(syntheticConsumer("delivery-events", time.Unix(20, 0), 14, "_INBOX.Base", 13, 13))
	head := syntheticStore(syntheticConsumer("delivery-events", time.Unix(30, 0), 14, "_INBOX.Head", 13, 13))
	if differences := wirerecord.CompareStore(before, base, head, wirerecord.StoreStarts{Head: captureWithInboxes("_INBOX.Head")}); len(differences) != 0 {
		t.Fatalf("a durable both builds create again alike compared as %v, want no difference", differences)
	}
}

func TestCompareStoreFailsOnAHeadThatCreatesAgainADurableTheBaseKeeps(t *testing.T) {
	t.Parallel()
	before := syntheticStore(syntheticConsumer("delivery-events", time.Unix(10, 0), 2, "_INBOX.Before", 13, 13))
	base := syntheticStore(syntheticConsumer("delivery-events", time.Unix(10, 0), 2, "_INBOX.Before", 13, 13))
	head := syntheticStore(syntheticConsumer("delivery-events", time.Unix(30, 0), 2, "_INBOX.Before", 13, 13))
	differences := wirerecord.CompareStore(before, base, head, wirerecord.StoreStarts{})
	if !hasDifference(differences, "consumer WIRE/delivery-events", "created again by the head") {
		t.Fatalf("a head that creates again a kept durable compared as %v", differences)
	}
}

func TestCompareStoreFailsOnADurableCreatedAgainAtAnotherStartSequence(t *testing.T) {
	t.Parallel()
	before := syntheticStore(syntheticConsumer("delivery-events", time.Unix(10, 0), 2, "_INBOX.Before", 13, 13))
	base := syntheticStore(syntheticConsumer("delivery-events", time.Unix(20, 0), 14, "_INBOX.Base", 13, 13))
	head := syntheticStore(syntheticConsumer("delivery-events", time.Unix(30, 0), 2, "_INBOX.Head", 13, 13))
	differences := wirerecord.CompareStore(before, base, head, wirerecord.StoreStarts{})
	if !hasDifference(differences, "consumer WIRE/delivery-events", "config.opt_start_seq") {
		t.Fatalf("a durable created again at another start sequence compared as %v", differences)
	}
}

func TestCompareStoreFailsOnAFloorPastAnUndeliveredMessage(t *testing.T) {
	t.Parallel()
	before := syntheticStore(syntheticConsumer("wire-intake", time.Unix(10, 0), 1, "", 1, 1))
	base := syntheticStore(syntheticConsumer("wire-intake", time.Unix(10, 0), 1, "", 3, 3))
	head := syntheticStore(syntheticConsumer("wire-intake", time.Unix(10, 0), 1, "", 3, 3))
	deliveries := func(sequences ...uint64) wirerecord.Capture {
		var operations []wirerecord.Operation
		for _, sequence := range sequences {
			reply := fmt.Sprintf("$JS.ACK.WIRE.wire-intake.1.%d.%d.1797000000000000000.0", sequence, sequence)
			operations = append(operations,
				wirerecord.Operation{Direction: "server", Verb: "MSG", Subject: fmt.Sprintf("wire.%d", sequence), Reply: reply, Payload: "message"},
				wirerecord.Operation{Direction: "client", Verb: "PUB", Subject: reply, Payload: "+ACK"},
			)
		}
		return wirerecord.Capture{Programs: map[string][]wirerecord.Operation{"program": operations}}
	}
	if differences := wirerecord.CompareStore(before, base, head, wirerecord.StoreStarts{Head: deliveries(2, 3)}); len(differences) != 0 {
		t.Fatalf("a floor past delivered and acknowledged messages compared as %v", differences)
	}
	differences := wirerecord.CompareStore(before, base, head, wirerecord.StoreStarts{Head: deliveries(2)})
	if !hasDifference(differences, "consumer WIRE/wire-intake", "message 3") {
		t.Fatalf("a floor past an undelivered message compared as %v", differences)
	}
}

// acknowledge pulls and double-acknowledges exactly count messages of consumer, waiting for them
// within ctx: a stream counts a stored message pending on its durables only after it acknowledges
// the publish, so a pull that does not wait can find nothing right after a publish.
func acknowledge(t *testing.T, ctx context.Context, consumer jetstream.Consumer, count int) {
	t.Helper()
	batch, err := consumer.Fetch(count, jetstream.FetchContext(ctx))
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

func syntheticStore(consumer wirerecord.ConsumerSnapshot) wirerecord.StoreSnapshot {
	info, _ := json.Marshal(jetstream.StreamInfo{
		Config:  jetstream.StreamConfig{Name: "WIRE", Subjects: []string{"wire.>"}, Metadata: map[string]string{"envoy_stream_id": "wire-stream"}},
		Created: time.Unix(1, 0).UTC(),
		State:   jetstream.StreamState{Msgs: 3, FirstSeq: 1, LastSeq: 3},
	})
	return wirerecord.StoreSnapshot{Streams: []wirerecord.StreamSnapshot{{
		Name: "WIRE", Info: info,
		Consumers: []wirerecord.ConsumerSnapshot{consumer},
	}}}
}

func syntheticConsumer(name string, created time.Time, start uint64, deliver string, delivered, floor uint64) wirerecord.ConsumerSnapshot {
	info, _ := json.Marshal(jetstream.ConsumerInfo{
		Stream: "WIRE", Name: name, Created: created.UTC(),
		Config: jetstream.ConsumerConfig{
			Durable: name, DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: start,
			AckPolicy: jetstream.AckExplicitPolicy, FilterSubject: "wire.>", DeliverSubject: deliver,
		},
		Delivered: jetstream.SequenceInfo{Stream: delivered},
		AckFloor:  jetstream.SequenceInfo{Stream: floor},
	})
	return wirerecord.ConsumerSnapshot{Name: name, Info: info}
}

func hasDifference(differences []wirerecord.Difference, where, what string) bool {
	return slices.ContainsFunc(differences, func(difference wirerecord.Difference) bool {
		return difference.Where == where && strings.Contains(difference.What, what)
	})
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
	short, err := wirerecord.AwaitPendingCounted(ctx, conn)
	if err != nil {
		t.Fatalf("read the durables' pending counts: %v", err)
	}
	if len(short) != 0 {
		t.Logf("pending counts still short when the wait ended: %v", short)
	}
	read, err := wirerecord.Snapshot(ctx, conn)
	if err != nil {
		t.Fatalf("read the store: %v", err)
	}
	if len(read.Streams) != 1 || read.Streams[0].Name != "WIRE" {
		t.Fatalf("the store reads as %+v, want the stream WIRE with its identity and its messages", read)
	}
	var info jetstream.StreamInfo
	if err := json.Unmarshal(read.Streams[0].Info, &info); err != nil {
		t.Fatalf("decode stream info: %v", err)
	}
	if info.Config.Metadata["envoy_stream_id"] != "wire-stream" || info.State.Msgs < 3 {
		t.Fatalf("snapshot lost the stream identity or messages: %s", read.Streams[0].Info)
	}
	return read
}

// One step's publication sent twice is a difference, though each copy has the form the base sent.
func TestCompareFailsOnADuplicatedStepPublication(t *testing.T) {
	t.Parallel()
	operation := wirerecord.Operation{Step: "step 07 publish", Direction: "client", Verb: "PUB", Subject: "notifications.team.wire", Payload: `{"event_id":"wire-fixed"}`}
	base := wirerecord.Capture{Programs: map[string][]wirerecord.Operation{"envoy-listener": {operation}}}
	head := wirerecord.Capture{Programs: map[string][]wirerecord.Operation{"envoy-listener": {operation, operation}}}
	if differences := wirerecord.Compare(base, base, wirerecord.Deltas{}); len(differences) != 0 {
		t.Fatalf("a capture differs from itself: %v", differences)
	}
	differences := wirerecord.Compare(base, head, wirerecord.Deltas{})
	if len(differences) != 1 || differences[0].Where != "envoy-listener (step 07 publish)" || !strings.Contains(differences[0].What, "head holds 2, the other side 1") {
		t.Fatalf("a duplicated step publication compared as %v, want the step's publication counted twice", differences)
	}
}

// Two operations that shared one id now carry two, or the reverse: with a fixed id of the fixture
// the payload itself differs, and with a run-local id the placeholders relate otherwise.
func TestCompareFailsOnAChangedIDRelationship(t *testing.T) {
	t.Parallel()
	const (
		fixed      = "5a1c0d3e9b7f42688e0f6a2b4c1d3e5f"
		otherFixed = "6b2d1e4f0c8a53799f1a7b3c5d2e4f60"
		local      = "0123456789abcdef0123456789abcdef"
		otherLocal = "fedcba9876543210fedcba9876543210"
	)
	capture := func(first, second string) wirerecord.Capture {
		return wirerecord.Capture{FixedValues: []string{fixed, otherFixed}, Programs: map[string][]wirerecord.Operation{"envoy-listener": {
			{Step: "step 06 send", Direction: "client", Verb: "PUB", Subject: "wire.one", Payload: `{"event_id":"` + first + `"}`},
			{Step: "step 06 send", Direction: "client", Verb: "PUB", Subject: "wire.two", Payload: `{"source_event_id":"` + second + `"}`},
		}}}
	}
	for _, each := range []struct {
		name       string
		base, head wirerecord.Capture
	}{
		{"a fixed id now two", capture(fixed, fixed), capture(fixed, otherFixed)},
		{"a run-local id now two", capture(local, local), capture(local, otherLocal)},
		{"two run-local ids now one", capture(local, otherLocal), capture(local, local)},
	} {
		if differences := wirerecord.Compare(each.base, each.base, wirerecord.Deltas{}); len(differences) != 0 {
			t.Fatalf("%s: an unchanged capture differs: %v", each.name, differences)
		}
		if differences := wirerecord.Compare(each.base, each.head, wirerecord.Deltas{}); len(differences) == 0 {
			t.Errorf("%s compared equal", each.name)
		}
	}
	renamed := capture(otherLocal, otherLocal)
	if differences := wirerecord.Compare(capture(local, local), renamed, wirerecord.Deltas{}); len(differences) != 0 {
		t.Fatalf("one run-local id renamed alike in both operations compared as %v, want no difference", differences)
	}
}

// A generated deliver inbox renamed the same way at each of its occurrences is no difference, and
// one renamed two ways is.

func TestCompareRenamesADeliverInboxConsistently(t *testing.T) {
	t.Parallel()
	capture := func(deliver, subscription string) wirerecord.Capture {
		return wirerecord.Capture{Programs: map[string][]wirerecord.Operation{"dispatch": {
			{Connection: 1, Direction: "client", Verb: "PUB", Subject: "$JS.API.CONSUMER.CREATE.WIRE.intake", Reply: "_INBOX.Mux.reply", Payload: `{"config":{"deliver_subject":"` + deliver + `"}}`},
			{Connection: 1, Direction: "client", Verb: "SUB", Subject: subscription, SID: "1"},
			{Connection: 1, Direction: "server", Verb: "MSG", Subject: subscription, SID: "1", Reply: "$JS.ACK.WIRE.intake.1.1.1.1797000000000000000.0", Payload: "one"},
			{Connection: 1, Direction: "client", Verb: "PUB", Subject: "$JS.ACK.WIRE.intake.1.1.1.1797000000000000000.0", Payload: "+ACK"},
		}}}
	}
	base := capture("_INBOX.First", "_INBOX.First")
	if differences := wirerecord.Compare(base, capture("_INBOX.Second", "_INBOX.Second"), wirerecord.Deltas{}); len(differences) != 0 {
		t.Fatalf("a consistent inbox rename differs: %v", differences)
	}
	if differences := wirerecord.Compare(base, capture("_INBOX.Second", "_INBOX.Third"), wirerecord.Deltas{}); len(differences) == 0 {
		t.Fatal("one deliver inbox renamed two ways compared equal")
	}
}

func captureWithInboxes(subjects ...string) wirerecord.Capture {
	operations := make([]wirerecord.Operation, 0, len(subjects))
	for i, subject := range subjects {
		operations = append(operations, wirerecord.Operation{Connection: 1, Direction: "client", Verb: "SUB", Subject: subject, SID: fmt.Sprint(i + 1)})
	}
	return wirerecord.Capture{Programs: map[string][]wirerecord.Operation{"program": operations}}
}
