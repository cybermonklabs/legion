package testwait

import (
	"testing"
	"testing/synctest"
	"time"
)

func Idle(t testing.TB, d time.Duration, why string) {
	t.Helper()
	requireWhy(t, "Idle", why, "which timer of the code's own its span outlasts, and why")
	synctest.Wait()
	synctest.Sleep(d)
}

// Bubble runs f in a testing/synctest bubble whose deadline is the test binary's whole -test.timeout
// after the bubble starts, on the bubble's clock. That clock moves only while every goroutine in the
// bubble is blocked, so a wait there spends almost no real time, and its deadline is the same however
// late the bubble starts. The binary's real deadline still ends a bubble whose goroutines are stuck
// outside its clock.
func Bubble(t *testing.T, f func(t testing.TB)) {
	t.Helper()
	timeout, bounded := timeoutFlag()
	synctest.Test(t, func(t *testing.T) {
		f(bubbled{T: t, deadline: time.Now().Add(timeout), bounded: bounded})
	})
}

type bubbled struct {
	*testing.T
	deadline time.Time
	bounded  bool
}

func (b bubbled) Deadline() (time.Time, bool) { return b.deadline, b.bounded }
