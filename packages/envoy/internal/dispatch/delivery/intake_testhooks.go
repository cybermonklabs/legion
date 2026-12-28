//go:build testhooks

package delivery

import "time"

type intakeHooks struct {
	shortHolds         bool
	reportEveryStandby bool
}

// ShortTestIntakeRenewal is the renewal and check period used with WithShortTestHolds.
const ShortTestIntakeRenewal = intakeHoldRenew / 2

// WithShortTestHolds halves the expiry, renewal and standby poll intervals together, so a
// subprocess test need not move the database's clock ahead of the stopped holder's loss timer.
// The loss margin, statement budgets and ownership checks are unchanged.
func WithShortTestHolds(enabled bool) IntakeOption {
	return func(tuning *intakeTuning) { tuning.hooks.shortHolds = enabled }
}

// WithTestStandbyReports reports every actual standby decision without changing timers or ownership.
func WithTestStandbyReports(enabled bool) IntakeOption {
	return func(tuning *intakeTuning) { tuning.hooks.reportEveryStandby = enabled }
}

func (h intakeHooks) shortSchedule() (ttl, renew, poll time.Duration, short bool) {
	return intakeHoldTTL / 2, ShortTestIntakeRenewal, durableBindInterval / 2, h.shortHolds
}

func (h intakeHooks) reportsEveryStandby() bool { return h.reportEveryStandby }
