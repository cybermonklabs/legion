//go:build testhooks

package delivery

// ResetForTest forgets every repository's default branch and every compare hold, under the
// cache's lock, as an empty Branches holds none: the test reset hook calls it (package api's
// resetCachesForTest), so a repository a test sets up again is read afresh rather than answered
// from what an earlier test's stubbed GitHub said of it.
func (c *Branches) ResetForTest() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.known = nil
	c.compares = nil
}

// ResetForTest forgets every claim and every settled answer, under the claims' lock, as an empty
// CommitPullReads holds none: the test reset hook calls it (package api's resetCachesForTest), so
// a commit a test reads again is read through at once rather than after a span an earlier test's
// read began.
func (c *CommitPullReads) ResetForTest() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.notBefore = nil
}
