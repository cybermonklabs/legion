package main

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

// touchPending updates a pending row.
func touchPending() {
	_ = "update doc_settlements_pending set seq = seq + 1 where artifact_id = $1"
}

func afterAnUpdate() {
	touchPending()
	_ = docs.TakeCopyLock() // want `^copylockorder: main\.afterAnUpdate calls docs\.TakeCopyLock, which takes the copy lock, after main\.touchPending, which takes a pending row`
}

// pend and hooks.pend hold the pending row's writer, which a call through them runs.
var pend = docs.MarkPending

type hooks struct{ pend func() error }

var stored = hooks{pend: docs.MarkPending}

func throughAVariable() {
	_ = pend()
	_ = docs.TakeCopyLock() // want `^copylockorder: main\.throughAVariable calls docs\.TakeCopyLock, which takes the copy lock, after .*, which takes a pending row`
}

func throughAField() {
	_ = stored.pend()
	_ = docs.TakeCopyLock() // want `^copylockorder: main\.throughAField calls docs\.TakeCopyLock, which takes the copy lock, after .*, which takes a pending row`
}

func panickedBranch(bad bool) {
	if bad {
		_ = docs.MarkPending()
		panic("bad")
	}
	_ = docs.TakeCopyLock() // allowed: the path that took the pending row ended at its panic
}

func clockAfterFunc(c clock.Clock) {
	c.AfterFunc(time.Second, func() { _ = docs.MarkPending() })
	_ = docs.TakeCopyLock() // allowed: the clock's AfterFunc runs what it is passed on a goroutine of its own
}

func fakeAfterFunc(f *clocktest.Fake) {
	f.AfterFunc(time.Second, func() { _ = docs.MarkPending() })
	_ = docs.TakeCopyLock() // allowed: the fake clock's AfterFunc, likewise
}

// timer has an AfterFunc of a package AfterFuncPackages does not list, which runs what it is
// passed at the call.
type timer struct{}

func (timer) AfterFunc(d time.Duration, f func()) { f() }

func otherAfterFunc() {
	timer{}.AfterFunc(time.Second, func() { _ = docs.MarkPending() })
	_ = docs.TakeCopyLock() // want `^copylockorder: main\.otherAfterFunc calls docs\.TakeCopyLock, which takes the copy lock, after main\.timer\.AfterFunc, which takes a pending row`
}
