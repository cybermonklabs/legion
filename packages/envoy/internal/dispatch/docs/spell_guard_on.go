//go:build spellguard

package docs

import (
	"errors"
	"sync/atomic"
)

var errSearchUnderLock = errors.New("docs: a search for spellings runs while an owner lock or a room's lock is held for its write")

type spellGuard struct {
	spellingUnderLock atomic.Bool
}

func (g *spellGuard) spellsUnderLock(on bool) {
	g.spellingUnderLock.Store(on)
}

// Searching is the path-wide check's hook: it refuses a search whose run holds a lock (an owner
// lock, or a room's lock entered under it), whichever goroutine searches, but for the spelling a
// request makes under its lock after its tries (spellRun.lockHeldForSearch).
func (p *spellPlace) Searching() error {
	if p.run.lockHeldForSearch() {
		return errSearchUnderLock
	}
	return nil
}

func (r *spellRun) lockHeldForSearch() bool {
	return r != nil && r.locked.Load() && !r.spellingUnderLock.Load()
}
