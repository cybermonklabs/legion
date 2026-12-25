package main

import (
	"strings"
	"testing"
)

// TestTheLongestDeployLockWaitIsReadFromItsWaitstart: a wait on the deploy lock that two
// once-a-second samples see, at 1.4 s and 2.4 s by its pg_locks.waitstart, is a 2.4 s wait that
// fails the 2 s limit, though its run of two samples reads 2 s.
func TestTheLongestDeployLockWaitIsReadFromItsWaitstart(t *testing.T) {
	t.Parallel()
	deploy := func(waited float64) lockWait {
		return lockWait{pid: 7, locktype: "advisory", target: deployLockTarget, waitedS: waited}
	}
	other := lockWait{pid: 9, locktype: "advisory", target: "commit_order_lock", waitedS: 30}
	summary := summarizeUngranted([]ungrantedSample{{waits: []lockWait{deploy(1.4), other}}, {waits: []lockWait{deploy(2.4)}}, {}}, 0)
	if summary.DeployLockLongestWaitS != 2.4 {
		t.Fatalf("the longest deploy lock wait is %g s, want the 2.4 s its waitstart gives", summary.DeployLockLongestWaitS)
	}
	m := deployLockWaitMeasure(&deployLockReading{Samples: summary.Samples, LongestS: summary.DeployLockLongestWaitS})
	if !m.Gated || m.State != measureFail {
		t.Errorf("deploy.lock_wait.max of a 2.4 s wait is %s (gated %t), want a gated fail", m.State, m.Gated)
	}
}

// TestADeployLockWaitWithinOneIntervalOfTheLimitIsUnmeasured: a wait the once-a-second samples see
// at 0.95 s and 1.95 s reads 2 s, and may have lasted to 2.95 s, since the next sample came a
// second later: with the sampler's interval, which its summary records, it may have passed the 2 s
// limit, so its line is unmeasured, not a pass. A reading whose interval stays at or under the limit
// passes, and a reading with no interval is unmeasured.
func TestADeployLockWaitWithinOneIntervalOfTheLimitIsUnmeasured(t *testing.T) {
	t.Parallel()
	deploy := func(waited float64) lockWait {
		return lockWait{pid: 7, locktype: "advisory", target: deployLockTarget, waitedS: waited}
	}
	summary := summarizeUngranted([]ungrantedSample{{waits: []lockWait{deploy(0.95)}}, {waits: []lockWait{deploy(1.95)}}, {}}, 0)
	if summary.DeployLockLongestWaitS != 2 || summary.IntervalS != ungrantedLockInterval.Seconds() {
		t.Fatalf("the summary reads the wait at %g s at an interval of %g s, want 2 s at %g s", summary.DeployLockLongestWaitS, summary.IntervalS, ungrantedLockInterval.Seconds())
	}
	reading := func(longest, interval float64) measure {
		return deployLockWaitMeasure(&deployLockReading{Samples: summary.Samples, LongestS: longest, IntervalS: interval})
	}
	if m := reading(summary.DeployLockLongestWaitS, summary.IntervalS); !m.Gated || m.State != measureUnmeasured || m.Value != nil || !strings.Contains(m.Reason, "interval") {
		t.Errorf("deploy.lock_wait.max of a reading of 2 s at an interval of 1 s is %+v, want gated unmeasured naming the interval", m)
	}
	if m := reading(1, 1); m.State != measurePass || m.Value == nil || *m.Value != 1 {
		t.Errorf("deploy.lock_wait.max of a reading of 1 s at an interval of 1 s is %+v, want a pass of 1 s", m)
	}
	if m := reading(1, 0); m.State != measureUnmeasured || !strings.Contains(m.Reason, "no interval") {
		t.Errorf("deploy.lock_wait.max of a reading with no interval is %+v, want unmeasured naming the missing interval", m)
	}
}
