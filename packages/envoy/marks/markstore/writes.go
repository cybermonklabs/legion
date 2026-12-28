package markstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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
	write, err := markWrite(s.conn, at.Owner, at.Session, mark, s.endTTL)
	if err != nil {
		return 0, &Refused{Op: op, Err: err}
	}
	return s.write(ctx, op, at, native.MarkKindMark+"."+at.Owner+"."+at.Session, at.Mark, write)
}

// End ends the mark that at found, with one of the contract's reasons and the time of the end. A mark
// that cannot be decoded is ended under a new id, and one that the server cannot read is refused. The end
// goes by itself after native.MarkEndedTTL.
func (s *Store) End(ctx context.Context, at Reading, reason string, when time.Time) (uint64, error) {
	standing, mark := at.Judge(nil)
	ended, err := endOf(standing, mark, reason, when)
	if err != nil {
		return 0, &Refused{Op: "end the mark of " + at.Session + " under " + at.Owner, Err: err}
	}
	return s.Set(ctx, at, ended)
}

// SetComplete writes that every mark of at's owner is right in the store that at found.
func (s *Store) SetComplete(ctx context.Context, at Reading) (uint64, error) {
	op := "write the complete key of " + at.Owner
	write, err := completeWrite(s.conn, at.Owner, at.Store)
	if err != nil {
		return 0, &Refused{Op: op, Err: err}
	}
	return s.write(ctx, op, at, native.MarkKindComplete+"."+at.Owner, at.Complete, write)
}

func (s *Store) write(ctx context.Context, op string, at Reading, key string, found Value, write publish) (uint64, error) {
	if found.IsUnreadable {
		return 0, &Refused{Op: op, Err: &bus.UnreadableSubjectError{Stream: stream, Subject: keySubject + key}}
	}
	return written(op, s.conn, at.connection, func() (uint64, error) {
		if found.Data != nil {
			return write(ctx, found.Revision)
		}
		isRead := false
		revision, err := bus.CreateIfAbsent(ctx, s.api, stream, keySubject+key, s.writer, func(ctx context.Context, revision uint64) (uint64, error) {
			isRead = true
			return write(ctx, revision)
		})
		if err != nil && !isRead && !errors.Is(err, bus.ErrSubjectExists) && !errors.Is(err, bus.ErrUnreadableSubject) {
			return 0, &Outage{Op: op, Err: err}
		}
		return revision, err
	})
}

func markWrite(conn *nats.Conn, owner, session string, mark native.Mark, endTTL time.Duration) (publish, error) {
	key, err := native.MarkKey(owner, session)
	if err != nil {
		return nil, err
	}
	value, err := native.EncodeMark(mark)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, revision uint64) (uint64, error) {
		if mark.State == native.MarkStateEnded {
			return kvpublish.UpdateExpiring(ctx, conn, keySubject+key, value, revision, endTTL)
		}
		return kvpublish.Update(ctx, conn, keySubject+key, value, revision)
	}, nil
}

func completeWrite(conn *nats.Conn, owner, store string) (publish, error) {
	key, err := native.CompleteKey(owner)
	if err != nil {
		return nil, err
	}
	value, err := native.EncodeComplete(native.Complete{Store: store})
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, revision uint64) (uint64, error) {
		return kvpublish.Update(ctx, conn, keySubject+key, value, revision)
	}, nil
}

func endOf(standing marks.Standing, mark native.Mark, reason string, when time.Time) (native.Mark, error) {
	switch standing {
	case marks.Stands:
	case marks.Unknown:
		id := make([]byte, 16)
		rand.Read(id)
		mark.ID = hex.EncodeToString(id)
	default:
		return native.Mark{}, fmt.Errorf("%w: the mark is %s", ErrNoMark, standing)
	}
	mark.State, mark.Reason, mark.At = native.MarkStateEnded, reason, when
	return mark, nil
}

func written(op string, conn *nats.Conn, at connection, send func() (uint64, error)) (uint64, error) {
	if connectionOf(conn) != at {
		return 0, &Outage{Op: op, Err: ErrReconnected}
	}
	revision, err := send()
	var outage *Outage
	switch {
	case errors.As(err, &outage):
		return 0, err
	case errors.Is(err, bus.ErrSubjectExists) || errors.Is(err, jetstream.ErrKeyRevisionMismatch):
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
