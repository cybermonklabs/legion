package kvwatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
)

const streamProbeInterval = 2 * time.Second

const streamConfirmMaxAge = 4 * time.Second

func (w *Watcher) Check() error {
	stream, err := w.KV().ReadStreamState(context.Background())
	eventline.APIError("Watcher.Check", "STREAM.INFO", err)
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
	eventline.APIError("Watcher.confirmStream", "STREAM.INFO", err)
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
	w.probeTimer = w.probeAfter(w.probeInterval, func() { w.probe(generation) })
}

func (w *Watcher) probe(generation uint64) {
	w.mu.RLock()
	inflight := w.confirmDone
	w.mu.RUnlock()
	if inflight != nil {
		<-inflight
	} else {
		switch check, state := w.confirmStream(generation); check {
		case streamMoot:
			return
		case streamSame:
			w.readMissed(generation, state)
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if generation == w.generation && !w.stopped {
		w.armProbe(generation)
	}
}

func (w *Watcher) readMissed(generation uint64, state bus.StreamState) {
	w.mu.RLock()
	applied, missed := w.applied, w.missed
	besideUnread := generation == w.generation && w.following && len(w.unreadKeys.list()) > 0
	w.mu.RUnlock()
	if !besideUnread || state.LastSeq <= applied {
		return
	}
	if applied >= missed {
		newest, err := w.settleFor(applied)
		w.mu.Lock()
		defer w.mu.Unlock()
		if err == nil && generation == w.generation {
			w.missed = newest
		}
		return
	}
	w.mu.Lock()
	stands := generation == w.generation && !w.stopped && w.following && w.applied < missed
	if stands {
		w.stopFollowing()
		w.armReread(generation, 0, missedCause)
	}
	w.mu.Unlock()
	if stands {
		w.logger().Warn(w.name+" watch brings no later record of its bucket past one that the leader cannot read; its cache stops following and is read again",
			slog.String("bucket", w.bucket), slog.Uint64("applied", applied), slog.Uint64("missed", missed))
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
	return nil, w.attemptedAt.IsZero() || now.Sub(w.attemptedAt) > w.probeInterval
}
