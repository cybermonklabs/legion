package markstore

import (
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
)

const (
	stream     = "KV_" + native.MarksBucket
	keySubject = "$KV." + native.MarksBucket + "."
)

// Store is the store of marks over one connection, for a program that may read it at its leader. An owner
// may not, since such a read reaches the keys of every owner.
type Store struct {
	conn   *nats.Conn
	api    bus.JetStreamAPI
	writer string
}

// New returns the store of marks over conn, which must send nothing again after a reconnect
// (nats.ReconnectBufSize(-1)): a write belongs to the connection on which its condition was read.
// writer names the caller in unreadable, the counter of the reads of a key that the store lists and does
// not return, or whose value cannot be decoded. It may be nil.
func New(conn *nats.Conn, writer string, unreadable *metrics.Counter) (*Store, error) {
	if err := sendsOnce(conn); err != nil {
		return nil, err
	}
	api := bus.JetStreamAPI{Requests: conn, Unreadable: unreadable}
	api.RegisterUnreadableSeries(stream, writer)
	return &Store{conn: conn, api: api, writer: writer}, nil
}

// Value is what the store holds under one key: its bytes, nil where the key is missing, and the revision
// on which the next write of the key is conditional. Stored is when the store took it, or the removal of the key. An older
// end that was on its way can take the place of a newer one, and then only this time tells that it is not over for as long
// as it says. It is zero where the server does not say it, and nobody knows then how long that end has stood.
// IsUnreadable says that the store lists the key and does not return it, so nobody knows its bytes.
type Value struct {
	Data         []byte
	Revision     uint64
	Stored       time.Time
	IsUnreadable bool
}

// Reading is one reading of the store for a session, or, with an empty Session, for an owner alone:
// the store's identity, the owner's complete key, and the session's mark, read in this order at the
// store's leader and on one connection.
type Reading struct {
	Owner, Session string
	Store          string
	Complete       Value
	Mark           Value

	connection connection
}

type connection struct {
	conn       *nats.Conn
	reconnects uint64
}

func connectionOf(conn *nats.Conn) connection {
	return connection{conn: conn, reconnects: conn.Stats().Reconnects}
}

// Ends reports whether the reading ends the mark with id (marks.Ends). A service asks this about the mark that it has
// answered, and removes the answer then.
func (r Reading) Ends(id string) bool {
	return !r.Mark.IsUnreadable && marks.Ends(id, r.Store, r.Complete.Data, r.Mark.Data)
}

// Judge concludes from the reading, by marks.Judge. A mark that the server cannot read is unknown.
func (r Reading) Judge(owners marks.Owners) (marks.Standing, native.Mark) {
	if r.Mark.IsUnreadable {
		return marks.Unknown, native.Mark{}
	}
	return marks.Judge(owners, r.Owner, r.Store, r.Complete.Data, r.Mark.Data)
}

// IsComplete reports whether the owner has put its marks right in the store that was read.
func (r Reading) IsComplete() bool { return marks.IsCompleteIn(r.Store, r.Complete.Data) }

// IsOwnerGone reports whether an operator has written that key for an owner that never comes back.
func (r Reading) IsOwnerGone() bool { return marks.IsOwnerGoneIn(r.Store, r.Complete.Data) }

// MayOwnerBeGone reports whether an operator has written that key for an owner that never comes back, or can have: the server
// does not return its value, or nobody can decode it. A service writes no first "nothing waits" then, so no agent freezes
// whose mark and answers can go. An answer that is there stays (Ends).
func (r Reading) MayOwnerBeGone() bool {
	_, err := native.DecodeComplete(r.Complete.Data)
	return r.Complete.IsUnreadable || r.Complete.Data != nil && err != nil || r.IsOwnerGone()
}

// Read reads complete.<owner> and then the mark of session, or complete.<owner> alone where session is
// empty. A key counts as missing only where the leader's index does not list it.
func (s *Store) Read(ctx context.Context, owner, session string) (Reading, error) {
	op := "read the mark of " + session + " under " + owner
	if session == "" {
		op = "read the complete key of " + owner
	}
	completeKey, err := native.CompleteKey(owner)
	if err != nil {
		return Reading{}, &Refused{Op: op, Err: err}
	}
	reading := Reading{Owner: owner, Session: session, connection: connectionOf(s.conn)}
	summary, err := bus.ReadStreamSummary(ctx, s.api, stream)
	if err != nil {
		return Reading{}, &Outage{Op: op, Err: err}
	}
	reading.Store = summary.ID
	if reading.Complete, err = s.value(ctx, completeKey); err != nil {
		return Reading{}, &Outage{Op: op, Err: err}
	}
	if session != "" {
		markKey, err := native.MarkKey(owner, session)
		if err != nil {
			return Reading{}, &Refused{Op: op, Err: err}
		}
		if reading.Mark, err = s.value(ctx, markKey); err != nil {
			return Reading{}, &Outage{Op: op, Err: err}
		}
	}
	if err := s.checkConnection(reading); err != nil {
		return Reading{}, &Outage{Op: op, Err: err}
	}
	if _, err := native.DecodeComplete(reading.Complete.Data); reading.Complete.Data != nil && err != nil {
		s.api.CountUnreadable(stream, s.writer)
	}
	s.countUndecodable(reading.Mark)
	return reading, nil
}

func (s *Store) countUndecodable(mark Value) {
	if _, err := native.DecodeMark(mark.Data); mark.Data != nil && err != nil {
		s.api.CountUnreadable(stream, s.writer)
	}
}

func (s *Store) value(ctx context.Context, key string) (Value, error) {
	stored, err := bus.LastValue(ctx, s.api, stream, keySubject+key, s.writer)
	if errors.Is(err, bus.ErrUnreadableSubject) {
		return Value{IsUnreadable: true}, nil
	}
	return valueOf(stored), err
}

func valueOf(stored bus.StreamValue) Value {
	return Value{Data: stored.Data, Revision: stored.Seq, Stored: stored.Stored}
}
