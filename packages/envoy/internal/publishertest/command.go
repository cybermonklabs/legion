package publishertest

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// StreamConfig returns the settings this build declares for the notification stream.
func StreamConfig() natsgo.StreamConfig { return bus.StreamConfig() }

// StreamCarriedSubjects returns the subjects this build declares on the notification stream.
func StreamCarriedSubjects() []string { return bus.StreamCarriedSubjects() }

// ClickHouseDurableConfig returns the settings this build declares for the event store's durable
// on the notification stream.
func ClickHouseDurableConfig() natsgo.ConsumerConfig { return bus.ClickHouseDurableConfig() }

// CreateCIDurable makes the durable Dispatch's CI intake reads the notification stream by, with the
// settings this build declares for it.
func CreateCIDurable(t testing.TB, publisher *envoybus.Publisher) {
	t.Helper()
	if err := requireClient(t, publisher).CreateCIDurable(t.Context(), bus.DispatchCIDurableConfig()); err != nil {
		t.Fatalf("publishertest: create %s: %v", bus.DispatchCIDurable, err)
	}
}

// SessionResumeSubject returns the subject a listener stores sessionID's resume record on.
func SessionResumeSubject(sessionID string) string { return bus.SessionResumeSubject(sessionID) }

// ConnectionProbeHeader is set on a delivery that only asks whether the session still answers.
const ConnectionProbeHeader = bus.ConnectionProbeHeader

// DeliverSubject returns the subject a listener hands sessionID its messages on.
func DeliverSubject(sessionID string) string { return bus.DeliverSubject(sessionID) }

// ProvisionListenerBuckets makes the buckets a listener copies on url's server, each with replicas
// copies, and marks the server as a fixture's.
func ProvisionListenerBuckets(t testing.TB, url string, replicas int) {
	t.Helper()
	bustest.ProvisionURL(t, url, replicas)
}

// ProvisionPrivateProjects makes the declared private-projects bucket on url's server.
func ProvisionPrivateProjects(t testing.TB, url string) {
	t.Helper()
	provision(t, url, "the private-projects bucket", bustest.ProvisionPrivateProjects)
}

// ProvisionCIEvidence makes the declared CI copy and receipt streams, with their consumers, on
// url's server.
func ProvisionCIEvidence(t testing.TB, url string) {
	t.Helper()
	provision(t, url, "the CI evidence streams", bustest.ProvisionCIEvidence)
}

func provision(t testing.TB, url, what string, declare func(natsgo.JetStreamContext, int) error) {
	t.Helper()
	conn := testnats.Connect(t, url)
	defer conn.Close()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("publishertest: open JetStream: %v", err)
	}
	if err := declare(js, 1); err != nil {
		t.Fatalf("publishertest: provision %s: %v", what, err)
	}
}

// ConnectEventPublisher opens a publisher for the events a test sends in the listener's place. Each
// publish waits for its acknowledgement until the test gives up, not for the transport's own bound.
func ConnectEventPublisher(t testing.TB, url string) *envoybus.Publisher {
	t.Helper()
	client, err := bus.Connect([]string{url}, bus.WithName(t.Name()),
		bus.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())),
		bus.WithPublishAcknowledgementClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	if err != nil {
		t.Fatalf("publishertest: connect the event publisher: %v", err)
	}
	t.Cleanup(client.Close)
	return publisherOver(t, client)
}

// ServerIntervals sets how often a server's publisher repeats its own traffic. A zero field keeps
// the server's interval.
type ServerIntervals struct {
	// Ping is the time between the pings that find a silent cut.
	Ping time.Duration
	// SubjectsRefresh is the time between reads of the notification stream's subjects.
	SubjectsRefresh time.Duration
}

// ConnectServer opens the publisher Dispatch's server opens on url, and returns once it is
// connected and has finished the work it starts at a connection. Its log lines stay out of the
// process's default logger.
func ConnectServer(t testing.TB, url string, environment func(string) (string, bool), every ServerIntervals) *envoybus.Publisher {
	t.Helper()
	logged := &logtest.Buffer{}
	options := []bus.ConnectOption{bus.WithName("dispatch"), bus.WithEnvironment(environment), bus.WithConnectInBackground(),
		bus.WithSilentCutDetection(), bus.WithLogger(slog.New(slog.NewJSONHandler(logged, nil)))}
	if every.Ping != 0 {
		options = append(options, bus.WithSilentCutPingInterval(every.Ping))
	}
	if every.SubjectsRefresh != 0 {
		options = append(options, bus.WithStreamSubjectsRefresh(every.SubjectsRefresh))
	}
	client, err := bus.Connect([]string{url}, options...)
	if err != nil {
		t.Fatalf("publishertest: connect the server's publisher: %v", err)
	}
	t.Cleanup(client.Close)
	testwait.Until(t, "the server's publisher to connect and read the deployed subjects", func() (string, bool) {
		if client.Connected() && client.HookedConnectionEvents() >= 1 {
			return "", true
		}
		return fmt.Sprintf("connected %t, hooked events %d, logged %s", client.Connected(), client.HookedConnectionEvents(), logged.String()), false
	})
	return publisherOver(t, client)
}

func publisherOver(t testing.TB, client *bus.Client) *envoybus.Publisher {
	t.Helper()
	publisher := new(envoybus.Publisher)
	value := reflect.ValueOf(publisher).Elem()
	for i := range value.NumField() {
		field := value.Field(i)
		if field.Type() == reflect.TypeFor[*bus.Client]() {
			reflect.NewAt(field.Type(), field.Addr().UnsafePointer()).Elem().Set(reflect.ValueOf(client))
			return publisher
		}
	}
	t.Fatal("publishertest: the publisher has no field for a bus client")
	return nil
}

// PublishUnflushed publishes payload on subject so that only a close of publisher's connection can
// send it, and returns the number of bytes the connection then holds unsent.
func PublishUnflushed(t testing.TB, publisher *envoybus.Publisher, subject string, payload []byte) int {
	t.Helper()
	conn := requireClient(t, publisher).Connection()
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("publishertest: flush setup traffic: %v", err)
	}
	isolateWriteBuffer(t, conn)
	if err := conn.Publish(subject, payload); err != nil {
		t.Fatalf("publishertest: publish on %s: %v", subject, err)
	}
	buffered, err := conn.Buffered()
	if err != nil {
		t.Fatalf("publishertest: read the publisher's buffered bytes: %v", err)
	}
	return buffered
}

func isolateWriteBuffer(t testing.TB, conn *natsgo.Conn) {
	t.Helper()
	state := reflect.ValueOf(conn).Elem()
	mu := state.FieldByName("mu")
	if !mu.IsValid() || mu.Type() != reflect.TypeFor[sync.RWMutex]() {
		t.Fatal("nats.go Conn no longer has its mu sync.RWMutex connection lock")
	}
	lock := (*sync.RWMutex)(mu.Addr().UnsafePointer())
	lock.Lock()
	defer lock.Unlock()

	bw := state.FieldByName("bw")
	if !bw.IsValid() || bw.Kind() != reflect.Pointer || bw.IsNil() || bw.Type().Elem().Name() != "natsWriter" {
		t.Fatal("nats.go Conn no longer has an initialized bw *natsWriter")
	}
	bw = reflect.NewAt(bw.Type(), bw.Addr().UnsafePointer()).Elem()
	writer := reflect.New(bw.Type().Elem())
	writer.Elem().Set(bw.Elem())
	buf := writer.Elem().FieldByName("bufs")
	if !buf.IsValid() || buf.Type() != reflect.TypeFor[[]byte]() || buf.Len() != 0 {
		t.Fatal("nats.go publisher does not have an empty bufs []byte after flushing setup traffic")
	}
	reflect.NewAt(buf.Type(), buf.Addr().UnsafePointer()).Elem().SetBytes(nil)
	bw.Set(writer)
}

// ConnectionClosed reports whether publisher's connection is closed for good.
func ConnectionClosed(t testing.TB, publisher *envoybus.Publisher) bool {
	t.Helper()
	return requireClient(t, publisher).Connection().IsClosed()
}

// ConsumerFilters returns the filter subject of each consumer of stream, by the consumer's name.
func (s *Stream) ConsumerFilters(ctx context.Context, stream string) (map[string]string, error) {
	consumers, err := bus.ListConsumers(ctx, s.client.Connection(), stream)
	if err != nil {
		return nil, err
	}
	filters := make(map[string]string, len(consumers))
	for _, consumer := range consumers {
		filters[consumer.Name] = consumer.Config.FilterSubject
	}
	return filters, nil
}

// ConsumerPosition is a place in a stream and in one consumer's deliveries.
type ConsumerPosition struct{ Consumer, Stream uint64 }

// ConsumerProgress is a consumer's binding and its deliveries at one read.
type ConsumerProgress struct {
	PushBound     bool
	Delivered     ConsumerPosition
	AckFloor      ConsumerPosition
	NumPending    uint64
	NumAckPending int
}

// ReadConsumer reads durable's progress on stream once, within the client's own request bound.
func (s *Stream) ReadConsumer(stream, durable string) (ConsumerProgress, error) {
	info, err := s.client.JS().ConsumerInfo(stream, durable)
	if err != nil {
		return ConsumerProgress{}, err
	}
	return ConsumerProgress{
		PushBound:     info.PushBound,
		Delivered:     ConsumerPosition{Consumer: info.Delivered.Consumer, Stream: info.Delivered.Stream},
		AckFloor:      ConsumerPosition{Consumer: info.AckFloor.Consumer, Stream: info.AckFloor.Stream},
		NumPending:    info.NumPending,
		NumAckPending: info.NumAckPending,
	}, nil
}
