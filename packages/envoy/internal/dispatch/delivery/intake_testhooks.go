//go:build testhooks

package delivery

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
)

type intakeHooks struct {
	shortHolds          bool
	reportEveryStandby  bool
	stopArmed           atomic.Pointer[func()]
	beforeRelease       atomic.Pointer[func()]
	attempted           atomic.Pointer[func(d *heldDurable)]
	retrying            atomic.Pointer[func(d *heldDurable, wait time.Duration)]
	checked             atomic.Pointer[func()]
	awaitingSettings    atomic.Pointer[func()]
	settingsWaiting     atomic.Pointer[func(retrying bool)]
	recordWatchAttached atomic.Pointer[func()]
}

// ShortTestIntakeRenewal is the renewal and check period used with WithShortTestHolds.
const ShortTestIntakeRenewal = intakeHoldRenew / 2

const shortTestHeadWriteRedeliverAfter = time.Second

// WithShortTestHolds halves the expiry, renewal and standby poll intervals together, so a
// subprocess test need not move the database's clock ahead of the stopped holder's loss timer.
// An event whose write was not stored is delivered again after shortTestHeadWriteRedeliverAfter,
// not headWriteRedeliverAfter. The loss margin, statement budgets and ownership checks are unchanged.
func WithShortTestHolds(enabled bool) IntakeOption {
	return func(tuning *intakeTuning) {
		tuning.shortHolds = enabled
		if enabled {
			tuning.headWriteRedeliverAfter = shortTestHeadWriteRedeliverAfter
		}
	}
}

// WithTestStandbyReports reports every actual standby decision without changing timers or ownership.
func WithTestStandbyReports(enabled bool) IntakeOption {
	return func(tuning *intakeTuning) { tuning.reportEveryStandby = enabled }
}

// WithMergedHeadClock sets the clock that the merged-head reader's settler key scan, bounded by
// cistore.RecordWait, runs on: clock.Real() unless a test gives one, and when c is nil.
func WithMergedHeadClock(c clock.Clock) IntakeOption {
	return func(tuning *intakeTuning) {
		if c != nil {
			tuning.mergedHeadClock = c
		}
	}
}

// SetStopBudget sets how long a stop waits for the held work.
func (h *HeldDurable) SetStopBudget(budget time.Duration) {
	h.tuning.stopBudget = budget
}

func (h *intakeHooks) runAfterHoldSchedule(ttl, renew, poll *time.Duration) {
	if h.shortHolds {
		*ttl, *renew, *poll = intakeHoldTTL/2, ShortTestIntakeRenewal, durableBindInterval/2
	}
}

func (h *intakeHooks) runBeforeStandbyReport(throttle *bindThrottle) {
	if h.reportEveryStandby {
		throttle.mu.Lock()
		defer throttle.mu.Unlock()
		throttle.standby = time.Time{}
	}
}

func (h *intakeHooks) runAfterStopArmed() { runHook(&h.stopArmed) }

func (h *intakeHooks) runBeforeRelease() { runHook(&h.beforeRelease) }

func (h *intakeHooks) runAfterAttempt(d *heldDurable) {
	if hook := h.attempted.Load(); hook != nil {
		(*hook)(d)
	}
}

func (h *intakeHooks) runBeforeRetryWait(d *heldDurable, wait time.Duration) {
	if hook := h.retrying.Load(); hook != nil {
		(*hook)(d, wait)
	}
}

func (h *intakeHooks) runAfterCheck() { runHook(&h.checked) }

func (h *intakeHooks) runBeforeSettingsWait() { runHook(&h.awaitingSettings) }

func (h *intakeHooks) runAfterSettingsPass(retrying bool) {
	if hook := h.settingsWaiting.Load(); hook != nil {
		(*hook)(retrying)
	}
}

func (h *intakeHooks) runAfterRecordWatchAttach() { runHook(&h.recordWatchAttached) }

type ciIntakeHooks struct {
	beforeCommit      atomic.Pointer[func() error]
	beforeFetchRecord atomic.Pointer[func() error]
	afterFetch        atomic.Pointer[func(ctx context.Context, n int, err error)]
	fetched           atomic.Pointer[func(n int)]
	watched           atomic.Pointer[func()]
	beforePublish     atomic.Pointer[func() error]
	beforeCreate      atomic.Pointer[func() error]
	streamFirst       atomic.Pointer[func(uint64) uint64]
	beforeRead        atomic.Pointer[func(int)]
	beforeClock       atomic.Pointer[func(int64) error]
}

func (h *ciIntakeHooks) runBeforeCommit() error { return failingHook(&h.beforeCommit) }

func (h *ciIntakeHooks) runBeforeFetchRecord() error { return failingHook(&h.beforeFetchRecord) }

func (h *ciIntakeHooks) runAfterFetch(ctx context.Context, n int, err error) {
	if hook := h.afterFetch.Load(); hook != nil {
		(*hook)(ctx, n, err)
	}
}

func (h *ciIntakeHooks) runAfterBatch(n int) {
	if hook := h.fetched.Load(); hook != nil {
		(*hook)(n)
	}
}

func (h *ciIntakeHooks) runAfterWatch() { runHook(&h.watched) }

func (h *ciIntakeHooks) runBeforePublish() error { return failingHook(&h.beforePublish) }

func (h *ciIntakeHooks) runBeforeCreate() error { return failingHook(&h.beforeCreate) }

func (h *ciIntakeHooks) runBeforeRead(n int) {
	if hook := h.beforeRead.Load(); hook != nil {
		(*hook)(n)
	}
}

func (h *ciIntakeHooks) runBeforeClock(consumerCreated int64) error {
	if hook := h.beforeClock.Load(); hook != nil {
		return (*hook)(consumerCreated)
	}
	return nil
}

func (h *ciIntakeHooks) readStreamFirst(seq uint64) uint64 {
	if hook := h.streamFirst.Load(); hook != nil {
		return (*hook)(seq)
	}
	return seq
}

type deliveryHooks struct {
	beforeHandBackPublish atomic.Pointer[func()]
	afterHandBackAdmitted atomic.Pointer[func()]
}

func (h *deliveryHooks) runBeforeHandBackPublish() { runHook(&h.beforeHandBackPublish) }

func (h *deliveryHooks) runAfterHandBackAdmitted() { runHook(&h.afterHandBackAdmitted) }

type durableHooks struct {
	boundHook   func()
	attemptHook func()
}

func (h *durableHooks) runAfterBound() {
	if h.boundHook != nil {
		h.boundHook()
	}
}

func (h *durableHooks) runBeforeAttempt() {
	if h.attemptHook != nil {
		h.attemptHook()
	}
}

func runHook(hook *atomic.Pointer[func()]) {
	if run := hook.Load(); run != nil {
		(*run)()
	}
}

func failingHook(hook *atomic.Pointer[func() error]) error {
	if run := hook.Load(); run != nil {
		return (*run)()
	}
	return nil
}
