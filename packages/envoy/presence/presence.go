package presence

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func Write(ctx context.Context, conn *nats.Conn, sid string, record native.Presence) (uint64, error) {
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
	revision, err := kvpublish.Put(ctx, conn, subject, value)
	if err != nil {
		return 0, writeFailure(op, err)
	}
	return revision, nil
}

// End removes the presence of one process of a session, on no condition: a process has a key of its own,
// and its clientInstanceID never comes back. It refuses an empty one, since every process of the session
// without an id has the same key.
func End(ctx context.Context, conn *nats.Conn, sid, clientInstanceID string) error {
	op := "end a presence of " + sid
	if clientInstanceID == "" {
		return &Refused{Op: op, Err: errors.New("the process has no client instance id, so its key is not its own")}
	}
	subject, err := native.PresenceKeySubject(sid, clientInstanceID)
	if err != nil {
		return &Refused{Op: op, Err: err}
	}
	if err := kvpublish.Remove(ctx, conn, subject); err != nil {
		return writeFailure(op, err)
	}
	return nil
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
