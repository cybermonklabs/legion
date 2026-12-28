package listenerservertest

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	// LiveWindow is how long after its last registration a session is live (session.LiveWindow).
	LiveWindow = session.LiveWindow
	// GoneHorizon is how long past LiveWindow a session that has not registered again is
	// unresponsive, and gone after (session.GoneHorizon).
	GoneHorizon = session.GoneHorizon
)

// Buckets writes the session and role buckets of a NATS server whose stream the test provisioned
// as a session's plugin and a listener write them, and reads them as Dispatch reads them, for the
// test of a reader that runs with no listener, such as Dispatch's outbox. Its writes go through
// the listener's own registries, on a connection of its own, and are dated by the clock the test
// gives.
type Buckets struct {
	conn     *natsgo.Conn
	client   *bus.Client
	roles    *store.Registry
	sessions *session.SessionRegistry
	now      func() time.Time
}

// OpenBuckets opens the session and role registries of the NATS server at natsURL, creating
// their buckets where they are missing, with registrations stamped by now.
func OpenBuckets(t *testing.T, natsURL string, now func() time.Time) *Buckets {
	t.Helper()
	conn := bustest.Fixture(testnats.Connect(t, natsURL))
	return &Buckets{
		conn:     conn,
		client:   bustest.Client(t, natsURL),
		roles:    listenertest.OpenRoleRegistry(t, conn),
		sessions: listenertest.OpenSessionRegistry(t, conn, session.WithSessionClock(now)),
		now:      now,
	}
}

// Register registers sessionID as a live session's plugin does, through the listener
// test-machine, and answers what went wrong rather than failing a test: a row runs it on a
// goroutine of the reader under test.
func (b *Buckets) Register(sessionID string) error {
	return b.sessions.Put(sessionID, session.SessionEntry{MachineID: machineID, SelfSubscribed: true})
}

// Claim has sessionID claim role outright through the listener test-machine, as a session's
// plugin does, and answers what went wrong as Register does.
func (b *Buckets) Claim(sessionID, role string) error {
	_, _, err := b.roles.SetRole(sessionID, machineID, role, false)
	return err
}

// RegisteredAt writes sessionID's registration as last made at at, straight into the session
// bucket: the registry stamps every registration it writes with its clock's now.
func (b *Buckets) RegisteredAt(t testing.TB, sessionID string, at time.Time) {
	t.Helper()
	record, err := json.Marshal(session.SessionEntry{SelfSubscribed: true, UpdatedAt: at.UnixMilli()})
	if err != nil {
		t.Fatalf("encode the registration of %s: %v", sessionID, err)
	}
	js, err := b.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	sessions, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	if _, err := sessions.Put(sessionID, record); err != nil {
		t.Fatalf("register %s as last seen at %s: %v", sessionID, at, err)
	}
}

// HolderState is the state of the session role's claim names, as Dispatch resolves a role's
// holder (roles.ResolveHolder) on the clock OpenBuckets was given.
func (b *Buckets) HolderState(t testing.TB, role string) listenerwire.SessionState {
	t.Helper()
	read := roles.NewBuckets(b.client, roles.Windows{Now: b.now})
	resolution, err := roles.ResolveHolder(testwait.Context(t), read, read, role)
	if err != nil {
		t.Fatalf("resolve the holder of %s: %v", role, err)
	}
	return resolution.HolderState
}

// LastStored is the last envelope the stream holds on subject.
func (b *Buckets) LastStored(t testing.TB, subject string) listenerwire.Envelope {
	t.Helper()
	return lastStored(t, b.client, subject)
}

// DrainFirstKept writes role's drain cursor at the first copy role's kept lane holds, as the
// listener's drain writes it once it has walked that copy, and returns that copy's sequence.
func (b *Buckets) DrainFirstKept(t testing.TB, role string) uint64 {
	t.Helper()
	ctx := testwait.Context(t)
	stored, err := b.client.NextStoredMessage(ctx, bus.KeptRoleSubject(role), 1)
	if err != nil || stored.Sequence == 0 {
		t.Fatalf("read the first copy on role %s's kept lane: %v", role, err)
	}
	cursor, err := json.Marshal(bus.KeptRoleCursor{Kept: stored.Sequence})
	if err != nil {
		t.Fatalf("encode the drain's cursor: %v", err)
	}
	if _, err := b.client.PublishCursorAt(ctx, bus.KeptRoleCursorSubject(role), cursor, 0); err != nil {
		t.Fatalf("write role %s's drain cursor: %v", role, err)
	}
	return stored.Sequence
}

func lastStored(t testing.TB, client *bus.Client, subject string) listenerwire.Envelope {
	t.Helper()
	stored, err := client.JS().GetLastMsg(bus.Stream, subject)
	if err != nil {
		t.Fatalf("read the copy stored on %s: %v", subject, err)
	}
	var item listenerwire.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil {
		t.Fatalf("decode the copy stored on %s, %s: %v", subject, stored.Data, err)
	}
	return item
}

// Publisher is Dispatch's bus client toward a stream: it publishes envelopes, as Dispatch does when
// it queues a message for a session no listener holds, and reads a direct Send's first handling,
// as Dispatch's accept route does.
type Publisher struct {
	client *bus.Client
}

// PublishReportingDuplicateWithin publishes item and returns once the stream has acknowledged it,
// reporting whether the stream already held it.
func (p *Publisher) PublishReportingDuplicateWithin(ctx context.Context, item listenerwire.Envelope) (bool, error) {
	return p.client.PublishReportingDuplicateWithin(ctx, item)
}

// DirectSendReceivedAt is when session first handled attempt of the direct Send of message, as the
// listener recorded it under requestKey and token, and the id of the event it handled.
func (p *Publisher) DirectSendReceivedAt(ctx context.Context, session, message string, attempt int, requestKey, token string) (time.Time, string, error) {
	return p.client.DirectSendReceivedAt(ctx, session, message, attempt, requestKey, token)
}
