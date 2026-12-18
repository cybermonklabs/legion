package diag

import (
	"cmp"
	"slices"
)

// LineMap is where a change puts the lines of a base file: the head line that base line line of
// the file the head names path is, and false where the change rewrote or deleted that line.
type LineMap func(path string, line int) (int, bool)

// CompareLines matches base and head findings, after mapping each base finding's paths through
// renames (old path to new path; renamed), and returns what the change did to them. Each list is
// in path and line order.
//
// The findings of a Key that no Shared finding holds are matched as a multiset: of b equal
// findings at the base and h at the head, min(b, h) are unchanged, the earliest in the file, the
// other head ones new and the other base ones fixed.
//
// The findings of a Key that a Shared finding holds, on either side, name one of several things
// of one file by one anchor, so counting them would let a change that fixes one and breaks another
// pass. Those are split by Detail, and each part is followed through the change (track): a base
// finding is unchanged where lines moves its lines into a head finding of its part.
func CompareLines(base, head []Finding, renames map[string]string, lines LineMap) Delta {
	base, head = sorted(base), sorted(head)
	mapped := make([]Finding, len(base))
	baseKeys := make([]string, len(base))
	headKeys := make([]string, len(head))
	tracked := map[string]bool{}
	for i, f := range base {
		mapped[i] = renamed(f, renames)
		baseKeys[i] = mapped[i].Key()
		tracked[baseKeys[i]] = tracked[baseKeys[i]] || f.Shared
	}
	for i, f := range head {
		headKeys[i] = f.Key()
		tracked[headKeys[i]] = tracked[headKeys[i]] || f.Shared
	}
	part := func(key string, f Finding) string {
		if tracked[key] {
			return key + "\x00" + f.Detail
		}
		return key
	}
	baseOf, headOf := map[string][]int{}, map[string][]int{}
	for i, k := range baseKeys {
		p := part(k, mapped[i])
		baseOf[p] = append(baseOf[p], i)
	}
	for i, k := range headKeys {
		p := part(k, head[i])
		headOf[p] = append(headOf[p], i)
	}
	matchedBase, matchedHead := make([]bool, len(base)), make([]bool, len(head))
	for p, bs := range baseOf {
		hs := headOf[p]
		if tracked[baseKeys[bs[0]]] {
			track(mapped, head, bs, hs, lines, matchedBase, matchedHead)
			continue
		}
		for n := range min(len(bs), len(hs)) {
			matchedBase[bs[n]], matchedHead[hs[n]] = true, true
		}
	}
	var d Delta
	for i, f := range head {
		if matchedHead[i] {
			d.Unchanged = append(d.Unchanged, f)
		} else {
			d.New = append(d.New, f)
		}
	}
	for i, f := range base {
		if !matchedBase[i] {
			d.Fixed = append(d.Fixed, f)
		}
	}
	return d
}

// span is the lines a finding is about: Line to End where End follows Line, else Line alone.
func span(f Finding) (from, to int) {
	if f.End > f.Line {
		return f.Line, f.End
	}
	return f.Line, f.Line
}

// track matches the base findings bs of one part with its head findings hs by line. Each line of
// a base finding's span that the change keeps (lines) votes for the head finding whose span holds
// the line it moved to, and the pairs with the most votes match first: a finding that moved with
// a sibling inserted above it, or whose first line the change edited, keeps its votes, and one
// whose kept lines went to a sibling the change left clean has none, and is fixed. A base finding
// none of whose lines the change kept, such as a function it reformatted whole, has no place at the
// head: it, and the head findings no kept base line reaches, are matched by count in file order, as
// an untracked key's are, so such a rewrite fails nothing.
func track(base, head []Finding, bs, hs []int, lines LineMap, matchedBase, matchedHead []bool) {
	at := func(path string, line int) (int, bool) {
		if lines == nil {
			return line, true
		}
		return lines(path, line)
	}
	type pair struct{ x, y, votes int }
	var pairs []pair
	placeless := make([]bool, len(bs))
	reached := make([]bool, len(hs))
	for x, bi := range bs {
		votes := make([]int, len(hs))
		from, to := span(base[bi])
		kept := 0
		for l := from; l <= to; l++ {
			m, ok := at(base[bi].Path, l)
			if !ok {
				continue
			}
			kept++
			for y, hi := range hs {
				if hf, ht := span(head[hi]); hf <= m && m <= ht {
					votes[y]++
					reached[y] = true
				}
			}
		}
		placeless[x] = kept == 0
		for y, v := range votes {
			if v > 0 {
				pairs = append(pairs, pair{x, y, v})
			}
		}
	}
	slices.SortStableFunc(pairs, func(a, b pair) int {
		return cmp.Or(cmp.Compare(b.votes, a.votes), cmp.Compare(a.x, b.x), cmp.Compare(a.y, b.y))
	})
	for _, p := range pairs {
		if bi, hi := bs[p.x], hs[p.y]; !matchedBase[bi] && !matchedHead[hi] {
			matchedBase[bi], matchedHead[hi] = true, true
		}
	}
	var loose []int
	for x, bi := range bs {
		if !matchedBase[bi] && placeless[x] {
			loose = append(loose, bi)
		}
	}
	for y, hi := range hs {
		if len(loose) == 0 {
			break
		}
		if !matchedHead[hi] && !reached[y] {
			matchedBase[loose[0]], matchedHead[hi] = true, true
			loose = loose[1:]
		}
	}
}
