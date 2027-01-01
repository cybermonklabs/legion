package checkins

import "time"

// Clock is the clock that judges check-ins. A check-in waits on no timer and has no deadline: Dispatch
// reads the time and compares it with stored times, so the clock gives the time alone.
type Clock interface {
	Now() time.Time
}
