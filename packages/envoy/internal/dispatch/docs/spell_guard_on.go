//go:build spellguard

package docs

import "errors"

// errSearchUnderLock is the path-wide check's refusal of a search that runs while a lock is held
// for the write or settlement whose place it runs within.
var errSearchUnderLock = errors.New("docs: a search for spellings runs while an owner lock or a room's lock is held for its write")

// Searching is the path-wide check's hook: it refuses a search whose run holds a lock (an owner
// lock, or a room's lock entered under it), whichever goroutine searches, but for the spelling a
// request makes under its lock after its tries (spellRun.lockHeldForSearch).
func (p *spellPlace) Searching() error {
	if p.run.lockHeldForSearch() {
		return errSearchUnderLock
	}
	return nil
}

// lockHeldForSearch reports whether a search started under r runs while a lock is held for it,
// other than the spelling a request makes under its lock after its tries (spellPlace.Searching).
func (r *spellRun) lockHeldForSearch() bool {
	return r != nil && r.locked.Load() && !r.spellingUnderLock.Load()
}
