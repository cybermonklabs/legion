package indexupkeep

import "time"

// The two warnings a cycle that passed its deadline logs on the overdue line.
const (
	// WarningPassedDeadline is the first cycle in a row past its deadline.
	WarningPassedDeadline = "passed its deadline"
	// WarningNoLongerFitsADay is the second cycle in a row past its deadline, and each after it.
	WarningNoLongerFitsADay = "no longer fits a day"
)

// Overdue reports R11's maintenance warning: a cycle that has been due for longer than age, the
// cycle deadline, measured from the time it became due, which the record keeps across restarts.
// With no cycle due it is not.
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

// OverrunWarning is the warning of a cycle that passed its deadline, overruns being the count of
// cycles in a row past theirs with it: the plain one for the first, and from the second in a row
// that the cycle no longer fits a day.
func OverrunWarning(overruns int) string {
	if overruns >= 2 {
		return WarningNoLongerFitsADay
	}
	return WarningPassedDeadline
}

// OverrunsAtCompletion is the count of cycles in a row past their deadline once a cycle completes:
// a cycle that passed its deadline was counted when it did (NextStatement), so the count stands;
// one that completed on time ends the run, and the count is 0.
func OverrunsAtCompletion(overruns int, overran bool) int {
	if overran {
		return overruns
	}
	return 0
}
