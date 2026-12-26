package duty

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
)

// ValidateHoldOptions checks the renewal bounds and supplies the real clock when Clock is nil.
// Both hold drivers call it before sending the take statement.
func ValidateHoldOptions(name string, opts HoldOptions) (HoldOptions, error) {
	if opts.Margin < 0 || opts.TTL <= opts.Margin || opts.Renew <= 0 || opts.Renew >= opts.TTL-opts.Margin {
		return opts, fmt.Errorf("hold %q: options TTL %s, Renew %s, Margin %s: need 0 <= Margin < TTL and 0 < Renew < TTL - Margin",
			name, opts.TTL, opts.Renew, opts.Margin)
	}
	opts.Clock = orReal(opts.Clock)
	return opts, nil
}

// HoldLifecycle keeps a hold's renewal schedule, loss deadline and stop/join state without storage.
// One driver goroutine calls NextRenewal and Renewed in pairs, then defers RenewalsDone.
// Lost, Deadline, Lose and Stop may be called concurrently with that goroutine.
// A lifecycle must not be copied after Start.
type HoldLifecycle struct {
	name          string
	opts          HoldOptions
	ctx           context.Context
	stop          context.CancelFunc
	done          chan struct{}
	renewals      *clock.Ticker
	cancelRenewal context.CancelFunc

	mu       sync.Mutex
	deadline time.Time
	timer    clock.Timer
	expired  bool
	lost     chan struct{}
}

// Start initializes a zero lifecycle after a successful take sent at sent on opts.Clock.
// opts must be the result of ValidateHoldOptions. The driver must start its renewal goroutine
// before returning the hold, even when the take answered after the loss deadline.
func (h *HoldLifecycle) Start(name string, opts HoldOptions, sent time.Time) {
	h.name, h.opts = name, opts
	h.ctx, h.stop = context.WithCancel(context.Background())
	h.done = make(chan struct{})
	h.deadline = sent.Add(opts.TTL - opts.Margin)
	h.lost = make(chan struct{})
	h.mu.Lock()
	h.timer = opts.Clock.AfterFunc(h.deadline.Sub(opts.Clock.Now()), h.expire)
	h.mu.Unlock()
}

// NextRenewal waits for the next renewal and returns its bounded context and send time.
// A false result ends the driver loop. The first call arms the ticker on the driver goroutine;
// Renewed arms each later tick only after the preceding statement has answered.
func (h *HoldLifecycle) NextRenewal() (context.Context, time.Time, bool) {
	if h.renewals == nil {
		h.renewals = clock.NewTicker(h.opts.Clock, h.opts.Renew, false)
	}
	select {
	case <-h.ctx.Done():
		return nil, time.Time{}, false
	case <-h.lost:
		return nil, time.Time{}, false
	case <-h.renewals.C():
	}
	sent := h.renewals.Took()
	bounded, cancel := h.opts.Clock.WithTimeout(h.ctx, h.opts.Renew)
	h.cancelRenewal = cancel
	return bounded, sent, true
}

// Renewed reports the renewal's answer and releases its bounded context. An error leaves the
// deadline unchanged; zero affected rows lose the hold. A confirmed renewal never revives a
// deadline that has passed. The next due tick is retained when an unanswered renewal used its
// whole interval, so the driver tries again at once rather than waiting another interval.
func (h *HoldLifecycle) Renewed(sent time.Time, rows int64, err error) {
	h.cancelRenewal()
	switch {
	case err != nil:
		if h.ctx.Err() == nil {
			logTo(h.opts.Logger).Warn("renew hold failed; the loss deadline stays where it was", "hold", h.name, "deadline", h.Deadline(), "error", err)
		}
	case rows == 0:
		logTo(h.opts.Logger).Warn("hold lost: its row has lapsed, names another holder or is gone", "hold", h.name)
		h.Lose()
		return
	default:
		h.confirm(sent)
	}
	h.renewals.Next()
}

// RenewalsDone stops the ticker and joins the driver's completion to Stop. Only the driver
// goroutine calls it, once, after it has finished its last storage operation.
func (h *HoldLifecycle) RenewalsDone() {
	if h.renewals != nil {
		h.renewals.Stop()
	}
	close(h.done)
}

// Stop cancels the renewal, waits for the driver to finish, and closes Lost before the caller
// releases or lapses the stored hold. Repeated calls join the same completed driver.
func (h *HoldLifecycle) Stop() {
	h.stop()
	<-h.done
	h.Lose()
}

// Lost closes when the deadline passes, a renewal loses ownership, Lose runs or Stop completes.
func (h *HoldLifecycle) Lost() <-chan struct{} { return h.lost }

// Deadline returns the last confirmed send time plus TTL - Margin, or an earlier loss time.
// Once Lost closes the deadline never moves again.
func (h *HoldLifecycle) Deadline() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.deadline
}

// Lose closes Lost once and moves a future deadline back to the current time on the hold's clock.
func (h *HoldLifecycle) Lose() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.loseLocked()
}

func (h *HoldLifecycle) confirm(sent time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.expired {
		return
	}
	if !h.opts.Clock.Now().Before(h.deadline) {
		h.loseLocked()
		return
	}
	h.deadline = sent.Add(h.opts.TTL - h.opts.Margin)
	h.timer.Reset(h.deadline.Sub(h.opts.Clock.Now()))
}

func (h *HoldLifecycle) expire() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.expired || h.opts.Clock.Now().Before(h.deadline) {
		return
	}
	h.loseLocked()
}

func (h *HoldLifecycle) loseLocked() {
	if h.expired {
		return
	}
	h.expired = true
	h.timer.Stop()
	if now := h.opts.Clock.Now(); now.Before(h.deadline) {
		h.deadline = now
	}
	close(h.lost)
}
