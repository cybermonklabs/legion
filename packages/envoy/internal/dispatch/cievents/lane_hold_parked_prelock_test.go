package cievents

import "testing"

// Answers under a repository's old name whose bodies do not parse, to reads of suites the record
// holds under that name with no repository id, as a parked read's stub holds them, never deadlock
// with a live batch of the same suites under the repository's new name, though the two batches
// share no head lock: the answers' batch locks the suite rows its parked reads write, sorted, before
// its first apply, as the live batch does (renamedSuites).
//
// Mutant (fails): a Lock step over the objects its kind's handler parses alone (the first case
// deadlocks).
func TestMalformedAnswersOfSuitesWithNoRepositoryIDLockTheirRowsInOrder(t *testing.T) {
	t.Parallel()
	renamedSuites(t, 0, true)
}
