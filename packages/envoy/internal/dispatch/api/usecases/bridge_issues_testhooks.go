//go:build testhooks

package usecases

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const IssueAskRepairTimeoutForTest = issueAskRepairTimeout

var ParentStatusRepairCallForTest = parentStatusRepair.call

type ParentStatusRepairForTest = parentStatusRepair

func ParentStatusRepairKeyForTest(v *parentStatusRepair) string { return v.key }

var ReadParentStatusRepairsForTest = readParentStatusRepairs
