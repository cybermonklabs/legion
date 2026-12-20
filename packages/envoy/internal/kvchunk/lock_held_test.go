package kvchunk_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// sendCount counts the writes a Write sends (kvchunk.Sent).
type sendCount struct{ atomic.Int64 }

func (s *sendCount) Inc(...[2]string) { s.Add(1) }

// A write made under a context its caller marks as made under a lock (bus.WithLockHeld) while its
// connection is down sends nothing and answers the loss at once, unsent, so its caller lets the lock
// go before it waits for the connection: a registration's pass writes the session's row under the
// session's lock (cmd/listener's registerPass, through store.Registry.UpsertPlanned and
// putInterestAt) and waits for the connection with the lock let go (registersAgain). Write's first
// call is its read of the server's max payload, which waits for no connection under the mark
// (bus.BoundedOn).
//
// The row cuts the hold and refuses every reconnect, then writes a record past one message under
// the marked context of the row's give-up. It requires the answer while the connection is still
// down and that context still live: bus.ErrRequestLostWithConnection, unsent (bus.RequestUnsent),
// with no write counted sent and the head never called; once the hold is restored, the bucket holds
// no chunk and no value under the key. The loss is one its caller's wait for the connection reads
// (bus.Reconnected), and the same marked write made again once that wait has answered stores the
// record in chunks.
//
// The negative control is the max payload read through bus.Bounded, which reads no mark and waits
// for the connection until its context ends: the row gives up waiting for the write's answer.
func TestAWriteUnderALockWithItsConnectionDownSendsNothingAndAnswersTheLoss(t *testing.T) {
	t.Parallel()
	r := newChunkLossRig(t, kvchunktest.SmallPayloadURL(t), "kvchunk_lock_held")
	const key = "held"
	var heads atomic.Int64
	sent := &sendCount{}
	write := func(ctx context.Context) (kvchunk.Written, error) {
		return kvchunk.Write(ctx, r.kv, key, chunkLossRecord, nil, kvchunk.Layout{}, func(_ context.Context, head []byte) (uint64, error) {
			heads.Add(1)
			return r.kv.Put(key, head)
		}, time.Now, slog.Default(), "record", sent)
	}
	locked := bus.WithLockHeld(r.ctx)

	r.hold.Cut()
	testwait.Until(t, "the client to read its connection down once the hold was cut", func() (string, bool) {
		return r.conn.Status().String(), !r.conn.IsConnected()
	})
	answered := make(chan error, 1)
	go func() {
		written, err := write(locked)
		if written != (kvchunk.Written{}) {
			err = fmt.Errorf("a write that answered %+v, with %v", written, err)
		}
		answered <- err
	}()
	err := testwait.Receive(t, "the answer of the write made under a lock while its connection was down", answered)
	if !errors.Is(err, bus.ErrRequestLostWithConnection) || !bus.RequestUnsent(err) {
		t.Fatalf("the write made under a lock while its connection was down answered %v (unsent: %t), want bus.ErrRequestLostWithConnection, unsent", err, bus.RequestUnsent(err))
	}
	if locked.Err() != nil {
		t.Fatalf("the write answered %v once its context had ended (%v): it waited for the connection", err, locked.Err())
	}
	if r.conn.IsConnected() {
		t.Fatal("the connection read up again while the hold refused every reconnect, so the row cannot tell a write that waited for no connection from one the reconnect answered")
	}
	if n, h := sent.Load(), heads.Load(); n != 0 || h != 0 {
		t.Fatalf("the write made while its connection was down counted %d write(s) sent and called its head %d time(s), want none", n, h)
	}

	r.hold.Restore()
	if !bus.Reconnected(r.ctx, err) {
		t.Fatalf("its caller's wait for the connection read the write's answer %v as no loss it waits out", err)
	}
	if live := kvchunktest.LiveChunkKeys(t, r.raw); len(live) != 0 {
		t.Fatalf("once the connection was back the bucket holds the chunks %v, want none: the write made while it was down sent a chunk", live)
	}
	if _, err := r.raw.Get(key); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("once the connection was back a read of %s answered %v, want nats.ErrKeyNotFound", key, err)
	}
	written, err := write(locked)
	if err != nil || !written.Stored || !written.Layout.Chunked() || heads.Load() != 1 {
		t.Fatalf("the write made again under the lock once the connection was back: %+v (%v), head called %d time(s); want the record stored in chunks and its head called once", written, err, heads.Load())
	}
}
