package publishertest

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	envoystore "github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const StreamName = bus.Stream

var ErrNoStreamID = bus.ErrNoStreamID

// ProvisionStream provisions the notification stream on urls with s and returns its subjects.
func ProvisionStream(t testing.TB, urls []string, s testnatsstream.Settings) []string {
	t.Helper()
	return bustest.ProvisionStream(t, urls, s).Subjects
}

// Connect opens a public publisher on urls and waits until it is connected.
func Connect(t testing.TB, urls []string, env func(string) (string, bool), clocks envoybus.PublisherClocks) *envoybus.Publisher {
	t.Helper()
	if env == nil {
		env = func(string) (string, bool) { return "", false }
	}
	publisher, err := envoybus.ConnectPublisher(t.Name(), urls, env, "", clocks)
	if err != nil {
		t.Fatalf("publishertest: connect publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	testwait.Eventually(t, "the publisher connection", publisher.Connected)
	return publisher
}

// ConnectPromptReconnect opens a publisher whose reconnect attempts start without the ordinary delay.
func ConnectPromptReconnect(t testing.TB, urls []string, clocks envoybus.PublisherClocks) *envoybus.Publisher {
	t.Helper()
	options := []bus.ConnectOption{bus.WithName(t.Name()), bus.WithPromptReconnect()}
	if clocks.Window != nil {
		options = append(options, bus.WithWindowClock(clocks.Window))
	}
	if clocks.Acknowledgement != nil {
		options = append(options, bus.WithPublishAcknowledgementClock(clocks.Acknowledgement))
	}
	client, err := bus.Connect(urls, options...)
	if err != nil {
		t.Fatalf("publishertest: connect prompt-reconnect publisher: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	publisher := new(envoybus.Publisher)
	value := reflect.ValueOf(publisher).Elem()
	for i := range value.NumField() {
		field := value.Field(i)
		if field.Type() == reflect.TypeFor[*bus.Client]() {
			reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Set(reflect.ValueOf(client))
			return publisher
		}
	}
	t.Fatal("publishertest: publisher contains no bus client")
	return nil
}

// MarkFixture marks conn as a test fixture connection so registries may create copied buckets on it.
func MarkFixture(conn *natsgo.Conn) {
	bustest.Fixture(conn)
}

func clientWithin(owner reflect.Value) *bus.Client {
	if owner.Kind() != reflect.Pointer || owner.IsNil() || owner.Elem().Kind() != reflect.Struct {
		return nil
	}
	if owner.Type() == reflect.TypeFor[*bus.Client]() {
		return (*bus.Client)(owner.UnsafePointer())
	}
	for i := range owner.Elem().NumField() {
		if client := clientWithin(owner.Elem().Field(i)); client != nil {
			return client
		}
	}
	return nil
}

func requireClient(t testing.TB, publisher *envoybus.Publisher) *bus.Client {
	t.Helper()
	client := clientWithin(reflect.ValueOf(publisher))
	if client == nil {
		t.Fatalf("publishertest: %T holds no bus client", publisher)
	}
	return client
}

// SendMarkerOn publishes a non-stored marker message on publisher's own NATS connection so a
// subscriber on subject sees every earlier send of that connection before the marker.
func SendMarkerOn(t testing.TB, publisher *envoybus.Publisher, subject, header, value string) {
	t.Helper()
	msg := natsgo.NewMsg(subject)
	msg.Header.Set(header, value)
	msg.Header.Set(natsgo.ExpectedStreamHdr, "no-stream-stores-a-test-marker")
	if err := requireClient(t, publisher).Connection().PublishMsg(msg); err != nil {
		t.Fatalf("publishertest: publish marker to %s: %v", subject, err)
	}
}

// RoleReads resolves role claims on a public publisher's connection with a test clock.
type RoleReads struct {
	reader *roles.Buckets
}

// RoleReadsAt returns role-claim reads on publisher's connection judged by live, horizon and now.
func RoleReadsAt(publisher *envoybus.Publisher, live, horizon time.Duration, now func() time.Time) *RoleReads {
	client := clientWithin(reflect.ValueOf(publisher))
	if client == nil {
		panic("publishertest: publisher holds no bus client")
	}
	return &RoleReads{reader: roles.NewBuckets(client, roles.Windows{Live: live, Horizon: horizon, Now: now})}
}

// Resolve reads the role claim and its holder state.
func (r *RoleReads) Resolve(ctx context.Context, role string) (envoybus.RoleResolution, error) {
	read, err := roles.ResolveHolder(ctx, r.reader, r.reader, role)
	return envoybus.RoleResolution{
		State: read.State, Holder: read.Holder, HolderState: read.HolderState,
		LastSeen: read.LastSeen, ClaimRevision: read.ClaimRevision,
		HolderClientInstanceID: read.HolderClientInstanceID, HolderHandedBack: read.HolderHandedBack,
		HolderEpoch: read.HolderEpoch, HolderClaimedAt: read.HolderClaimedAt,
	}, err
}

// WatchControllerClaims wakes the project whose controller claim was written.
func (r *RoleReads) WatchControllerClaims(ctx context.Context, wake func(project string)) error {
	return r.reader.WatchControllerClaims(ctx, wake)
}

// KeptExpiries reads kept-copy expiry notices on a dedicated connection with a test window clock.
type KeptExpiries struct {
	reader *bus.KeptExpiryReader
	client *bus.Client
}

// ConnectKeptExpiries opens a kept-expiry reader with windowClock and reports its connection state.
func ConnectKeptExpiries(t testing.TB, name string, urls []string, windowClock clock.Clock) *KeptExpiries {
	t.Helper()
	var held *bus.Client
	reader, err := bus.ConnectKeptExpiryReader(urls, bus.WithName(name),
		bus.WithWindowClock(windowClock), bus.WithStartCheck(func(c *bus.Client) error {
			held = c
			return nil
		}))
	if err != nil {
		t.Fatalf("publishertest: connect kept-expiry reader: %v", err)
	}
	t.Cleanup(reader.Close)
	return &KeptExpiries{reader: reader, client: held}
}

// Next reads the first expiry notice at or after sequence.
func (r *KeptExpiries) Next(ctx context.Context, sequence uint64) (envoybus.KeptExpiryEvent, error) {
	stored, err := r.reader.Next(ctx, sequence)
	if err != nil {
		return envoybus.KeptExpiryEvent{}, err
	}
	return envoybus.KeptExpiryEvent{DeliveryID: stored.MsgID, Sequence: stored.Sequence, Subject: stored.Subject, Data: stored.Data}, nil
}

// Connected reports whether the expiry reader's connection is currently connected.
func (r *KeptExpiries) Connected() bool { return r.client != nil && r.client.Connected() }

// Close closes the expiry reader.
func (r *KeptExpiries) Close() { r.reader.Close() }

// Message is one delivered or fetched message's subject and bytes.
type Message struct {
	Subject string
	Data    []byte
}

// Stream provides behaviour-level JetStream and bucket operations for tests without exposing a
// private bus client or raw connection.
type Stream struct {
	client     *bus.Client
	subscriber *natsgo.Conn
}

// OpenStream opens a test-side admin handle on urls using env.
func OpenStream(t testing.TB, urls []string, env func(string) (string, bool)) *Stream {
	t.Helper()
	var opts []bus.ConnectOption
	if env != nil {
		opts = append(opts, bus.WithEnvironment(env))
	}
	client, err := bus.Connect(urls, opts...)
	if err != nil {
		t.Fatalf("publishertest: open stream admin: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	var sub *natsgo.Conn
	if env != nil {
		sub, err = bus.Dial("test-subscriber", urls, env)
		if err != nil {
			t.Fatalf("publishertest: dial subscriber: %v", err)
		}
		t.Cleanup(sub.Close)
	}
	return &Stream{client: client, subscriber: sub}
}

// StreamOf returns stream and bucket test behaviours on publisher's existing connection without
// exposing the private client or closing it.
func StreamOf(t testing.TB, publisher *envoybus.Publisher) *Stream {
	t.Helper()
	return &Stream{client: requireClient(t, publisher)}
}

// Granted starts an NKey-granted NATS server, provisions the notification stream and returns a
// public publisher, a behaviour-level stream helper and the grant handle.
func Granted(t testing.TB, allow ...string) (*envoybus.Publisher, *Stream, *testnats.NkeyGrant) {
	t.Helper()
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, allow...)
	urls := []string{grant.URL}
	env := testnats.SeedOnly(seed)
	ProvisionStream(t, urls, testnatsstream.Settings{Environment: env})
	publisher := Connect(t, urls, env, envoybus.PublisherClocks{})
	stream := OpenStream(t, urls, env)
	return publisher, stream, grant
}

func (s *Stream) subConn() *natsgo.Conn {
	if s.subscriber != nil {
		return s.subscriber
	}
	return s.client.Connection()
}

// MaxPayload returns the server's negotiated maximum payload size in bytes.
func (s *Stream) MaxPayload() int64 { return s.subConn().MaxPayload() }

// Subscribe subscribes to subject and returns a channel of received messages.
func (s *Stream) Subscribe(t testing.TB, subject string) <-chan Message {
	t.Helper()
	out := make(chan Message, 16)
	if _, err := s.subConn().Subscribe(subject, func(msg *natsgo.Msg) {
		out <- Message{Subject: msg.Subject, Data: msg.Data}
	}); err != nil {
		t.Fatalf("publishertest: subscribe %s: %v", subject, err)
	}
	s.Flush(t)
	return out
}

// Flush flushes pending protocol traffic on the subscriber connection.
func (s *Stream) Flush(t testing.TB) {
	t.Helper()
	if err := s.subConn().FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("publishertest: flush subscriber: %v", err)
	}
	delivered := make(chan struct{})
	if err := s.subConn().Barrier(func() { close(delivered) }); err != nil {
		t.Fatalf("publishertest: wait for subscriber callbacks: %v", err)
	}
	testwait.Receive(t, "subscriber callbacks before the flush", delivered)
}

// StoredCount returns the number of messages the notification stream holds matching filter.
func (s *Stream) StoredCount(t testing.TB, filter string) uint64 {
	t.Helper()
	info, err := s.client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: filter})
	if err != nil {
		t.Fatalf("publishertest: read stream info: %v", err)
	}
	var total uint64
	for _, count := range info.State.Subjects {
		total += count
	}
	return total
}

// LastSequence returns the notification stream's current last sequence.
func (s *Stream) LastSequence(t testing.TB) uint64 {
	t.Helper()
	info, err := s.client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("publishertest: read stream last sequence: %v", err)
	}
	return info.State.LastSeq
}

func toPublicStored(read bus.StoredMessage) envoybus.StoredMessage {
	return envoybus.StoredMessage{
		Sequence: read.Sequence, Subject: read.Subject, Time: read.Time, Data: read.Data, MsgID: read.MsgID,
		Keep: envoybus.Keep{
			For: read.Keep.For, Key: read.Keep.Key, Since: read.Keep.Since, Receipts: read.Keep.Receipts,
			Receipt: envoybus.KeptReceipt(read.Keep.Receipt),
		},
	}
}

// NextStored reads the first stored message on subject at or after seq.
func (s *Stream) NextStored(t testing.TB, ctx context.Context, subject string, seq uint64) (envoybus.StoredMessage, error) {
	t.Helper()
	read, err := s.client.NextStoredMessage(ctx, subject, seq)
	return toPublicStored(read), err
}

// LastStored reads the last stored message on subject.
func (s *Stream) LastStored(t testing.TB, ctx context.Context, subject string) (envoybus.StoredMessage, error) {
	t.Helper()
	read, err := s.client.LastStoredMessage(ctx, subject)
	return toPublicStored(read), err
}

// StoredMessages walks every stored message on subject in stream sequence order.
func (s *Stream) StoredMessages(t testing.TB, ctx context.Context, subject string) []envoybus.StoredMessage {
	t.Helper()
	var items []envoybus.StoredMessage
	for seq := uint64(1); ; {
		stored, err := s.client.NextStoredMessage(ctx, subject, seq)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return items
		}
		if err != nil {
			t.Fatalf("publishertest: read %s after %d: %v", subject, seq, err)
		}
		items = append(items, toPublicStored(stored))
		seq = stored.Sequence + 1
	}
}

// FetchDurable creates durable filtering filter on the notification stream, verifies pending count
// equals want, fetches and acks want messages when want > 0, and returns them.
func (s *Stream) FetchDurable(t testing.TB, ctx context.Context, durable, filter string, want int) []Message {
	t.Helper()
	js := s.client.JS()
	consumer, err := js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: durable, FilterSubject: filter, AckPolicy: natsgo.AckExplicitPolicy,
	})
	if err != nil {
		t.Fatalf("publishertest: add consumer %s for %s: %v", durable, filter, err)
	}
	if consumer.NumPending != uint64(want) {
		t.Fatalf("publishertest: %s has %d pending messages, want %d", filter, consumer.NumPending, want)
	}
	if want == 0 {
		return nil
	}
	sub, err := js.PullSubscribe(filter, durable, natsgo.Bind(bus.Stream, durable))
	if err != nil {
		t.Fatalf("publishertest: bind %s to %s: %v", durable, filter, err)
	}
	t.Cleanup(func() {
		if err := sub.Unsubscribe(); err != nil {
			t.Errorf("publishertest: unsubscribe %s: %v", durable, err)
		}
	})
	msgs, err := sub.Fetch(want, natsgo.Context(ctx))
	if err != nil || len(msgs) != want {
		t.Fatalf("publishertest: fetch %d from %s: got %d (%v)", want, filter, len(msgs), err)
	}
	out := make([]Message, len(msgs))
	for i, m := range msgs {
		out[i] = Message{Subject: m.Subject, Data: m.Data}
		if err := m.AckSync(natsgo.Context(ctx)); err != nil {
			t.Fatalf("publishertest: ack %s: %v", m.Subject, err)
		}
	}
	return out
}

// SetSubjects updates the notification stream's subject list and returns an idempotent restore func.
func (s *Stream) SetSubjects(t testing.TB, subjects []string) func() {
	t.Helper()
	prev := bustest.SetStreamSubjects(t, s.client.JS(), subjects)
	restore := sync.OnceFunc(func() { bustest.SetStreamSubjects(t, s.client.JS(), prev.Subjects) })
	t.Cleanup(restore)
	return restore
}

// NarrowAgentCapture replaces notifications.agent.> with only holders' legacy agent subjects.
func (s *Stream) NarrowAgentCapture(t testing.TB, holders ...string) func() {
	t.Helper()
	info, err := s.client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("publishertest: read stream subjects: %v", err)
	}
	narrowed := slices.DeleteFunc(slices.Clone(info.Config.Subjects), func(subject string) bool {
		return subject == contracts.AgentTopicPrefix+">"
	})
	for _, holder := range holders {
		narrowed = append(narrowed, contracts.LegacyAgentSubject(holder))
	}
	return s.SetSubjects(t, narrowed)
}

// Fill fills the notification stream to capacity.
func (s *Stream) Fill(t *testing.T) {
	t.Helper()
	bustest.FillStream(t, s.client)
}

// PublishStoredAs stores item on subject under msgID.
func (s *Stream) PublishStoredAs(t testing.TB, ctx context.Context, subject string, item contracts.Envelope, msgID string) {
	t.Helper()
	if err := s.client.PublishStoredAs(ctx, subject, item, msgID); err != nil {
		t.Fatalf("publishertest: store %s under %q: %v", subject, msgID, err)
	}
}

// Purge deletes all messages in the notification stream.
func (s *Stream) Purge(t testing.TB) {
	t.Helper()
	if err := s.client.JS().PurgeStream(bus.Stream); err != nil {
		t.Fatalf("publishertest: purge stream: %v", err)
	}
}

// StreamMsgCount returns the message count of stream name.
func (s *Stream) StreamMsgCount(t testing.TB, name string) uint64 {
	t.Helper()
	info, err := s.client.JS().StreamInfo(name)
	if err != nil {
		t.Fatalf("publishertest: read stream %s: %v", name, err)
	}
	return info.State.Msgs
}

// IsKeptRoleSubject reports whether subject is on a role's kept lane.
func IsKeptRoleSubject(subject string) bool {
	return strings.HasPrefix(subject, bus.KeptRoleSubjectPrefix)
}

// StreamMessages reads every message in the notification stream on conn in stream order.
func StreamMessages(t testing.TB, conn *natsgo.Conn) []*natsgo.RawStreamMsg {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("publishertest: open JetStream: %v", err)
	}
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("publishertest: read stream: %v", err)
	}
	if info.State.Msgs == 0 {
		return nil
	}
	sub, err := js.SubscribeSync(">", natsgo.BindStream(bus.Stream), natsgo.OrderedConsumer(), natsgo.StartSequence(info.State.FirstSeq))
	if err != nil {
		t.Fatalf("publishertest: subscribe to stream snapshot: %v", err)
	}
	defer func() {
		if err := sub.Unsubscribe(); err != nil {
			t.Errorf("publishertest: unsubscribe stream snapshot: %v", err)
		}
	}()
	ctx := testwait.Context(t)
	messages := make([]*natsgo.RawStreamMsg, 0, info.State.Msgs)
	for sequence := info.State.FirstSeq; sequence <= info.State.LastSeq; sequence++ {
		msg, err := sub.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatalf("publishertest: read stream message %d: %v", sequence, err)
		}
		meta, err := msg.Metadata()
		if err != nil {
			t.Fatalf("publishertest: read metadata for message %d: %v", sequence, err)
		}
		if meta.Sequence.Stream != sequence {
			t.Fatalf("publishertest: stream sequence = %d, want %d", meta.Sequence.Stream, sequence)
		}
		messages = append(messages, &natsgo.RawStreamMsg{
			Subject: msg.Subject, Sequence: sequence, Header: msg.Header, Data: msg.Data, Time: meta.Timestamp,
		})
	}
	return messages
}

// PurgeBefore purges messages below seq from the notification stream.
func (s *Stream) PurgeBefore(t testing.TB, seq uint64) {
	t.Helper()
	if err := s.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: seq}); err != nil {
		t.Fatalf("publishertest: purge stream before %d: %v", seq, err)
	}
}

// DeleteMsg deletes the message at seq from the notification stream.
func (s *Stream) DeleteMsg(t testing.TB, seq uint64) {
	t.Helper()
	if err := s.client.JS().DeleteMsg(bus.Stream, seq); err != nil {
		t.Fatalf("publishertest: delete message %d: %v", seq, err)
	}
}

// RemoveStream deletes the notification stream.
func (s *Stream) RemoveStream(t testing.TB) {
	t.Helper()
	bustest.RemoveStream(t, s.client.JS())
}

// RemoveStreamNamed deletes stream name.
func (s *Stream) RemoveStreamNamed(t testing.TB, name string) {
	t.Helper()
	bustest.RemoveStreamNamed(t, s.client.JS(), name)
}

// TakeSubjectsInto creates stream name capturing subjects.
func (s *Stream) TakeSubjectsInto(t testing.TB, name string, subjects []string) {
	t.Helper()
	bustest.TakeSubjectsInto(t, s.client.Connection(), name, subjects)
}

// PublishRaw publishes raw bytes directly to subject with optional msgID and returns the sequence.
func (s *Stream) PublishRaw(t testing.TB, subject string, data []byte, msgID string) uint64 {
	t.Helper()
	var opts []natsgo.PubOpt
	if msgID != "" {
		opts = append(opts, natsgo.MsgId(msgID))
	}
	ack, err := s.client.JS().Publish(subject, data, opts...)
	if err != nil {
		t.Fatalf("publishertest: publish to %s: %v", subject, err)
	}
	return ack.Sequence
}

// PublishKeptExpiry stores an expiry notice on the notification stream.
func (s *Stream) PublishKeptExpiry(t testing.TB, ctx context.Context, notice envoybus.KeptCopyExpiry) {
	t.Helper()
	if err := s.client.PublishKeptCopyExpiry(ctx, bus.KeptCopyExpiry(notice)); err != nil {
		t.Fatalf("publishertest: store expiry notice for %s/%d: %v", notice.Role, notice.Sequence, err)
	}
}

// PublishKeptCopy stores a kept envelope on role's kept lane under msgID.
func (s *Stream) PublishKeptCopy(t testing.TB, ctx context.Context, role string, item contracts.Envelope, msgID string, keep envoybus.Keep) {
	t.Helper()
	k := bus.Keep{For: keep.For, Key: keep.Key, Since: keep.Since, Receipts: keep.Receipts, Receipt: bus.KeptReceipt(keep.Receipt)}
	if _, err := s.client.PublishStoredAckKeptFor(ctx, bus.KeptRoleSubject(role), item, msgID, k); err != nil {
		t.Fatalf("publishertest: keep copy on %s: %v", role, err)
	}
}

// PutSessionRecord writes raw session bucket bytes for holder.
func (s *Stream) PutSessionRecord(t testing.TB, holder string, record []byte) {
	t.Helper()
	kv, err := s.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("publishertest: open session bucket: %v", err)
	}
	if _, err := kv.Put(holder, record); err != nil {
		t.Fatalf("publishertest: put session %s: %v", holder, err)
	}
}

// SessionRecord reads a session's raw registration bytes.
func (s *Stream) SessionRecord(t testing.TB, holder string) ([]byte, error) {
	t.Helper()
	kv, err := s.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		return nil, err
	}
	entry, err := kv.Get(holder)
	if err != nil {
		return nil, err
	}
	return entry.Value(), nil
}

// ExpireSessionRecord purges holder's key from the session bucket without leaving a delete marker.
func (s *Stream) ExpireSessionRecord(t testing.TB, holder string) {
	t.Helper()
	kv, err := s.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("publishertest: open session bucket: %v", err)
	}
	if _, err := kv.Get(holder); err != nil {
		t.Fatalf("publishertest: confirm session %s exists: %v", holder, err)
	}
	if err := s.client.JS().PurgeStream("KV_"+bus.SessionBucket, &natsgo.StreamPurgeRequest{
		Subject: testnats.KVSubject(bus.SessionBucket, holder),
	}); err != nil {
		t.Fatalf("publishertest: purge session %s: %v", holder, err)
	}
}

// SeedRoleHolders creates the role and session buckets and seeds role -> holder mappings at at.
func (s *Stream) SeedRoleHolders(t testing.TB, holders map[string]string, at time.Time) {
	t.Helper()
	stamp := at.UnixMilli()
	claims := bustest.OpenTestBucket(t, s.client, natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: natsgo.FileStorage})
	sessions := bustest.OpenTestBucket(t, s.client, natsgo.KeyValueConfig{Bucket: bus.SessionBucket, Storage: natsgo.FileStorage})
	put := func(kv bus.KeyValue, key string, entry any) {
		t.Helper()
		value, err := json.Marshal(entry)
		if err != nil {
			t.Fatalf("publishertest: encode %q: %v", key, err)
		}
		if _, err := kv.Put(key, value); err != nil {
			t.Fatalf("publishertest: write %q: %v", key, err)
		}
	}
	for role, holder := range holders {
		put(claims, envoystore.RoleClaimKeyOf(role), envoystore.RoleClaim{
			HolderSessionID: holder, ClaimedAt: stamp, RenewedAt: stamp,
		})
		put(sessions, holder, session.SessionEntry{
			SessionID: holder, MachineID: "test-machine", UpdatedAt: stamp, SelfSubscribed: true,
		})
	}
}

// SubscribeRelay subscribes to sessionID's delivery relay subject and returns a close function.
func SubscribeRelay(t testing.TB, url, sessionID string, respond func() []byte) func() {
	t.Helper()
	conn := testnats.Connect(t, url)
	if _, err := conn.Subscribe(bus.DeliverSubject(sessionID), func(msg *natsgo.Msg) {
		_ = msg.Respond(respond())
	}); err != nil {
		t.Fatalf("publishertest: subscribe relay for %s: %v", sessionID, err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("publishertest: flush relay for %s: %v", sessionID, err)
	}
	return conn.Close
}

// ProbeRelay probes sessionID's delivery relay subject on url.
func ProbeRelay(ctx context.Context, t testing.TB, url, sessionID string) error {
	t.Helper()
	conn := testnats.Connect(t, url)
	defer conn.Close()
	msg := natsgo.NewMsg(bus.DeliverSubject(sessionID))
	msg.Header.Set(bus.ConnectionProbeHeader, "1")
	_, err := conn.RequestMsgWithContext(ctx, msg)
	return err
}

// AwaitNoRelay waits until sessionID's delivery relay subject has no responder on url.
func AwaitNoRelay(t testing.TB, url, sessionID string) {
	t.Helper()
	conn := testnats.Connect(t, url)
	defer conn.Close()
	testnats.AwaitNoSubscription(t, conn, bus.DeliverSubject(sessionID))
	msg := natsgo.NewMsg(bus.DeliverSubject(sessionID))
	msg.Header.Set(bus.ConnectionProbeHeader, "1")
	if _, err := conn.RequestMsgWithContext(testwait.Context(t), msg); !errors.Is(err, natsgo.ErrNoResponders) {
		t.Fatalf("publishertest: probe %s after close: %v, want no responders", sessionID, err)
	}
}
