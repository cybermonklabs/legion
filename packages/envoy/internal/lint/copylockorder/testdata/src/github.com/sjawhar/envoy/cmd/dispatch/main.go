// Command dispatch is a second main package, a root of the rule, which declares the two functions
// of package main that copylockorder.OwnTransactionFunctions names.
package main

import "github.com/sjawhar/envoy/internal/dispatch/docs"

// restoreDecidedWordings and repairIssueAsks run in a transaction of their own.
func restoreDecidedWordings() { _ = (&docs.Service{}).RestoreDecidedWordings() }

func repairIssueAsks() { _ = docs.MarkPending() }

func main() {
	repairIssueAsks()
	_ = docs.TakeCopyLock() // allowed: repairIssueAsks committed the pending row it took
	boot()
}

func boot() {
	_ = docs.MarkPending()
	restoreDecidedWordings() // want `^copylockorder: main\.boot calls main\.restoreDecidedWordings, which takes the copy lock, after docs\.MarkPending, which takes a pending row \(cmd/dispatch/main\.go:19:6\)\.`
}
