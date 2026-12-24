//go:build testhooks

package xidwindowtest

import (
	"fmt"
	"os"
	"runtime"
	"sync"
)

const XidRequireGapsEnv = "DISPATCH_XID_REQUIRE_GAP_JUDGMENT"

var xidThreadClockAvailability struct {
	once        sync.Once
	unavailable string
}

func xidThreadClocksUnavailable() string {
	probe := &xidThreadClockAvailability
	probe.once.Do(func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		switch {
		case readXidThreadClock().thread == 0:
			probe.unavailable = "this thread's scheduler clocks cannot be read (CLOCK_THREAD_CPUTIME_ID and the run_delay of /proc/thread-self/schedstat; this build reads them on Linux only)"
		case !xidHoldOnce():
			probe.unavailable = "this thread cannot be held out of NUMA balancing (its get_mempolicy or its set_mempolicy MPOL_LOCAL failed)"
		case !xidHoldMemory():
			probe.unavailable = "the process's memory cannot be held out of NUMA balancing (its mbind MPOL_LOCAL was refused, or /proc/self/maps could not be read)"
		}
	})
	return probe.unavailable
}

func xidHoldOnce() bool {
	release, held := xidHoldThread()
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
