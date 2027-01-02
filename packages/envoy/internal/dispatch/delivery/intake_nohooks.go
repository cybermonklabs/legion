//go:build !testhooks

package delivery

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/clock"
)

type intakeHooks struct{}

func (*intakeHooks) aroundTake(holdClock clock.Bounded) clock.Bounded { return holdClock }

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

func (*ciIntakeHooks) runBeforeCommit(err error) error { return err }

func (*ciIntakeHooks) aroundFetchRecord(record func() error) func() error { return record }

func (*ciIntakeHooks) runAfterFetch(context.Context, int, error) {}

func (*ciIntakeHooks) afterClockRead(now time.Time) time.Time { return now }

func (*ciIntakeHooks) runAfterBatch(int) {}

func (*ciIntakeHooks) runAfterWatch() {}

func (*ciIntakeHooks) aroundCreate(create func() error) func() error { return create }

type ciWindowHooks struct{}

func (ciWindowHooks) runAfterViewsRead() {}

type deliveryHooks struct{}

func (*deliveryHooks) runBeforeHandBackPublish() {}

func (*deliveryHooks) runAfterHandBackAdmitted() {}

type durableHooks struct{}

func (*durableHooks) runAfterBound() {}

func (*durableHooks) runBeforeAttempt() {}
