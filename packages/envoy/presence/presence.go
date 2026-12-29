package presence

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const sessionReadsInFlight = 32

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

// SessionPresence is what the presence bucket holds of one session: the last record of each of its
// processes, in the order in which the bucket stored them. The entry with the newest StoredAt decides
// the state and says when the session was last seen, and it need not be the last entry.
//
// Present says that the bucket holds a record, not that the session is alive: a session that crashed
// keeps its records, and StateAt alone says when it is gone. Present is false only where the bucket
// holds none, whether the session never wrote one or each of its processes was stopped.
type SessionPresence struct {
	SessionID string
	Present   bool
	Entries   []PresenceEntry
}

// StateAt is the session's state at now, by the age of its newest record: live to
// session.LiveWindow, unresponsive to session.GoneHorizon, then gone, as the listener judges a
// registration. A session with no record is gone.
//
// For a session whose presence the read service writes, the age of a missing or old record says that the
// session is away only while ServiceRecord.AbsenceKnown is true: the service may have been away itself.
func (p SessionPresence) StateAt(now time.Time) session.State {
	if len(p.Entries) == 0 {
		return session.Gone
	}
	newest := slices.MaxFunc(p.Entries, func(a, b PresenceEntry) int { return a.StoredAt.Compare(b.StoredAt) })
	switch age := newest.Age(now); {
	case age <= session.LiveWindow:
		return session.Live
	case age <= session.GoneHorizon:
		return session.Unresponsive
	}
	return session.Gone
}

// PresenceEntry is the last record of one process. The key gives its instance id and the server gives
// StoredAt, so both hold where Record is nil: the stored value does not decode there, and the process
// counts by its age all the same.
type PresenceEntry struct {
	ClientInstanceID string
	InstanceMissing  bool
	Revision         uint64
	StoredAt         time.Time
	Record           *native.Presence
}

func (e PresenceEntry) Age(now time.Time) time.Duration {
	return now.Sub(e.StoredAt)
}

// ReadSession reads the records of the session sid from the stream's leader.
//
// A session that changes its process stores the new process's record before the old one's is stopped.
// So where a key was stopped, or left, after the keys were listed, the session may hold a newer record
// under a key that the list does not name, or that was read before it was stored: the keys are listed
// again, and each is read again. A marker up to the list's last sequence calls for no new list, since
// the stream's info takes that sequence before it takes the keys.
//
// Only an answer with Present false and no error says that the session has no record. An error says
// nothing about the session: it is a *Refused where the same read would fail again, for an id of
// another form, a missing bucket or a missing right, and an *Outage for every other failure.
//
// ctx alone does not bound the read. While nats.go reconnects it holds its connection's lock for a
// whole handshake, up to 5 s, and a call on the connection waits for that lock whatever ctx says. So
// a caller with a deadline bounds the whole call from outside, as bus.BoundedOnConnection does.
func ReadSession(ctx context.Context, js jetstream.JetStream, sid string) (SessionPresence, error) {
	entries, err := readSession(ctx, js, sid, "read the presence of "+sid)
	if err != nil {
		return SessionPresence{}, err
	}
	return sessionOf(sid, entries), nil
}

// ReadSessions reads each session that sids names as ReadSession does, and answers one item for each
// id, also for a session with no record. Where one session cannot be read, it answers that read's
// error and no session. It refuses more than listenerwire.MaxSessionQueryIDs ids before any request.
// ctx alone does not bound it: a caller with a deadline bounds the call from outside, for the reason
// that ReadSession gives.
func ReadSessions(ctx context.Context, js jetstream.JetStream, sids []string) (map[string]SessionPresence, error) {
	if len(sids) > listenerwire.MaxSessionQueryIDs {
		return nil, &Refused{Op: "read the presence of several sessions", Err: fmt.Errorf("%d session ids, past the %d that one read may name", len(sids), listenerwire.MaxSessionQueryIDs)}
	}
	ctx, cancel := withinDefault(ctx, js)
	defer cancel()
	reads, ctx := errgroup.WithContext(ctx)
	reads.SetLimit(sessionReadsInFlight)
	sessions := make([]SessionPresence, len(sids))
	for i, sid := range sids {
		reads.Go(func() error {
			held, err := ReadSession(ctx, js, sid)
			sessions[i] = held
			return err
		})
	}
	if err := reads.Wait(); err != nil {
		return nil, err
	}
	named := make(map[string]SessionPresence, len(sids))
	for _, held := range sessions {
		named[held.SessionID] = held
	}
	return named, nil
}

func sessionOf(sid string, entries []PresenceEntry) SessionPresence {
	slices.SortFunc(entries, func(a, b PresenceEntry) int { return cmp.Compare(a.Revision, b.Revision) })
	return SessionPresence{SessionID: sid, Present: len(entries) > 0, Entries: entries}
}
