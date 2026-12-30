package nativeclient

import (
	"maps"
	"slices"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type followRemoval struct {
	topic, reason string
	list          listNumber
	isTold        bool
	saves         uint64
}

func (r *followRemoval) isOlderThan(list listNumber) bool {
	return list.logID == r.list.logID && list.seq > r.list.seq
}

func (f *follows) hearsRemovals(n *followNews, list listNumber, saves uint64, stored native.SessionListRequest, off []string) {
	has := n.list
	for t, r := range f.removals {
		holds := slices.Contains(has.topics, t)
		switch {
		case slices.Contains(stored.Add, t), slices.Contains(stored.Remove, t) && r.isOlderThan(list):
			delete(f.removals, t)
		case has.takenOff[t] != "":
			if list.logID != r.list.logID || r.isOlderThan(list) {
				r.list = list
			}
		case r.isTold && saves >= r.saves, holds && r.isOlderThan(list) && !slices.Contains(off, t):
			delete(f.removals, t)
		case holds:
			has.takenOff[t] = r.reason
		}
	}
	has.topics = slices.DeleteFunc(slices.Clone(has.topics), func(t string) bool { return has.takenOff[t] != "" })
	has.untold = slices.DeleteFunc(slices.Clone(has.untold), func(t string) bool { return has.takenOff[t] != "" })
	has.leaves = maps.Clone(has.leaves)
	maps.DeleteFunc(has.leaves, func(t string, _ []string) bool { return has.takenOff[t] != "" })
	for _, t := range slices.Sorted(maps.Keys(has.takenOff)) {
		if r := f.removals[t]; r == nil || r.reason != has.takenOff[t] {
			f.removals[t] = &followRemoval{topic: t, reason: has.takenOff[t], list: list}
			n.removals = append(n.removals, f.removals[t])
		}
	}
}

func (f *follows) undecided(takenOff map[string]string) map[string]string {
	adding := slices.Clone(f.adding)
	for _, try := range f.tries {
		if !try.stale {
			adding = append(adding, try.request.Add...)
		}
	}
	for _, t := range adding {
		if r := f.removals[t]; r != nil && takenOff[t] != "" {
			takenOff[t] = r.reason
		} else {
			delete(takenOff, t)
		}
	}
	return takenOff
}

func (f *follows) isRemoved(topic string) bool {
	r := f.removals[topic]
	return r != nil && r.isTold
}

func (f *follows) isBack(n *followNews) bool {
	return slices.ContainsFunc(n.removals, func(r *followRemoval) bool { return f.removals[r.topic] == nil })
}

func (f *follows) isBeingTold(topic string) bool {
	return slices.ContainsFunc(f.news, func(n *followNews) bool {
		return slices.ContainsFunc(n.removals, func(r *followRemoval) bool { return r.topic == topic })
	})
}

func (f *follows) isHeld(c *followChange) bool { return !c.ends && f.isBeingTold(c.topic) }

func (f *follows) standing(topic string) []followChange {
	c := f.pending(topic)
	if c == nil {
		return nil
	}
	wishes := append(slices.Clone(c.before), *c)
	if f.isBeingTold(topic) {
		wishes = slices.DeleteFunc(wishes, followChange.isMarked)
	}
	return wishes
}

func (c followChange) isMarked() bool { return !c.ends && c.wasFollowed }

func (f *follows) endedBy(removals []*followRemoval) (ended []followAnswer) {
	for _, r := range removals {
		for _, c := range f.changes {
			if c.topic != r.topic {
				continue
			}
			for _, wish := range append(slices.Clone(c.before), *c) {
				if wish.isMarked() {
					ended = append(ended, followAnswer{topic: wish.topic, number: wish.number, isRemoved: true})
				}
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
