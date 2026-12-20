package legionfacts

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
)

// keptBudget is the most rows the inputs one process keeps between its passes may hold
// (metrics.Kept): each mark of legion_observations it holds, and each row of an issue's other
// inputs, is a row. A process holds them whatever the projects it computes, so the budget holds
// the largest tree of production with room for the trees beside it: on 2026-12-18 INFRA-6366's
// 961 issues held 535,944 marks, and the whole table 3.49 million. A row costs the process about
// the bytes kept_test.go's TestTheKeptInputsCostWhatTheBudgetSays measures (the PR of this budget
// records the figure), so the budget is that many bytes times keptBudget at most.
const keptBudget = 4_000_000

// keptInputs is what one process keeps between its passes: each issue's inputs (metrics.Kept),
// and the cursor rows its last committed page wrote (wrote), which say whether the passes it ran
// followed each other.
//
// The inputs are true only while no pass but this process's own came between: a feed's rows that
// another process's pass read, the lease having moved there, said which issues moved, and this
// process never heard them. Every pass writes the cursor rows in the transaction of its write
// (advanceCursors), so a page that finds them other than this process's last page wrote them
// (judge) follows a pass of another process, or the reset of the logs (resetSinceRead), and
// forgets everything it holds: the process reads each issue cold again, as a process that has
// just started does. That is constraint 4 of dispatch://INFRA-4847's R9: the kept state is the
// lease holder's alone and a process that takes the lease starts cold.
type keptInputs struct {
	inputs *metrics.Kept
	wrote  *feedCursors
}

// newKeptInputs is what a process that has just started keeps: nothing.
func newKeptInputs() *keptInputs {
	return &keptInputs{inputs: metrics.NewKept(keptBudget)}
}

// judge forgets everything this process keeps unless the cursor rows a page read (cursors, and
// committed, whether any row stood at all) are the ones this process's last committed page wrote.
func (k *keptInputs) judge(cursors feedCursors, committed bool) {
	if k.wrote == nil || !committed || !sameCursors(*k.wrote, cursors) {
		k.forgetAll()
	}
}

// committed records the cursor rows a page's write left (advanceCursors), once the transaction
// that wrote them has committed: cursors as the page wrote them, each moment cut to the microsecond
// a timestamptz keeps, as pgx drops the digits below it when it binds a time, so the record equals
// what the next page's readCursors reads back.
func (k *keptInputs) committed(cursors feedCursors) {
	stored := func(at time.Time) time.Time { return at.Truncate(time.Microsecond) }
	cursors.observations.aheadAt, cursors.observations.stamped = stored(cursors.observations.aheadAt), stored(cursors.observations.stamped)
	cursors.changes.ReadAt, cursors.rollAt = stored(cursors.changes.ReadAt), stored(cursors.rollAt)
	if cursors.changes.At != nil {
		at := stored(*cursors.changes.At)
		cursors.changes.At = &at
	}
	k.wrote = &cursors
}

// forgetAll forgets every input and the cursor rows, so the next page reads every issue cold.
func (k *keptInputs) forgetAll() {
	k.inputs.Clear()
	k.wrote = nil
}
