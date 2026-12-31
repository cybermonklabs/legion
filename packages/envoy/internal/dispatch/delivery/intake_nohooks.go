//go:build !testhooks

package delivery

import (
	"context"
	"time"
)

type intakeHooks struct{}

func (*intakeHooks) runAfterHoldSchedule(_, _, _ *time.Duration) {}

func (*intakeHooks) runBeforeStandbyReport(*bindThrottle) {}

func (*intakeHooks) runAfterStopArmed() {}

func (*intakeHooks) runBeforeRelease() {}

func (*intakeHooks) runAfterAttempt(*heldDurable) {}

func (*intakeHooks) runBeforeRetryWait(*heldDurable, time.Duration) {}

func (*intakeHooks) runAfterCheck() {}

func (*intakeHooks) runBeforeSettingsWait() {}

func (*intakeHooks) runAfterSettingsPass(bool) {}

func (*intakeHooks) runAfterRecordWatchAttach() {}

type ciIntakeHooks struct{}

func (*ciIntakeHooks) runBeforeCommit() error { return nil }

func (*ciIntakeHooks) runBeforeFetchRecord() error { return nil }

func (*ciIntakeHooks) runAfterFetch(context.Context, int, error) {}

func (*ciIntakeHooks) runAfterBatch(int) {}

func (*ciIntakeHooks) runAfterWatch() {}

func (*ciIntakeHooks) runBeforePublish() error { return nil }

func (*ciIntakeHooks) runBeforeCreate() error { return nil }

func (*ciIntakeHooks) runBeforeRead(int) {}

func (*ciIntakeHooks) runBeforeClock(int64) error { return nil }

func (*ciIntakeHooks) readStreamFirst(seq uint64) uint64 { return seq }

type deliveryHooks struct{}

func (*deliveryHooks) runBeforeHandBackPublish() {}

func (*deliveryHooks) runAfterHandBackAdmitted() {}

type durableHooks struct{}

func (*durableHooks) runAfterBound() {}

func (*durableHooks) runBeforeAttempt() {}
