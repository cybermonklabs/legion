// Package pace times what a program repeats: a period under the program's period cap, a limit that
// a loop counts in its passes, and a line that a loop writes again while a state lasts.
package pace

import "time"

// Capped is period under limit, a program's period cap: limit where it is set and shorter, and
// otherwise period.
func Capped(limit, period time.Duration) time.Duration {
	if limit > 0 && period > limit {
		return limit
	}
	return period
}

// PassesOver is how many passes, each period after the last, span the time of count passes each
// every after the last, rounded up: a limit a loop counts in its passes then acts under a period cap
// at the first pass at or after its uncapped time. It is count where period is every or longer.
func PassesOver(count int, every, period time.Duration) int {
	if period <= 0 || period >= every {
		return count
	}
	return int((time.Duration(count)*every + period - 1) / period)
}
