package delivery

import "testing"

// takerName is a taker the census computes, which the rule cannot read.
func takerName() string { return "groups.go:computed -> ChangeLogKey" }

const groupsTest = "TestASessionGroupWriteTakesTheChangeLogLockBeforeItsRows"

var changeLockGoTakers = map[string]string{
	"changes.go:ChangeLogKey -> lockChangesStatement": groupsTest,
	"groups.go:writeSessionGroup -> ChangeLogKey":     groupsTest,
	"groups.go:DeleteSessionGroup -> ChangeLogKey":    groupsTest,
	"groups.go:bothTaker -> ChangeLogKey":             groupsTest,
	"groups.go:goneTaker -> ChangeLogKey":             groupsTest, // want `^changelocktakers: changeLockGoTakers names groups\.go:goneTaker -> ChangeLogKey, which no function of the package's non-test files takes the change log's lock as: drop the entry, or name the taker as it is now$`
	"changes.go:writeSessionGroup -> ChangeLogKey":    groupsTest, // want `^changelocktakers: changeLockGoTakers names changes\.go:writeSessionGroup -> ChangeLogKey, which no function`
	"groups.go:commentTaker -> ChangeLogKey":          groupsTest, // want `^changelocktakers: changeLockGoTakers names groups\.go:commentTaker -> ChangeLogKey, which no function`
	takerName():                                       groupsTest, // want `^changelocktakers: an entry of changeLockGoTakers whose key the rule cannot read as a string constant$`
}

// testTaker is a test file's taker, which the rule does not read.
func testTaker(batch *Batch) { // allowed: a test file's function takes no lock the census must name
	ChangeLogKey(batch)
}

func TestASessionGroupWriteTakesTheChangeLogLockBeforeItsRows(t *testing.T) {
	testTaker(&Batch{})
	if len(changeLockGoTakers) == 0 {
		t.Fatal("no takers")
	}
}
