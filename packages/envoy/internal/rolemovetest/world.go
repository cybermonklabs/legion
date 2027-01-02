// Package rolemovetest has both sides of a move and the stores of the groups' records in memory. They compare what the
// servers compare, and a test says which writes get no answer, never arrive, or arrive later.
package rolemovetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/rolelease"
)

// Fate is what becomes of a write of a mover.
type Fate uint8

const (
	// Arrives is a write that the store judges and answers.
	Arrives Fate = iota
	// Unanswered is a write that the store judges, and whose answer is lost.
	Unanswered
	// Lost is a write that never reaches the store.
	Lost
	// Late is a write without an answer that the store judges once Land is called for it.
	Late
	// Busy is a write that the store refuses, since another one on the same cutoff is still on its way.
	Busy
	// Refused is a write that the store never takes, as one without the right to it.
	Refused
)

// World is all stores that a move of one Group of roles reads. Fate says what becomes of a mover's next write, and none
// means that it arrives.
type World struct {
	Group    string
	Notes    *Notes
	Listener *Side
	Service  *Side
	Fate     func(rolemove.Action) Fate

	now    func() time.Time
	mu     sync.Mutex
	late   []func() rolemove.WriteResult
	movers int
}

// New returns a world where the listeners serve both groups under the number 1, and where nothing else is stored. The two
// stores of the records have revisions of their own. Its Group is bus.RoleGroupRest, and now is the clock of every store.
func New(now func() time.Time) *World {
	w := &World{Group: bus.RoleGroupRest, now: now}
	w.Notes = &Notes{world: w}
	w.Listener = newSide(w, rolelease.SideListener)
	w.Service = newSide(w, rolelease.SideService)
	for store := range w.Notes.stores {
		w.Notes.stores[store].values = map[string]noteValue{}
		w.Notes.stores[store].last = uint64(100 * store)
		w.Notes.Put(store, bus.RoleGroupSmall, roles.Group{Side: roles.GroupListener, Number: 1, Roles: []string{}})
		w.Notes.Put(store, bus.RoleGroupRest, roles.Group{Side: roles.GroupListener, Number: 1})
	}
	return w
}

// Mover is a mover of the Group that starts here now. Each start has a key of its own.
func (w *World) Mover(goal rolelease.Side) *rolemove.Mover {
	w.movers++
	return &rolemove.Mover{
		Notes: w.Notes, Listener: w.Listener, Service: w.Service,
		State: rolemove.State{Group: w.Group, Goal: goal, Key: fmt.Appendf(nil, "the key of start %d", w.movers)},
	}
}

// Side is one of the two sides.
func (w *World) Side(side rolelease.Side) *Side {
	if side == rolelease.SideListener {
		return w.Listener
	}
	return w.Service
}

// Late is how many writes are still under way.
func (w *World) Late() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.late)
}

// Land lets the store judge one of the writes that are under way.
func (w *World) Land(i int) rolemove.WriteResult {
	w.mu.Lock()
	defer w.mu.Unlock()
	write := w.late[i]
	w.late = slices.Delete(w.late, i, i+1)
	return write()
}

func (w *World) write(a rolemove.Action, judge func() rolemove.WriteResult) rolemove.WriteResult {
	w.mu.Lock()
	defer w.mu.Unlock()
	fate := Arrives
	if w.Fate != nil {
		fate = w.Fate(a)
	}
	switch fate {
	case Arrives:
		return judge()
	case Unanswered:
		judge()
	case Late:
		w.late = append(w.late, judge)
	case Busy:
		return rolemove.WriteResult{State: rolemove.WriteRefused, Failure: rolemove.FailureCutoffBusy, Cause: "last sequence by subject mismatch"}
	case Refused:
		return rolemove.WriteResult{State: rolemove.WriteRefused, Failure: rolemove.FailureNoRight, Cause: "the mover has no right to this write"}
	}
	return rolemove.WriteResult{State: rolemove.WriteUnknown, Cause: "no answer"}
}

func done(revision uint64) rolemove.WriteResult {
	return rolemove.WriteResult{State: rolemove.WriteDone, Revision: revision}
}

func refused(cause string) rolemove.WriteResult {
	return rolemove.WriteResult{State: rolemove.WriteRefused, Cause: cause}
}

func wrongSide() rolemove.WriteResult {
	return rolemove.WriteResult{State: rolemove.WriteRefused, Failure: rolemove.FailureWrongSide, Cause: "this side takes no such write"}
}

// stamp is the time that a store gives now. It is finer than the milliseconds that the groups' records keep, as on a server.
func (w *World) stamp() time.Time { return w.now().UTC().Truncate(time.Millisecond).Add(456_789) }

type noteValue struct {
	answer   roles.GroupAnswer
	revision uint64
}

// Notes are the two stores of the groups' records.
type Notes struct {
	world  *World
	stores [2]struct {
		state  rolemove.ReadState
		last   uint64
		values map[string]noteValue
	}
}

// Answer sets whether a store answers, or exists at all.
func (n *Notes) Answer(store int, state rolemove.ReadState) {
	n.world.mu.Lock()
	defer n.world.mu.Unlock()
	n.stores[store].state = state
}

// Put stores a record whatever stands there. It panics if the record is none.
func (n *Notes) Put(store int, group string, record roles.Group) {
	text, err := roles.EncodeGroup(group, record)
	if err != nil {
		panic(err)
	}
	n.PutText(store, group, text)
}

// PutText stores any text under a group's key, and none takes the key away.
func (n *Notes) PutText(store int, group string, text []byte) {
	n.world.mu.Lock()
	defer n.world.mu.Unlock()
	n.stores[store].state = rolemove.ReadFound
	n.put(store, group, text)
}

func (n *Notes) put(store int, group string, text []byte) uint64 {
	s := &n.stores[store]
	s.last++
	s.values[group] = noteValue{answer: answerOf(group, text), revision: s.last}
	return s.last
}

func answerOf(group string, text []byte) roles.GroupAnswer {
	if text == nil {
		return roles.GroupAnswer{}
	}
	g, err := roles.DecodeGroup(group, text)
	switch {
	case errors.Is(err, roles.ErrNewerGroup):
		return roles.GroupAnswer{Said: roles.GroupNewer}
	case err != nil:
		return roles.GroupAnswer{Said: roles.GroupSpoiled}
	}
	return roles.GroupAnswer{Said: roles.GroupGood, Group: g}
}

// Group is what both stores together say of a group, whether they answer or not.
func (n *Notes) Group(group string) roles.Group {
	n.world.mu.Lock()
	defer n.world.mu.Unlock()
	var newest roles.Group
	for store := range n.stores {
		if g := n.read(store, group).Answer.Group; g.Number > newest.Number {
			newest = g
		}
	}
	return newest
}

func (n *Notes) read(store int, group string) rolemove.NoteRead {
	value := n.stores[store].values[group]
	return rolemove.NoteRead{State: rolemove.ReadFound, Revision: value.revision, At: n.world.now(), Answer: value.answer}
}

// Read implements rolemove.Notes.
func (n *Notes) Read(context.Context) rolemove.NotesRead {
	n.world.mu.Lock()
	defer n.world.mu.Unlock()
	var read rolemove.NotesRead
	for store := range n.stores {
		if state := n.stores[store].state; state != rolemove.ReadFound {
			silent := rolemove.NoteRead{State: state, Answer: roles.GroupAnswer{Said: roles.GroupUnread}, Cause: "no answer"}
			read.Small[store], read.Rest[store] = silent, silent
			continue
		}
		read.Small[store], read.Rest[store] = n.read(store, bus.RoleGroupSmall), n.read(store, bus.RoleGroupRest)
	}
	return read
}

// Write implements rolemove.Notes.
func (n *Notes) Write(_ context.Context, write rolemove.NoteWrite) rolemove.WriteResult {
	return n.world.write(rolemove.Action{Kind: rolemove.ActionNote, Note: write}, func() rolemove.WriteResult {
		text, err := roles.EncodeGroup(write.Group, write.Record)
		switch {
		case err != nil:
			return refused(err.Error())
		case n.stores[write.Store].state == rolemove.ReadMissing:
			return refused("no stream takes the record")
		case n.stores[write.Store].state != rolemove.ReadFound:
			return rolemove.WriteResult{State: rolemove.WriteUnknown, Cause: "the store gives no answer"}
		case n.stores[write.Store].values[write.Group].revision != write.Revision:
			return refused("wrong last sequence")
		}
		return done(n.put(write.Store, write.Group, text))
	})
}

func newest[T any](values []T) (T, bool) {
	if len(values) == 0 {
		var none T
		return none, false
	}
	return values[len(values)-1], true
}
