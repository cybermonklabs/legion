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
	var gaveUp error
	if idle != nil {
		if _, finished := takeWithin(ctx, idle); !finished {
			gaveUp = context.Cause(ctx)
			w.logUnfinished(w.name+" watcher end found a watch still starting", gaveUp)
		}
	}
	w.mu.Lock()
	retired := w.retired
	w.retired = nil
	stopping := make([]chan error, 0, len(w.stopping))
	for _, done := range w.stopping {
		stopping = append(stopping, done)
	}
	w.stopping = nil
	w.ended = true
	w.endCause = gaveUp
	w.mu.Unlock()
	results := make(chan error, len(retired)+len(stopping))
	for _, watcher := range retired {
		go func() { results <- watcher.stop() }()
	}
	for _, done := range stopping {
		go func() { results <- <-done }()
	}
	stopped := 0
	for range len(retired) + len(stopping) {
		if err, returned := takeWithin(ctx, results); returned {
			w.logEnd(err)
			stopped++
		} else {
			w.logEnd(fmt.Errorf("delete its consumer: %w", context.Cause(ctx)))
		}
	}
	w.mu.RLock()
	reading := w.confirmDone
	w.mu.RUnlock()
	readAnswered := true
	if reading != nil {
		if _, readAnswered = takeWithin(ctx, reading); !readAnswered {
			w.logUnfinished(w.name+" watcher end found a read of its bucket's stream still in flight", context.Cause(ctx))
		}
	}
	if gaveUp == nil && readAnswered && stopped == len(retired)+len(stopping) {
		w.logger().Info(w.name+" watcher ended", slog.String("bucket", w.bucket), slog.Int("stopped", stopped))
	}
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

func lateStop(err, endCause error) error {
	if err == nil || !lostConnection(endCause) || errors.Is(err, nats.ErrConsumerNotFound) {
		return err
	}
	return fmt.Errorf("%w: %w", endCause, err)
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

func (s *subscription) stop() error {
	err := s.watcher.Stop()
	eventline.APIError("subscription.stop", "CONSUMER.DELETE", err)
	s.cancel()
	return err
}

func (s *subscription) discard() {
	bus.DrainWatcher(s.watcher)
	s.cancel()
}

func (s *subscription) retireWithin(run context.Context, after AfterFunc) {
	stopped := make(chan struct{})
	go s.drainWithin(after, stopped)
	select {
	case <-stopped:
	case <-run.Done():
	}
}

func (s *subscription) drainWithin(after AfterFunc, stopped chan<- struct{}) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = s.stop()
	}()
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
