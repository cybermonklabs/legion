package envoyload

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

// relayRefusalInstance is the listener generation of a relay_refusal test on real processes.
const relayRefusalInstance = "relay-refusal-a"

// The listener's two series relay_refusal's record is compared with.
const (
	relayRefusedSeries  = `envoy_session_delivery_outcomes_total{outcome="refused"}`
	relayTooLargeSeries = `envoy_session_delivery_refusals_total{reason="too_large"}`
)

// relayRefusalDriver is the session driver of a relay_refusal test on real processes: the session
// driver on a listener build, with the harness's own connection to that listener's NATS server,
// its JetStream client and its stream reader. It reports the server's max payload, or reported
// where that is set.
type relayRefusalDriver struct {
	*ListenerSessions
	conn       *nats.Conn
	js         jetstream.JetStream
	tracker    *OfferedTracker
	reported   int64
	identities sessionIdentityPool
}

var _ RelayRefusalStream = (*relayRefusalDriver)(nil)

func (d *relayRefusalDriver) MaxPayload() int64 {
	if d.reported > 0 {
		return d.reported
	}
	return d.conn.MaxPayload()
}

func (d *relayRefusalDriver) PublishSized(ctx context.Context, subject string, size int) (StoredMessage, error) {
	return publishSized(ctx, d.js, d.tracker, subject, size)
}

func (d *relayRefusalDriver) SessionConsumer(ctx context.Context, sessionID string) (ConsumerRead, error) {
	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		return ConsumerRead{}, fmt.Errorf("session %s can have no consumer", sessionID)
	}
	consumer, err := d.js.Consumer(ctx, bus.Stream, name)
	if err != nil {
		return ConsumerRead{}, err
	}
	info := consumer.CachedInfo()
	return ConsumerRead{Consumer: name, Delivered: info.Delivered.Stream, AckFloor: info.AckFloor.Stream, At: time.Now().UTC()}, nil
}

func (d *relayRefusalDriver) sessionIdentityPool() *sessionIdentityPool { return &d.identities }

func (d *relayRefusalDriver) NextSessionID(prefix string) (string, error) {
	return d.identities.next(prefix)
}

// relayRefusalRig is an event context on real processes: a NATS server of the test's own, the
// head's listener on it, the harness's connection and stream reader, and the session driver on that
// listener, which reports reported as the max payload where it is above 0. It answers the context
// and the listener.
func relayRefusalRig(t *testing.T, reported int64) (*EventContext, *listenertest.Listener) {
	t.Helper()
	_, natsURL := testnats.Start(t)
	token := id.New()
	listener := listenertest.Start(t, listenertest.Options{NATSURL: natsURL, MachineID: "relay-refusal", Token: token})
	listener.WaitForOutput(t, `"msg":"envoy-listener ready (NATS connected)"`)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's log:\n%s", listener.Output.String())
		}
	})
	conn := testnats.Connect(t, natsURL)
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	reading, stopReading := context.WithCancel(context.Background())
	t.Cleanup(stopReading)
	tracker := NewOfferedTracker()
	if err := tracker.ObserveStream(reading, js, bus.Stream); err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	sessions, err := NewListenerSessions(ListenerSessionsConfig{
		Connect:   func(id string) (*nats.Conn, error) { return nats.Connect(natsURL, nats.Name(id)) },
		Listeners: map[string]*listenerclient.Client{relayRefusalInstance: {URL: listener.URL, Token: token, HTTP: &http.Client{Transport: transport}}},
		Seed:      1,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sessions.Close() })
	driver := &relayRefusalDriver{ListenerSessions: sessions, conn: conn, js: js, tracker: tracker, reported: reported}
	return &EventContext{Sessions: driver, Replicas: []ReplicaProcess{{MachineID: "relay-refusal", InstanceID: relayRefusalInstance, Address: listener.URL}},
		SettleBound: time.Minute}, listener
}

// runRelayRefusal runs relay_refusal with params on e.
func runRelayRefusal(t *testing.T, e *EventContext, params map[string]any) (EventRecord, error) {
	t.Helper()
	event := ScheduledEvent{Name: relayRefusalEvent, Phase: "one", Params: params}
	reserveMakerEvent(e, event)
	return RunEvent(testwait.Context(t), e, event)
}

// relay_refusal on the head's listener: each message it stores for its fresh session lies 64 bytes
// below the server's max payload, so the stream stores it and the relay refuses its frame as too
// large. The record names each message with its session, event id, stream sequence and stored
// time, none of them framed, and the listener counts exactly those refusals, outcome refused and
// reason too_large. The session ends absent, so the run's accounting counts no lost delivery.
func TestARelayRefusalRecordsEachMessageItsRelayRefusedTooLarge(t *testing.T) {
	t.Parallel()
	e, listener := relayRefusalRig(t, 0)
	record, err := runRelayRefusal(t, e, map[string]any{"reason": relayRefusalTooLarge, "count": 2})
	if err != nil || record.Outcome != "made" {
		t.Fatalf("relay_refusal: outcome %s, error %v", record.Outcome, err)
	}
	requireFaultRecordSchema(t, "relay_refusal_event", record)
	if _, ok := record.Fields["not_exercised"]; ok {
		t.Errorf("the record of too_large holds not_exercised: %v", record.Fields["not_exercised"])
	}
	session := makerField[string](t, record, "session_id")
	refused := makerField[[]RelayRefusal](t, record, "refused")
	if len(refused) != 2 {
		t.Fatalf("the record names %d refused messages, want 2: %+v", len(refused), refused)
	}
	for i, r := range refused {
		if r.Session != session || !strings.HasPrefix(r.EventID, "envoyload-maker-") || r.StoredAt.IsZero() || r.FrameSeen ||
			i > 0 && r.StreamSeq <= refused[i-1].StreamSeq {
			t.Errorf("refused[%d] is %+v, want a message of %s with its event id, stored time and a stream sequence above the one before, no frame of it seen", i, r, session)
		}
	}
	for _, series := range []string{relayRefusedSeries, relayTooLargeSeries} {
		if got, served := listener.Sample(t, series); !served || got != float64(len(refused)) {
			t.Errorf("the listener serves %s at %v (served %t), want the %d refusals the record names", series, got, served, len(refused))
		}
	}
	if i := e.specIndex(session); i < 0 || !e.SessionSpecs[i].Policy.Absent {
		t.Errorf("the session %s is not absent after the event: its spec reads %+v", session, e.SessionSpecs)
	}
}

// A frame that reaches relay_refusal's session fails the event, naming its message: with a max
// payload reported far below the server's, the message fits a frame, which the relay sends and the
// session answers, so the record says the frame was seen and the listener counts no refusal.
func TestARelayRefusalFailsOnAFrameThatReachedItsSession(t *testing.T) {
	t.Parallel()
	e, listener := relayRefusalRig(t, 64<<10)
	record, err := runRelayRefusal(t, e, map[string]any{"reason": relayRefusalTooLarge, "count": 1})
	refused := makerField[[]RelayRefusal](t, record, "refused")
	if len(refused) != 1 || !refused[0].FrameSeen {
		t.Fatalf("the record names %+v, want the one message with its frame seen", refused)
	}
	makerFailed(t, record, err, fmt.Sprintf("message %d (event %s)", refused[0].StreamSeq, refused[0].EventID))
	requireFaultRecordSchema(t, "relay_refusal_event", record)
	if got, _ := listener.Sample(t, relayRefusedSeries); got != 0 {
		t.Errorf("the listener counts %v refusals of a message it relayed, want 0", got)
	}
}

// relay_refusal of a reason no harness input causes starts and stores nothing and records the
// reason's cause under not_exercised, with no refused list. A reason the docs do not list fails,
// naming the reasons, and so does too_large at a session driver without RelayRefusalStream, before
// it starts anything.
func TestARelayRefusalOfAReasonNoStoredMessageCausesRecordsItsCause(t *testing.T) {
	t.Parallel()
	for reason, cause := range RelayRefusalsNotExercised() {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			e, s, _ := newEventTestContext(t, 0)
			record, err := runRelayRefusal(t, e, map[string]any{"reason": reason, "count": 2})
			if err != nil || record.Outcome != "made" || record.Fields["not_exercised"] != cause || len(s.calls) > 0 {
				t.Fatalf("relay_refusal of %s: outcome %s, error %v, not_exercised %v, acts %v; want made with its cause and nothing acted", reason, record.Outcome, err, record.Fields["not_exercised"], s.calls)
			}
			if _, ok := record.Fields["refused"]; ok {
				t.Errorf("the record of %s, which no harness input causes, holds refused: %v", reason, record.Fields["refused"])
			}
			requireFaultRecordSchema(t, "relay_refusal_event", record)
		})
	}
	for _, row := range []struct{ name, reason, want string }{
		{"a reason the docs do not list", "too_small", "too_large, ambiguous_key"},
		{"too_large without the driver's extension", relayRefusalTooLarge, "RelayRefusalStream"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e, s, _ := newEventTestContext(t, 0)
			record, err := runRelayRefusal(t, e, map[string]any{"reason": row.reason, "count": 2})
			makerFailed(t, record, err, row.want)
			if len(s.calls) > 0 {
				t.Errorf("relay_refusal acted %v before it failed", s.calls)
			}
			requireFaultRecordSchema(t, "relay_refusal_event", record)
		})
	}
}

// docsDeliveryRefusalReasons is each reason docs/architecture.md lists for
// envoy_session_delivery_refusals_total in its table of series, in the docs' order.
func docsDeliveryRefusalReasons(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "architecture.md"))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(data)) {
		if !strings.HasPrefix(line, "| `envoy_session_delivery_refusals_total` |") {
			continue
		}
		cells := strings.Split(line, "|")
		i := slices.IndexFunc(cells, func(c string) bool { return strings.Contains(c, "`reason`:") })
		if i < 0 {
			t.Fatalf("docs/architecture.md's row of envoy_session_delivery_refusals_total names no reason label: %s", line)
		}
		_, list, _ := strings.Cut(cells[i], "`reason`:")
		var reasons []string
		for j, part := range strings.Split(list, "`") {
			if j%2 == 1 {
				reasons = append(reasons, part)
			}
		}
		return reasons
	}
	t.Fatal("docs/architecture.md has no row of envoy_session_delivery_refusals_total")
	return nil
}

// Each reason docs/architecture.md lists for envoy_session_delivery_refusals_total is either the
// one relay_refusal makes, too_large, or named with its cause in RelayRefusalsNotExercised, and
// RelayRefusalsNotExercised names no other reason.
func TestEveryDeliveryRefusalReasonOfTheDocsIsMadeOrNamedNotExercised(t *testing.T) {
	t.Parallel()
	reasons := docsDeliveryRefusalReasons(t)
	notExercised := RelayRefusalsNotExercised()
	if !slices.Contains(reasons, relayRefusalTooLarge) {
		t.Errorf("the docs' reasons %v do not hold %s, the one relay_refusal makes", reasons, relayRefusalTooLarge)
	}
	if cause, ok := notExercised[relayRefusalTooLarge]; ok {
		t.Errorf("%s, which relay_refusal makes, is named not exercised: %s", relayRefusalTooLarge, cause)
	}
	for _, reason := range reasons {
		if reason != relayRefusalTooLarge && notExercised[reason] == "" {
			t.Errorf("the docs' reason %s is neither made nor named not exercised with its cause", reason)
		}
	}
	for reason := range notExercised {
		if !slices.Contains(reasons, reason) {
			t.Errorf("%s is named not exercised but is no reason the docs list: %v", reason, reasons)
		}
	}
}
