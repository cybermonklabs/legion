//go:build !spellguard

package docs

// Searching is the path-wide check's hook: it refuses nothing outside the spellguard build.
func (p *spellPlace) Searching() error { return nil }

// spellGuard keeps nothing of a run outside the spellguard build (spell_guard_on.go).
type spellGuard struct{}

func (*spellGuard) spellsUnderLock(bool) {}
