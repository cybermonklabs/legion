package kvwatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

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
	w.clearProbeArm()
	w.clearIdleArm()
	w.clearDeadlineArm()
	w.clearCandidatesLocked()
	w.generation++
	// A stopped watcher completes no read, so a caller waiting for a copy it can serve stops
	// waiting (WaitComplete), and a barrier under way proves nothing (WaitCaughtUp).
	w.wakeComplete()
	w.wakeApplied()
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

// end is End's work, run once.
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
	// The stops retire began that have not returned yet: End waits for each, within ctx, as for
	// the stops it makes itself, and counts and logs it the same way.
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
	// A read of the bucket's stream counted before the stop (confirmStream) is the last one, since
	// none starts once the watcher is stopped: once it has answered, none reaches the server after
	// End returns. It is waited for after the stops, whose deletes must reach the server before the
	// connection drains, so a slow read delays none of them.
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

// takeWithin waits within ctx for a value on c, or for c's close, and reports whether it got one.
// A value sent, or a close made, by the moment it reads ctx as ended is taken all the same: a
// select on c and ctx picks either when both are ready, and ctx can already be done, since a
// hook's context ends the moment the connection is lost and a drain of a connection already
// reconnecting runs the hooks on one that has. So End never says that a stop or a watch had not
// finished when it had.
func takeWithin[T any](ctx context.Context, c <-chan T) (T, bool) {
	return takeWithinAfter(ctx, c, nil)
}

// takeWithinAfter is takeWithin, running ended, when not nil, once it has read ctx as ended and
// before it reads c that last time: a test sends there what a stop would send at that moment.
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

// lostConnection reports whether err says the connection was lost before a request reached the
// server or its answer came back: the drain hook's own cause (bus.ErrConnectionLost), a request
// the bus ended at that loss (bus.ErrRequestLostWithConnection: the watcher's stop, which a drop
// or a running client's close cuts off, bus.KeyWatcher.Stop), and what nats.go answers a request
// with when its connection is closed, disconnected by a reconnect, reconnecting, or, with the
// reconnect buffer off, refusing a publish until it reconnects.
func lostConnection(err error) bool {
	return errors.Is(err, bus.ErrConnectionLost) || errors.Is(err, bus.ErrRequestLostWithConnection) ||
		errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, nats.ErrDisconnected) ||
		errors.Is(err, nats.ErrConnectionReconnecting) || errors.Is(err, nats.ErrReconnectBufExceeded)
}

// lateStop is how stopping a watcher that a watch armed after End had taken the retired ones
// ended. When End stopped waiting for that watch because the connection was lost, the stop runs
// on a connection the drain has gone on without (nats.go refuses it as "connection draining"
// once the connection's drain begins, nats.go's Unsubscribe), so a failure other than the consumer
// being gone is that loss, and the consumer is left to the server as End's own are.
func lateStop(err, endCause error) error {
	if err == nil || !lostConnection(endCause) || errors.Is(err, nats.ErrConsumerNotFound) {
		return err
	}
	return fmt.Errorf("%w: %w", endCause, err)
}

// logEnd logs how stopping one retired watcher ended (End).
func (w *Watcher) logEnd(err error) {
	switch {
	case err == nil, errors.Is(err, nats.ErrBadSubscription):
		// Stopped, or its subscription had already ended.
	case errors.Is(err, nats.ErrConsumerNotFound):
		w.logger().Warn(w.name+" watcher's consumer was already gone at its end",
			slog.String("bucket", w.bucket), slog.String("error", err.Error()))
	case lostConnection(err):
		// A delete refused while nats.go reconnects is logged by name (bus.Reconnecting), not as
		// nats.go's "outbound buffer limit exceeded".
		w.logger().Warn(w.name+" watcher's consumer was left to the server: the connection was lost before its delete",
			slog.String("bucket", w.bucket), slog.String("error", bus.Reconnecting(err).Error()))
	default:
		w.logger().Error(w.name+" watcher end failed",
			slog.String("bucket", w.bucket), slog.String("error", err.Error()))
	}
}

// logUnfinished logs what End could not wait for: at WARN when the connection was lost, since the
// server then ends what it would have, and at ERROR when End's deadline passed.
func (w *Watcher) logUnfinished(message string, cause error) {
	level := slog.LevelError
	if lostConnection(cause) {
		level = slog.LevelWarn
	}
	w.logger().Log(context.Background(), level, message, slog.String("bucket", w.bucket), slog.String("error", bus.Reconnecting(cause).Error()))
}

// watchDone counts a watch out (watching), and wakes End once none is left. move, expect and
// reported are the watch's own (watch): a Rewatch that returned nil covers the disconnects the bus
// reported before it began (rewatched), while one that failed leaves its caller to run the hook
// again. The last setup to exit, installed, discarded or failed, has the cache forget the fences
// that setup held back (cleanupFences): with no setup left, no read can still install that the
// copy's gap evidence or a held fence was kept for. It also hands off a repair no one owns: a last
// setup that leaves while the copy needs a read that none of its owners will make (unownedLocked)
// arms one re-read of the current generation, through the handle of the latest Rewatch begun since
// the last install (rewatchKV) when there is one. A setup whose error goes back to a caller that
// runs it again (rerunsLocked) leaves the repair to that caller.
func (w *Watcher) watchDone(move bool, expect, reported uint64, err error) {
	w.mu.Lock()
	w.watching--
	last := w.watching == 0
	if move && err == nil {
		w.rewatched = max(w.rewatched, reported)
	}
	if last && (err == nil || !w.rerunsLocked(move, expect)) && w.unownedLocked() {
		if w.rewatchKV != nil {
			w.kv = *w.rewatchKV
		}
		w.armReread(w.generation, 0, unownedCause)
	}
	if last && w.idle != nil {
		close(w.idle)
		w.idle = nil
	}
	cleanup := last && !w.stopped
	w.mu.Unlock()
	if cleanup {
		w.cleanupFences()
	}
}

// rerunsLocked reports, under mu, whether the caller of a watch that failed runs it again: a
// Rewatch's does (the bus's recovery after a reconnect hook, the self-health rebuild's next pass,
// the CI verify watch's repair), a re-read's does while its generation is still current (reread
// arms itself again), and Start's records the error for a Rewatch to repair while no watcher is
// current. A re-read whose generation moved arms nothing, and Start only logs once a Rewatch
// installed a watcher.
func (w *Watcher) rerunsLocked(move bool, expect uint64) bool {
	return move || (expect != 0 && expect == w.generation) || (expect == 0 && w.watcher == nil)
}

// unownedLocked reports, under mu, whether the copy needs a read that none of its owners holds:
// the watcher runs and has no terminal error, which a Rewatch repairs (Err); the copy does not
// follow its bucket; no installed read is under way that can still complete (completes); no
// re-read is armed that has not fired; and every disconnect the bus reported is covered by a
// Rewatch that began after it and returned nil, since the reconnect hook's Rewatch owns the
// replacement of a reported disconnect until then. A disconnect only a read found (lifeEnded) is
// not counted: the hook's Rewatch for that reconnect may have begun before it. Its caller holds no
// setup in flight beside its own.
func (w *Watcher) unownedLocked() bool {
	return !w.stopped && w.err == nil && !w.following &&
		!(w.reading && w.completes(w.generation)) &&
		(w.rereadTimer == nil || w.rereadFired) &&
		w.reported <= w.rewatched
}

// cleanupFences hands the cache its fence cleanup (Cache.CleanupFences) outside mu and under
// applyMu, as every cache hook is called. A watch returns without waiting on a hook another
// goroutine holds: when applyMu is taken, the cleanup runs once that hook lets it go.
func (w *Watcher) cleanupFences() {
	if !w.applyMu.TryLock() {
		go func() {
			w.applyMu.Lock()
			defer w.applyMu.Unlock()
			w.cache.CleanupFences(w)
		}()
		return
	}
	defer w.applyMu.Unlock()
	w.cache.CleanupFences(w)
}

// subscription is one watcher of the bucket (bus.KeyValue.WatchKeys) and the cancel of the context
// its subscription lives in (watch). Whoever stops it, or reads it to its end, cancels that
// context, which releases the goroutine nats.go parks on it.
type subscription struct {
	watcher *bus.KeyWatcher
	cancel  context.CancelFunc
}

// stop unsubscribes the watcher, which deletes the ordered consumer nats.go created for it, then
// cancels its context, and returns the stop's error: a delete the loss of the watcher's connection
// cut off answers that loss at once (bus.KeyWatcher.Stop), which End logs as a consumer left to
// the server (lostConnection). It never waits for the watcher's updates to close: they close once
// the subscription's goroutine has delivered what it holds, which needs a reader (consume,
// discard), since nats.go's delivery blocks holding the watcher's lock on a full 256-entry buffer.
// A stop is safe at any moment, mid-scan included: the jetstream watcher has no timer that could
// send after the close.
func (s *subscription) stop() error {
	err := s.watcher.Stop()
	s.cancel()
	return err
}

// discard reads and drops the watcher's entries until nats.go closes them, then cancels its
// context. A watcher nothing reads keeps its subscription's goroutine parked on a full buffer for
// the life of the process.
func (s *subscription) discard() {
	bus.DrainWatcher(s.watcher)
	s.cancel()
}

// retireWithin retires a watcher that was never installed: a watch's run ended while its create
// was in flight, or a newer generation or stream overtook it (watch). It stops the watcher and
// waits for that stop until it returns or run ends, whichever is first. The stop also ends at
// the watcher's connection loss (bus.KeyWatcher.Stop), without waiting out its consumer delete,
// a request that takes no context. Otherwise a watch under a live run returns with its watcher
// stopped, as the previous watcher's stop does (watch). The rest goes on by itself (drainWithin):
// nothing of the watcher outlives the stop by more than bus.AbandonedWatcherDrain, a wait armed
// through after, the watcher's AfterFunc (WithAfterFunc).
func (s *subscription) retireWithin(run context.Context, after AfterFunc) {
	stopped := make(chan struct{})
	go s.drainWithin(after, stopped)
	select {
	case <-stopped:
	case <-run.Done():
	}
}

// drainWithin stops the watcher (stop, which unsubscribes it, deleting its consumer, then cancels
// its context, releasing the goroutine nats.go parks on it) and closes stopped when that returns.
// It reads and drops the watcher's entries while the stop runs, as discard does, and after it until
// nats.go closes them or bus.AbandonedWatcherDrain passes, whichever comes first. So nothing of the
// watcher outlives the stop by more than that bound. The wait is armed through after once the stop
// returns, signals without blocking (notify), and is stopped when the drain ends.
func (s *subscription) drainWithin(after AfterFunc, stopped chan<- struct{}) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = s.stop()
	}()
	drainAfterStop(s.watcher.Updates(), done, after, stopped)
}

// drainAfterStop reads updates while done's stop runs, joins that stop even if updates close
// first, and bounds the tail by bus.AbandonedWatcherDrain through after. When stopped is nonnil,
// it closes once the stop returns, independently of the tail (retireWithin).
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

// ScanStops joins watcher stops from ScanExistingKeys, ScanExistingKeysOn, ScanExistingRecords
// and ScanWritesSince run under its Context. A scan returns without waiting for its watcher's
// stop, which deletes the ordered consumer nats.go created for the watch: its retirement
// stops the watcher on a goroutine of its own. A caller that must outlast that delete, such as a
// loop whose end the listener waits for before it drains NATS, runs its scans under Context and
// then calls Wait. A scan registers its stop before it returns, and Wait returns once the stop of
// every scan registered so far has returned and its watch's context has been cancelled. Wait does
// not wait for the rest of the retirement, which goes on reading and dropping the stopped
// watcher's updates until nats.go closes them or bus.AbandonedWatcherDrain passes on the scan's
// idle clock. A scan that made no watch, or whose watch closed before the scan was done with it,
// stops nothing and registers nothing.
//
// Except for certified ScanExistingRecords scans, the context passed to a scan must not end
// before Wait returns. Otherwise nats.go can unsubscribe before Stop's consumer delete is
// answered; use context.Background() or context.WithoutCancel, before or after Context.
// A certified ScanExistingRecords scan keeps the caller's context as its request and delivery
// budget but separates the watch's lifetime internally, so its caller may pass a deadline.
//
// Call Wait only after all associated scan calls return. Do not start another scan using this
// owner until Wait returns. The zero value is ready to use, and a ScanStops must not be copied
// after its first use.
type ScanStops struct {
	stops sync.WaitGroup
}

// scanStopsKey is the context key of the ScanStops a scan's stop registers with (ScanStops.Context).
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

// scanStopsOf is the ScanStops ctx carries (ScanStops.Context), or nil when it carries none, as a
// request's scan does.
func scanStopsOf(ctx context.Context) *ScanStops {
	stops, _ := ctx.Value(scanStopsKey{}).(*ScanStops)
	return stops
}

// add registers one stop a scan hands its retirement. A nil s, a scan no caller owns, registers
// nothing.
func (s *ScanStops) add() {
	if s != nil {
		s.stops.Add(1)
	}
}

// done ends the registration add made, once the stop has returned and the watch's context has
// been cancelled. A nil s ends nothing.
func (s *ScanStops) done() {
	if s != nil {
		s.stops.Done()
	}
}
