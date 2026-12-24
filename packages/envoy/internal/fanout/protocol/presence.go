package protocol

import (
	"strings"
	"time"
)

// A session has presence while one of its presence keys' last entry is a write younger than
// envoy_presence's max_age by stream time. Presence lapses by age, which leaves no message, so the
// core decides a lapse at its tick: a marked session with a copy waiting whose presence stood and no
// longer stands owes one lapse wake. A new core counts every session's presence as having stood, so
// a session with no standing key lapses once at its first tick.

// PresenceEntry is one entry of envoy_presence a presence reader read: its key, <sid>.<instance>,
// which names its session, its stream sequence, its stored time, and whether it removes its key (a
// delete, purge or subject-delete marker).
type PresenceEntry struct {
	Key     string
	Rev     uint64
	At      time.Time
	Removed bool
}

// presenceState is each of the partition's sessions' presence keys' last entries, each session's
// newest put revision, the sessions whose presence stood at the last tick that weighed it, whether
// a tick has weighed it in this core, and envoy_presence's max_age, 0 for none.
type presenceState struct {
	keys      map[string]map[string]PresenceEntry
	puts      map[string]uint64
	stood     map[string]bool
	evaluated bool
	maxAge    time.Duration
}

func newPresenceState() presenceState {
	return presenceState{keys: map[string]map[string]PresenceEntry{}, puts: map[string]uint64{}, stood: map[string]bool{}}
}

// PresenceEntry takes e, an entry of envoy_presence the owner read, where its key names a session of
// the partition: it becomes its key's last entry, and a put is its session's presence record
// (Presence) and, where newer, its newest put revision.
func (p *Partition) PresenceEntry(e PresenceEntry) {
	sid, _, _ := strings.Cut(e.Key, ".")
	if !p.sessionPartition(sid) {
		return
	}
	keys := p.presence.keys[sid]
	if keys == nil {
		keys = map[string]PresenceEntry{}
		p.presence.keys[sid] = keys
	}
	keys[e.Key] = e
	if e.Removed {
		return
	}
	p.presence.puts[sid] = max(p.presence.puts[sid], e.Rev)
	p.Presence(sid, e.At)
}

// PresenceMaxAge takes envoy_presence's max_age as the owner's activation read it, 0 for no age
// limit, under which a write stands until a marker removes its key.
func (p *Partition) PresenceMaxAge(d time.Duration) {
	p.presence.maxAge = d
}

// PresenceKey is key's last entry, and false where the core read none.
func (p *Partition) PresenceKey(key string) (PresenceEntry, bool) {
	sid, _, _ := strings.Cut(key, ".")
	e, ok := p.presence.keys[sid][key]
	return e, ok
}

// PresenceRev is the stream sequence of sid's newest presence put the core read, 0 for none.
func (p *Partition) PresenceRev(sid string) uint64 {
	return p.presence.puts[sid]
}

// CarryPresenceFrom moves previous's presence keys, newest put revisions and standing or lapsed
// state to p, a core built in previous's place, and clears them from previous. It replays no put
// through Presence, resets no absence and carries neither the tail-read flag nor the max age.
func (p *Partition) CarryPresenceFrom(previous *Partition) {
	maxAge := p.presence.maxAge
	p.presence, previous.presence = previous.presence, newPresenceState()
	p.presence.maxAge = maxAge
}

// presenceLapses are the sessions whose presence stood at the last tick that weighed it and no
// longer stands at now, once the presence tail is read: every session with a presence key and
// every marked one.
func (p *Partition) presenceLapses(now time.Time) map[string]bool {
	if !p.tailRead {
		return nil
	}
	lapsed := map[string]bool{}
	weigh := func(sid string) {
		stood, weighed := p.presence.stood[sid]
		if !weighed {
			stood = !p.presence.evaluated
		}
		stands := p.presenceStands(sid, now)
		if stood && !stands {
			lapsed[sid] = true
		}
		p.presence.stood[sid] = stands
	}
	for sid := range p.presence.keys {
		weigh(sid)
	}
	for sid := range p.ages {
		if _, keyed := p.presence.keys[sid]; !keyed {
			weigh(sid)
		}
	}
	p.presence.evaluated = true
	return lapsed
}

// presenceStands reports whether one of sid's presence keys' last entry is a write younger than
// the max age at now.
func (p *Partition) presenceStands(sid string, now time.Time) bool {
	for _, e := range p.presence.keys[sid] {
		if !e.Removed && (p.presence.maxAge == 0 || now.Sub(e.At) < p.presence.maxAge) {
			return true
		}
	}
	return false
}
