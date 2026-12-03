package metrics // want package:"2 lines of the close make a length"

import "time"

// IssueFacts is one issue's facts.
type IssueFacts struct {
	WorkHours float64
}

// Grown closes the open part of the facts at now: the close, which may make a length of a
// stored fact.
func (f IssueFacts) Grown(start, now time.Time) IssueFacts {
	elapsed := now.Sub(start)
	f.WorkHours += elapsed.Hours() // allowed: the close makes a length of a stored fact
	return f
}
