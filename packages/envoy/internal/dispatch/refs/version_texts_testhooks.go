//go:build testhooks

package refs

import "sync/atomic"

// versionParseCounter counts parsed versions only in the test build.
type versionParseCounter struct {
	count atomic.Uint64
}

func (c *versionParseCounter) add() { c.count.Add(1) }

// Parses is how many versions c has parsed (parse): one for each version a read found unheld,
// which a test reads to tell a read that parsed from one the cache answered.
func (c *VersionTexts) Parses() uint64 {
	return c.parses.count.Load()
}
