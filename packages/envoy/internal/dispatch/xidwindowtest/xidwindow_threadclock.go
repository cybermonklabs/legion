package xidwindowtest

import (
	"fmt"
	"os"
	"runtime"
	"sync"
	"testing"
)

const XidRequireGapsEnv = "DISPATCH_XID_REQUIRE_GAP_JUDGMENT"

var xidThreadClockAvailability = &xidThreadClockProbe{read: readXidThreadClock, hold: xidHoldThread, memory: xidHoldMemory}

type xidThreadClockProbe struct {
	once        sync.Once
	read        func() xidThreadClock
	hold        func() (release func(), held bool)
	memory      func() bool
	unavailable string
}

func xidThreadClocksUnavailable() string {
	probe := xidThreadClockAvailability
	probe.once.Do(func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		switch {
		case probe.read().thread == 0:
			probe.unavailable = "this thread's scheduler clocks cannot be read (CLOCK_THREAD_CPUTIME_ID and the run_delay of /proc/thread-self/schedstat; this build reads them on Linux only)"
		case !xidHoldOnce(probe.hold):
			probe.unavailable = "this thread cannot be held out of NUMA balancing (its get_mempolicy or its set_mempolicy MPOL_LOCAL failed)"
		case !probe.memory():
			probe.unavailable = "the process's memory cannot be held out of NUMA balancing (its mbind MPOL_LOCAL was refused, or /proc/self/maps could not be read)"
		}
	})
	return probe.unavailable
}

func xidHoldOnce(hold func() (release func(), held bool)) bool {
	release, held := hold()
	release()
	return held
}

func XidNoGapJudgment() string {
	if raceDetector {
		return "the race detector is on, and its scheduling stretches a gap past any bound, so the race build judges window shape alone"
	}
	return xidThreadClocksUnavailable()
}

func xidGapsRequired() bool { return os.Getenv(XidRequireGapsEnv) != "" }

func xidUnjudgedGapsProblem() string {
	reason := XidNoGapJudgment()
	if reason == "" || !xidGapsRequired() {
		return ""
	}
	return fmt.Sprintf("XID RIG PROBLEM (not a finding about the code): %s is set, so this run must judge statement-free gaps, and it cannot: %s", XidRequireGapsEnv, reason)
}

func RequireXidGapJudgment(t testing.TB) {
	t.Helper()
	if problem := xidUnjudgedGapsProblem(); problem != "" {
		t.Fatal(problem)
	}
	if reason := XidNoGapJudgment(); reason != "" {
		t.Skipf("this run judges window shape alone, not statement-free gaps: %s", reason)
	}
}
