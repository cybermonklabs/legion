package rechook

import (
	"slices"
	"sync"
)

// A Seen is something that code asked and that no declaration shows, by its kind and what was asked of it.
type Seen [2]string

type seenSet struct {
	mu   sync.Mutex
	held map[Seen]bool
}

func (s *seenSet) add(one Seen) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held[one] {
		return false
	}
	if s.held == nil {
		s.held = map[Seen]bool{}
	}
	s.held[one] = true
	return true
}

func (s *seenSet) list() []Seen {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Seen, 0, len(s.held))
	for one := range s.held {
		out = append(out, one)
	}
	return out
}

var unheldSeen seenSet

// Saw notes what the calling goroutine asked. It goes to the record that the goroutine holds, as a mark does, or to what
// belongs to no test.
//
// This package has no caller of it. Whoever compiles the package into the standard library adds the file that calls it.
func Saw(kind, what string) {
	if !Recording() {
		return
	}
	one := Seen{kind, what}
	if l := ownLabels(getProfLabel()); l != nil {
		if r := l.held.Load(); r != nil {
			r.seen.add(one)
			if l.held.Load() == r {
				return
			}
		}
	}
	if unheldSeen.add(one) && started.Load() {
		raw.mu.Lock()
		defer raw.mu.Unlock()
		if raw.stopped {
			return
		}
		if err := write(unattributedLine{Kind: "unattributed", Seen: []Seen{one}}); err != nil {
			stop(err)
		}
	}
}

// late, where it is set, gives the looks that nobody could tell of as they happened. Each belongs to no test.
var late func() []Seen

// everSeen is what the test of r saw, and the tests under it, and each test above it itself up to now, which
// is when the test of r ends.
func (r *record) everSeen() []Seen {
	all := slices.Concat(r.seen.list(), r.seenBelow)
	for up := r.up; up != nil; up = up.up {
		all = append(all, up.seen.list()...)
	}
	slices.SortFunc(all, func(a, b Seen) int { return slices.Compare(a[:], b[:]) })
	return slices.Compact(all)
}
