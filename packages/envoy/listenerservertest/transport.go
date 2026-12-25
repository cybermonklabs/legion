package listenerservertest

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatsstream"
)

// Fixture provisions the notification stream without running a listener, so a test can control
// the listener's registration, drain and receipt actions independently of its client's work.
type Fixture struct {
	address string
	writer  string
	seed    string
	client  *bus.Client
}

func StartFixture(t *testing.T) *Fixture {
	t.Helper()
	_, address := testnats.Start(t)
	bustest.ProvisionStream(t, []string{address}, testnatsstream.Settings{})
	return &Fixture{address: address, writer: address, client: bustest.Client(t, address)}
}

// Registration and drain actions need a separate administrative identity so fixture writes do
// not broaden the grant under which the client's publications must succeed.
func StartDispatchFixture(t *testing.T, machine string) *Fixture {
	t.Helper()
	seed, public := testnats.User(t)
	grant := natsgrant.Dispatch(machine)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})
	bustest.ProvisionStream(t, []string{server.AdminURL}, testnatsstream.Settings{})
	return &Fixture{address: server.AdminURL, writer: server.URL(), seed: seed, client: bustest.Client(t, server.AdminURL)}
}

func (f *Fixture) Address() string { return f.address }

func (f *Fixture) WriterCredentials() (address, seed string) { return f.writer, f.seed }

// Publisher keeps raw bus handles private so client tests depend only on the listener boundary.
type Publisher struct {
	client *bus.Client
}

func (s *Server) Publisher(t testing.TB) *Publisher {
	t.Helper()
	return &Publisher{client: bustest.Client(t, s.natsURL)}
}

func (f *Fixture) Publisher(t testing.TB) *Publisher {
	t.Helper()
	return &Publisher{client: bustest.Client(t, f.writer, bus.WithEnvironment(testnats.SeedOnly(f.seed)))}
}

func (p *Publisher) PublishReportingDuplicateWithin(ctx context.Context, item listenerwire.Envelope) (bool, error) {
	return p.client.PublishReportingDuplicateWithin(ctx, item)
}

func (p *Publisher) DirectSendReceivedAt(ctx context.Context, session, message string, attempt int, requestKey, token string) (time.Time, string, error) {
	return p.client.DirectSendReceivedAt(ctx, session, message, attempt, requestKey, token)
}

func (p *Publisher) StreamID(ctx context.Context) (string, error) { return p.client.StreamID(ctx) }

func (p *Publisher) HolderState(ctx context.Context, role string, now func() time.Time) (listenerwire.SessionState, error) {
	read := roles.NewBuckets(p.client, roles.Windows{Now: now})
	resolution, err := roles.ResolveHolder(ctx, read, read, role)
	return resolution.HolderState, err
}

type DirectSendAttempt struct {
	Session string
	Message string
	Attempt int
}

type DirectSendPublication struct {
	StreamID string
	Sequence uint64
	EventID  string
	Epoch    string
}

type PublicationAck struct {
	Sequence  uint64
	Duplicate bool
	Resent    bool
}

func (p *Publisher) PublishEnrolledDirectSend(ctx context.Context, item listenerwire.Envelope, send listenerwire.DirectSend, epoch string) (PublicationAck, error) {
	ack, err := p.client.PublishEnrolledDirectSend(ctx, item, send, epoch)
	return PublicationAck{Sequence: ack.Sequence, Duplicate: ack.Duplicate, Resent: ack.Resent}, err
}

func (p *Publisher) RecordDirectSendOrigin(ctx context.Context, attempt DirectSendAttempt, publication DirectSendPublication) error {
	return p.client.RecordDirectSendOrigin(ctx, bus.DirectSendAttempt(attempt), bus.DirectSendPublication(publication))
}

func (p *Publisher) RecordDirectSendHandling(ctx context.Context, attempt DirectSendAttempt, publication DirectSendPublication, key, token string, at time.Time) error {
	return p.client.RecordDirectSendHandling(ctx, bus.DirectSendAttempt(attempt), bus.DirectSendPublication(publication), key, token, at)
}

func (s *Server) LastSessionCopy(t testing.TB, sessionID string) listenerwire.Envelope {
	t.Helper()
	return lastSessionCopy(t, s.client, sessionID)
}

func (f *Fixture) LastSessionCopy(t testing.TB, sessionID string) listenerwire.Envelope {
	t.Helper()
	return lastSessionCopy(t, f.client, sessionID)
}

func lastSessionCopy(t testing.TB, client *bus.Client, sessionID string) listenerwire.Envelope {
	t.Helper()
	stored, err := client.JS().GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(sessionID))
	if err != nil {
		t.Fatalf("read the copy stored for %s: %v", sessionID, err)
	}
	var item listenerwire.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil {
		t.Fatalf("decode the stored copy for %s: %v", sessionID, err)
	}
	return item
}

type StoredCopy struct {
	Sequence uint64
	Envelope listenerwire.Envelope
}

func (f *Fixture) FirstKeptCopy(ctx context.Context, role string) (StoredCopy, error) {
	stored, err := f.client.NextStoredMessage(ctx, bus.KeptRoleSubject(role), 1)
	if err != nil {
		return StoredCopy{}, err
	}
	copy := StoredCopy{Sequence: stored.Sequence}
	if err := json.Unmarshal(stored.Data, &copy.Envelope); err != nil {
		return StoredCopy{}, fmt.Errorf("decode role %s's kept copy at %d: %w", role, stored.Sequence, err)
	}
	return copy, nil
}

func (f *Fixture) NextSessionCopy(ctx context.Context, sessionID string, sequence uint64) (StoredCopy, error) {
	stored, err := f.client.NextStoredMessage(ctx, contracts.LegacyAgentSubject(sessionID), sequence)
	if err != nil {
		return StoredCopy{}, err
	}
	copy := StoredCopy{Sequence: stored.Sequence}
	if err := json.Unmarshal(stored.Data, &copy.Envelope); err != nil {
		return StoredCopy{}, err
	}
	return copy, nil
}

type DrainCursor struct {
	Kept               uint64
	Claiming           uint64
	DeadLetter         string
	ForwardUnconfirmed uint64
	EndID              string
	Sequence           uint64
	Written            time.Time
}

func (f *Fixture) WriteDrainedThrough(ctx context.Context, role string, sequence uint64) error {
	body, err := json.Marshal(bus.KeptRoleCursor{Kept: sequence})
	if err != nil {
		return err
	}
	_, err = f.client.PublishCursorAt(ctx, bus.KeptRoleCursorSubject(role), body, 0)
	return err
}

func (f *Fixture) ReadDrainCursor(ctx context.Context, role string) (DrainCursor, error) {
	stored, err := f.client.ReadKeptRoleCursor(ctx, role)
	if err != nil {
		return DrainCursor{}, err
	}
	return DrainCursor{
		Kept: stored.Cursor.Kept, Claiming: stored.Cursor.Claiming, DeadLetter: stored.Cursor.DeadLetter,
		ForwardUnconfirmed: stored.Cursor.ForwardUnconfirmed, EndID: stored.Cursor.EndID,
		Sequence: stored.Sequence, Written: stored.Written,
	}, nil
}
