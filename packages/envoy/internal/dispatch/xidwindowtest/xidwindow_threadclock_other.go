//go:build !linux && testhooks

package xidwindowtest

func xidThread() int { return 0 }

func readXidThreadClock() xidThreadClock { return xidThreadClock{} }

func xidHoldThread() (release func(), held bool) { return func() {}, true }

func xidWatchThreadClock() (stop func(), ok bool) { return func() {}, false }

func xidDropThreadClock(int) {}

func xidHoldWindowMemory() (unheld string) { return "" }

func xidHoldMemory() bool { return true }
