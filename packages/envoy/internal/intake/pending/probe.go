package pending

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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

// Run pulls the pending durable envoy-intake-ci-pending until ctx ends: one copy at a time, in the
// order the stream stored them, each published and acknowledged under work before the next is
// taken (take), so a copy taken before ctx ended is processed to its end unless work ends too. A
// pull that finds the durable gone marks it absent, so no more copies are made, and binds it again
// after a backoff.
func (l *Lane) Run(ctx, work context.Context) {
	for failures := 1; ctx.Err() == nil; failures++ {
		err := l.pull(ctx, work)
		if ctx.Err() != nil {
			return
		}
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

// pull binds the pending durable and takes its copies until ctx ends or a pull fails, each copy
// it took under work.
func (l *Lane) pull(ctx, work context.Context) error {
	js := l.config.Bus.JS()
	info, err := js.ConsumerInfo(bus.IntakeCIPendingStream, bus.IntakeCIPendingDurable, nats.Context(ctx))
	if err != nil {
		return fmt.Errorf("read the durable %s: %w", bus.IntakeCIPendingDurable, err)
	}
	sub, err := js.PullSubscribe(stores.PendingFilter, bus.IntakeCIPendingDurable, nats.Bind(bus.IntakeCIPendingStream, bus.IntakeCIPendingDurable))
	if err != nil {
		return fmt.Errorf("bind the durable %s: %w", bus.IntakeCIPendingDurable, err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	l.durableAbsent.Store(false)
	ackWait := info.Config.AckWait
	if ackWait <= 0 {
		ackWait = stores.AckWait
	}
	for {
		waiting, cancel := context.WithTimeout(ctx, pullWait)
		msgs, err := sub.Fetch(1, nats.Context(waiting))
		cancel()
		for _, msg := range msgs {
			if err := l.take(work, msg, ackWait); err != nil {
				return err
			}
		}
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case len(msgs) > 0:
		case err == nil, errors.Is(err, context.DeadlineExceeded), errors.Is(err, nats.ErrTimeout):
			if err := l.drained(ctx); err != nil {
				return err
			}
		default:
			return fmt.Errorf("pull from the durable %s: %w", bus.IntakeCIPendingDurable, err)
		}
	}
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
func (l *Lane) take(ctx context.Context, msg *nats.Msg, ackWait time.Duration) error {
	stop := keepInProgress(msg, ackWait)
	defer stop()
	var (
		d    delivery.Delivery
		body string
		item contracts.Envelope
	)
	for read := false; ; {
		if !read {
			var err error
			d, body, err = readCopy(ctx, msg, l.config.Bodies.Objects())
			switch {
			case ctx.Err() != nil:
				return ctx.Err()
			case errors.Is(err, nats.ErrObjectNotFound):
				l.gap(d, BodyAbsent, err, slog.LevelError)
				return l.acknowledge(ctx, msg, d, "")
			case errors.Is(err, delivery.ErrUnreadable), errors.Is(err, errNotACopy):
				l.gap(d, ProjectionRefused, err, slog.LevelError)
				return l.acknowledge(ctx, msg, d, body)
			case err != nil:
				l.config.Logger.Warn("intake ci pending copy read failed", slog.String("subject", msg.Subject), slog.String("error", err.Error()))
				if err := l.config.Clock.Sleep(ctx, time.Second); err != nil {
					return err
				}
				continue
			}
			if item, err = cilane.Envelope(d.Event, d.SenderID, d.Body); err != nil {
				l.gap(d, ProjectionRefused, err, slog.LevelError)
				return l.acknowledge(ctx, msg, d, body)
			}
			// The projected envelope carries everything publish needs; drop the raw body before
			// waiting on probe intervals or retries so an object-backed payload is not pinned.
			d.Body = nil
			read = true
		}
		if err := l.awaitProbe(ctx); err != nil {
			return err
		}
		switch tried, err := l.publish(ctx, d, item); {
		case err == nil:
			l.probed()
			return l.acknowledge(ctx, msg, d, body)
		case ctx.Err() != nil:
			return ctx.Err()
		case refused(err):
			l.gap(d, refusalReason(err), err, slog.LevelError)
			return l.acknowledge(ctx, msg, d, body)
		default:
			l.fail(tried, d, err)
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

// keepInProgress sends msg's progress acknowledgement each third of ackWait until stop is called,
// so a copy the probe holds is not given again. It runs on the wall clock, since the
// acknowledgement wait it holds off is the server's.
func keepInProgress(msg *nats.Msg, ackWait time.Duration) (stop func()) {
	ticker := time.NewTicker(ackWait / 3)
	done := make(chan struct{})
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				_ = msg.InProgress()
			case <-done:
				return
			}
		}
	}()
	return func() { close(done) }
}
