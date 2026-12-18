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
// pass. Those are followed through the change instead (track): a base finding is unchanged where
// lines moves its lines into a head finding of that key whose Detail can name the same thing
// (alike). Detail splits no key, since a change may edit it while the function it names stays as
// it was. Where a Detail does not say which thing a finding is of, because two things of one
// anchor carry the same Detail (ambiguous), no reading of the lines can be told from another, so
// those findings are counted as a multiset instead: the anchor then adds a new finding only where
// the head holds more findings of it than the base does.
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
	baseOf, headOf := map[string][]int{}, map[string][]int{}
	for i, k := range baseKeys {
		baseOf[k] = append(baseOf[k], i)
	}
	for i, k := range headKeys {
		headOf[k] = append(headOf[k], i)
	}
	matchedBase, matchedHead := make([]bool, len(base)), make([]bool, len(head))
	for key, bs := range baseOf {
		hs := headOf[key]
		if tracked[key] && !ambiguous(mapped, bs) && !ambiguous(head, hs) {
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

// track matches the base findings bs of one key with its head findings hs by line. Each line of
// a base finding's span that the change keeps (lines) votes for the head finding whose span holds
// the line it moved to, and the pairs with the most votes match first: a finding that moved with
// a sibling inserted above it, or whose first line the change edited, keeps its votes, and one
// whose kept lines went to a sibling the change left clean has none, and is fixed. Between head
// findings that a base finding's lines reach alike, the one of its Detail matches, which tells two
// callbacks of one name apart where the change moved neither. A base finding none of whose lines
// the change kept, such as a function it reformatted whole, has no place at the head: it, and the
// head findings no kept base line reaches, are matched by count in file order, as an untracked
// key's are, so such a rewrite fails nothing.
func track(base, head []Finding, bs, hs []int, lines LineMap, matchedBase, matchedHead []bool) {
	at := func(path string, line int) (int, bool) {
		if lines == nil {
			return line, true
		}
		return lines(path, line)
	}
	type pair struct {
		x, y, votes int
		same        bool // the two findings' Detail is the same text
	}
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
			if hf := head[hs[y]]; v > 0 && !another(base[bi], hf) {
				pairs = append(pairs, pair{x: x, y: y, votes: v, same: base[bi].Detail == hf.Detail})
			}
		}
	}
	sameFirst := func(p pair) int {
		if p.same {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(pairs, func(a, b pair) int {
		return cmp.Or(cmp.Compare(b.votes, a.votes), cmp.Compare(sameFirst(a), sameFirst(b)),
			cmp.Compare(a.x, b.x), cmp.Compare(a.y, b.y))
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
		if !matchedHead[hi] && !reached[y] && !another(base[loose[0]], head[hi]) {
			matchedBase[loose[0]], matchedHead[hi] = true, true
			loose = loose[1:]
		}
	}
}

// another reports whether a head finding is of another of the things its anchor names than the
// base finding is. A Detail tells those things apart, and a change may edit it, so a difference
// alone says nothing: a hook's dependency array goes from "[first]" to "[first, extra]", or to a
// sibling's "[second]", on the callback that was there all along. What says the head finding is
// another's is the two findings' Details standing for two things of both sides: the base file
// holds a thing of the head finding's Detail, and the head file holds one of the base finding's.
// So a change that fixes the "[first]" callback while the "[second]" one of its name turns too
// long is a fixed finding and a new one, which the lines alone read as one callback moved, the
// two bodies being the same text; where the "[first]" callback is gone from the head, nothing of
// the head stands for it, and its finding followed its lines into the callback that holds them.
func another(base, head Finding) bool {
	if base.Detail == head.Detail {
		return false
	}
	return slices.Contains(base.Siblings, head.Detail) && slices.Contains(head.Siblings, base.Detail)
}

// ambiguous reports whether the Detail of any of the findings idx of one key leaves open which
// thing of its anchor that finding is of, because another thing of the anchor carries the same
// Detail. Two callbacks of one name passed the same dependency array carry one Detail between
// them, so a finding of either reads the same, and a change that edits one cannot be told from a
// change that moved the other.
func ambiguous(findings []Finding, idx []int) bool {
	for _, i := range idx {
		f := findings[i]
		if len(f.Siblings) == 0 {
			continue
		}
		shares := 0
		for _, sibling := range f.Siblings {
			if sibling == f.Detail {
				shares++
			}
		}
		if shares > 1 {
			return true
		}
	}
	return false
}
