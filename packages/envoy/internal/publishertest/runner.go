package publishertest

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// RunnerHub controls a runner test's stream and its publisher connection.
type RunnerHub struct {
	client *bus.Client
}

// RunnerAck is the stored publication's sequence and duplicate result.
type RunnerAck struct {
	Sequence  uint64
	Duplicate bool
}

// RunnerStream is the runner test's retained stream identity and message count.
type RunnerStream struct {
	Identity string
	Messages uint64
}

// OpenRunnerHub opens a runner publisher that reconnects promptly and whose JetStream requests and
// pulls wait for wait, or until the test gives up where wait is zero.
func OpenRunnerHub(t testing.TB, urls []string, environment func(string) (string, bool), prefix string, wait time.Duration) (*envoybus.Publisher, *RunnerHub) {
	t.Helper()
	if environment == nil {
		environment = func(string) (string, bool) { return "", false }
	}
	if wait == 0 {
		wait = bustest.AnsweredWait(t)
	}
	client, err := bus.Connect(urls, bus.WithName(t.Name()), bus.WithEnvironment(environment), bus.WithInboxPrefix(prefix),
		bus.WithPromptReconnect(), bus.WithRequestWait(wait))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	publisher := new(envoybus.Publisher)
	value := reflect.ValueOf(publisher).Elem()
	for i := range value.NumField() {
		field := value.Field(i)
		if field.Type() == reflect.TypeFor[*bus.Client]() {
			reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Set(reflect.ValueOf(client))
			return publisher, &RunnerHub{client: client}
		}
	}
	t.Fatal("publishertest: the publisher holds no bus client")
	return nil, nil
}

// ProvisionRunnerStream makes the notification stream a runner test uses.
func ProvisionRunnerStream(t testing.TB, urls []string, settings testnatsstream.Settings) {
	t.Helper()
	bustest.ProvisionStream(t, urls, settings)
}

// SetDuplicateWindow changes the runner stream's publication deduplication window.
func (h *RunnerHub) SetDuplicateWindow(t testing.TB, wait time.Duration) {
	t.Helper()
	bustest.SetStreamDuplicateWindow(t, h.client.JS(), wait)
}

// RemoveStream deletes the runner stream so the test can create a new incarnation.
func (h *RunnerHub) RemoveStream(t testing.TB) {
	t.Helper()
	bustest.RemoveStream(t, h.client.JS())
}

// Stream reads the runner stream's identity and retained message count.
func (h *RunnerHub) Stream() (RunnerStream, error) {
	info, err := h.client.JS().StreamInfo(bus.Stream)
	if err != nil {
		return RunnerStream{}, err
	}
	return RunnerStream{Identity: info.Config.Metadata[bus.StreamIDMetadataKey], Messages: info.State.Msgs}, nil
}

// RunnerInfo reads the named runner durable's declaration and progress.
func (h *RunnerHub) RunnerInfo(ctx context.Context) (*envoybus.ConsumerInfo, error) {
	info, err := h.client.DispatchDurable(bus.DispatchMergeBotRunnerDurable).Info(ctx)
	if info == nil {
		return nil, err
	}
	return &envoybus.ConsumerInfo{Stream: info.Stream, Name: info.Name, Created: info.Created,
		Config: envoybus.ConsumerConfig(info.Config), Delivered: envoybus.ConsumerSequence(info.Delivered),
		AckFloor: envoybus.ConsumerSequence(info.AckFloor), NumAckPending: info.NumAckPending,
		NumRedelivered: info.NumRedelivered, NumWaiting: info.NumWaiting, NumPending: info.NumPending, PushBound: info.PushBound}, err
}

// RunnerLeader reads the server currently leading the runner durable.
func (h *RunnerHub) RunnerLeader(ctx context.Context) (string, error) {
	info, err := h.client.JS().ConsumerInfo(bus.Stream, bus.DispatchMergeBotRunnerDurable, nats.Context(ctx))
	if err != nil || info.Cluster == nil {
		return "", err
	}
	return info.Cluster.Leader, nil
}

// CreateRunner declares the runner durable with config without replacing an existing one.
func (h *RunnerHub) CreateRunner(ctx context.Context, config envoybus.ConsumerConfig) (*envoybus.ConsumerInfo, error) {
	_, err := h.client.DispatchDurable(bus.DispatchMergeBotRunnerDurable).Create(ctx, bus.DispatchConsumerConfig(config))
	if err != nil {
		return nil, err
	}
	return h.RunnerInfo(ctx)
}

// DeleteRunner deletes the runner durable as a destructive test control.
func (h *RunnerHub) DeleteRunner(ctx context.Context) error {
	return h.client.JS().DeleteConsumer(bus.Stream, bus.DispatchMergeBotRunnerDurable, nats.Context(ctx))
}

// ConsumerNames lists every consumer so a runner restart can prove none was added or removed.
func (h *RunnerHub) ConsumerNames() []string {
	var names []string
	for name := range h.client.JS().ConsumerNames(bus.Stream) {
		names = append(names, name)
	}
	return names
}

// Publish stores bytes on subject under the supplied publication identity.
func (h *RunnerHub) Publish(subject string, data []byte, id string) (*RunnerAck, error) {
	var options []nats.PubOpt
	if id != "" {
		options = append(options, nats.MsgId(id))
	}
	ack, err := h.client.JS().Publish(subject, data, options...)
	if ack == nil {
		return nil, err
	}
	return &RunnerAck{Sequence: ack.Sequence, Duplicate: ack.Duplicate}, err
}

// MessageExists reads whether the stream still holds the exact runner sequence.
func (h *RunnerHub) MessageExists(sequence uint64) error {
	_, err := h.client.JS().GetMsg(bus.Stream, sequence)
	return err
}

// StepDown asks the runner consumer's current leader to relinquish leadership.
func (h *RunnerHub) StepDown(ctx context.Context) error {
	reply, err := h.client.Connection().RequestWithContext(ctx, "$JS.API.CONSUMER.LEADER.STEPDOWN."+bus.Stream+"."+bus.DispatchMergeBotRunnerDurable, nil)
	if err != nil {
		return err
	}
	var answer struct {
		Success bool `json:"success"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil {
		return err
	}
	if !answer.Success {
		return errors.New("publishertest: runner leader did not accept the step-down")
	}
	return nil
}

// Reconnects counts completed socket reconnects on the runner reader's connection.
func (h *RunnerHub) Reconnects() uint64 { return h.client.Connection().Stats().Reconnects }

// Reconnect drops the runner reader's socket and starts a reconnect.
func (h *RunnerHub) Reconnect() error { return h.client.Connection().ForceReconnect() }

// ConnectionState reads the runner reader's connection state.
func (h *RunnerHub) ConnectionState() (string, bool) {
	conn := h.client.Connection()
	return conn.Status().String(), conn.IsConnected()
}

// AssertRunnerDeleteRefused sends a real delete under the runner credential and checks its refusal.
func (h *RunnerHub) AssertRunnerDeleteRefused(t testing.TB) {
	t.Helper()
	conn := h.client.Connection()
	if err := conn.LastError(); err != nil {
		t.Fatalf("runner connection had an earlier error: %v", err)
	}
	subject := "$JS.API.CONSUMER.DELETE." + bus.Stream + "." + bus.DispatchMergeBotRunnerDurable
	reply := conn.NewInbox()
	sub, err := conn.SubscribeSync(reply)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()
	if err := conn.PublishRequest(subject, reply, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the runner delete to be refused", func() (string, bool) {
		err := conn.LastError()
		if err == nil {
			return "no permission violation received", false
		}
		if !errors.Is(err, nats.ErrPermissionViolation) || !strings.Contains(err.Error(), subject) {
			t.Fatalf("delete refusal = %v, want a permission violation for %s", err, subject)
		}
		return err.Error(), true
	})
}

// RunnerSourceSubjects returns the stream subjects declared for the runner's source.
func RunnerSourceSubjects() []string {
	return bus.StreamCarriedSubjects()
}
