package presence

import (
	"context"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func Write(ctx context.Context, conn *nats.Conn, sid string, record native.Presence) (uint64, error) {
	return WriteOn(ctx, clock.Real(), conn, sid, record)
}

// WriteOn is Write whose bound of a ctx that carries no deadline, nats.go's JetStream default
// timeout, is armed on clk. The clock is there for a test that asserts that bound: it passes a
// clocktest.Fake and moves it past the bound, rather than waiting the bound out on the wall clock.
// Production calls Write.
func WriteOn(ctx context.Context, clk clock.Timeouts, conn *nats.Conn, sid string, record native.Presence) (uint64, error) {
	op := "write the presence of " + sid
	if record.SessionID != sid {
		return 0, &Refused{Op: op, Err: fmt.Errorf("the record is the presence of session %q", record.SessionID)}
	}
	subject, err := native.PresenceKeySubject(record.SessionID, record.ClientInstanceID)
	if err != nil {
		return 0, &Refused{Op: op, Err: err}
	}
	value, err := native.EncodePresence(record)
	if err != nil {
		return 0, &Refused{Op: op, Err: err}
	}
	revision, err := kvpublish.Put(ctx, clk, conn, subject, value)
	if err != nil {
		return 0, writeFailure(op, err)
	}
	return revision, nil
}

type SessionPresence struct {
	Present bool
	Entries []PresenceEntry
}

type PresenceEntry struct {
	ClientInstanceID string
	InstanceMissing  bool
	Revision         uint64
	StoredAt         time.Time
}

func (e PresenceEntry) Age(now time.Time) time.Duration {
	return now.Sub(e.StoredAt)
}

func ReadSession(ctx context.Context, js jetstream.JetStream, sid string) (SessionPresence, error) {
	entries, err := readSession(ctx, js, sid, "read the presence of "+sid)
	if err != nil {
		return SessionPresence{}, err
	}
	return SessionPresence{Present: len(entries) > 0, Entries: entries}, nil
}
