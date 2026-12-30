//go:build !testhooks

package delivery

import "time"

type intakeHooks struct{}

func (intakeHooks) shortSchedule() (ttl, renew, poll time.Duration, short bool) {
	return 0, 0, 0, false
}

func (intakeHooks) reportsEveryStandby() bool { return false }
