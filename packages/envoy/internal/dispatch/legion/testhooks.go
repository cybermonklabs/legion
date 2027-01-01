//go:build testhooks

package legion

import (
	"context"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type intakeHooks struct {
	takeOverHook      func(body func())
	callQueued        func(project string)
	wakeHandled       func()
	discoveryReadTime func() time.Time
}

func (h intakeHooks) runAfterTakeOver(body func()) {
	if h.takeOverHook != nil {
		h.takeOverHook(body)
		return
	}
	body()
}

func (h intakeHooks) afterCallQueued(project string) {
	if h.callQueued != nil {
		h.callQueued(project)
	}
}

func (h intakeHooks) afterWakeHandled() {
	if h.wakeHandled != nil {
		h.wakeHandled()
	}
}

func (h intakeHooks) discoveryTime(now time.Time) time.Time {
	if h.discoveryReadTime != nil {
		return h.discoveryReadTime().UTC()
	}
	return now
}

// StepHooks holds a test's barrier in TransactionStep. AfterGate runs where a transaction passed,
// with the gate held and before its COMMIT.
type StepHooks struct {
	AfterGate func()
}

func (h StepHooks) afterGate() {
	if h.AfterGate != nil {
		h.AfterGate()
	}
}

// RaiseHooks are a test's barriers and failure observer in a raise (RaiseFence); each may be nil.
// BeforeLocks runs after the initial read and before BeginTx; AfterGate holds the gate before
// commit. SetupFailed identifies errors originating in the initial read, transaction start,
// activation setup or registry read, excluding lock-timeout refusals and gate or post-gate errors.
type RaiseHooks struct {
	BeforeLocks func()
	AfterGate   func()
	SetupFailed func(error)
}

func (h RaiseHooks) beforeLocks() {
	if h.BeforeLocks != nil {
		h.BeforeLocks()
	}
}

func (h RaiseHooks) afterGate() {
	if h.AfterGate != nil {
		h.AfterGate()
	}
}

func (h RaiseHooks) afterSetupFailed(err error) {
	if err == nil || h.SetupFailed == nil || store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		return
	}
	h.SetupFailed(err)
}

func ReadWhole(ctx context.Context, pool *store.Pool, setting Settings, reason string) error {
	in := newIntake(pool, nil, StateReaders{})
	_, current, _, err := in.position(ctx, setting.Project)
	if err != nil {
		return err
	}
	owed := owedRead{setting: setting, reason: reason, joined: []string{reason}, clears: current.readReasons}
	var pending *wholeRead
	_, err = in.readWhole(ctx, owed, &pending)
	return err
}
