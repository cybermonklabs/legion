package markstore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
)

type publish = func(ctx context.Context, revision uint64) (uint64, error)

// Set writes mark over what at found under its key, and returns the revision of the mark.
func (s *Store) Set(ctx context.Context, at Reading, mark native.Mark) (uint64, error) {
	op := "set the mark of " + at.Session + " under " + at.Owner
	key, write, err := markWrite(s.conn, at.Owner, at.Session, mark, 0)
	if err != nil {
		return 0, &Refused{Op: op, Err: err}
	}
	return s.write(ctx, op, at, key, at.Mark, write)
}

// End ends the mark that at found, with one of the contract's reasons and the time of the end. A mark
// that cannot be decoded is ended under native.UndecodableMarkID, and one that the server cannot read is refused. The
// end stays until the owner has seen it and has written its own end over it, however long the owner is away.
//
// An operator means the session, whose mark the servers can have lost. So the end is written also where at found no mark,
// and over an earlier end, under the id of that one: an answer to that mark can still wait for it. The owner takes it for
// the end of the suspend that its record holds.
func (s *Store) End(ctx context.Context, at Reading, reason string, when time.Time) (uint64, error) {
	standing, mark := at.Judge(nil)
	if reason != native.MarkEndOperator && !standing.Counts() {
		return 0, noMark("end the mark of "+at.Session+" under "+at.Owner, standing)
	}
	return s.Set(ctx, at, endOf(mark, native.UndecodableMarkID, reason, when))
}

// SetOwnerGone writes the complete key of at's owner for the store that at found, as an operator's word that this owner never
// comes back. A missing mark of its sessions keeps no role from then on, and no answer.
func (s *Store) SetOwnerGone(ctx context.Context, at Reading) (uint64, error) {
	op := "write the complete key of " + at.Owner
	key, write, err := completeWrite(s.conn, at.Owner, native.Complete{Store: at.Store, IsOwnerGone: true})
	if err != nil {
		return 0, &Refused{Op: op, Err: err}
	}
	return s.write(ctx, op, at, key, at.Complete, write)
}

func (s *Store) write(ctx context.Context, op string, at Reading, key string, found Value, write publish) (uint64, error) {
	return written(op, s.conn, at.connection, func() (uint64, error) {
		if found.Data == nil && !found.IsUnreadable {
			var err error
			if found, err = s.value(ctx, key); err != nil {
				return 0, &Outage{Op: op, Err: err}
			}
			if found.Data != nil {
				return 0, fmt.Errorf("%w: it holds a value at number %d", ErrChanged, found.Revision)
			}
		}
		if found.IsUnreadable {
			return 0, &bus.UnreadableSubjectError{Stream: stream, Subject: keySubject + key}
		}
		return write(ctx, found.Revision)
	})
}

func markWrite(conn *nats.Conn, owner, session string, mark native.Mark, goesAfter time.Duration) (key string, write publish, err error) {
	if key, err = native.MarkKey(owner, session); err != nil {
		return "", nil, err
	}
	value, err := native.EncodeMark(mark)
	if err != nil {
		return "", nil, err
	}
	return key, func(ctx context.Context, revision uint64) (uint64, error) {
		if goesAfter > 0 {
			return kvpublish.UpdateExpiring(ctx, conn, keySubject+key, value, revision, goesAfter)
		}
		return kvpublish.Update(ctx, conn, keySubject+key, value, revision)
	}, nil
}

func completeWrite(conn *nats.Conn, owner string, complete native.Complete) (key string, write publish, err error) {
	if key, err = native.CompleteKey(owner); err != nil {
		return "", nil, err
	}
	value, err := native.EncodeComplete(complete)
	if err != nil {
		return "", nil, err
	}
	return key, func(ctx context.Context, revision uint64) (uint64, error) {
		return kvpublish.Update(ctx, conn, keySubject+key, value, revision)
	}, nil
}

// endOf is the end of mark, under unnamed where nobody knows the id of that one.
func endOf(mark native.Mark, unnamed, reason string, when time.Time) native.Mark {
	mark.State, mark.ID, mark.Reason, mark.At = native.MarkStateEnded, cmp.Or(mark.ID, unnamed), reason, when
	return mark
}

func noMark(op string, standing marks.Standing) error {
	return &Refused{Op: op, Err: fmt.Errorf("%w: the mark is %s", ErrNoMark, standing)}
}

func written(op string, conn *nats.Conn, at connection, send func() (uint64, error)) (uint64, error) {
	if conn == nil || connectionOf(conn) != at {
		return 0, &Outage{Op: op, Err: ErrReconnected}
	}
	revision, err := send()
	var outage *Outage
	switch {
	case errors.As(err, &outage):
		return 0, err
	case errors.Is(err, jetstream.ErrKeyRevisionMismatch):
		return 0, &Refused{Op: op, Err: fmt.Errorf("%w: %w", ErrChanged, err)}
	case kvpublish.IsOutage(err):
		return 0, &Outage{Op: op, Err: err}
	case err != nil:
		return 0, &Refused{Op: op, Err: err}
	case connectionOf(conn) != at:
		return 0, &Outage{Op: op, Err: ErrReconnected}
	}
	return revision, nil
}

func sendsOnce(conn *nats.Conn) error {
	if conn.Opts.ReconnectBufSize >= 0 {
		return errors.New("markstore: the connection sends a write again after a reconnect: set nats.ReconnectBufSize(-1)")
	}
	return nil
}

func (s *Store) checkConnection(at Reading) error {
	if connectionOf(s.conn) != at.connection {
		return ErrReconnected
	}
	return nil
}
