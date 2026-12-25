// Package limitstate shares GitHub limit values without linking their storage.
package limitstate

import (
	"fmt"
	"time"

	"github.com/sjawhar/envoy/githubrate"
)

// Limit is one scope's rate limit as it was read or written.
type Limit struct {
	Scope     string
	Until     time.Time
	Wait      time.Duration
	Strikes   int
	StruckAt  time.Time
	Cause     githubrate.Cause
	StartedAt time.Time
	RESTOnly  bool
	recorded  time.Time
}

// Recorded returns the time the store last wrote the limit, or zero for an unrecorded limit.
func (l Limit) Recorded() time.Time { return l.recorded }

// SetRecorded records the last write's timestamp.
func (l *Limit) SetRecorded(recorded time.Time) { l.recorded = recorded }

// Held names the counter's message and the calls that a hold stops.
type Held struct {
	Key       string
	Kind      githubrate.ScopeKind
	ID        string
	Stops     githubrate.Stops
	StopsName string
}

// HoldOf converts a committed limit into a hold event. The id is stable across extensions
// of a live hold of the same cause.
func HoldOf(limit Limit, held Held, struck int) githubrate.Hold {
	return githubrate.Hold{
		HoldID: githubrate.HoldID(limit.Scope, limit.StartedAt), ScopeKind: held.Kind, ScopeID: held.ID,
		Stops: held.Stops, StopsName: held.StopsName, StartedAt: limit.StartedAt, Until: limit.Until,
		Cause: limit.Cause, Detail: detail(limit.Cause, struck),
	}
}

func detail(cause githubrate.Cause, struck int) string {
	switch cause {
	case githubrate.CausePrimaryLimit:
		return "GitHub answered that no request is left until its limit resets"
	case githubrate.CauseSecondaryLimit:
		if struck > 1 {
			return fmt.Sprintf("GitHub answered with its secondary rate limit, %d times in a row", struck)
		}
		return "GitHub answered with its secondary rate limit"
	case githubrate.CauseBudgetFloor:
		return "the App's budget is under its floor until it resets"
	case githubrate.CauseOwnBackoff:
		if struck > 1 {
			return fmt.Sprintf("backing off after %d rate-limited answers in a row", struck)
		}
		return "backing off after a rate-limited answer"
	}
	return ""
}
