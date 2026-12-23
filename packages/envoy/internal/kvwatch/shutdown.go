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

	"github.com/sjawhar/envoy/internal/bus"
)

// Stop retires the watcher for a shutdown, before the NATS drain. Its end then belongs to no live
// generation, so it records nothing and logs nothing, and every later Rewatch is a no-op: a
// reconnect hook or a self-health rebuild still running at shutdown arms no new watcher and
// reports no error. It disarms the current generation's waits, its scan's idle wait among them. It
// makes no request of the server, so it returns at once against one that does not answer: the
// watcher it retires, and any a watch in flight arms after it, are kept for End, and their consume
// goes on reading them, dropping what they deliver, until they end.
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

// End stops the watcher (Stop) and ends every watcher it retired while the connection still
// carries requests: the listener runs it from the bus's drain hook (bus.Client.AddDrainHook),
// before the connection's own drain. It waits, within ctx, for a watch still in flight to arm its
// watcher, then stops each one, which unsubscribes it, deletes the ordered consumer nats.go created
// for it and cancels the context its subscription lives in, and waits for those deletes within ctx.
// Left to the connection's drain, that delete races the drain and is refused as "connection
// draining" (bus.Client.AddDrainHook says how). A consumer already gone (a NATS restart loses an
// ordered consumer outright, and a disconnect past its inactive threshold lets the server delete
// it) is what the delete was for, so it is logged at WARN, and so is a delete the connection was
// lost before (lostConnection): the server deletes a consumer whose interest is gone on its own.
// Any other failure, and a delete still unanswered when ctx's deadline passes, is an ERROR. A
// watcher retire took out of service while a re-read waits has its stop under way already: End
// waits for that stop the same way, logs how it ended and counts it. A watch that arms its watcher
// after End has taken them stops that watcher itself (watch). After it has waited for each stop
// it made or found under way, End also waits, within ctx, for a read of the bucket's stream
// already in flight before the stop (confirmStream counts one from before its send: the probe's,
// the gate's or the completion check's), so a slow read holds back none of the deletes: no read
// starts once the watcher is stopped, so once that one has answered, none is left to reach the
// server after End returns. End does its work once: a later End, or one beside it, waits for the
// first to finish, within the first's ctx, and ends nothing more.
//
// Once every watcher it stopped has returned from its stop, whatever the deletes found, no watch
// was left starting and no read of the stream was left in flight, End logs `<name> watcher ended`
// at INFO, with the number it stopped.
// When ctx ended a wait first, the ERROR or WARN it logged for that wait is the record, and it logs
// no such line. That line, and not the state of the watcher's consumer, is what says the watcher
// ended: a consumer the server lost does not stay lost, since nats.go's ordered consumer creates a
// new one in its place once its idle heartbeats have been missing for a whole check (5 s
// heartbeats, checked every 10 s: nats.go v1.55.0 js.go, activityCheck). End then deletes that one
// with nothing else to report, or, while its create is still in flight, deletes nothing, since
// nats.go has not yet named it to the subscription (js.go deleteConsumer). nats.go deletes that
// one itself once the create answers and it finds the subscription closed (resetOrderedConsumer),
// but in a goroutine nothing waits for, so a connection that closes first leaves it for the server
// to remove once its interest is gone.
//
// End stops each watcher at once, whether or not its scan has ended: each watcher's subscription
// must end, and the consumer it names be deleted, before the connection drains (a consumer nats.go
// has not yet named, above, may be left to the server). That is safe with the jetstream watcher,
// which sends nothing once its subscription has ended, and its consume reads it until it closes.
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

// ScanStops joins the watcher stops of the scans a caller runs under its Context
// (ScanExistingKeys, ScanExistingKeysOn, ScanWritesSince). A scan returns without waiting for its
// watcher's stop, which deletes the ordered consumer nats.go created for the watch: its retirement
// stops the watcher on a goroutine of its own. A caller that must outlast that delete, such as a
// loop whose end the listener waits for before it drains NATS, runs its scans under Context and
// then calls Wait. A scan registers its stop before it returns, and Wait returns once the stop of
// every scan registered so far has returned and its watch's context has been cancelled. Wait does
// not wait for the rest of the retirement, which goes on reading and dropping the stopped
// watcher's updates until nats.go closes them or bus.AbandonedWatcherDrain passes on the scan's
// idle clock. A scan that made no watch, or whose watch closed before the scan was done with it,
// stops nothing and registers nothing.
//
// The context passed to a scan must not end before Wait returns. When it ends, nats.go
// unsubscribes the watch itself, and the scan's Stop can then return before the delete is
// answered. Use context.Background() or context.WithoutCancel for the context passed to the scan.
// The caller may apply context.WithoutCancel before or after Context.
//
// Call Wait only after all associated scan calls return. Do not start another scan using this
// owner until Wait returns. The zero value is ready to use, and a ScanStops must not be copied
// after its first use.
type ScanStops struct {
	stops sync.WaitGroup
}

type scanStopsKey struct{}

// Context is parent carrying s, so that each scan run under it registers its stop with s.
func (s *ScanStops) Context(parent context.Context) context.Context {
	return context.WithValue(parent, scanStopsKey{}, s)
}

// Wait returns once the stop of every scan registered with s has returned and its watch's context
// has been cancelled (ScanStops).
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
