package kvwatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
)

func (w *Watcher) Stop() {
	if w.halted != nil {
		w.halted()
	}
	w.mu.Lock()
	w.stopped = true
	if w.watcher != nil {
		w.retired = append(w.retired, w.watcher)
	}
	w.watcher = nil
	w.clearRepairArm()
	w.clearRereadArm()
	w.clearScheduledArm()
	w.clearProbeArm()
	w.clearIdleArm()
	w.waitSince = time.Time{}
	w.generation++
	w.wakeComplete()
	w.mu.Unlock()
}

func (w *Watcher) End(ctx context.Context) {
	w.endOnce.Do(func() { w.end(ctx) })
}

func (w *Watcher) end(ctx context.Context) {
	w.Stop()
	w.mu.Lock()
	var idle chan struct{}
	if w.watching > 0 {
		idle = make(chan struct{})
		w.idle = idle
	}
	w.mu.Unlock()
	finished := true
	if idle != nil {
		finished = w.awaitReturn(ctx, idle, " watcher end found a watch or its callback still running")
	}
	w.mu.Lock()
	retired := w.retired
	w.retired = nil
	stops := make([]<-chan error, 0, len(retired)+len(w.stopping))
	for _, done := range w.stopping {
		stops = append(stops, done)
	}
	w.stopping = nil
	w.mu.Unlock()
	for _, watcher := range retired {
		stops = append(stops, watcher.stopping())
	}
	stopped := 0
	for _, done := range stops {
		if ctx.Err() == nil {
			if err, returned := takeWithin(ctx, done); returned {
				w.logEnd(err)
				stopped++
				continue
			}
		}
		w.logEnd(fmt.Errorf("delete its consumer: %w", context.Cause(ctx)))
	}
	w.mu.RLock()
	reading := w.confirmDone
	w.mu.RUnlock()
	if reading != nil && !w.awaitReturn(ctx, reading, " watcher end found a read of its bucket's stream still in flight") {
		finished = false
	}
	if finished && stopped == len(stops) {
		w.logger().Info(w.name+" watcher ended", slog.String("bucket", w.bucket), slog.Int("stopped", stopped))
	}
}

func (w *Watcher) awaitReturn(ctx context.Context, returned <-chan struct{}, unfinished string) bool {
	if _, taken := takeWithin(ctx, returned); taken {
		return true
	}
	w.logUnfinished(w.name+unfinished, context.Cause(ctx))
	<-returned
	return false
}

func (w *Watcher) haltContext() context.Context {
	if w.halt == nil {
		return context.Background()
	}
	return w.halt
}

func (w *Watcher) retireStopped(sub *subscription) bool {
	w.mu.Lock()
	stopped := w.stopped
	if stopped {
		w.retired = append(w.retired, sub)
	}
	w.mu.Unlock()
	if stopped {
		sub.discard()
	}
	return stopped
}

func takeWithin[T any](ctx context.Context, c <-chan T) (T, bool) {
	return takeWithinAfter(ctx, c, nil)
}

func takeWithinAfter[T any](ctx context.Context, c <-chan T, ended func()) (T, bool) {
	select {
	case value := <-c:
		return value, true
	case <-ctx.Done():
	}
	if ended != nil {
		ended()
	}
	select {
	case value := <-c:
		return value, true
	default:
		var none T
		return none, false
	}
}

func lostConnection(err error) bool {
	return errors.Is(err, bus.ErrConnectionLost) || errors.Is(err, bus.ErrRequestLostWithConnection) ||
		errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, nats.ErrDisconnected) ||
		errors.Is(err, nats.ErrConnectionReconnecting) || errors.Is(err, nats.ErrReconnectBufExceeded)
}

func (w *Watcher) logEnd(err error) {
	switch {
	case err == nil, errors.Is(err, nats.ErrBadSubscription):
	case errors.Is(err, nats.ErrConsumerNotFound):
		w.logger().Warn(w.name+" watcher's consumer was already gone at its end",
			slog.String("bucket", w.bucket), slog.String("error", err.Error()))
	case lostConnection(err):
		w.logger().Warn(w.name+" watcher's consumer was left to the server: the connection was lost before its delete",
			slog.String("bucket", w.bucket), slog.String("error", bus.Reconnecting(err).Error()))
	default:
		w.logger().Error(w.name+" watcher end failed",
			slog.String("bucket", w.bucket), slog.String("error", err.Error()))
	}
}

func (w *Watcher) logUnfinished(message string, cause error) {
	level := slog.LevelError
	if lostConnection(cause) {
		level = slog.LevelWarn
	}
	w.logger().Log(context.Background(), level, message, slog.String("bucket", w.bucket), slog.String("error", bus.Reconnecting(cause).Error()))
}

func (w *Watcher) watchDone() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.watching--
	if w.watching == 0 && w.idle != nil {
		close(w.idle)
		w.idle = nil
	}
}

type subscription struct {
	watcher *bus.KeyWatcher
	cancel  context.CancelFunc
}

func (s *subscription) stopAside(ctx context.Context, stopped func(error)) bool {
	return bus.GoOnConnection(ctx, s.watcher.Conn(), func(retained context.Context) {
		err := s.watcher.StopWithin(retained)
		s.cancel()
		stopped(err)
	})
}

func (s *subscription) stopping() <-chan error {
	stopped := make(chan error, 1)
	if !s.stopAside(context.Background(), func(err error) { stopped <- err }) {
		s.cancel()
		stopped <- nats.ErrConnectionClosed
	}
	return stopped
}

func (s *subscription) stop() error {
	err := <-s.stopping()
	eventline.APIError("subscription.stop", "CONSUMER.DELETE", err)
	return err
}

func (s *subscription) discard() {
	if !bus.GoOnConnection(context.Background(), s.watcher.Conn(), func(context.Context) {
		bus.DrainWatcher(s.watcher)
		s.cancel()
	}) {
		s.cancel()
	}
}

func (s *subscription) retireWithin(run context.Context, after AfterFunc) {
	stopped := make(chan struct{})
	if !bus.GoOnConnection(context.Background(), s.watcher.Conn(), func(retained context.Context) { s.drainWithin(retained, after, stopped) }) {
		s.cancel()
		return
	}
	select {
	case <-stopped:
	case <-run.Done():
	}
}

func (s *subscription) drainWithin(ctx context.Context, after AfterFunc, stopped chan<- struct{}) {
	done := make(chan struct{})
	if !s.stopAside(ctx, func(error) { close(done) }) {
		s.cancel()
		close(done)
	}
	drainAfterStop(s.watcher.Updates(), done, after, stopped)
}

func drainAfterStop(updates <-chan jetstream.KeyValueEntry, done <-chan struct{}, after AfterFunc, stopped chan<- struct{}) {
	waiting := done
	var expired <-chan struct{}
	for updates != nil {
		select {
		case _, open := <-updates:
			if !open {
				updates = nil
			}
		case <-waiting:
			if stopped != nil {
				close(stopped)
			}
			waiting = nil
			signal := make(chan struct{}, 1)
			timer := after(bus.AbandonedWatcherDrain, notify(signal))
			defer timer.Stop()
			expired = signal
		case <-expired:
			updates = nil
		}
	}
	if waiting != nil {
		<-done
		if stopped != nil {
			close(stopped)
		}
	}
}

type ScanStops struct {
	stops sync.WaitGroup
}

type scanStopsKey struct{}

func (s *ScanStops) Context(parent context.Context) context.Context {
	return context.WithValue(parent, scanStopsKey{}, s)
}

func (s *ScanStops) Wait() {
	s.stops.Wait()
}

func scanStopsOf(ctx context.Context) *ScanStops {
	stops, _ := ctx.Value(scanStopsKey{}).(*ScanStops)
	return stops
}

func (s *ScanStops) add() {
	if s != nil {
		s.stops.Add(1)
	}
}

func (s *ScanStops) done() {
	if s != nil {
		s.stops.Done()
	}
}
