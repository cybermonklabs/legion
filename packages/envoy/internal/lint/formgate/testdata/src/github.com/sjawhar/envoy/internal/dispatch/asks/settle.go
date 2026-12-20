// Package asks holds the one writer of an ask's answer state and the changes it writes.
package asks

// Change is a change of an ask's answer state.
type Change struct{ State string }

// Settled is a change ready to write.
type Settled struct{ change Change }

// Queue writes the state from a parameter, which can be open.
func (Settled) Queue(exec func(string, ...any)) {
	exec(`update asks set state = $2, answer = $3 where id = $1`) // allowed: the one writer of an ask's answer state, which formgate.AskOpeningWriterCensus names
}

// Reopened writes a withdrawn ask open again.
func Reopened() Change { return Change{State: "open"} } // allowed: the package asks builds its own changes

// Restored restores a retracted ask to the state it held.
func Restored(state string) Change { return Change{State: state} }

// Recorded states the state an earlier release recorded.
func Recorded(state string) Change { return Change{State: state} }

// Answered answers an ask.
func Answered() Change { return Change{State: "answered"} }

// Settle settles an ask with change.
func Settle(id string, change Change) Settled { return Settled{change: change} }
