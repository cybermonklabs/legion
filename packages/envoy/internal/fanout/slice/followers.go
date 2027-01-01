package slice

import (
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/followers"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
)

type answering struct {
	mu         sync.Mutex
	lists      *route.State
	place      uint64
	unresolved map[string]bool
}

func (c *core) listsStand(start Start) {
	unresolved := make(map[string]bool)
	for _, name := range start.NotReadable {
		unresolved[name] = true
	}
	for name, s := range c.sessions {
		if s.missing != nil {
			unresolved[name] = true
		}
	}
	c.answering.mu.Lock()
	defer c.answering.mu.Unlock()
	c.answering.lists, c.answering.place, c.answering.unresolved = c.route, start.Place.LogSeq, unresolved
}

func (a *answering) resolve(session string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.unresolved, session)
}

func (a *answering) standing() (lists *route.State, unresolved map[string]bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.lists == nil || a.lists.At() < a.place {
		return nil, nil
	}
	unresolved = make(map[string]bool, len(a.unresolved))
	for name := range a.unresolved {
		unresolved[name] = true
	}
	return a.lists, unresolved
}

// Listed says whether the slice's lists stand at the log place that it took over, or above it. It can be asked
// from any goroutine, and returns at once.
func (r *Runner) Listed() bool {
	lists, _ := r.core.answering.standing()
	return lists != nil
}

// Followers names the sessions of the slice whose list in force follows topic, by the rule for copies, and the
// topics of that list that do. A session whose list cannot be read, or is still to be found in the log, is not
// named, and makes the reading unresolved. It can be asked from any goroutine, and returns at once.
func (r *Runner) Followers(topic string) followers.Reading {
	lists, unresolved := r.core.answering.standing()
	if lists == nil {
		return followers.Reading{Unresolved: true}
	}
	at, following := lists.Followers(topic, r.core.now().UnixNano())
	reading := followers.Reading{LogID: r.core.logID, LogSeq: at, Unresolved: len(unresolved) > 0}
	for _, f := range following {
		if !unresolved[f.Session] {
			reading.Followers = append(reading.Followers, followers.Follower{Session: f.Session, Topics: f.Topics, Projects: f.Rights.Projects()})
		}
	}
	return reading
}
