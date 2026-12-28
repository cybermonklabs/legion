// Command server is a main package, a root of the rule: each shape of the rule's order is read in
// its own functions.
package main

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

func main() {}

func afterPending() {
	_ = docs.MarkPending()
	_ = docs.TakeCopyLock() // want `^copylockorder: main\.afterPending calls docs\.TakeCopyLock, which takes the copy lock, after docs\.MarkPending, which takes a pending row \(cmd/server/main\.go:14:6\)\. Take the copy lock \(lockProjectCopies, `
}

func afterEvent() {
	_ = docs.AppendEvent()
	_ = docs.TakeCopyLock() // want `^copylockorder: main\.afterEvent calls docs\.TakeCopyLock, which takes the copy lock, after docs\.AppendEvent, which takes an event append \(cmd/server/main\.go:19:6\)\.`
}

func lockFirst() {
	_ = docs.TakeCopyLock() // allowed: the copy lock before the pending row and the event append
	_ = docs.MarkPending()
	_ = docs.AppendEvent()
}

func returnedBranch(done bool) {
	if done {
		_ = docs.MarkPending()
		return
	}
	_ = docs.TakeCopyLock() // allowed: the path that took the pending row ended at its return
}

func mergedBranch(more bool) {
	if more {
		_ = docs.MarkPending()
	}
	_ = docs.TakeCopyLock() // want `^copylockorder: main\.mergedBranch calls docs\.TakeCopyLock, which takes the copy lock, after docs\.MarkPending`
}

func switched(kind int) {
	switch kind {
	case 1:
		_ = docs.AppendEvent()
	case 2:
		panic("no")
	}
	_ = docs.TakeCopyLock() // want `^copylockorder: main\.switched calls docs\.TakeCopyLock, which takes the copy lock, after docs\.AppendEvent`
}

func inGo() {
	go docs.MarkPending()
	_ = docs.TakeCopyLock() // allowed: a go statement runs on a goroutine of its own
}

func deferred() {
	defer docs.MarkPending()
	_ = docs.TakeCopyLock() // allowed: a deferred call counts toward what a function takes, not toward its order
}

func pendLater() {
	defer docs.MarkPending()
}

func afterADeferredPending() {
	pendLater()
	_ = docs.TakeCopyLock() // want `^copylockorder: main\.afterADeferredPending calls docs\.TakeCopyLock, which takes the copy lock, after main\.pendLater, which takes a pending row`
}

func afterFunc() {
	time.AfterFunc(time.Second, func() { _ = docs.MarkPending() })
	_ = docs.TakeCopyLock() // allowed: time.AfterFunc runs what it is passed on a goroutine of its own
}

type group struct{}

func (group) Go(work func() error) {}

func goMethod() {
	group{}.Go(docs.MarkPending)
	_ = docs.TakeCopyLock() // allowed: a Go method runs what it is passed on a goroutine of its own
}

func runNow(work func() error) { _ = work() }

func passed() {
	runNow(docs.MarkPending)
	_ = docs.TakeCopyLock() // want `^copylockorder: main\.passed calls docs\.TakeCopyLock, which takes the copy lock, after main\.runNow, which takes a pending row`
}

type pender interface{ Pend() error }

func throughAnInterface(p pender) {
	_ = p.Pend()
	_ = docs.TakeCopyLock() // want `^copylockorder: main\.throughAnInterface calls docs\.TakeCopyLock, which takes the copy lock, after main\.pender\.Pend, which takes a pending row`
}

var _ pender = docs.Pender{}

func loop() {
	for range 2 {
		_ = docs.TakeCopyLock() // want `^copylockorder: main\.loop calls docs\.TakeCopyLock, which takes the copy lock, after docs\.MarkPending`
		_ = docs.MarkPending()
	}
}

func inline() {
	_ = docs.MarkPending()
	_ = "select pg_advisory_xact_lock($1, hashtext($2))" // allowed: a statement is ordered only through a function of its own
}

func inALiteral() {
	func() {
		_ = docs.MarkPending()
		_ = docs.TakeCopyLock() // want `^copylockorder: the function literal at cmd/server/main\.go:116 in main\.inALiteral calls docs\.TakeCopyLock, which takes the copy lock, after docs\.MarkPending`
	}()
}
