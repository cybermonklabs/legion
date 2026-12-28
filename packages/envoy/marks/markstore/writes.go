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

// writes are the writes of one connection. first makes the first write of a key: it proves the key
// missing, since the store takes a write at revision 0 also over a value that it cannot read.
type writes struct {
	conn   *nats.Conn
	endTTL time.Duration
	first  func(ctx context.Context, subject string, publish publish) (uint64, error)
}

func (w writes) set(ctx context.Context, at Reading, mark native.Mark) (uint64, error) {
	op := "set the mark of " + at.Session + " under " + at.Owner
	key, err := native.MarkKey(at.Owner, at.Session)
	if err != nil {
		return 0, &Refused{Op: op, Err: err}
	}
	value, err := native.EncodeMark(mark)
	if err != nil {
		return 0, &Refused{Op: op, Err: err}
	}
	return w.write(ctx, op, at, key, at.Mark, func(ctx context.Context, revision uint64) (uint64, error) {
		if mark.State == native.MarkStateEnded {
			return kvpublish.UpdateExpiring(ctx, w.conn, keySubject+key, value, revision, w.endTTL)
		}
		return kvpublish.Update(ctx, w.conn, keySubject+key, value, revision)
	})
}

func (w writes) end(ctx context.Context, at Reading, reason string, when time.Time) (uint64, error) {
	standing, mark := at.Judge(nil)
	switch {
	case standing == marks.Stands:
	case at.Mark.Data != nil && standing == marks.Unknown:
		id := make([]byte, 16)
		rand.Read(id)
		mark.ID = hex.EncodeToString(id)
	default:
		return 0, &Refused{Op: "end the mark of " + at.Session + " under " + at.Owner, Err: fmt.Errorf("%w: the mark is %s", ErrNoMark, standing)}
	}
	mark.State, mark.Reason, mark.At = native.MarkStateEnded, reason, when
	return w.set(ctx, at, mark)
}

func (w writes) complete(ctx context.Context, at Reading) (uint64, error) {
	op := "write the complete key of " + at.Owner
	key, err := native.CompleteKey(at.Owner)
	if err != nil {
		return 0, &Refused{Op: op, Err: err}
	}
	value, err := native.EncodeComplete(native.Complete{Store: at.Store})
	if err != nil {
		return 0, &Refused{Op: op, Err: err}
	}
	return w.write(ctx, op, at, key, at.Complete, func(ctx context.Context, revision uint64) (uint64, error) {
		return kvpublish.Update(ctx, w.conn, keySubject+key, value, revision)
	})
}

func (w writes) write(ctx context.Context, op string, at Reading, key string, found Value, publish publish) (uint64, error) {
	if err := sameConnection(w.conn, at); err != nil {
		return 0, &Outage{Op: op, Err: err}
	}
	var revision uint64
	var err error
	if found.Data == nil {
		revision, err = w.first(ctx, keySubject+key, publish)
	} else {
		revision, err = publish(ctx, found.Revision)
	}
	switch {
	case errors.Is(err, bus.ErrSubjectExists) || errors.Is(err, jetstream.ErrKeyRevisionMismatch):
		return 0, &Refused{Op: op, Err: fmt.Errorf("%w: %w", ErrChanged, err)}
	case err != nil:
		return 0, writeFailure(op, err)
	}
	if err := sameConnection(w.conn, at); err != nil {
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

func sameConnection(conn *nats.Conn, at Reading) error {
	if conn.Stats().Reconnects != at.connection {
		return ErrReconnected
	}
	return nil
}
