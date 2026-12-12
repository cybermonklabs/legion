package presence

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Write is the one write of a client instance's presence: record, which must be session sid's,
// encoded by native.EncodePresence and put under its key (native.PresenceKey) in kv, the
// envoy_presence bucket the caller opened. It returns the revision the bucket stored it at. A
// record the codec refuses, or one of another session, is refused before anything is sent. kv
// gives no reach to its connection's asynchronous errors, so a put the connection's grant refuses
// ends as its context does, an *Outage.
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
		return 0, publishFailure(ctx, kv, op, err, nil, nil)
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

// ReadSession reads session sid's presence on js: the last entry of each of its keys,
// $KV.envoy_presence.<sid>.*, delivered by one ordered consumer read to its end, which it then
// deletes, all within the reads natsgrant.KVRead("envoy_presence") grants. A key whose last entry
// is a delete or purge marker holds no entry. A key that is no presence key of sid, which no
// writer through Write makes, is refused rather than read as some instance's.
func ReadSession(ctx context.Context, js jetstream.JetStream, sid string) (SessionPresence, error) {
	_, entries, err := readSession(ctx, js, sid, "read the presence of "+sid)
	if err != nil {
		return SessionPresence{}, err
	}
	return SessionPresence{Present: len(entries) > 0, Entries: entries}, nil
}

// readSession is ReadSession's read for op, which StopIf makes too, with the handle of the bucket
// it opened.
func readSession(ctx context.Context, js jetstream.JetStream, sid, op string) (jetstream.KeyValue, []PresenceEntry, error) {
	if !native.ValidSessionID(sid) {
		return nil, nil, &Refused{Op: op, Err: fmt.Errorf("%q is not a session id of the native path", sid)}
	}
	conn := js.Conn()
	before := conn.LastError()
	kv, err := js.KeyValue(ctx, native.PresenceBucket)
	if err != nil {
		return nil, nil, failure(op+": open the bucket", err, conn, before)
	}
	// The watch unsubscribes, and deletes its consumer, when its context ends; this context ends
	// once Stop has done both, so no goroutine waits on the caller's.
	watchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	watcher, err := kv.Watch(watchCtx, sid+".*")
	if err != nil {
		return nil, nil, failure(op+": create the read's consumer", err, conn, before)
	}
	entries, err := readToEnd(ctx, watcher, sid, op)
	// Stop deletes the consumer through nats.go's legacy JetStream context, whose answer for a
	// consumer already gone is its own ErrConsumerNotFound: that delete has nothing left to do.
	stopped := watcher.Stop()
	if err != nil {
		return nil, nil, failure(op, err, conn, before)
	}
	if stopped != nil && !errors.Is(stopped, nats.ErrConsumerNotFound) {
		return nil, nil, failure(op+": delete the read's consumer", stopped, conn, before)
	}
	return kv, entries, nil
}

// errWatchEnded is a watch whose updates ended before its last initial entry.
var errWatchEnded = errors.New("the read's consumer ended before it delivered the last entry")

// readToEnd reads watcher's updates of session sid's keys up to the end of its initial entries and
// returns the last entry of each key, in the order the bucket stored them. A key whose last update
// is a delete or purge marker holds no entry, so an ordered consumer's reset, which delivers each
// update after the last one it delivered, leaves each key as the bucket holds it. A key that is no
// presence key of sid is refused once the updates are read to their end, so the watch's delivery
// is never left waiting on a channel nobody reads.
func readToEnd(ctx context.Context, watcher jetstream.KeyWatcher, sid, op string) ([]PresenceEntry, error) {
	last := map[string]jetstream.KeyValueEntry{}
	for done := false; !done; {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case entry, open := <-watcher.Updates():
			switch {
			case !open:
				return nil, errWatchEnded
			case entry == nil:
				done = true
			case entry.Operation() == jetstream.KeyValuePut:
				last[entry.Key()] = entry
			default:
				delete(last, entry.Key())
			}
		}
	}
	entries := make([]PresenceEntry, 0, len(last))
	for key, entry := range last {
		id, missing, ok := instanceOf(sid, key)
		if !ok {
			return nil, &Refused{Op: op, Err: fmt.Errorf("the bucket holds the key %s, which is no presence key of %s", key, sid)}
		}
		entries = append(entries, PresenceEntry{ClientInstanceID: id, InstanceMissing: missing, Revision: entry.Revision(), StoredAt: entry.Created()})
	}
	slices.SortFunc(entries, func(a, b PresenceEntry) int { return cmp.Compare(a.Revision, b.Revision) })
	return entries, nil
}

// instanceOf is the client instance key names as a presence key of session sid
// (native.PresenceKey): the id whose base64url encoding without padding is the key's last token,
// or none, missing, for the token a client that sent no id has. ok is false for a key that is no
// presence key of sid, one whose token is no canonical encoding of an id PresenceKey takes.
func instanceOf(sid, key string) (id string, missing, ok bool) {
	token, found := strings.CutPrefix(key, sid+".")
	if !found {
		return "", false, false
	}
	if token == native.PresenceMissingInstance {
		return "", true, true
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(raw) == 0 {
		return "", false, false
	}
	if canonical, err := native.PresenceKey(sid, string(raw)); err != nil || canonical != key {
		return "", false, false
	}
	return string(raw), false, true
}
