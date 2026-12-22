//go:build !spellguard

package pmdoc

// The path-wide check records nothing outside the spellguard build (spell_guard_on.go): a search
// walks no stack and keeps nothing.

type spellGuard struct{}

func (*spellGuard) guardWithoutPlace() {}

func (*spellGuard) recordRefusal(error) {}

// SearchViolations returns the searches the spellguard build recorded since the last call, each
// with the stack that started it, and forgets them: each search that ran without a place, or whose
// place's Searching refused it. Outside that build it returns none. A test's own render, which
// builds its expected text, is not recorded, and neither is a caller that is no server code.
func SearchViolations() []string { return nil }
