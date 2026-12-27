package publishertest

import (
	"context"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ConnectOwningStream opens the publisher a listener opens on urls: it makes the notification
// stream, at one copy, and keeps its settings while it is open. The returned Stream reads and
// changes streams on the same connection.
func ConnectOwningStream(t testing.TB, urls []string, name string) (*envoybus.Publisher, *Stream) {
	t.Helper()
	if name == "" {
		name = t.Name()
	}
	client, err := bus.ConnectOwningStream(urls, bus.WithName(name), bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("publishertest: connect the stream's owner: %v", err)
	}
	testcleanup.Add(t, func() { bustest.Close(t, client) })
	return publisherOver(t, client), &Stream{client: client}
}

// OpenAnswered opens a publisher, and a Stream on its connection, whose start and requests wait
// until the test gives up instead of the transport's own bounds.
func OpenAnswered(t testing.TB, url string, environment func(string) (string, bool)) (*envoybus.Publisher, *Stream) {
	t.Helper()
	client := bustest.Client(t, url, bustest.Answered(t, bus.WithEnvironment(environment))...)
	return publisherOver(t, client), &Stream{client: client}
}

// OpenHeld opens a publisher, and a Stream on its connection, as OpenAnswered does, and also holds
// the clock its bucket calls are bounded on until the test gives up.
func OpenHeld(t testing.TB, url string, environment func(string) (string, bool)) (*envoybus.Publisher, *Stream) {
	t.Helper()
	client := bustest.HeldClient(t, url, bus.WithEnvironment(environment))
	return publisherOver(t, client), &Stream{client: client}
}

// SetLimits gives the notification stream the settings this build declares, at one copy, and makes
// it refuse a publish past maxBytes bytes or maxMessages messages. A limit of -1 is no limit.
func (s *Stream) SetLimits(t testing.TB, maxBytes, maxMessages int64) {
	t.Helper()
	config := bus.StreamConfig()
	config.Replicas, config.Discard = 1, natsgo.DiscardNew
	config.MaxBytes, config.MaxMsgs = maxBytes, maxMessages
	if _, err := s.client.JS().UpdateStream(&config, testnats.MaxWait(t)); err != nil {
		t.Fatalf("publishertest: limit %s to %d bytes and %d messages: %v", config.Name, maxBytes, maxMessages, err)
	}
}

// StreamState is when a stream was made, what it holds and how many consumers it has.
type StreamState struct {
	Created                            time.Time
	FirstSeq, LastSeq, Messages, Bytes uint64
	Consumers                          int
}

// StateOf reads the state of the stream name.
func (s *Stream) StateOf(t testing.TB, name string) StreamState {
	t.Helper()
	info, err := s.client.JS().StreamInfo(name, testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("publishertest: read the state of %s: %v", name, err)
	}
	return StreamState{
		Created: info.Created, FirstSeq: info.State.FirstSeq, LastSeq: info.State.LastSeq,
		Messages: info.State.Msgs, Bytes: info.State.Bytes, Consumers: info.State.Consumers,
	}
}

// MessagesFrom reads each message the notification stream holds at or after from, oldest first. It
// fails the test where a sequence in that range holds no message.
func (s *Stream) MessagesFrom(t testing.TB, from uint64) []envoybus.StoredMessage {
	t.Helper()
	state := s.StateOf(t, bus.Stream)
	var held []envoybus.StoredMessage
	for seq := max(from, state.FirstSeq); seq <= state.LastSeq && state.Messages > 0; seq++ {
		message, err := s.client.JS().GetMsg(bus.Stream, seq, testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("publishertest: read the message at %d: %v", seq, err)
		}
		held = append(held, envoybus.StoredMessage{Sequence: message.Sequence, Subject: message.Subject,
			Time: message.Time, Data: message.Data, MsgID: message.Header.Get(natsgo.MsgIdHdr)})
	}
	return held
}

// MessageAt reads the notification message stored at seq, returning an error if that sequence is absent.
func (s *Stream) MessageAt(seq uint64) (envoybus.StoredMessage, error) {
	message, err := s.client.JS().GetMsg(bus.Stream, seq)
	if err != nil {
		return envoybus.StoredMessage{}, err
	}
	return envoybus.StoredMessage{Sequence: message.Sequence, Subject: message.Subject,
		Time: message.Time, Data: message.Data, MsgID: message.Header.Get(natsgo.MsgIdHdr)}, nil
}

// EnsureReceiptConsumer declares the dedicated CI receipt consumer with an explicit acknowledgement policy.
func (s *Stream) EnsureReceiptConsumer(t testing.TB) {
	t.Helper()
	if _, err := s.client.JS().AddConsumer(cievidence.ReceiptsStream, &natsgo.ConsumerConfig{
		Durable: cievidence.ReceiptsDurable, FilterSubject: cievidence.ReceiptsSubjects, AckPolicy: natsgo.AckExplicitPolicy,
	}); err != nil {
		t.Fatalf("publishertest: declare the dedicated receipt consumer: %v", err)
	}
}

// StoreRaw stores data on subject and returns its sequence, or the hub's refusal. It fails no test,
// so a handler outside the test's goroutine can call it.
func (s *Stream) StoreRaw(subject string, data []byte) (uint64, error) {
	ack, err := s.client.JS().Publish(subject, data)
	if err != nil {
		return 0, err
	}
	return ack.Sequence, nil
}

// PurgeStreamBefore deletes the messages of the stream name below seq.
func (s *Stream) PurgeStreamBefore(t testing.TB, name string, seq uint64) {
	t.Helper()
	if err := s.client.JS().PurgeStream(name, &natsgo.StreamPurgeRequest{Sequence: seq}); err != nil {
		t.Fatalf("publishertest: purge %s before %d: %v", name, seq, err)
	}
}

// AcknowledgeNext takes the next want messages of the pull consumer durable, which reads filter on
// the stream name, and returns once the server has stored the acknowledgement of each.
func (s *Stream) AcknowledgeNext(t testing.TB, ctx context.Context, name, durable, filter string, want int) {
	t.Helper()
	sub, err := s.client.JS().PullSubscribe(filter, "", natsgo.Bind(name, durable))
	if err != nil {
		t.Fatalf("publishertest: bind %s on %s: %v", durable, name, err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	batch, err := sub.Fetch(want, natsgo.Context(ctx))
	if err != nil || len(batch) != want {
		t.Fatalf("publishertest: fetch %d messages of %s: got %d, %v", want, durable, len(batch), err)
	}
	for _, message := range batch {
		if err := message.AckSync(natsgo.Context(ctx)); err != nil {
			t.Fatalf("publishertest: acknowledge a message of %s: %v", durable, err)
		}
	}
}

// HoldDeliveryDurable makes Dispatch's delivery durable and holds it as an intake of an earlier
// build does: a subscriber that acknowledges every message and does nothing else with it. The
// returned function lets the durable go and returns once the server shows no subscriber on it.
func (s *Stream) HoldDeliveryDurable(t testing.TB) (letGo func()) {
	t.Helper()
	inbox := natsgo.NewInbox()
	holder, err := s.client.Connection().Subscribe(inbox, func(message *natsgo.Msg) { _ = message.Ack() })
	if err != nil {
		t.Fatalf("publishertest: subscribe the durable's holder: %v", err)
	}
	if _, err := s.client.JS().AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: bus.DispatchDeliveryDurable, DeliverSubject: inbox, FilterSubject: "notifications.github.>",
		AckPolicy: natsgo.AckExplicitPolicy,
	}); err != nil {
		t.Fatalf("publishertest: make the durable the holder reads: %v", err)
	}
	return func() {
		t.Helper()
		if err := holder.Unsubscribe(); err != nil {
			t.Fatalf("publishertest: let the delivery durable go: %v", err)
		}
		testwait.Until(t, "the holder to let the delivery durable go", func() (bool, bool) {
			info, err := s.client.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
			return true, err == nil && !info.PushBound
		})
	}
}

// CIRecordBucket writes raw CI head records in the listener's place.
type CIRecordBucket struct{ bucket bus.KeyValue }

// OpenCIRecordBucket makes an empty CI record bucket, held in memory, on publisher's connection.
func OpenCIRecordBucket(t testing.TB, publisher *envoybus.Publisher) *CIRecordBucket {
	t.Helper()
	return &CIRecordBucket{bucket: bustest.OpenTestBucket(t, requireClient(t, publisher), natsgo.KeyValueConfig{
		Bucket: bus.CIStateBucket, Storage: natsgo.MemoryStorage, History: 1,
	})}
}

// Put stores value under key.
func (b *CIRecordBucket) Put(ctx context.Context, key string, value []byte) error {
	_, err := b.bucket.PutWithin(ctx, key, value)
	return err
}

// AwaitConnectionWork waits until publisher has connected and finished the work it starts at a
// connection.
func AwaitConnectionWork(t testing.TB, publisher *envoybus.Publisher) {
	t.Helper()
	client := requireClient(t, publisher)
	testwait.Eventually(t, "the publisher to connect and read the deployed subjects", func() bool {
		return client.HookedConnectionEvents() != 0
	})
}

// StalledWrite is a publisher's connection with a socket write that cannot end, which holds the
// connection's lock.
type StalledWrite struct{ conn *natsgo.Conn }

// StallWrite stalls a write of publisher's connection, which dialled hold's address, until the test
// ends.
func StallWrite(t *testing.T, publisher *envoybus.Publisher, hold *testnats.HandshakeHold) *StalledWrite {
	t.Helper()
	conn := requireClient(t, publisher).Connection()
	hold.HoldStalledWrite(t, conn)
	return &StalledWrite{conn: conn}
}

// RequireLockHeld fails the test where the write no longer holds the connection's lock.
func (w *StalledWrite) RequireLockHeld(t testing.TB) {
	t.Helper()
	testnats.RequireLockHeld(t, w.conn)
}

// WebhookCopyPublisher is WebhookPublisher's publication with the listener's storage of CI copies
// and receipts.
type WebhookCopyPublisher struct{ webhookPublisher }

// WebhookCopies returns the listener's publication, CI copies included, on publisher's connection.
func WebhookCopies(t testing.TB, publisher *envoybus.Publisher) WebhookCopyPublisher {
	t.Helper()
	return WebhookCopyPublisher{webhookPublisher{client: requireClient(t, publisher)}}
}

// PublishStoredEachWithin stores item on stream under privateKey and returns its sequence.
func (p WebhookCopyPublisher) PublishStoredEachWithin(ctx context.Context, item contracts.Envelope, stream, privateKey string, published func(topic string, duplicate, resent bool, size int)) (uint64, error) {
	return p.client.PublishStoredEachWithin(ctx, item, stream, privateKey, published)
}
