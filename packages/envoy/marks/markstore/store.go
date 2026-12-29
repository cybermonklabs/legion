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
	endTTL time.Duration
}

// New returns the store of marks over conn, which must send nothing again after a reconnect
// (nats.ReconnectBufSize(-1)): a write belongs to the connection on which its condition was read.
// writer names the caller in unreadable, the counter of the reads of a key that the store lists and does
// not return, or whose value cannot be decoded. It may be nil.
func New(conn *nats.Conn, writer string, unreadable *metrics.Counter) (*Store, error) {
	return NewWithAPI(conn, writer, bus.JetStreamAPI{Requests: conn, Unreadable: unreadable})
}

// NewWithAPI permits a caller to account for every leader request without duplicating mark policy.
func NewWithAPI(conn *nats.Conn, writer string, api bus.JetStreamAPI) (*Store, error) {
	if err := sendsOnce(conn); err != nil {
		return nil, err
	}
	if api.Requests == nil {
		return nil, errors.New("markstore: no request API was supplied")
	}
	api.RegisterUnreadableSeries(stream, writer)
	return &Store{conn: conn, api: api, writer: writer, endTTL: native.MarkEndedTTL}, nil
}

// Value is what the store holds under one key: its bytes, nil where the key is missing, and the revision
// on which the next write of the key is conditional. IsUnreadable says that the store lists the key and
// does not return it, so nobody knows its bytes.
type Value struct {
	Data         []byte
	Revision     uint64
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

// Judge concludes from the reading, by marks.Judge. A mark that the server cannot read is unknown.
func (r Reading) Judge(owners marks.Owners) (marks.Standing, native.Mark) {
	if r.Mark.IsUnreadable {
		return marks.Unknown, native.Mark{}
	}
	return marks.Judge(owners, r.Owner, r.Store, r.Complete.Data, r.Mark.Data)
}

// IsComplete reports whether the owner has put its marks right in the store that was read.
func (r Reading) IsComplete() bool {
	complete, err := native.DecodeComplete(r.Complete.Data)
	return err == nil && complete.Store == r.Store
}

// Read reads complete.<owner> and then the mark of session, or complete.<owner> alone where session is
// empty. A key counts as missing only where the leader's index does not list it.
func (s *Store) Read(ctx context.Context, owner, session string) (Reading, error) {
	return s.read(ctx, owner, session, nil)
}

// ReadAt uses a caller's pre-read snapshot; the caller must validate a fresh snapshot after ReadAt.
func (s *Store) ReadAt(ctx context.Context, owner, session string, before bus.StreamInfo) (Reading, error) {
	if before.ID == "" {
		return Reading{}, errors.New("markstore: the supplied snapshot has no store identity")
	}
	return s.read(ctx, owner, session, &before)
}

func (s *Store) read(ctx context.Context, owner, session string, before *bus.StreamInfo) (Reading, error) {
	op := "read the mark of " + session + " under " + owner
	if session == "" {
		op = "read the complete key of " + owner
	}
	completeKey, err := native.CompleteKey(owner)
	if err != nil {
		return Reading{}, &Refused{Op: op, Err: err}
	}
	reading := Reading{Owner: owner, Session: session, connection: connectionOf(s.conn)}
	if before == nil {
		summary, err := bus.ReadStreamSummary(ctx, s.api, stream)
		if err != nil {
			return Reading{}, &Outage{Op: op, Err: err}
		}
		reading.Store = summary.ID
	} else {
		reading.Store = before.ID
	}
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
	s.countUndecodable([]Entry{{Value: reading.Mark}})
	return reading, nil
}

func (s *Store) countUndecodable(entries []Entry) {
	for _, entry := range entries {
		if _, err := native.DecodeMark(entry.Data); entry.Data != nil && err != nil {
			s.api.CountUnreadable(stream, s.writer)
		}
	}
}

func (s *Store) value(ctx context.Context, key string) (Value, error) {
	stored, err := bus.LastValue(ctx, s.api, stream, keySubject+key, s.writer)
	if errors.Is(err, bus.ErrUnreadableSubject) {
		return Value{IsUnreadable: true}, nil
	}
	return Value{Data: stored.Data, Revision: stored.Seq}, err
}
