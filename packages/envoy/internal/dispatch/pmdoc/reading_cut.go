package pmdoc

import "slices"

// The suffix cut. A part whose free blocks are all leaves among the children of one pair of
// parents that every reading matches (forced, or the two roots) can split where those children
// end the same way on both sides: X = L.R live and Y = L'.R' uploaded, where
//
//   - S1: f, the pair of R's first block and R''s first block, is forced, and R* pairs R[i] with
//     R'[i] for each i, each pair forced, of one written content, or an edit in place, at most
//     one of them an edit, so |R| = |R'|, R* moves nothing and its edit is in order;
//   - S2: no forced pair crosses the cut, live on one side of it and uploaded on the other;
//   - S3: the free blocks are leaves, so no reading pairs them inside a subtree, and their
//     contents' free copies are all among X and Y, since the part holds every free copy of a
//     content, so no reading pairs them across parents;
//   - S4: for each written content, the free blocks' surplus of live over uploaded copies in L
//     and L' and in R and R' is not of opposite signs, so a reading that pairs nothing across the
//     cut reaches min(live, uploaded) unchanged pairs of each content, the most any reading does,
//     and R* keeps that many of each content of R unchanged;
//   - S5: where R* holds an edit, a reading B of the left, whose edits in place are pins taken from
//     the blocks the most unchanged pairs leave over (judged on the part's totals), keeps lambda,
//     the longest common subsequence of L and L' by content, of unchanged pairs in its run, and
//     lambdaB, its run through its pins, is at least lambdaAny, the longest common subsequence of
//     L and L' over every pair a reading could keep: of one written content, or of a left-over
//     live and a left-over uploaded block that may be an edit in place.
//
// Then no best reading pairs a block across the cut. A reading's edits are in its run, so its
// moves are the unchanged pairs its run leaves out. B with R*, T*, keeps as many unchanged pairs
// as any reading (S4), lambda + U of them in its run, U being R*'s unchanged pairs, which are
// |R| or |R| - 1. A run of a reading C that crosses the cut holds crossing pairs of one direction
// only, since two of opposite directions are out of order with each other, and never f with them.
// If it holds left-to-right pairs, the last at index j of R', it keeps only left pairs before
// them and R' pairs after j: with k such pairs, j >= k since R'[0] is f's, and since f is out of
// it, its R' pairs after j are at most |R| - 1 - j, so it holds at most lambda + |R| - 1 unchanged
// pairs, and at most lambdaAny + |R| - 1 pairs; the same holds on R's indexes for right-to-left
// pairs; and a reading that pairs a block across the cut outside its run keeps at most |R| - 1
// pairs of R in it. So where R* is all unchanged, C moves at least one block more than T*. Where it
// holds an edit, C moves at least as many, and where as many, its run holds lambda + |R| - 1
// unchanged pairs and so at most lambdaAny - lambda <= lambdaB - lambda edits, fewer than T*'s,
// which are B's pins and R*'s edit. So every best reading keeps R* with a run through all of R, f
// among it, and the left's best readings are the best readings of the left alone. R*'s stand-ins
// are those the loose readings of R's runs leave (looseRun). Where f is not unique in both trees,
// the run it opens reaches into the left, whose loose readings are not yet read, so the cut stands
// only where that run of R holds no free pair.

// cut splits part at a suffix cut within share of the budget, deciding R* and leaving part the
// free blocks of the left, and answers whether it cut.
func (r *readings) cut(part *readingPart, share int) bool {
	live, next := r.live, r.next
	if len(part.live) == 0 || len(part.next) == 0 {
		return false
	}
	p, q := live.parent[part.live[0]], next.parent[part.next[0]]
	if p >= 0 && r.forced[p] != q || p < 0 && q >= 0 {
		return false
	}
	for _, i := range part.live {
		if live.parent[i] != p || live.end[i] != i+1 {
			return false
		}
	}
	for _, j := range part.next {
		if next.parent[j] != q || next.end[j] != j+1 {
			return false
		}
	}
	xs, ys := live.siblingsOf(p), next.siblingsOf(q)
	pairs := func(x, y int) bool {
		if r.forced[x] >= 0 || r.forcedBy[y] >= 0 {
			return r.forced[x] == y
		}
		return live.key[x] == next.key[y] || r.editable(x, y)
	}
	shift := len(ys) - len(xs)
	tail := 0
	for tail < min(len(xs), len(ys)) && pairs(xs[len(xs)-1-tail], ys[len(ys)-1-tail]) {
		tail++
	}
	from := len(xs) - tail
	for from < len(xs) && r.forced[xs[from]] < 0 {
		from++
	}
	if from == len(xs) || from == 0 {
		return false
	}
	nextFrom := from + shift
	// S2.
	for _, x := range xs[:from] {
		if y := r.forced[x]; y >= 0 && next.parent[y] == q && next.sibling[y] >= nextFrom {
			return false
		}
	}
	// S4, and the left-over blocks judged on the part's totals.
	type counts struct{ left, right int }
	surplus := map[int]counts{}
	for at, x := range xs {
		if r.forced[x] < 0 {
			c := surplus[live.key[x]]
			if at < from {
				c.left++
			} else {
				c.right++
			}
			surplus[live.key[x]] = c
		}
	}
	for at, y := range ys {
		if r.forcedBy[y] < 0 {
			c := surplus[next.key[y]]
			if at < nextFrom {
				c.left--
			} else {
				c.right--
			}
			surplus[next.key[y]] = c
		}
	}
	for _, c := range surplus {
		if c.left > 0 && c.right < 0 || c.left < 0 && c.right > 0 {
			return false
		}
	}
	// S4: R* keeps each content of R unchanged as often as the side with fewer free copies holds
	// it there.
	liveR, nextR, keptR := map[int]int{}, map[int]int{}, map[int]int{}
	edits := 0
	for at := from; at < len(xs); at++ {
		x, y := xs[at], ys[at+shift]
		if r.forced[x] >= 0 {
			continue
		}
		liveR[live.key[x]]++
		nextR[next.key[y]]++
		if live.key[x] == next.key[y] {
			keptR[live.key[x]]++
		} else {
			edits++
		}
	}
	for key, count := range liveR {
		if keptR[key] != min(count, nextR[key]) {
			return false
		}
	}
	if edits > 1 {
		return false
	}
	total := func(key int) int { c := surplus[key]; return c.left + c.right }
	overLive := func(x int) bool { return r.forced[x] < 0 && total(live.key[x]) > 0 }
	overNext := func(y int) bool { return r.forcedBy[y] < 0 && total(next.key[y]) < 0 }
	// S5: B's pins are at most the edits the left-over blocks of each kind allow, less R*'s.
	liveOver, nextOver := map[int]int{}, map[int]int{}
	kindOf := map[int]int{}
	for _, x := range xs {
		kindOf[live.key[x]] = live.kind[x]
	}
	for _, y := range ys {
		kindOf[next.key[y]] = next.kind[y]
	}
	for key := range surplus {
		if over := total(key); over > 0 {
			liveOver[kindOf[key]] += over
		} else {
			nextOver[kindOf[key]] -= over
		}
	}
	bound := 0
	for kind, count := range liveOver {
		bound += min(count, nextOver[kind])
	}
	work := 0
	charge := func(units int) bool {
		work += units
		return work <= share
	}
	defer func() { r.a.spend(min(work, share)) }()
	if edits == 0 {
		return r.decideSuffix(part, xs[from:], ys[nextFrom:], charge)
	}
	// B's pins, from the last left-over live block of the left back, each at the latest left-over
	// uploaded block before the cut and before the pin after it, each spending the left's surplus
	// of its content, so B keeps as many pairs unchanged as any reading; its run through them must
	// keep lambda of them, or B moves more than a best reading of the left.
	spentLive, spentNext := map[int]int{}, map[int]int{}
	var pins [][2]int
	lastY := nextFrom
	for at := from - 1; at >= 0 && len(pins) < bound-edits; at-- {
		x := xs[at]
		if key := live.key[x]; !overLive(x) || surplus[key].left <= spentLive[key] {
			continue
		}
		for to := lastY - 1; to >= 0; to-- {
			if !charge(1) {
				return false
			}
			y := ys[to]
			if key := next.key[y]; overNext(y) && -surplus[key].left > spentNext[key] && r.editable(x, y) {
				spentLive[live.key[x]]++
				spentNext[key]++
				pins = append(pins, [2]int{at, to})
				lastY = to
				break
			}
		}
	}
	slices.Reverse(pins)
	// S5's runs.
	nextAt := map[int][]int{}
	var nextOverAt []int
	for at, y := range ys[:nextFrom] {
		if r.forcedBy[y] < 0 {
			nextAt[next.key[y]] = append(nextAt[next.key[y]], at)
			if overNext(y) {
				nextOverAt = append(nextOverAt, at)
			}
		}
	}
	equal := func(x int, lo, hi int, visit func(int)) {
		if y := r.forced[x]; y >= 0 {
			if next.parent[y] == q && next.sibling[y] >= lo && next.sibling[y] < hi {
				visit(next.sibling[y])
			}
			return
		}
		places := nextAt[live.key[x]]
		for at := sortSearch(places, hi) - 1; at >= 0 && places[at] >= lo; at-- {
			visit(places[at])
		}
	}
	lambdaB := len(pins)
	liveLo, nextLo := 0, 0
	for _, pin := range append(pins, [2]int{from, nextFrom}) {
		length, ok := readingLCS(xs[liveLo:pin[0]], charge, func(x int, visit func(int)) { equal(x, nextLo, pin[1], visit) })
		if !ok {
			return false
		}
		lambdaB += length
		liveLo, nextLo = pin[0]+1, pin[1]+1
	}
	lambdaAny, ok := readingLCS(xs[:from], charge, func(x int, visit func(int)) {
		if !overLive(x) {
			equal(x, 0, nextFrom, visit)
			return
		}
		var places []int
		equal(x, 0, nextFrom, func(at int) { places = append(places, at) })
		for _, at := range nextOverAt {
			if next.key[ys[at]] != live.key[x] && r.editable(x, ys[at]) {
				places = append(places, at)
			}
		}
		slices.Sort(places)
		for at := len(places) - 1; at >= 0; at-- {
			visit(places[at])
		}
	})
	if !ok || lambdaB < lambdaAny {
		return false
	}
	lambda, ok := readingLCS(xs[:from], charge, func(x int, visit func(int)) { equal(x, 0, nextFrom, visit) })
	if !ok || lambdaB-len(pins) != lambda {
		return false
	}
	return r.decideSuffix(part, xs[from:], ys[nextFrom:], charge)
}

// decideSuffix records R*, R[i] at R'[i], as every best reading keeps it, fixing its free pairs
// as forced for the left's readings, each standing in where the loose readings of its run leave it
// (looseRun), and leaves part the free blocks of the left. It answers false, recording nothing,
// where the first run of R, which f opens where f is not unique in both trees, holds a free pair,
// or where charge refuses.
func (r *readings) decideSuffix(part *readingPart, xs, ys []int, charge func(int) bool) bool {
	live, next := r.live, r.next
	once := func(at int) bool {
		return len(r.liveOf[live.key[xs[at]]]) == 1 && len(r.nextOf[next.key[ys[at]]]) == 1 && r.forced[xs[at]] == ys[at]
	}
	for at := 0; at < len(xs) && !once(at); at++ {
		if r.forced[xs[at]] < 0 {
			return false
		}
	}
	pair := make(map[int]int, len(xs))
	for at, x := range xs {
		pair[x] = ys[at]
	}
	moved := map[int]bool{}
	var refused []int
	leaves := func(x2, y2, x, y int) bool { return true }
	runStart := 0
	for at := 0; at <= len(xs); at++ {
		if at < len(xs) && !once(at) {
			continue
		}
		if !r.looseRun(xs[runStart:at], ys[runStart:at], func(x int) int { return pair[x] }, leaves, nil, charge, moved, &refused) {
			return false
		}
		runStart = at + 1
	}
	for at, x := range xs {
		if y := ys[at]; r.forced[x] < 0 {
			r.forced[x], r.forcedBy[y] = y, x
			r.chosen[x], r.standing[x] = y, !moved[x]
		}
	}
	r.refused = append(r.refused, refused...)
	part.live = slices.DeleteFunc(part.live, func(i int) bool { return r.forced[i] >= 0 })
	part.next = slices.DeleteFunc(part.next, func(j int) bool { return r.forcedBy[j] >= 0 })
	return true
}

// readingLCS is the length of the longest common subsequence of xs and an uploaded list, where
// matches calls visit with the places in that list that each live block may pair with, from the
// last to the first (Hunt and Szymanski), each place charged one; ok is false where charge
// refuses one.
func readingLCS(xs []int, charge func(int) bool, matches func(x int, visit func(int))) (length int, ok bool) {
	var ends []int
	ok = true
	for _, x := range xs {
		if !ok || !charge(1) {
			return 0, false
		}
		matches(x, func(place int) {
			if ok = ok && charge(1); !ok {
				return
			}
			at := sortSearch(ends, place)
			if at == len(ends) {
				ends = append(ends, place)
			} else {
				ends[at] = place
			}
		})
	}
	return len(ends), ok
}

// sortSearch is the first index of sorted at which the value is at least value.
func sortSearch(sorted []int, value int) int {
	at, _ := slices.BinarySearch(sorted, value)
	return at
}
