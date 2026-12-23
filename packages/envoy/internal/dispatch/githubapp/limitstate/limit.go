// Package limitstate shares GitHub limit values without linking their storage.
package limitstate

import "time"

// Limit is one scope's rate limit as it was read or written.
type Limit struct {
	Scope string
	// Until is when a request under Scope may be sent again, by the store's clock.
	Until time.Time
	// Wait is how long the limit had left when read or written, zero or less once it has passed.
	Wait time.Duration
	// Strikes counts consecutive secondary limits before a clear or a reset.
	Strikes int
	// StruckAt is the latest strike's time, zero when there was no strike.
	StruckAt time.Time
	// recorded identifies the stored revision so a stale clear cannot delete a newer limit.
	recorded time.Time
}

// Recorded returns the time the store last wrote the limit, or zero for an unrecorded limit.
func (l Limit) Recorded() time.Time { return l.recorded }

// SetRecorded attaches the revision read by the store.
func (l *Limit) SetRecorded(recorded time.Time) { l.recorded = recorded }
