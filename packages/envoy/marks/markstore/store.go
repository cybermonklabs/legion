package markstore

import (
	"context"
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
// may not, since such a read reaches the keys of every owner: it uses Owner.
type Store struct {
	conn   *nats.Conn
	api    bus.JetStreamAPI
	writer string
	endTTL time.Duration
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
	return &Store{conn: conn, api: api, writer: writer, endTTL: native.MarkEndedTTL}, nil
}

// Value is the stored value of one key: its bytes, nil where the key is missing, and the revision on
// which the next write of the key is conditional.
type Value struct {
	Data     []byte
	Revision uint64
}

// Reading is one reading of the store for a session, or, with an empty Session, for an owner alone:
// the store's identity, the owner's complete key, and the session's mark, read in this order at the
// store's leader and on one connection.
type Reading struct {
	Owner, Session string
	Store          string
	Complete       Value
	Mark           Value

	connection uint64
}

// Judge concludes from the reading, by marks.Judge.
func (r Reading) Judge(owners marks.Owners) (marks.Standing, native.Mark) {
	return marks.Judge(owners, r.Owner, r.Store, r.Complete.Data, r.Mark.Data)
}

// IsComplete reports whether the owner has put its marks right in the store that was read.
func (r Reading) IsComplete() bool {
	complete, err := native.DecodeComplete(r.Complete.Data)
	return err == nil && complete.Store == r.Store
}

// Read reads complete.<owner> and then the mark of session, or complete.<owner> alone where session is
// empty. A key counts as missing only where the leader's index does not list it. A key that is listed
// and not returned is an error, bus.ErrUnreadableSubject: nobody knows then whether a mark stands.
func (s *Store) Read(ctx context.Context, owner, session string) (Reading, error) {
	op := "read the mark of " + session + " under " + owner
	if session == "" {
		op = "read the complete key of " + owner
	}
	completeKey, err := native.CompleteKey(owner)
	if err != nil {
		return Reading{}, &Refused{Op: op, Err: err}
	}
	reading := Reading{Owner: owner, Session: session, connection: s.conn.Stats().Reconnects}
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
	if err := sameConnection(s.conn, reading); err != nil {
		return Reading{}, &Outage{Op: op, Err: err}
	}
	if _, err := native.DecodeComplete(reading.Complete.Data); reading.Complete.Data != nil && err != nil {
		s.api.CountUnreadable(stream, s.writer)
	}
	if _, err := native.DecodeMark(reading.Mark.Data); reading.Mark.Data != nil && err != nil {
		s.api.CountUnreadable(stream, s.writer)
	}
	return reading, nil
}

// Set writes mark over what at found under its key, and returns the revision of the mark.
func (s *Store) Set(ctx context.Context, at Reading, mark native.Mark) (uint64, error) {
	return s.writes().set(ctx, at, mark)
}

// End ends the mark that at found, with one of the contract's reasons and the time of the end. A mark
// that cannot be decoded is ended under a new id. The end goes by itself after native.MarkEndedTTL.
func (s *Store) End(ctx context.Context, at Reading, reason string, when time.Time) (uint64, error) {
	return s.writes().end(ctx, at, reason, when)
}

// SetComplete writes that every mark of at's owner is right in the store that at found.
func (s *Store) SetComplete(ctx context.Context, at Reading) (uint64, error) {
	return s.writes().complete(ctx, at)
}

func (s *Store) writes() writes {
	return writes{conn: s.conn, endTTL: s.endTTL, first: func(ctx context.Context, subject string, publish publish) (uint64, error) {
		return bus.CreateIfAbsent(ctx, s.api, stream, subject, s.writer, publish)
	}}
}

func (s *Store) value(ctx context.Context, key string) (Value, error) {
	stored, err := bus.LastValue(ctx, s.api, stream, keySubject+key, s.writer)
	return Value{Data: stored.Data, Revision: stored.Seq}, err
}
