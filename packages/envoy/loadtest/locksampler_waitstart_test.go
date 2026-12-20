package main

import "testing"

// TestTheLongestDeployLockWaitIsReadFromItsWaitstart: a wait on the deploy lock that two
// once-a-second samples see, at 1.4 s and 2.4 s by its pg_locks.waitstart, is a 2.4 s wait that
// fails the 2 s limit, though its run of two samples reads 2 s.
func TestTheLongestDeployLockWaitIsReadFromItsWaitstart(t *testing.T) {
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
