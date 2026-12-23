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

// Write is the one write of a client instance's presence: record, which must be session sid's,
// encoded by native.EncodePresence and published to its key's subject,
// $KV.envoy_presence.<key> (native.PresenceKeySubject), on conn as a request under ctx
// (kvpublish.Put). It returns the revision the bucket's stream stored it at, the sequence its
// publish acknowledgement names. A record the codec refuses, or one of another session, is
// refused before anything is sent.
//
// Write opens no bucket handle and sends no $JS.API subject, so it runs on a connection of an
// account without JetStream that imports the bucket's key subjects as a service, a native
// session's, as it runs on one of the account that holds the bucket. A put conn's grant does not
// cover draws no reply: the server drops it and tells conn alone, by a permissions violation, so
// Write ends as ctx does, or at nats.go's JetStream default timeout on the wall clock where ctx
// carries no deadline, and answers *Refused naming that violation. A put no stream answered, or no
// answer before that end with no such violation, is an *Outage.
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
// natsgrant.KVRead("envoy_presence") grants. A key whose last entry is a delete, purge or subject
// delete marker holds no entry. A key that is no presence key of sid, which no writer through
// Write makes, is none of its instances, and the read passes over it.
func ReadSession(ctx context.Context, js jetstream.JetStream, sid string) (SessionPresence, error) {
	entries, err := readSession(ctx, js, sid, "read the presence of "+sid)
	if err != nil {
		return SessionPresence{}, err
	}
	return SessionPresence{Present: len(entries) > 0, Entries: entries}, nil
}
