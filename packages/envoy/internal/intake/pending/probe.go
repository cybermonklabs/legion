package pending

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/cilane"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/stores"
)

// maxPullBackoff is the longest the pending durable's pull waits before it binds again after a
// failed pull, as the delivery durables' pulls wait.
const maxPullBackoff = time.Minute

// Run pulls the pending durable envoy-intake-ci-pending until ctx ends, in byte-budgeted batches
// in stored order. Each copy is published and acknowledged under work before the next is taken
// (take), so copies taken before ctx ended finish unless work ends too. A pull that finds the
// durable gone marks it absent, so no more copies are made, and binds it again after a backoff.
func (l *Lane) Run(ctx, work context.Context) {
	for failures := 0; ctx.Err() == nil; {
		progressed, err := l.pull(ctx, work)
		if ctx.Err() != nil {
			return
		}
		if progressed {
			failures = 0
		}
		failures++
		if errors.Is(err, nats.ErrConsumerNotFound) || errors.Is(err, nats.ErrConsumerDeleted) {
			l.absent()
			l.expireFailure()
		} else {
			l.config.Logger.Warn("intake ci pending pull failed", slog.String("durable", bus.IntakeCIPendingDurable), slog.String("error", err.Error()))
		}
		if l.config.Clock.Sleep(ctx, min(time.Second<<min(failures-1, 6), maxPullBackoff)) != nil {
			return
		}
	}
}

// absent marks the pending durable gone, logging it at ERROR the first time.
func (l *Lane) absent() {
	if !l.durableAbsent.Swap(true) {
		l.config.Logger.Error(DurableAbsentLine, slog.String("durable", bus.IntakeCIPendingDurable),
			slog.String("stream", bus.IntakeCIPendingStream), slog.String("action", "no copy is made: each later delivery that needs one is a gap"))
	}
}

// pull binds the pending durable and takes its copies until ctx ends or a pull fails. It finishes
// every batch already in hand under work and joins its progress acknowledgements before returning.
func (l *Lane) pull(ctx, work context.Context) (bool, error) {
	js := l.config.Bus.JS()
	info, err := js.ConsumerInfo(bus.IntakeCIPendingStream, bus.IntakeCIPendingDurable, nats.Context(ctx))
	if err != nil {
		return false, fmt.Errorf("read the durable %s: %w", bus.IntakeCIPendingDurable, err)
	}
	l.durableAbsent.Store(false)
	pull, err := bus.BindPull(l.config.Bus.Connection(), info, stores.PendingFilter)
	if err != nil {
		return false, fmt.Errorf("bind the durable %s: %w", bus.IntakeCIPendingDurable, err)
	}
	ackWait := info.Config.AckWait
	if ackWait <= 0 {
		ackWait = stores.AckWait
	}
	// Fetch can hold an arrival before takeBatch starts its progress keeper. A third of AckWait
	// leaves room for the first tick and its report, not a guarantee about scheduling or transit.
	// Round a zero quotient up to one nanosecond so every positive AckWait yields a positive
	// window, while the production pull bound remains five seconds.
	fetchWait := min(pullWait, max(ackWait/3, time.Nanosecond))
	progressed := false
	for {
		l.mu.Lock()
		batch := DrainBatch
		if l.state == failed {
			batch = 1
		}
		l.mu.Unlock()
		waiting, cancel := context.WithTimeout(ctx, fetchWait)
		msgs, err := pull.Fetch(waiting, batch, DrainBytes)
		cancel()
		if len(msgs) > 0 {
			progressed = true
		}
		if err := l.takeBatch(ctx, work, msgs, ackWait); err != nil {
			return progressed, err
		}
		switch {
		case ctx.Err() != nil:
			return progressed, ctx.Err()
		case len(msgs) > 0:
		case err == nil, errors.Is(err, context.DeadlineExceeded), errors.Is(err, nats.ErrTimeout):
			progressed = true
			if err := l.drained(ctx); err != nil {
				return progressed, err
			}
		default:
			return progressed, fmt.Errorf("pull from the durable %s: %w", bus.IntakeCIPendingDurable, err)
		}
	}
}

// takeBatch protects queued copies as well as the copy being taken. take retries a failed
// publication in place at the probe's pace, so later copies remain protected behind it and never
// publish first. An error leaves the unacknowledged suffix to the durable. Progress is sent in
// stored order, so the suffix's acknowledgement waits also expire in that order after release.
// Once ctx ends (Drain), a working or draining lane still completes every copy it holds, and only
// a failed lane, whose next try waits on the probe's pace, releases its unacknowledged suffix
// before taking the next copy. A take that fails once ctx has ended releases the copies it did not
// finish, its own included, whatever the lane's state, since nothing in this process takes them
// again.
func (l *Lane) takeBatch(ctx, work context.Context, msgs []*nats.Msg, ackWait time.Duration) error {
	if len(msgs) == 0 {
		return nil
	}
	progress := startProgress(msgs, ackWait)
	defer progress.stop()
	for i, msg := range msgs {
		// The suffix is released in stored order via Nak so a replacement processor preserves
		// order without waiting out AckWait.
		if ctx.Err() != nil && l.failing() {
			if work.Err() == nil {
				for _, tail := range msgs[i:] {
					_ = tail.Nak()
				}
			}
			return ctx.Err()
		}
		if err := l.take(ctx, work, msg); err != nil {
			if ctx.Err() != nil && work.Err() == nil {
				for _, tail := range msgs[i:] {
					_ = tail.Nak()
				}
			}
			return err
		}
		progress.complete()
	}
	return nil
}

// drained is the pull's turn when it found no copy to take: where the durable holds none, the
// GitHub durable tries the lane again, at once after a drain and, where every copy of a failed
// lane was a gap, once ProbeInterval has passed since the try that failed.
func (l *Lane) drained(ctx context.Context) error {
	if !l.copying() {
		return nil
	}
	reading, cancel := context.WithTimeout(ctx, consumerRead)
	defer cancel()
	info, err := l.config.Bus.JS().ConsumerInfo(bus.IntakeCIPendingStream, bus.IntakeCIPendingDurable, nats.Context(reading))
	if err != nil {
		return fmt.Errorf("read the durable %s: %w", bus.IntakeCIPendingDurable, err)
	}
	if info.NumPending > 0 || info.NumAckPending > 0 {
		return nil
	}
	l.expireFailure()
	return nil
}

// expireFailure restores direct publishing on the GitHub durable where the copies have drained,
// or where the lane failed with no copy left to try and ProbeInterval has passed since its try.
func (l *Lane) expireFailure() {
	l.mu.Lock()
	restored := l.state == draining || (l.state == failed && !l.config.Clock.Now().Before(l.lastTry.Add(ProbeInterval)))
	if restored {
		l.state = working
	}
	l.mu.Unlock()
	if restored {
		l.config.Logger.Info(LaneRestoredLine, slog.String("durable", bus.IntakeCIPendingDurable))
	}
}

// take publishes the CI-lane publications of msg, one copy, and acknowledges it, then deletes its
// pending body. A copy that is refused for its own reason, or whose pending body is gone, is
// counted as its gap and acknowledged, and is no failure of the lane. While the lane fails, each
// try waits for the probe's pace (awaitProbe); a try that fails is made again at the next. It
// returns an error once ctx has ended or the acknowledgement failed, leaving the copy to the
// durable.
func (l *Lane) take(ctx, work context.Context, msg *nats.Msg) error {
	var (
		d    delivery.Delivery
		body string
		item contracts.Envelope
	)
	for read := false; ; {
		if !read {
			var err error
			d, body, err = readCopy(work, msg, l.config.Bodies.Objects())
			switch {
			case work.Err() != nil:
				return work.Err()
			case errors.Is(err, nats.ErrObjectNotFound):
				l.gap(d, BodyAbsent, err, slog.LevelError)
				return l.acknowledge(work, msg, d, "")
			case errors.Is(err, delivery.ErrUnreadable), errors.Is(err, errNotACopy):
				l.gap(d, ProjectionRefused, err, slog.LevelError)
				return l.acknowledge(work, msg, d, body)
			case err != nil:
				l.config.Logger.Warn("intake ci pending copy read failed", slog.String("subject", msg.Subject), slog.String("error", err.Error()))
				if err := l.config.Clock.Sleep(ctx, time.Second); err != nil {
					return err
				}
				continue
			}
			if item, err = cilane.Envelope(d.Event, d.SenderID, d.Body); err != nil {
				l.gap(d, ProjectionRefused, err, slog.LevelError)
				return l.acknowledge(work, msg, d, body)
			}
			// The projected envelope carries everything publish needs; drop the raw body before
			// waiting on probe intervals or retries so an object-backed payload is not pinned.
			d.Body = nil
			read = true
		}
		// Probe pacing waits on ctx (pulling) so Drain releases a failed-lane copy promptly
		// instead of waiting out ProbeInterval loops past DrainLimit.
		if err := l.awaitProbe(ctx); err != nil {
			return err
		}
		switch tried, err := l.publish(work, d, item); {
		case err == nil:
			l.probed()
			return l.acknowledge(work, msg, d, body)
		case work.Err() != nil:
			return work.Err()
		case refused(err):
			l.gap(d, refusalReason(err), err, slog.LevelError)
			return l.acknowledge(work, msg, d, body)
		default:
			l.fail(tried, d, err)
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
	}
}

// awaitProbe waits, while the lane fails, until ProbeInterval has passed on the processor's clock
// since the start of the try that failed, and then reads the pending durable, so a durable gone
// while the lane failed is found at the probe's pace.
func (l *Lane) awaitProbe(ctx context.Context) error {
	l.mu.Lock()
	probing, due := l.state == failed, l.lastTry.Add(ProbeInterval)
	l.mu.Unlock()
	if !probing {
		return nil
	}
	if wait := due.Sub(l.config.Clock.Now()); wait > 0 {
		if err := l.config.Clock.Sleep(ctx, wait); err != nil {
			return err
		}
	}
	reading, cancel := context.WithTimeout(ctx, consumerRead)
	defer cancel()
	_, err := l.config.Bus.JS().ConsumerInfo(bus.IntakeCIPendingStream, bus.IntakeCIPendingDurable, nats.Context(reading))
	if err != nil && ctx.Err() == nil {
		return fmt.Errorf("read the durable %s: %w", bus.IntakeCIPendingDurable, err)
	}
	return err
}

// probed marks the lane draining once a copy's try published: the rest of the copies publish one
// after another, with no pace.
func (l *Lane) probed() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.state == failed {
		l.state = draining
	}
}

// failing reports whether the lane is failed: no probe has published since its last failure, so
// its next try waits on the probe's pace (awaitProbe).
func (l *Lane) failing() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.state == failed
}

// acknowledge acknowledges msg, a copy of d, waiting for the durable's answer, and then deletes
// body, its pending body, where it has one: a pending body is deleted only once no copy names it.
func (l *Lane) acknowledge(ctx context.Context, msg *nats.Msg, d delivery.Delivery, body string) error {
	if err := msg.AckSync(nats.Context(ctx)); err != nil {
		return fmt.Errorf("acknowledge the copy %s: %w", msg.Subject, err)
	}
	if body == "" {
		return nil
	}
	deleting, cancel := context.WithTimeout(ctx, WriteBound)
	defer cancel()
	if err := l.config.Bodies.Delete(deleting, body); err != nil {
		l.config.Logger.Warn("intake ci pending body delete failed", slog.String("delivery", d.SenderID), slog.String("body", body), slog.String("error", err.Error()))
	}
	return nil
}

// batchProgress keeps every unfinished copy of a fetched batch in progress on the wall clock,
// since the acknowledgement wait it holds off is the server's. One goroutine serves the whole
// batch and stop joins it before returning, so no progress acknowledgement can outlive pull.
type batchProgress struct {
	mu     sync.Mutex
	msgs   []*nats.Msg
	next   int
	done   chan struct{}
	joined chan struct{}
}

func startProgress(msgs []*nats.Msg, ackWait time.Duration) *batchProgress {
	p := &batchProgress{
		msgs:   msgs,
		done:   make(chan struct{}),
		joined: make(chan struct{}),
	}
	interval := max(ackWait/3, time.Millisecond)
	ticker := time.NewTicker(interval)
	go func() {
		defer close(p.joined)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				p.beat()
			case <-p.done:
				return
			}
		}
	}()
	return p
}

func (p *batchProgress) beat() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.next >= len(p.msgs) {
		return
	}
	for _, msg := range p.msgs[p.next:] {
		_ = msg.InProgress()
	}
}

func (p *batchProgress) complete() {
	p.mu.Lock()
	p.msgs[p.next] = nil
	p.next++
	p.mu.Unlock()
}

func (p *batchProgress) stop() {
	close(p.done)
	<-p.joined
}
