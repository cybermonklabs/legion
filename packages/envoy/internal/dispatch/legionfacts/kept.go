package legionfacts

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
// the cursor rows its last committed page wrote (wrote), which say whether the passes it ran
// followed each other, and what its last committed page that carried the work no feed names found
// beyond its feeds (standing), which says whether a pass with every feed at its head has anything
// to do (idlePass).
//
// The inputs are true only while no pass but this process's own moved an input: a feed's rows
// that another process's pass read, the lease having moved there, said which issues moved, and
// this process never heard them. Every pass that reads a page writes the cursor rows in the
// transaction of its write (advanceCursors), so a page that finds them other than this process's
// last page wrote them (judge) follows a pass of another process, or the reset of the logs
// (resetSinceRead). It forgets everything it holds, and the process reads each issue cold again,
// as a process that has just started does, unless the rows say that what came between moved no
// input (quietSince): no event, no observation, no change of a pull request, and no project read
// whole. That is constraint 4 of dispatch://INFRA-4847's R9, which keeps the kept state the lease
// holder's alone so that no process computes from inputs another process's pass moved: a pass
// that moved no input leaves every input as the holder kept it, and one that moved any makes it
// forget them all. Two processes are woken by every commit, so the one that finds the
// lease held runs the pass after the holder's page, which reads only the change rows that page's
// own write appended, the facts rows' own; that pass leaves the holder's inputs warm. An idle pass
// writes no cursor row, so it leaves them as true as it found them.
//
// The standing is not forgotten with the inputs: it is what the registry and the settings stood at
// when that page judged every project's standing, which no other process's pass moves, and a pass
// compares them again before it calls itself idle.
type keptInputs struct {
	inputs   *metrics.Kept
	wrote    *feedCursors
	standing *pageStanding
}

// pageStanding is what a committed page that carried the work no feed names (passPage's unfed)
// read beyond its feeds: the stamped builds the registry served, this process's own among them
// (legionProjects), the Legion settings' mark it read before it read the projects
// (readSettingsMark), the moment it left in the roll row (rollAt), and whether it found the
// projects settled: no roll of two stamped builds and no project whose record names a newer build
// this process yields to. A page that found them so read every project its standing owed a whole
// read whole and recorded each in its own transaction, so while the registry, the settings and the
// roll row stand where it left them and no feed moves, the next page owes no work (idlePass).
type pageStanding struct {
	stamped  []string
	settings settingsMark
	rollAt   time.Time
	settled  bool
}

// newKeptInputs is what a process that has just started keeps: nothing.
func newKeptInputs() *keptInputs {
	return &keptInputs{inputs: metrics.NewKept(keptBudget)}
}

// judge forgets everything this process keeps unless the cursor rows a page read (cursors, and
// committed, whether any row stood at all) are the ones this process's last committed page wrote,
// or the pages between the two moved no input (quietSince), which reads the change log between
// the two change cursors where every other row says so. A failed read forgets everything too, and
// answers its error.
func (k *keptInputs) judge(ctx context.Context, q store.Queryer, cursors feedCursors, committed bool) error {
	if k.wrote != nil && committed && sameCursors(*k.wrote, cursors) {
		return nil
	}
	quiet, err := quietSince(ctx, q, k.wrote, cursors, committed)
	if err != nil || !quiet {
		k.forgetAll()
	}
	return err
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
