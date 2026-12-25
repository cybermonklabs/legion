//go:build testhooks

package delivery

// WithShortCIIntakeTestHolds halves the dedicated CI intake's hold expiry, renewal, loss margin,
// take budget and standby poll interval, so a test of a takeover after a holder dies waits half as
// long for the dead holder's lease to lapse. Every interval of the hold is halved together, so the
// take, the wait for the first renewal and that renewal's answer keep production's shares of the
// time before the loss deadline. Ownership checks are unchanged. Only a build with the testhooks
// tag has it.
func WithShortCIIntakeTestHolds() CIIntakeOption {
	return func(tuning *ciIntakeTuning) {
		tuning.holdTTL, tuning.holdRenew, tuning.holdMargin = intakeHoldTTL/2, ShortTestIntakeRenewal, intakeHoldMargin/2
		tuning.bindEvery = durableBindInterval / 2
	}
}
