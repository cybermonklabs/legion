package docs

import (
	"sync"

	"github.com/reearth/ygo/crdt"
)

type liveWriteRegistration struct {
	mu sync.Mutex

	readPoint bool
	from      uint64
	commits   int
	touched   map[string]blockTouch
	items     map[crdt.ID]struct{}

	caughtUp         map[string]struct{}
	caughtUpItems    map[crdt.ID]struct{}
	childrenCaughtUp bool
	children         bool
	unknown          bool

	parked, changedFragment, marginOnly int
	unkinded                            []registeredCommit
	deletes                             int64
	deletesRead                         bool
}

func (held *liveWriteRegistration) readAt(deletes int64) {
	held.mu.Lock()
	defer held.mu.Unlock()
	held.deletes, held.deletesRead = deletes, true
}

func (r *roomRendering) outlivedRead(held *liveWriteRegistration) bool {
	return held.deletesRead && r.instance != nil && r.instance.cursor.outlivedDelete(held.deletes)
}

func (r *roomRendering) registerLiveWrite(held *liveWriteRegistration, from uint64) {
	if r == nil || held == nil {
		return
	}
	r.registrationMu.Lock()
	defer r.registrationMu.Unlock()
	held.mu.Lock()
	defer held.mu.Unlock()
	held.readPoint, held.from = true, from
	held.commits, held.children, held.unknown, held.childrenCaughtUp = 0, false, false, false
	held.parked, held.changedFragment, held.marginOnly = 0, 0, 0
	held.unkinded = held.unkinded[:0]
	clear(held.touched)
	clear(held.items)
	clear(held.caughtUp)
	clear(held.caughtUpItems)
	r.writeRegistration = held
}

func (r *roomRendering) holdLiveWrite(held *liveWriteRegistration) {
	if r == nil || held == nil {
		return
	}
	r.registrationMu.Lock()
	defer r.registrationMu.Unlock()
	r.writeRegistration = held
}

func (r *roomRendering) endLiveWrite(held *liveWriteRegistration) {
	if r == nil || held == nil {
		return
	}
	r.registrationMu.Lock()
	defer r.registrationMu.Unlock()
	if r.writeRegistration == held {
		r.writeRegistration = nil
	}
}

type registeredCommit struct {
	seq        uint64
	inFragment bool
}

func (r *roomRendering) recordForLiveWrite(note *commitNote, fragmentChanged, inFragment, caughtUp bool) {
	r.registrationMu.Lock()
	defer r.registrationMu.Unlock()
	held := r.writeRegistration
	if held == nil {
		return
	}
	held.mu.Lock()
	defer held.mu.Unlock()
	if r.outlivedRead(held) {
		return
	}
	held.commits++
	for _, block := range note.touched {
		if block.id == "" && !block.placed {
			held.unknown = true
			continue
		}
		if block.placed {
			if held.items == nil {
				held.items = map[crdt.ID]struct{}{}
			}
			held.items[block.item] = struct{}{}
			if !caughtUp {
				delete(held.caughtUpItems, block.item)
			} else {
				if held.caughtUpItems == nil {
					held.caughtUpItems = map[crdt.ID]struct{}{}
				}
				held.caughtUpItems[block.item] = struct{}{}
			}
		}
		held.name(block.id, block.kind, caughtUp)
		held.name(block.was, block.kind, caughtUp)
	}
	if fragmentChanged {
		held.children, held.childrenCaughtUp = true, caughtUp
	}
	held.unkinded = append(held.unkinded, registeredCommit{seq: note.seq, inFragment: inFragment})
}

func (held *liveWriteRegistration) name(id string, kind blockTouch, caughtUp bool) {
	if id == "" {
		return
	}
	held.touched[id] = kind
	if !caughtUp {
		delete(held.caughtUp, id)
		return
	}
	if held.caughtUp == nil {
		held.caughtUp = map[string]struct{}{}
	}
	held.caughtUp[id] = struct{}{}
}

func (r *roomRendering) kindForLiveWrite(seq uint64, parked bool) {
	r.registrationMu.Lock()
	defer r.registrationMu.Unlock()
	held := r.writeRegistration
	if held == nil || seq == 0 {
		return
	}
	held.mu.Lock()
	defer held.mu.Unlock()
	for index, commit := range held.unkinded {
		if commit.seq != seq {
			continue
		}
		held.unkinded = append(held.unkinded[:index], held.unkinded[index+1:]...)
		held.count(commit.inFragment, parked)
		return
	}
}

type liveWriteCommitCounts struct {
	readPoint, unknown                bool
	commits, parked, fragment, margin int
}

func (held *liveWriteRegistration) kindTheRest() liveWriteCommitCounts {
	held.mu.Lock()
	defer held.mu.Unlock()
	for _, commit := range held.unkinded {
		held.count(commit.inFragment, false)
	}
	held.unkinded = held.unkinded[:0]
	return liveWriteCommitCounts{
		readPoint: held.readPoint, unknown: held.unknown, commits: held.commits,
		parked: held.parked, fragment: held.changedFragment, margin: held.marginOnly,
	}
}

func (held *liveWriteRegistration) count(inFragment, parked bool) {
	switch {
	case parked:
		held.parked++
	case inFragment:
		held.changedFragment++
	default:
		held.marginOnly++
	}
}

func (r *roomRendering) forgetLiveWriteCommit() {
	r.registrationMu.Lock()
	defer r.registrationMu.Unlock()
	if held := r.writeRegistration; held != nil {
		held.mu.Lock()
		if !r.outlivedRead(held) {
			held.commits++
			held.unknown = true
		}
		held.mu.Unlock()
	}
}
