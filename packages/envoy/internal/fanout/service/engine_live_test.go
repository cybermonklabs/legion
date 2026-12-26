//go:build natslive

package service_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// TestAnOwnerWhoseCopyFenceAgesOutWhileItsStreamIsFullStops checks that copy-fence loss stops
// production ownership and liveness, allowing a contender to copy every retained source once.
func TestAnOwnerWhoseCopyFenceAgesOutWhileItsStreamIsFullStops(t *testing.T) {
	options := fanouttest.Options{
		NotificationsAge:      20 * time.Second,
		ControlAge:            2 * 20 * time.Second / 3,
		NotificationsMaxBytes: adapterByteLimit,
		LivenessAge:           2 * time.Second,
	}
	w := adapterWorld(t, options)
	var logs logtest.Recorder
	gate := newAdapterGate()
	refresh := &adapterRefreshClock{Clock: clock.Real(), waiting: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(refresh.open)
	retired := make(chan error, 1)
	sid := w.sessionIn(t, "ses_aged_fence", 0)
	opts := w.options("aged-fence-owner")
	opts.Settings.Batch, opts.Clock, opts.Logger = 4, refresh, slog.New(&logs)
	opts.CheckpointEvery, opts.FenceRefreshEvery, opts.AuthorityPassEvery = 100*time.Millisecond, 10*time.Second, time.Hour
	opts.LivenessEvery = options.LivenessEvery()
	opts.HoldHooks.Turn = func(ctx context.Context, _ uint32, p *scan.Partition) {
		if gate.turn(ctx) {
			_, err := p.Retire(ctx, sid)
			retired <- err
		}
	}
	a := w.run(t, 0, opts, nil)
	w.awaitOwned(t, a.Service, "the production owner to acquire partition 0")
	renewals := fanouttest.WatchRenewals(t, w.ops, 0)
	registered := w.register(t, sid, ctxN(1))
	w.awaitItems(t, "before the stream fills", sid, ctxN(1), registration)
	testwait.Until(t, "the checkpoint to reach the stream's last message before the fence wait", func() ([2]uint64, bool) {
		cp, last := w.checkpoint(t, 0), w.lastSeq(t)
		return [2]uint64{cp, last}, cp >= registered && cp >= last
	})
	gate.hold(t)
	fenceSubject := native.CopyFenceSubject(0)
	fence := fanouttest.LastOn(t, w.ops.Leader(bus.Stream), bus.Stream, fenceSubject)
	testwait.Until(t, "an eight-second retention margin after the copy fence", func() (time.Duration, bool) {
		age := time.Since(fence.Time)
		return age, age >= 8*time.Second
	})
	var sources []uint64
	want := []string{registration}
	for range 8 {
		seq := w.directMail(t, sid)
		sources, want = append(sources, seq), append(want, copyOf(seq))
	}
	adapterFillNotifications(t, w)
	refresh.held.Store(true)
	stopFiller, fillerDone := adapterKeepNotificationsFull(t, w)
	defer stopFiller()
	testwait.Receive(t, "the refused refresh to wait before retrying", refresh.waiting)
	if !slices.ContainsFunc(logs.Records(), func(record slog.Record) bool {
		return strings.Contains(record.Message, "fence refresh was refused for room")
	}) {
		t.Fatal("the refresh did not reach the stream's byte-limit refusal before its retry waited")
	}
	testwait.Until(t, "the copy fence to leave ENVOY_NOTIFICATIONS by age", func() (bool, bool) {
		_, err := w.ops.Leader(bus.Stream).LastBySubject(testnats.Context(t), bus.Stream, fenceSubject)
		if err != nil && !errors.Is(err, bus.ErrNoMessage) {
			t.Fatal(err)
		}
		return err == nil, errors.Is(err, bus.ErrNoMessage)
	})
	retireSubject := native.RetirementRequestSubject(0)
	control := a.proxy.RecordAnswers(retireSubject, "")
	gate.release()
	err := testwait.Receive(t, "the next control record to be refused by the absent copy fence", retired)
	if !errors.Is(err, store.ErrFenceRefused) {
		t.Fatalf("the control record after the copy fence aged out answered %v, want store.ErrFenceRefused", err)
	}
	refusedAt := time.Now()
	if answers := control.Answers(); len(answers) == 0 {
		t.Fatal("the owner stopped without sending its next control record to the stream")
	}
	until := time.Now().Add(2*opts.LivenessEvery + 100*time.Millisecond)
	testwait.Until(t, "the stopped owner to make no further liveness renewal", func() (int, bool) {
		fanouttest.RequireNoRenewalAfter(t, renewals, opts.Settings.Holder, refusedAt)
		return len(renewals.Writes(t)), !time.Now().Before(until)
	})
	refresh.open()
	testwait.Until(t, "the stopped partition to leave the service's owned set", func() ([]uint32, bool) {
		owned := a.Owned()
		return owned, len(owned) == 0
	})
	if reqs := w.messagesOn(t, bus.Stream, retireSubject); len(reqs) != 0 {
		t.Fatalf("a retirement control record landed under no copy fence: %+v", reqs)
	}
	for _, pass := range w.messagesOn(t, bus.Stream, native.AuthorityPassSubject) {
		if pass.Time.After(fence.Time.Add(options.NotificationsAge)) {
			t.Fatalf("a control record landed after the copy fence aged out: sequence %d at %s", pass.Sequence, pass.Time)
		}
	}
	stopFiller()
	if err := testwait.Receive(t, "the filler writer to stop", fillerDone); err != nil {
		t.Fatalf("the filler writer: %v", err)
	}
	fanouttest.LiftNotificationsByteLimit(t, w.ops)
	a.drain(t)
	contender := w.options("aged-fence-contender")
	contender.Settings.Batch, contender.CheckpointEvery, contender.AuthorityPassEvery = 4, 100*time.Millisecond, time.Hour
	contender.LivenessEvery = options.LivenessEvery()
	b := w.run(t, 1, contender, nil)
	w.awaitItems(t, "the contender to copy each retained source once", sid, ctxN(1), want...)
	w.awaitCheckpoint(t, 0, sources[len(sources)-1])
	for _, source := range sources {
		if _, err := w.ops.Leader(bus.Stream).MessageAt(testnats.Context(t), bus.Stream, source); err != nil {
			t.Fatalf("source %d aged out before the contender copied it: %v", source, err)
		}
	}
	if n := b.Counts().MaxAboveCheckpoint[0]; n > 4 {
		t.Fatalf("the contender held %d sources above its checkpoint, want at most Batch=4", n)
	}
	fanouttest.RequireNoRenewalAfter(t, renewals, opts.Settings.Holder, refusedAt)
	fanouttest.RequireMailboxPredecessors(t, w.messagesOn(t, native.MailboxStream, mailboxOf(t, sid, ctxN(1))))
	t.Logf("the copy fence at %d aged out; the next control record was refused at %s; the contender copied all %d retained sources once", fence.Sequence, refusedAt.Format(time.RFC3339Nano), len(sources))
}

type adapterRefreshClock struct {
	clock.Clock
	held    atomic.Bool
	waiting chan struct{}
	release chan struct{}
	once    sync.Once
	opened  sync.Once
}

func (c *adapterRefreshClock) Sleep(ctx context.Context, d time.Duration) error {
	if d == 250*time.Millisecond && c.held.Load() {
		c.once.Do(func() { close(c.waiting) })
		select {
		case <-c.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return c.Clock.Sleep(ctx, d)
}

func (c *adapterRefreshClock) open() { c.opened.Do(func() { close(c.release) }) }

func adapterKeepNotificationsFull(t *testing.T, w *holdWorld) (func(), <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(testnats.Context(t))
	done := make(chan error, 1)
	go func() {
		ticks := time.NewTicker(time.Millisecond)
		defer ticks.Stop()
		for {
			select {
			case <-ctx.Done():
				done <- nil
				return
			case <-ticks.C:
				for _, size := range []int{1024, 64, 1} {
					for {
						_, err := w.writer.Publish(ctx, adapterNotificationFiller(), make([]byte, size), jetstream.WithExpectStream(bus.Stream))
						if err == nil {
							continue
						}
						if ctx.Err() != nil {
							done <- nil
							return
						}
						if !strings.Contains(err.Error(), "maximum bytes exceeded") {
							done <- fmt.Errorf("fill ENVOY_NOTIFICATIONS: %w", err)
							return
						}
						break
					}
				}
			}
		}
	}()
	t.Cleanup(cancel)
	return cancel, done
}
