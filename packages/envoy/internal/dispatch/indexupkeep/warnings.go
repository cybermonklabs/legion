package indexupkeep

import "time"

// Overdue reports R11's maintenance warning: a cycle that has been due for longer than age, the
// cycle deadline, measured from the time it became due, which the record keeps across restarts.
// The pass logs the overdue line at each pass while it holds, and the cycle runs on. With no cycle
// due it is not.
func Overdue(dueAt, now time.Time, age time.Duration) bool {
	return !dueAt.IsZero() && now.Sub(dueAt) > age
}

// Failing reports R11's telemetry warning: a gauge with no good reading for longer than age,
// measured from its last good reading, or, for a gauge that has never answered (goodAt nil), from
// the first pass that read it with its configuration; the record keeps both across restarts. With
// no first pass recorded it is not.
func Failing(goodAt *time.Time, firstPassAt, now time.Time, age time.Duration) bool {
	from := firstPassAt
	if goodAt != nil {
		from = *goodAt
	}
	return !from.IsZero() && now.Sub(from) > age
}
