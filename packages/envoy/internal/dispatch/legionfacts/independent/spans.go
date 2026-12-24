package independent

import (
	"slices"
	"time"
)

type span struct {
	from time.Time
	to   time.Time
}

func (s span) length() time.Duration {
	if !s.to.After(s.from) {
		return 0
	}
	return s.to.Sub(s.from)
}

func normalize(stretches []span) []span {
	kept := make([]span, 0, len(stretches))
	for _, stretch := range stretches {
		if stretch.length() > 0 {
			kept = append(kept, stretch)
		}
	}
	slices.SortFunc(kept, func(a, b span) int { return a.from.Compare(b.from) })
	joined := make([]span, 0, len(kept))
	for _, stretch := range kept {
		last := len(joined) - 1
		if last >= 0 && !stretch.from.After(joined[last].to) {
			if stretch.to.After(joined[last].to) {
				joined[last].to = stretch.to
			}
			continue
		}
		joined = append(joined, stretch)
	}
	return joined
}

func intersect(left, right []span) []span {
	var shared []span
	right = normalize(right)
	for _, l := range normalize(left) {
		for _, r := range right {
			overlap := span{from: l.from, to: l.to}
			if r.from.After(overlap.from) {
				overlap.from = r.from
			}
			if r.to.Before(overlap.to) {
				overlap.to = r.to
			}
			if overlap.length() > 0 {
				shared = append(shared, overlap)
			}
		}
	}
	return normalize(shared)
}

func subtract(left, right []span) []span {
	rest := normalize(left)
	for _, cut := range normalize(right) {
		remaining := make([]span, 0, len(rest)+1)
		for _, stretch := range rest {
			if !cut.to.After(stretch.from) || !stretch.to.After(cut.from) {
				remaining = append(remaining, stretch)
				continue
			}
			if cut.from.After(stretch.from) {
				remaining = append(remaining, span{from: stretch.from, to: cut.from})
			}
			if stretch.to.After(cut.to) {
				remaining = append(remaining, span{from: cut.to, to: stretch.to})
			}
		}
		rest = remaining
	}
	return normalize(rest)
}

func total(stretches []span) time.Duration {
	var covered time.Duration
	for _, stretch := range stretches {
		covered += stretch.length()
	}
	return covered
}

func hoursOf(covered time.Duration) float64 {
	return covered.Hours()
}

func markStretches(marks []mark, end time.Time, holds func(value string) bool) []span {
	var stretches []span
	for index, recorded := range marks {
		if !holds(recorded.value) {
			continue
		}
		stretch := span{from: recorded.at, to: end}
		if index+1 < len(marks) {
			stretch.to = marks[index+1].at
		}
		stretches = append(stretches, stretch)
	}
	return normalize(stretches)
}
