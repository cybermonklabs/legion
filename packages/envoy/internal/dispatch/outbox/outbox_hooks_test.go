//go:build testhooks

package outbox

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func setAfterRetryArmed(_ testing.TB, o *Outbox, hook func(time.Duration)) {
	o.afterRetryArmed = hook
}

func setAfterIntentPassArmed(_ testing.TB, o *Outbox, hook func(time.Duration)) {
	o.afterIntentPassArmed = hook
}

func setAfterListening(_ testing.TB, o *Outbox, hook func()) {
	o.afterListening = hook
}

func setBeforeServeWait(_ testing.TB, o *Outbox, hook func()) {
	o.beforeServeWait = hook
}

func addBeforeServeWait(_ testing.TB, o *Outbox, hook func()) {
	earlier := o.beforeServeWait
	o.beforeServeWait = func() {
		earlier()
		hook()
	}
}

func setBeforeStandbyWait(_ testing.TB, o *Outbox, hook func()) {
	o.beforeStandbyWait = hook
}

func setBeforeGateWait(_ testing.TB, o *Outbox, hook func()) {
	o.beforeGateWait = hook
}

func setAfterHoldRead(_ testing.TB, deps *Deps, hook func()) {
	deps.afterHoldRead = hook
}

func setAfterHoldLocked(_ testing.TB, deps *Deps, hook func()) {
	deps.afterHoldLocked = hook
}

func setAfterIntentSend(_ testing.TB, deps *Deps, hook func(model.DeliveryIntent)) {
	deps.afterIntentSend = hook
}

func setSendEndsTime(_ testing.TB, deps *Deps, limit time.Duration) {
	deps.sendEndsTime = limit
}

// setStepsStandInLineAtOnce takes the give-way (store.TurnLimits.GiveWay) off each step of the
// server's own work on pool: a step whose lock is busy stands in line for it at once, where
// otherwise it tries again for up to half of the time its context has left.
func setStepsStandInLineAtOnce(_ testing.TB, pool *store.Pool) {
	limits := pool.TurnLimits()
	limits.GiveWay = -1
	pool.SetTurnLimitsForTest(limits)
}
