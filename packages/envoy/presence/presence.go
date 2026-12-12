package presence

import (
	"context"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Write is the one write of a client instance's presence: record, which must be session sid's,
// encoded by native.EncodePresence and put under its key (native.PresenceKey) in kv, the
// envoy_presence bucket the caller opened. It returns the revision the bucket stored it at. A
// record the codec refuses, or one of another session, is refused before anything is sent.
//
// Write takes the bucket's handle alone, which gives no reach to the connection's asynchronous
// errors. The server drops a put the connection's grant does not cover and tells only the
// connection, so Write answers such a put as an *Outage once ctx ends, never as *Refused.
func Write(ctx context.Context, kv jetstream.KeyValue, sid string, record native.Presence) (uint64, error) {
	op := "write the presence of " + sid
	if record.SessionID != sid {
		return 0, &Refused{Op: op, Err: fmt.Errorf("the record is the presence of session %q", record.SessionID)}
	}
	key, err := record.Key()
	if err != nil {
		return 0, &Refused{Op: op, Err: err}
	}
	value, err := native.EncodePresence(record)
	if err != nil {
		return 0, &Refused{Op: op, Err: err}
	}
	revision, err := kv.Put(ctx, key, value)
	if err != nil {
		return 0, publishFailure(ctx, op, err, nil, nil, func(ctx context.Context) error {
			_, err := kv.Status(ctx)
			return err
		})
	}
	return revision, nil
}

// SessionPresence is what the envoy_presence bucket holds for one session: Present is false when
// it holds no entry, and otherwise Entries holds one entry for each client instance, in the order
// the bucket stored them.
type SessionPresence struct {
	Present bool
	Entries []PresenceEntry
}

// PresenceEntry is one client instance's presence entry: the instance its key names, or none for a
// client that sent no instance id (InstanceMissing), and the entry's own revision and the time the
// server stored it. No field of the value supplies any of them.
type PresenceEntry struct {
	ClientInstanceID string
	InstanceMissing  bool
	Revision         uint64
	StoredAt         time.Time
}

// Age is how long before now the server stored the entry: a presence's age is its entry's
// server-stored time, never a time a client wrote.
func (e PresenceEntry) Age(now time.Time) time.Duration {
	return now.Sub(e.StoredAt)
}

// ReadSession reads session sid's presence on js from the presence bucket's stream leader
// (readSession): the last entry of each of its keys, $KV.envoy_presence.<sid>.*, within the reads
// natsgrant.KVRead("envoy_presence") grants. A key whose last entry is a delete or purge marker
// holds no entry. A key that is no presence key of sid, which no writer through Write makes, is
// refused rather than read as some instance's.
func ReadSession(ctx context.Context, js jetstream.JetStream, sid string) (SessionPresence, error) {
	entries, err := readSession(ctx, js, sid, "read the presence of "+sid)
	if err != nil {
		return SessionPresence{}, err
	}
	return SessionPresence{Present: len(entries) > 0, Entries: entries}, nil
}
