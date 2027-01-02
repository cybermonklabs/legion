//go:build testhooks

package delivery

import (
	"cmp"
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	takeDeadline        clock.Deadline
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

// IntakeLimits lowers the delivery intake's head-write bounds: the deliveries an envelope whose own
// write failed gets before the intake keeps what failed or gives it up (headWriteMaxDeliveries), and
// the delay of each of its hand-backs (headWriteRedeliverAfter). A zero field keeps production's bound.
type IntakeLimits struct {
	HeadWriteMaxDeliveries  uint64
	HeadWriteRedeliverAfter time.Duration
}

// WithIntakeLimits runs the intakes under limits.
func WithIntakeLimits(limits IntakeLimits) IntakeOption {
	return func(tuning *intakeTuning) {
		tuning.headWriteMaxDeliveries = cmp.Or(limits.HeadWriteMaxDeliveries, tuning.headWriteMaxDeliveries)
		tuning.headWriteRedeliverAfter = cmp.Or(limits.HeadWriteRedeliverAfter, tuning.headWriteRedeliverAfter)
	}
}

// WithTestStandbyReports reports every actual standby decision without changing timers or ownership.
func WithTestStandbyReports(enabled bool) IntakeOption {
	return func(tuning *intakeTuning) { tuning.reportEveryStandby = enabled }
}

// WithTakeDeadline ends each try to take the durable's hold, its read and its take, at deadline in
// place of production's bound from the try's start: the moment a test process's own waits give up
// (DISPATCH_TEST_INTAKE_TAKE_DEADLINE in cmd/dispatch). The zero deadline keeps production's bound.
func WithTakeDeadline(deadline clock.Deadline) IntakeOption {
	return func(tuning *intakeTuning) { tuning.takeDeadline = deadline }
}

// SetStopBudget sets how long a stop waits for the held work.
func (h *HeldDurable) SetStopBudget(budget time.Duration) {
	h.tuning.stopBudget = budget
}

type takeClock struct {
	clock.Bounded
	deadline clock.Deadline
}

func (c takeClock) WithTimeout(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	return c.deadline.WithTimeout(c.Bounded, ctx, bound)
}

func (h *intakeHooks) aroundTake(holdClock clock.Bounded) clock.Bounded {
	return takeClock{holdClock, h.takeDeadline}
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
	offset            atomic.Int64
	beforeCommit      atomic.Pointer[func() error]
	beforeFetchRecord atomic.Pointer[func() error]
	afterFetch        atomic.Pointer[func(ctx context.Context, n int, err error)]
	fetched           atomic.Pointer[func(n int)]
	watched           atomic.Pointer[func()]
	beforeCreate      atomic.Pointer[func() error]
}

func (h *ciIntakeHooks) runBeforeCommit(err error) error {
	if err != nil {
		return err
	}
	return failingHook(&h.beforeCommit)
}

func (h *ciIntakeHooks) aroundFetchRecord(record func() error) func() error {
	return afterHook(&h.beforeFetchRecord, record)
}

func (h *ciIntakeHooks) runAfterFetch(ctx context.Context, n int, err error) {
	if hook := h.afterFetch.Load(); hook != nil {
		(*hook)(ctx, n, err)
	}
}

func (h *ciIntakeHooks) afterClockRead(now time.Time) time.Time {
	return now.Add(time.Duration(h.offset.Load()))
}

func (h *ciIntakeHooks) runAfterBatch(n int) {
	if hook := h.fetched.Load(); hook != nil {
		(*hook)(n)
	}
}

func (h *ciIntakeHooks) runAfterWatch() { runHook(&h.watched) }

func (h *ciIntakeHooks) aroundCreate(create func() error) func() error {
	return afterHook(&h.beforeCreate, create)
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

func afterHook(hook *atomic.Pointer[func() error], step func() error) func() error {
	return func() error {
		if err := failingHook(hook); err != nil {
			return err
		}
		return step()
	}
}

func failingHook(hook *atomic.Pointer[func() error]) error {
	if run := hook.Load(); run != nil {
		return (*run)()
	}
	return nil
}

// RouteEnvelope routes envelope through an intake of the merge window of windowRepos, as a running
// intake routes each envelope delivered to it.
func RouteEnvelope(ctx context.Context, pool *store.Pool, client *githubapp.Client, attributor *Attributor, windowRepos []string, envelope *contracts.Envelope) error {
	in := newIntake(newIntakeTuning(), nil, pool, nil, client, events.NewBroker(), nil, attributor)
	in.windowRepos = windowRepos
	_, failures := in.routeWithinHold(ctx, ctx, nil, envelope)
	var failed error
	for _, failure := range failures {
		failed = errors.Join(failed, failure.err)
	}
	return failed
}
