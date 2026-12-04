//go:build testhooks

package specresults

// ResetForTest empties the three caches, each under its own lock (bytelru.Cache.ClearForTest),
// so the reads that follow read GitHub again, as a process that has just started does: the test
// reset hook calls it (package api's resetCachesForTest), since a stubbed GitHub may answer the
// same check run, commit or workflow file differently in the test that follows.
func (c *Reads) ResetForTest() {
	c.init()
	c.checkRuns.ClearForTest()
	c.checks.ClearForTest()
	c.workflows.ClearForTest()
}
