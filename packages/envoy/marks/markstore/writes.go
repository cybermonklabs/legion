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

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvpublish"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/marks"
)

type publish = func(ctx context.Context, revision uint64) (uint64, error)

// Set writes mark over what at found under its key, and returns the revision of the mark.
func (s *Store) Set(ctx context.Context, at Reading, mark native.Mark) (uint64, error) {
	op := "set the mark of " + at.Session + " under " + at.Owner
	key, err := native.MarkKey(at.Owner, at.Session)
	if err != nil {
		return 0, &Refused{Op: op, Err: err}
	}
	value, err := native.EncodeMark(mark)
	if err != nil {
		return 0, &Refused{Op: op, Err: err}
	}
	return s.write(ctx, op, at, key, at.Mark, func(ctx context.Context, revision uint64) (uint64, error) {
		if mark.State == native.MarkStateEnded {
			return kvpublish.UpdateExpiring(ctx, s.conn, keySubject+key, value, revision, s.endTTL)
		}
		return kvpublish.Update(ctx, s.conn, keySubject+key, value, revision)
	})
}

// End ends the mark that at found, with one of the contract's reasons and the time of the end. A mark
// that cannot be decoded is ended under a new id, and one that the server cannot read is refused. The end
// goes by itself after native.MarkEndedTTL.
func (s *Store) End(ctx context.Context, at Reading, reason string, when time.Time) (uint64, error) {
	standing, mark := at.Judge(nil)
	switch {
	case standing == marks.Stands:
	case standing == marks.Unknown:
		id := make([]byte, 16)
		rand.Read(id)
		mark.ID = hex.EncodeToString(id)
	default:
		return 0, &Refused{Op: "end the mark of " + at.Session + " under " + at.Owner, Err: fmt.Errorf("%w: the mark is %s", ErrNoMark, standing)}
	}
	mark.State, mark.Reason, mark.At = native.MarkStateEnded, reason, when
	return s.Set(ctx, at, mark)
}

// SetComplete writes that every mark of at's owner is right in the store that at found.
func (s *Store) SetComplete(ctx context.Context, at Reading) (uint64, error) {
	op := "write the complete key of " + at.Owner
	key, err := native.CompleteKey(at.Owner)
	if err != nil {
		return 0, &Refused{Op: op, Err: err}
	}
	value, err := native.EncodeComplete(native.Complete{Store: at.Store})
	if err != nil {
		return 0, &Refused{Op: op, Err: err}
	}
	return s.write(ctx, op, at, key, at.Complete, func(ctx context.Context, revision uint64) (uint64, error) {
		return kvpublish.Update(ctx, s.conn, keySubject+key, value, revision)
	})
}

func (s *Store) write(ctx context.Context, op string, at Reading, key string, found Value, publish publish) (uint64, error) {
	if err := s.checkConnection(at); err != nil {
		return 0, &Outage{Op: op, Err: err}
	}
	if found.IsUnreadable {
		return 0, &Refused{Op: op, Err: &bus.UnreadableSubjectError{Stream: stream, Subject: keySubject + key}}
	}
	var revision uint64
	var err error
	isSent := found.Data != nil
	if isSent {
		revision, err = publish(ctx, found.Revision)
	} else {
		revision, err = bus.CreateIfAbsent(ctx, s.api, stream, keySubject+key, s.writer, func(ctx context.Context, revision uint64) (uint64, error) {
			isSent = true
			return publish(ctx, revision)
		})
	}
	switch {
	case err == nil:
	case errors.Is(err, bus.ErrSubjectExists) || errors.Is(err, jetstream.ErrKeyRevisionMismatch):
		return 0, &Refused{Op: op, Err: fmt.Errorf("%w: %w", ErrChanged, err)}
	case kvpublish.IsOutage(err) || !isSent && !errors.Is(err, bus.ErrUnreadableSubject):
		return 0, &Outage{Op: op, Err: err}
	default:
		return 0, &Refused{Op: op, Err: err}
	}
	if err := s.checkConnection(at); err != nil {
		return 0, &Outage{Op: op, Err: err}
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
