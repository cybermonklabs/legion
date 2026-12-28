package main

import (
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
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

const ownerLock = `select pg_catalog.pg_advisory_xact_lock($1::pg_catalog.int4,
	pg_catalog.hashtext($2::pg_catalog.text)) as owner_lock`

func queueLockWait(statement string, args ...any) {}

func queueOwnerLock() {
	queueLockWait(ownerLock, int32(0x4F574E52), "issue:EXAMPLE-1")
}

func queueOwnerEvent() {
	queueOwnerLock()
	_ = docs.AppendEvent()
}

func ownerLockAfterPending() {
	_ = docs.MarkPending()
	queueOwnerLock()
}

func ownerLockAfterEvent() {
	_ = docs.AppendEvent()
	queueOwnerLock()
}

func appendEventsUnderOwnerLocks() {
	queueOwnerEvent()
	queueOwnerEvent()
}

func lockProjectCopies() {
	queueLockWait(`select pg_catalog.pg_advisory_xact_lock($1::pg_catalog.int4,
		pg_catalog.hashtext($2::pg_catalog.text))`, int32(0x4F544852), "EXAMPLE")
}

func unrelatedNamespaceAfterPending() {
	_ = docs.MarkPending()
	lockProjectCopies()
}

func unrelatedNamespaceAfterEvent() {
	_ = docs.AppendEvent()
	lockProjectCopies()
}

func copyAfterOwnerAppend() {
	queueOwnerEvent()
	_ = docs.TakeCopyLock() // want `^copylockorder: main\.copyAfterOwnerAppend calls docs\.TakeCopyLock, which takes the copy lock, after main\.queueOwnerEvent, which takes an event append`
}
