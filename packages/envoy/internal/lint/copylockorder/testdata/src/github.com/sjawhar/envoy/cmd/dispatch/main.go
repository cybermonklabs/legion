// Command dispatch is a second main package, a root of the rule, which declares the functions of
// package main that copylockorder.OwnTransactionFunctions names.
package main

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"

// tryBootRepair, releasePass.run and startupState.openDatabase run in a transaction of their own.
func tryBootRepair() { _ = (&docs.Service{}).RestoreDecidedWordings() }

type releasePass struct{}

func (p releasePass) run() { _ = docs.MarkPending() }

type startupState struct{}

func (state *startupState) openDatabase() { releasePass{}.run() }

func main() {
	(&startupState{}).openDatabase()
	_ = docs.TakeCopyLock() // allowed: openDatabase's release pass committed the pending row it took
	boot()
}

func boot() {
	_ = docs.MarkPending()
	tryBootRepair() // want `^copylockorder: main\.boot calls main\.tryBootRepair, which takes the copy lock, after docs\.MarkPending, which takes a pending row \(cmd/dispatch/main\.go:25:6\)\.`
}
