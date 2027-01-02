package service

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/owner"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/state"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// handle goes over the connection that the process has at each call, so that a slice outlives its connections.
// It has the methods that fan-out's packages call, and another one panics: what it returned would stay on one
// connection. A connection that has closed gives no answer, and the next one may give it.
type handle struct {
	jetstream.JetStream
	on *atomic.Pointer[Stores]
	of func(*Stores) jetstream.JetStream
}

func (h handle) present() jetstream.JetStream { return h.of(h.on.Load()) }

func over[T any](h handle, request func(jetstream.JetStream) (T, error)) (answer T, err error) {
	on := h.on.Load()
	if !on.Valid() {
		return answer, errNotStoring
	}
	if answer, err = request(h.of(on)); errors.Is(err, nats.ErrConnectionClosed) {
		err = fmt.Errorf("%w: %v", errNotStoring, err)
	}
	return answer, err
}

func (h handle) Conn() *nats.Conn { return h.present().Conn() }

func (h handle) Options() jetstream.JetStreamOptions { return h.present().Options() }

func (h handle) Stream(ctx context.Context, stream string) (jetstream.Stream, error) {
	return over(h, func(js jetstream.JetStream) (jetstream.Stream, error) { return js.Stream(ctx, stream) })
}

func (h handle) ResetConsumerToSequence(ctx context.Context, stream, consumer string, seq uint64) (*jetstream.ConsumerResetResponse, error) {
	return over(h, func(js jetstream.JetStream) (*jetstream.ConsumerResetResponse, error) {
		return js.ResetConsumerToSequence(ctx, stream, consumer, seq)
	})
}

// writeHandle publishes too.
type writeHandle struct{ handle }

func (h writeHandle) PublishMsg(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	return over(h.handle, func(js jetstream.JetStream) (*jetstream.PubAck, error) { return js.PublishMsg(ctx, msg, opts...) })
}

// copyHandle writes a copy only while the process owns the slice of its session.
type copyHandle struct {
	writeHandle
	owned func(session string) error
}

func (h copyHandle) PublishMsg(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	session, _, _ := strings.Cut(strings.TrimPrefix(msg.Subject, native.SessionMailboxPrefix), ".")
	if err := h.owned(session); err != nil {
		return nil, err
	}
	return h.writeHandle.PublishMsg(ctx, msg, opts...)
}

// kept is the state of one slice over the connections that the slice was given last. It writes only while they
// may be used and the claim holds.
type kept struct {
	on    atomic.Pointer[Stores]
	claim func() (state.Owner, bool)
}

func (k *kept) write(do func(*state.State) (state.Answer, error)) (state.Answer, error) {
	on := k.on.Load()
	if !on.Valid() {
		return state.Answer{}, errNotStoring
	}
	if _, held := k.claim(); !held {
		return state.Answer{}, owner.ErrNotHeld
	}
	return do(on.State)
}

func (k *kept) ReadSign(ctx context.Context, slice int) (native.FanoutSign, uint64, error) {
	return k.on.Load().State.ReadSign(ctx, slice)
}

func (k *kept) WriteSign(ctx context.Context, slice int, sign native.FanoutSign, by state.Owner) (state.Answer, error) {
	return k.write(func(s *state.State) (state.Answer, error) { return s.WriteSign(ctx, slice, sign, by) })
}

func (k *kept) ReadLoss(ctx context.Context, store string) (native.FanoutLoss, uint64, error) {
	return k.on.Load().State.ReadLoss(ctx, store)
}

func (k *kept) WriteLoss(ctx context.Context, store string, loss native.FanoutLoss, revision uint64) (state.Answer, error) {
	return k.write(func(s *state.State) (state.Answer, error) { return s.WriteLoss(ctx, store, loss, revision) })
}

func (k *kept) PlaceWritten(ctx context.Context, slice int) (time.Time, error) {
	return k.on.Load().State.PlaceWritten(ctx, slice)
}

func (k *kept) ReadPlace(ctx context.Context, slice int) (native.FanoutPlace, uint64, error) {
	return k.on.Load().State.ReadPlace(ctx, slice)
}

func (k *kept) WritePlace(ctx context.Context, slice int, place native.FanoutPlace, by state.Owner) (state.Answer, error) {
	return k.write(func(s *state.State) (state.Answer, error) { return s.WritePlace(ctx, slice, place, by) })
}

func (k *kept) ReadOwner(ctx context.Context, slice int) (state.Owner, error) {
	return k.on.Load().State.ReadOwner(ctx, slice)
}

func (k *kept) ReadRow(ctx context.Context, slice int, session string) (native.FanoutRow, uint64, error) {
	return k.on.Load().State.ReadRow(ctx, slice, session)
}

func (k *kept) Behind(ctx context.Context, slice int) ([]string, error) {
	return k.on.Load().State.Behind(ctx, slice)
}

func (k *kept) ReadBehind(ctx context.Context, slice int, session string) (native.FanoutBehind, uint64, error) {
	return k.on.Load().State.ReadBehind(ctx, slice, session)
}

func (k *kept) WriteRow(ctx context.Context, slice int, session string, row native.FanoutRow, revision uint64) (state.Answer, error) {
	return k.write(func(s *state.State) (state.Answer, error) { return s.WriteRow(ctx, slice, session, row, revision) })
}

func (k *kept) Rows(ctx context.Context, slice int) iter.Seq2[state.Entry, error] {
	return k.on.Load().State.Rows(ctx, slice)
}

func (k *kept) WriteBehind(ctx context.Context, slice int, session string, mark native.FanoutBehind, by state.Owner) (state.Answer, error) {
	return k.write(func(s *state.State) (state.Answer, error) { return s.WriteBehind(ctx, slice, session, mark, by) })
}

func (k *kept) EndBehind(ctx context.Context, slice int, session string, by state.Owner) (state.Answer, error) {
	return k.write(func(s *state.State) (state.Answer, error) { return s.EndBehind(ctx, slice, session, by) })
}
