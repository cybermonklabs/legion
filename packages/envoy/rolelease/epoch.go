package rolelease

import "time"

// NextEpoch is the epoch of a new holder after last, 0 if no epoch is known. It starts at the clock in
// microseconds, so it is above every old epoch also when the record of them was lost.
func NextEpoch(last uint64, now time.Time) uint64 {
	return max(last+1, uint64(now.UnixMicro()))
}
