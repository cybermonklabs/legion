package delivery

import "testing"

// takerName is a taker the census computes, which the rule cannot read.
func takerName() string { return "groups.go:computed -> queueLockChanges" }

const groupsTest = "TestASessionGroupWriteTakesTheChangeLogLockBeforeItsRows"

var changeLockGoTakers = map[string]string{
	"changes.go:queueLockChanges -> LockDeliveryChangeLog": groupsTest,
	"groups.go:writeSessionGroup -> queueLockChanges":      groupsTest,
	"groups.go:DeleteSessionGroup -> queueLockChanges":     groupsTest,
	"groups.go:bothTaker -> queueLockChanges":              groupsTest,
	"groups.go:goneTaker -> queueLockChanges":              groupsTest, // want `^changelocktakers: changeLockGoTakers names groups\.go:goneTaker -> queueLockChanges, which no function of the package's non-test files takes the change log's lock as: drop the entry, or name the taker as it is now$`
	"changes.go:writeSessionGroup -> queueLockChanges":     groupsTest, // want `^changelocktakers: changeLockGoTakers names changes\.go:writeSessionGroup -> queueLockChanges, which no function`
	"groups.go:commentTaker -> queueLockChanges":           groupsTest, // want `^changelocktakers: changeLockGoTakers names groups\.go:commentTaker -> queueLockChanges, which no function`
	takerName(): groupsTest, // want `^changelocktakers: an entry of changeLockGoTakers whose key the rule cannot read as a string constant$`
}

// testTaker is a test file's taker, which the rule does not read.
func testTaker(batch *Batch) { // allowed: a test file's function takes no lock the census must name
	queueLockChanges(batch)
}

func TestASessionGroupWriteTakesTheChangeLogLockBeforeItsRows(t *testing.T) {
	testTaker(&Batch{})
	if len(changeLockGoTakers) == 0 {
		t.Fatal("no takers")
	}
}
