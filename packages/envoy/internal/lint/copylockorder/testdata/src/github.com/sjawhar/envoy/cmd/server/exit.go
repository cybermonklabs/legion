package main

import (
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// pendCode takes a pending row and answers an exit code; lockCode takes the copy lock.
func pendCode() int {
	_ = docs.MarkPending()
	return 0
}

func lockCode() int {
	_ = docs.TakeCopyLock()
	return 0
}

// exitOn takes pendCode's pending row only in os.Exit's argument, so it never returns holding it.
func exitOn(sub bool) {
	if sub {
		os.Exit(pendCode())
	}
}

func afterAnExit(sub bool) {
	exitOn(sub)
	_ = docs.TakeCopyLock() // allowed: exitOn takes its pending row only in os.Exit's argument
}

// exitAfter takes pendCode's pending row before os.Exit, outside its argument.
func exitAfter(sub bool) {
	if sub {
		code := pendCode()
		os.Exit(code)
	}
}

func afterACallBeforeAnExit(sub bool) {
	exitAfter(sub)
	_ = docs.TakeCopyLock() // want `^copylockorder: main\.afterACallBeforeAnExit calls docs\.TakeCopyLock, which takes the copy lock, after main\.exitAfter, which takes a pending row`
}

func pastAnExit(sub bool) {
	if sub {
		os.Exit(pendCode())
	}
	_ = docs.TakeCopyLock() // allowed: a call in os.Exit's arguments holds nothing past the exit
}

func lockInAnExit() {
	_ = docs.MarkPending()
	os.Exit(lockCode()) // want `^copylockorder: main\.lockInAnExit calls main\.lockCode, which takes the copy lock, after docs\.MarkPending`
}

func exitLocking() { os.Exit(lockCode()) }

func beforeAnExitThatLocks() {
	_ = docs.MarkPending()
	exitLocking() // want `^copylockorder: main\.beforeAnExitThatLocks calls main\.exitLocking, which takes the copy lock, after docs\.MarkPending`
}
