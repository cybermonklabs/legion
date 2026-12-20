//go:build !spellguard

package docs

// Searching is the path-wide check's hook: it refuses nothing outside the spellguard build.
func (p *spellPlace) Searching() error { return nil }
