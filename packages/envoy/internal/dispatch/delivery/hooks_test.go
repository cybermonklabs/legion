//go:build testhooks

package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

func setBeforeCommit(_ testing.TB, tuning *ciIntakeTuning, hook *func() error) {
	tuning.beforeCommit.Store(hook)
}

func setClockOffset(_ testing.TB, tuning *ciIntakeTuning, offset time.Duration) {
	tuning.offset.Store(int64(offset))
}

func clockOffset(tuning *ciIntakeTuning) time.Duration { return time.Duration(tuning.offset.Load()) }

func setFetched(_ testing.TB, tuning *ciIntakeTuning, hook *func(int)) {
	tuning.fetched.Store(hook)
}

func setAfterFetch(_ testing.TB, tuning *ciIntakeTuning, hook *func(context.Context, int, error)) {
	tuning.afterFetch.Store(hook)
}

func setWatched(_ testing.TB, tuning *ciIntakeTuning, hook *func()) {
	tuning.watched.Store(hook)
}

func setRecordWatchAttached(_ testing.TB, tuning *intakeTuning, hook *func()) {
	tuning.recordWatchAttached.Store(hook)
}

func setBeforeRelease(_ testing.TB, tuning *intakeTuning, hook *func()) {
	tuning.beforeRelease.Store(hook)
}

func setStopArmed(_ testing.TB, tuning *intakeTuning, hook *func()) {
	tuning.stopArmed.Store(hook)
}

func setChecked(_ testing.TB, tuning *intakeTuning, hook *func()) {
	tuning.checked.Store(hook)
}

func setRetrying(_ testing.TB, tuning *intakeTuning, hook *func(*heldDurable, time.Duration)) {
	tuning.retrying.Store(hook)
}

func setSettingsWaiting(_ testing.TB, tuning *intakeTuning, hook *func(bool)) {
	tuning.settingsWaiting.Store(hook)
}

func setBeforeHandBackPublish(_ testing.TB, delivery *intakeDelivery, hook *func()) {
	delivery.beforeHandBackPublish.Store(hook)
}

func setAfterHandBackAdmitted(_ testing.TB, delivery *intakeDelivery, hook *func()) {
	delivery.afterHandBackAdmitted.Store(hook)
}

func setBoundHook(_ testing.TB, intake *Intake, hook func()) {
	intake.boundHook = hook
}

func setAttemptHook(_ testing.TB, intake *Intake, hook func()) {
	intake.attemptHook = hook
}

func setWaiting(_ testing.TB, r *WindowReconcile, hook func(time.Time, bool)) {
	r.waiting = hook
}

func setWaitingReadiness(_ testing.TB, r *WindowReconcile, hook func()) {
	r.waitingReadiness = hook
}

// readinessAnchorsHeard reports whether setReadinessAsked hears when the repair stores a wait.
const readinessAnchorsHeard = true

func setReadinessAsked(_ testing.TB, r *WindowReconcile, hook func(int, time.Time)) {
	r.readinessAsked = hook
}

func setLoopWaiting(_ testing.TB, loop *duty.WokenLoop, hook func(time.Time, bool)) {
	loop.Hooks.Waiting = hook
}

func hearAttempts(tuning *intakeTuning, hear func(*heldDurable)) {
	before := tuning.attempted.Load()
	hook := func(d *heldDurable) {
		if before != nil {
			(*before)(d)
		}
		hear(d)
	}
	tuning.attempted.Store(&hook)
}

func hearRetries(tuning *intakeTuning, hear func(*heldDurable, time.Duration)) {
	before := tuning.retrying.Load()
	hook := func(d *heldDurable, wait time.Duration) {
		if before != nil {
			(*before)(d, wait)
		}
		hear(d, wait)
	}
	tuning.retrying.Store(&hook)
}

func copyHooks(to, from *intakeTuning) {
	to.stopArmed.Store(from.stopArmed.Load())
	to.beforeRelease.Store(from.beforeRelease.Load())
	to.attempted.Store(from.attempted.Load())
	to.retrying.Store(from.retrying.Load())
	to.checked.Store(from.checked.Load())
	to.awaitingSettings.Store(from.awaitingSettings.Load())
	to.settingsWaiting.Store(from.settingsWaiting.Load())
	to.takeDeadline = from.takeDeadline
}
