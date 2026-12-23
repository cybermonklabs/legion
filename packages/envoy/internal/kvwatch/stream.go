package kvwatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

const streamProbeInterval = 2 * time.Second

const streamConfirmMaxAge = 4 * time.Second

// Check reads the bucket's stream through KV's jetstream handle (bus.KeyValue.ReadStreamState), the
// round trip a store's health probe makes, returning its error, and records a terminal error (Err)
// when the bucket's stream is not the one the current watcher reads: the bucket was deleted and
// created again while the watcher ran. nats.go's ordered consumer can reset onto the new stream
// without ending the watcher, and its revisions number from 1 again, so the cache would stay frozen
// behind a live watcher. The copy stops following then, and the read under way, if any, completes
// nothing. The recorded error makes the listener's self-health rebuild the watcher, and that
// Rewatch reads the new bucket.
//
// The watcher normally finds a recreate first, within its probe interval, and reads the new bucket
// itself (confirmStream), so Check then finds the stream it reads unchanged. Check is the fallback
// for a recreate those reads of the stream missed: a probe that kept failing, or none armed.
//
// The stream is known by its creation time, and one path moves that time with no recreate.
// nats-server before v2.14.6 re-stamps a recovered stream's creation time in its file store, and
// an in-place config update persists the re-stamped time (nats-io/nats-server#8471, fixed in
// v2.14.6 and v2.15.0). So a stream config update after a server restart, followed by another
// restart, reads as a recreate. The reconnect hook's Rewatch after that restart, or the watcher's
// own probe, usually meets it first: either reads the same bucket again as a new epoch and adopts
// the new time, with no 503. When Check meets it first, /healthz answers 503 until the next
// self-health rebuild does the same. Either way the cost is one read, and Check is quiet from then
// on.
func (w *Watcher) Check() error {
	stream, err := w.KV().ReadStreamState(context.Background())
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.stopped && w.err == nil && !w.stream.IsZero() && !stream.Created.Equal(w.stream) {
		w.err = fmt.Errorf("%s bucket %s was recreated under its watcher", w.name, w.bucket)
		w.stopFollowing()
		w.wakeComplete()
	}
	return nil
}

type streamCheck int

const (
	streamSame streamCheck = iota
	streamReplaced
	streamUnread
	streamMoot
)

func (w *Watcher) confirmStream(generation uint64) (streamCheck, bus.StreamState) {
	w.mu.Lock()
	if generation != w.generation || w.stopped {
		w.mu.Unlock()
		return streamMoot, bus.StreamState{}
	}
	kv := w.kv
	if w.confirming == 0 {
		w.confirmDone = make(chan struct{})
	}
	w.confirming++
	w.mu.Unlock()
	sent := w.now()
	state, err := kv.ReadStreamState(context.Background())
	gone := errors.Is(err, nats.ErrStreamNotFound)
	w.mu.Lock()
	w.confirming--
	w.attemptedAt = w.now()
	if w.confirming == 0 {
		close(w.confirmDone)
		w.confirmDone = nil
	}
	if generation != w.generation || w.stopped {
		w.mu.Unlock()
		return streamMoot, bus.StreamState{}
	}
	if err != nil && !gone {
		ended := w.unread(generation, sent)
		w.mu.Unlock()
		if ended {
			w.logger().Warn(w.name+" could not read its bucket's stream for longer than its stale bound; its cache stops following and is re-read once the stream answers",
				slog.String("bucket", w.bucket), slog.String("error", err.Error()))
		}
		return streamUnread, bus.StreamState{}
	}
	w.unreadSince = time.Time{}
	if !gone && state.Created.Equal(w.stream) {
		if sent.After(w.confirmedAt) {
			w.confirmedAt = sent
		}
		w.mu.Unlock()
		return streamSame, state
	}
	stopped := w.following || w.reading
	w.stopFollowing()
	rereads := !gone && w.rereadTimer == nil
	if rereads {
		w.armReread(generation, 0, recreatedCause)
	}
	w.mu.Unlock()
	switch {
	case rereads:
		w.logger().Info(w.name+" bucket was recreated under its watcher; its cache stops following and is re-read from the new bucket, kept until the read completes",
			slog.String("bucket", w.bucket))
	case gone && stopped:
		w.logger().Info(w.name+" bucket was deleted under its watcher; its cache stops following and is kept until the bucket is created again and read",
			slog.String("bucket", w.bucket))
	}
	return streamReplaced, bus.StreamState{}
}

func (w *Watcher) unread(generation uint64, sent time.Time) bool {
	if w.unreadSince.IsZero() {
		w.unreadSince = sent
	}
	if !w.following || w.now().Sub(w.unreadSince) <= w.bound {
		return false
	}
	w.stopFollowing()
	if w.rereadTimer == nil {
		w.armReread(generation, w.rereadDelay(false), unconfirmedCause)
	}
	return true
}

func (w *Watcher) armProbe(generation uint64) {
	w.clearProbeArm()
	if w.probeInterval <= 0 {
		return
	}
	w.probeTimer = w.after(w.probeInterval, func() { w.probe(generation) })
}

func (w *Watcher) probe(generation uint64) {
	w.mu.RLock()
	inflight := w.confirmDone
	w.mu.RUnlock()
	if inflight != nil {
		<-inflight
	} else if check, _ := w.confirmStream(generation); check == streamMoot {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if generation == w.generation && !w.stopped {
		w.armProbe(generation)
	}
}

func (w *Watcher) clearProbeArm() {
	if w.probeTimer == nil {
		return
	}
	w.probeTimer.Stop()
	w.probeTimer = nil
}

func (w *Watcher) confirmation(generation uint64) (wait <-chan struct{}, send bool) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	now := w.now()
	if generation != w.generation || !w.following || now.Sub(w.confirmedAt) <= streamConfirmMaxAge {
		return nil, false
	}
	if w.confirmDone != nil {
		return w.confirmDone, false
	}
	return nil, w.attemptedAt.IsZero() || now.Sub(w.attemptedAt) > w.confirmInterval()
}

func (w *Watcher) confirmInterval() time.Duration {
	if w.probeInterval > 0 {
		return w.probeInterval
	}
	return streamProbeInterval
}
