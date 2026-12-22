// Package plantlimit stands in for a rate limiter beside plantinert: Take answers a literal that
// gives the slot back, which runs nothing a rule reads, and holds no call or effect of its own.
package plantlimit

// Take takes a slot and answers the literal that gives it back.
func Take() (giveBack func(), ok bool) {
	return func() {}, true
}
