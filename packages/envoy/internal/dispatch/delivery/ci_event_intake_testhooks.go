//go:build testhooks

package delivery

// WithShortCIIntakeTestHolds halves the dedicated CI intake's hold expiry, renewal and standby poll
// interval, as WithShortTestHolds does for the delivery intakes, so a test of a takeover after a
// holder dies waits half as long for the dead holder's lease to lapse. The loss margin, statement
// budgets and ownership checks are unchanged. Only a build with the testhooks tag has it.
func WithShortCIIntakeTestHolds() CIIntakeOption {
	return func(tuning *ciIntakeTuning) {
		tuning.holdTTL, tuning.holdRenew, tuning.bindEvery = intakeHoldTTL/2, ShortTestIntakeRenewal, durableBindInterval/2
	}
}
