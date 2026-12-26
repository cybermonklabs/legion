package protocol

import (
	"slices"
	"time"
)

// HoldCause is why a session is held: while any of its causes stands, every copy and marker of the
// session's contexts waits, in source order, and the hold ends when its last cause ends. A cause is
// keyed by the context it names, so the same cause on two contexts of one session is two causes.
type HoldCause string

// HoldUnavailable is the cause the resolver gives a context whose registration it can resolve to
// neither a pair nor unknown (contextstate.ResolveRegistration's unavailable): it stands until the
// context resolves, a registration replaces it, or it resolves unknown.
const HoldUnavailable HoldCause = "unavailable"

// HoldCauses is every cause a session hold carries, one closed list.
var HoldCauses = []HoldCause{HoldUnavailable}

// HoldKey is one cause of a session hold: the cause and the context it is keyed by.
type HoldKey struct {
	Cause   HoldCause
	Context string
}

// ForkSession is a core of the partition's configuration for the drain of session sid's hold,
// which decides sid's held sources again from the source after applied: it holds sid's contexts
// as the partition holds them, sid's presence, every project's authority in force and the
// agent-input cut, and no pass, so the first pass after each repository event it decides decides
// that event. Only sid's contexts are in it, so every copy and marker it owes is sid's.
func (p *Partition) ForkSession(sid string, applied Position) (*Partition, error) {
	state := State{
		Applied:   applied,
		Contexts:  map[ContextKey]ContextState{},
		Presence:  map[string]time.Time{},
		Authority: p.state.Authority,
		Cut:       p.state.Cut,
	}
	for _, key := range p.sessionContexts(sid) {
		state.Contexts[key] = p.state.Contexts[key]
	}
	if at, ok := p.state.Presence[sid]; ok {
		state.Presence[sid] = at
	}
	return New(p.cfg, state)
}

// SetSession puts session sid's contexts as from holds them in place of the partition's own: a
// context from does not hold has no state from then on.
func (p *Partition) SetSession(sid string, from State) {
	for _, key := range append([]ContextKey(nil), p.sessionContexts(sid)...) {
		delete(p.state.Contexts, key)
		delete(p.marks, key)
		delete(p.owed, key)
	}
	if p.state.Contexts == nil {
		p.state.Contexts = map[ContextKey]ContextState{}
	}
	for key, st := range from.Clone().Contexts {
		if key.Session == sid {
			p.state.Contexts[key] = st
		}
	}
	p.reorder()
}

// JoinSession puts session sid's contexts as drain, the core a drain of sid's hold decided its held
// sources with (ForkSession), holds them in place of the partition's own, with their absence marks
// and owed retirement requests.
func (p *Partition) JoinSession(sid string, drain *Partition) {
	p.SetSession(sid, drain.state)
	for _, key := range drain.sessionContexts(sid) {
		if at, ok := drain.marks[key]; ok {
			p.marks[key] = at
		}
		if revision, ok := drain.owed[key]; ok {
			p.owed[key] = revision
		}
	}
}

// ForkContext is a core of the partition's configuration for re-deciding one context key from the
// source after applied: it holds key's state as the partition holds it (none if absent), its
// session's presence, every project's authority in force and the agent-input cut, and no pass, so
// the first pass after each repository event it decides decides that event. Only key is in it, so
// every copy and marker it owes is key's.
func (p *Partition) ForkContext(key ContextKey, applied Position) (*Partition, error) {
	state := State{
		Applied:   applied,
		Contexts:  map[ContextKey]ContextState{},
		Presence:  map[string]time.Time{},
		Authority: p.state.Authority,
		Cut:       p.state.Cut,
	}
	if st, ok := p.state.Contexts[key]; ok {
		state.Contexts[key] = st
	}
	if at, ok := p.state.Presence[key.Session]; ok {
		state.Presence[key.Session] = at
	}
	return New(p.cfg, state)
}

// JoinContext puts key's state, absence mark and owed retirement request as replay, the core a
// context replay decided key's sources with (ForkContext), holds them in place of the partition's
// own, leaving every other context, absence mark, retirement request and partition-wide field
// unchanged. Where replay holds no state for key, key is removed.
func (p *Partition) JoinContext(key ContextKey, replay *Partition) {
	delete(p.state.Contexts, key)
	delete(p.marks, key)
	delete(p.owed, key)
	if st, ok := replay.state.Contexts[key]; ok {
		if p.state.Contexts == nil {
			p.state.Contexts = map[ContextKey]ContextState{}
		}
		st.Scope.Projects = slices.Clone(st.Scope.Projects)
		st.Topics = slices.Clone(st.Topics)
		st.Accepted = slices.Clone(st.Accepted)
		st.Follows = slices.Clone(st.Follows)
		p.state.Contexts[key] = st
		if at, ok := replay.marks[key]; ok {
			p.marks[key] = at
		}
		if revision, ok := replay.owed[key]; ok {
			p.owed[key] = revision
		}
	}
	p.reorder()
}

// ForgetContext takes key's state out of the partition: key copies nothing until a later head of
// its own puts a state in force, as a context no head has spoken for.
func (p *Partition) ForgetContext(key ContextKey) {
	if _, ok := p.state.Contexts[key]; !ok {
		return
	}
	delete(p.state.Contexts, key)
	delete(p.marks, key)
	delete(p.owed, key)
	p.reorder()
}
