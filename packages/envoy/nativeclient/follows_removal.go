package nativeclient

import (
	"maps"
	"slices"
)

type followRemoval struct {
	topic, reason string
	list          listNumber
	isTold        bool
	saves         uint64
}

func (r *followRemoval) isOlderThan(list listNumber) bool {
	return list.logID != r.list.logID || list.seq > r.list.seq
}

func (f *follows) hearsRemovals(n *followNews, list listNumber, saves uint64) {
	has := n.list
	for t, r := range f.removals {
		holds := slices.Contains(has.topics, t)
		switch {
		case has.takenOff[t] != "":
		case r.isTold && saves >= r.saves, holds && r.isOlderThan(list):
			delete(f.removals, t)
		case holds:
			has.topics = slices.DeleteFunc(has.topics, func(have string) bool { return have == t })
			has.takenOff[t] = r.reason
		}
	}
	for _, t := range slices.Sorted(maps.Keys(has.takenOff)) {
		if r := f.removals[t]; r == nil || r.reason != has.takenOff[t] {
			f.removals[t] = &followRemoval{topic: t, reason: has.takenOff[t], list: list}
			n.removals = append(n.removals, f.removals[t])
		}
	}
}

func (f *follows) undecided(takenOff map[string]string) map[string]string {
	for _, try := range f.tries {
		for _, t := range try.request.Add {
			if r := f.removals[t]; r != nil && takenOff[t] != "" {
				takenOff[t] = r.reason
			} else {
				delete(takenOff, t)
			}
		}
	}
	return takenOff
}

func (f *follows) isRemoved(topic string) bool {
	r := f.removals[topic]
	return r != nil && r.isTold && f.latest.takenOff[topic] != ""
}

func (f *follows) isBack(n *followNews) bool {
	return slices.ContainsFunc(n.removals, func(r *followRemoval) bool { return f.removals[r.topic] == nil })
}

func (f *follows) isHeld(c *followChange) bool {
	return !c.ends && slices.ContainsFunc(f.news, func(n *followNews) bool {
		return slices.ContainsFunc(n.removals, func(r *followRemoval) bool { return r.topic == c.topic })
	})
}

func (c followChange) isMarked() bool { return !c.ends && c.wasFollowed }

func (f *follows) endedBy(removals []*followRemoval) (ended []followAnswer) {
	for _, r := range removals {
		c := f.pending(r.topic)
		if c == nil {
			continue
		}
		for _, wish := range append(slices.Clone(c.before), *c) {
			if wish.isMarked() {
				ended = append(ended, followAnswer{topic: wish.topic, number: wish.number})
			}
		}
	}
	return ended
}

func (f *follows) dropsMarked(topic string) {
	f.changes = slices.DeleteFunc(f.changes, func(c *followChange) bool {
		if c.topic != topic {
			return false
		}
		left := slices.DeleteFunc(append(slices.Clone(c.before), *c), followChange.isMarked)
		if len(left) == 0 {
			return true
		}
		*c = left[len(left)-1]
		c.before = left[:len(left)-1]
		return false
	})
}
