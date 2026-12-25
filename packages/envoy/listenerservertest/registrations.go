package listenerservertest

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
)

// Registrations drives the real session and role registries without starting a listener's drain.
type Registrations struct {
	roles    *store.Registry
	sessions *session.SessionRegistry
	bucket   natsgo.KeyValue
	now      func() time.Time
}

func (f *Fixture) Registrations(t testing.TB, now func() time.Time) *Registrations {
	t.Helper()
	conn := testnats.Connect(t, f.address)
	t.Cleanup(conn.Close)
	bustest.Fixture(conn)
	roles := listenertest.OpenRoleRegistry(t, conn)
	sessions := listenertest.OpenSessionRegistry(t, conn, session.WithSessionClock(now))
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream for registrations: %v", err)
	}
	bucket, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	return &Registrations{roles: roles, sessions: sessions, bucket: bucket, now: now}
}

func (r *Registrations) Register(sessionID string) error {
	if err := r.sessions.Put(sessionID, session.SessionEntry{MachineID: machineID, SelfSubscribed: true}); err != nil {
		return fmt.Errorf("register %s: %w", sessionID, err)
	}
	return nil
}

func (r *Registrations) Claim(sessionID, role string) error {
	if _, _, err := r.roles.SetRole(sessionID, machineID, role, false); err != nil {
		return fmt.Errorf("claim %s for %s: %w", role, sessionID, err)
	}
	return nil
}

func (r *Registrations) ClaimUnresponsive(sessionID, role string) error {
	if err := r.Claim(sessionID, role); err != nil {
		return err
	}
	return r.age(sessionID, session.LiveWindow+time.Minute)
}

func (r *Registrations) Lapse(sessionID string) error {
	return r.age(sessionID, session.LiveWindow+time.Minute+session.GoneHorizon)
}

func (r *Registrations) age(sessionID string, age time.Duration) error {
	record, err := json.Marshal(session.SessionEntry{SelfSubscribed: true, UpdatedAt: r.now().Add(-age).UnixMilli()})
	if err != nil {
		return fmt.Errorf("encode the record of %s: %w", sessionID, err)
	}
	if _, err := r.bucket.Put(sessionID, record); err != nil {
		return fmt.Errorf("register %s as last seen %s ago: %w", sessionID, age, err)
	}
	return nil
}
