//go:build testhooks

package delivery

import "time"

type intakeHooks struct {
	shortHolds         bool
	reportEveryStandby bool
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
		tuning.hooks.shortHolds = enabled
		if enabled {
			tuning.headWriteRedeliverAfter = shortTestHeadWriteRedeliverAfter
		}
	}
}

// WithTestStandbyReports reports every actual standby decision without changing timers or ownership.
func WithTestStandbyReports(enabled bool) IntakeOption {
	return func(tuning *intakeTuning) { tuning.hooks.reportEveryStandby = enabled }
}

// WithTestAuthorityParkAge sets when an authority delivery can park in a test.
func WithTestAuthorityParkAge(age time.Duration) IntakeOption {
	return func(tuning *intakeTuning) { tuning.envelopeParkAge = age }
}

func (h intakeHooks) shortSchedule() (ttl, renew, poll time.Duration, short bool) {
	return intakeHoldTTL / 2, ShortTestIntakeRenewal, durableBindInterval / 2, h.shortHolds
}

func (h intakeHooks) reportsEveryStandby() bool { return h.reportEveryStandby }
