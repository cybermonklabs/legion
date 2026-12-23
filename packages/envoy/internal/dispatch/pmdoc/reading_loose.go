package pmdoc

// The loose pass read from the runs. Where the strict readings of a part keep every pair in
// order (sorted), or keep a suffix in order (cut), the loose readings are those that keep the same
// blocks unchanged and edited in place but let an edit pair cross any other pair of its run at no
// cost, moves counting among the unchanged pairs alone. A run is a parent's children between two
// unique blocks that every strict reading keeps in place; the forced pairs inside it, which every
// reading keeps, are kept in order by every strict reading here, so every loose one keeps them in
// its run of unchanged pairs too, and they cut the run into gaps. Free edits leave the unchanged
// pairs of a gap free to be any longest common subsequence of its free blocks by content, since
// how many edits a run holds is, per type, the smaller of its live and uploaded blocks left over,
// whichever copies those are; and any such subsequence extends to a loose best reading. So:
//
//   - an unchanged pair keeps its stand-in where it is in every longest common subsequence of its
//     gap: every one uses its live block, and with that one uploaded block alone (essential);
//   - an edit pair keeps its stand-in where neither of its blocks is in any of them, and no other
//     free block of its run, left over by one of them, could be edited with either of its blocks
//     keeping as much below it, which for two containers is the value of their children's
//     alignment (rival).
//     Else it loses it. Where that other block is never in fact edited with it, this takes away a
//     stand-in the edited readings keep, so each such edit is recorded (refused); a changed block
//     keeps no id, so its comment alone is lost.
//   - where every longest common subsequence of each gap of the run leaves the same free blocks
//     over, the readings with the free order match exactly those blocks, in any order, so an edit
//     pair of two containers keeps its stand-in where every best assignment of them holds it
//     (assign), which refuses no stand-in a best reading keeps, and records none.
//
// A run where no strict reading edits a block in place has no loose reading but its strict ones:
// with no block left over on both sides of a type, no pair is free to cross. A block whose strict
// readings disagree may be edited in one of them, so its run is read.

// looseRun records in moved each free live block of one run, xs live and ys uploaded in order,
// whose stand-in the loose readings take away, pair giving the uploaded block the strict readings
// keep each at (-1 for none, -2 where they disagree), and records in refused each live block of an
// edit it takes it from for another candidate. rival reports whether the edit pair x2, y2, which shares a block with
// the edit pair x, y, could keep as much below it, which only a pair of containers could not, and
// assign, where it is not nil, whether some best assignment of the run's left-over blocks, rows
// live and columns uploaded besides x and y, does not hold the edit pair x, y of two containers.
// Each table cell is charged one; false is where charge refuses.
func (r *readings) looseRun(xs, ys []int, pair func(x int) int, rival func(x2, y2, x, y int) bool, assign func(x, y int, rows, columns []int) bool, charge func(int) bool, moved map[int]bool, refused *[]int) bool {
	live, next := r.live, r.next
	edited := false
	for _, x := range xs {
		if y := pair(x); y == -2 || y >= 0 && r.forced[x] < 0 && live.key[x] != next.key[y] {
			edited = true
		}
	}
	if !edited {
		return true
	}
	everyX, someX, everyY, someY := map[int]bool{}, map[int]bool{}, map[int]bool{}, map[int]bool{}
	essential := map[int]int{}
	gap := func(gx, gy []int) bool {
		n, m := len(gx), len(gy)
		if !charge(2 * (n + 1) * (m + 1)) {
			return false
		}
		width := m + 1
		forward, backward := make([]int, (n+1)*width), make([]int, (n+1)*width)
		for i := 1; i <= n; i++ {
			for j := 1; j <= m; j++ {
				if live.key[gx[i-1]] == next.key[gy[j-1]] {
					forward[i*width+j] = forward[(i-1)*width+j-1] + 1
				} else {
					forward[i*width+j] = max(forward[(i-1)*width+j], forward[i*width+j-1])
				}
			}
		}
		for i := n - 1; i >= 0; i-- {
			for j := m - 1; j >= 0; j-- {
				if live.key[gx[i]] == next.key[gy[j]] {
					backward[i*width+j] = backward[(i+1)*width+j+1] + 1
				} else {
					backward[i*width+j] = max(backward[(i+1)*width+j], backward[i*width+j+1])
				}
			}
		}
		longest := forward[n*width+m]
		on := func(i, j int) bool {
			return live.key[gx[i]] == next.key[gy[j]] && forward[i*width+j]+1+backward[(i+1)*width+j+1] == longest
		}
		for i, x := range gx {
			without := 0
			for j := 0; j <= m; j++ {
				without = max(without, forward[i*width+j]+backward[(i+1)*width+j])
			}
			partners, partner := 0, -1
			for j := range gy {
				if on(i, j) {
					partners, partner = partners+1, gy[j]
				}
			}
			everyX[x], someX[x] = without < longest, partners > 0
			if without < longest && partners == 1 {
				essential[x] = partner
			}
		}
		for j, y := range gy {
			without := 0
			for i := 0; i <= n; i++ {
				without = max(without, forward[i*width+j]+backward[i*width+j+1])
			}
			everyY[y] = without < longest
			for i := range gx {
				if on(i, j) {
					someY[y] = true
					break
				}
			}
		}
		return true
	}
	var gx, gy []int
	at := 0
	for _, x := range xs {
		y := r.forced[x]
		if y < 0 {
			gx = append(gx, x)
			continue
		}
		for ; at < len(ys) && ys[at] != y; at++ {
			if r.forcedBy[ys[at]] < 0 {
				gy = append(gy, ys[at])
			}
		}
		at++
		if !gap(gx, gy) {
			return false
		}
		gx, gy = nil, nil
	}
	for ; at < len(ys); at++ {
		if r.forcedBy[ys[at]] < 0 {
			gy = append(gy, ys[at])
		}
	}
	if !gap(gx, gy) {
		return false
	}
	varying := false
	for _, x := range xs {
		varying = varying || r.forced[x] < 0 && someX[x] && !everyX[x]
	}
	for _, y := range ys {
		varying = varying || r.forcedBy[y] < 0 && someY[y] && !everyY[y]
	}
	// other reports whether a rival takes the stand-in of the edit pair x, y, and exact whether
	// the best assignments decided it.
	other := func(x, y int) (rivalled, exact bool) {
		var rows, columns []int
		for _, x2 := range xs {
			if x2 != x && r.forced[x2] < 0 && !everyX[x2] {
				rows = append(rows, x2)
			}
		}
		for _, y2 := range ys {
			if y2 != y && r.forcedBy[y2] < 0 && !everyY[y2] {
				columns = append(columns, y2)
			}
		}
		if assign != nil && !varying && (len(live.children[x]) > 0 || len(next.children[y]) > 0) {
			return assign(x, y, rows, columns), true
		}
		for _, x2 := range rows {
			if r.editable(x2, y) && rival(x2, y, x, y) {
				return true, false
			}
		}
		for _, y2 := range columns {
			if r.editable(x, y2) && rival(x, y2, x, y) {
				return true, false
			}
		}
		return false, false
	}
	for _, x := range xs {
		y := pair(x)
		if y < 0 || r.forced[x] >= 0 {
			continue
		}
		switch {
		case live.key[x] == next.key[y]:
			if partner, ok := essential[x]; !ok || partner != y {
				r.moveBelow(x, moved)
			}
		case someX[x] || someY[y]:
			r.moveBelow(x, moved)
		default:
			if rivalled, exact := other(x, y); rivalled {
				if !exact {
					*refused = append(*refused, x)
				}
				r.moveBelow(x, moved)
			}
		}
	}
	return true
}

// moveBelow records live block x and every block below it as moved: a container another reading
// keeps elsewhere takes its children with it.
func (r *readings) moveBelow(x int, moved map[int]bool) {
	for i := x; i < r.live.end[x]; i++ {
		moved[i] = true
	}
}

// runsOf splits a place whose forced pairs stand in order, xs live and ys uploaded, into its runs:
// the children between two forced pairs whose content is unique in both trees.
func (r *readings) runsOf(xs, ys []int) [][2][]int {
	var runs [][2][]int
	var rx, ry []int
	at := 0
	for _, x := range xs {
		y := r.forced[x]
		if y < 0 || len(r.liveOf[r.live.key[x]]) != 1 || len(r.nextOf[r.live.key[x]]) != 1 {
			rx = append(rx, x)
			continue
		}
		for ; at < len(ys) && ys[at] != y; at++ {
			ry = append(ry, ys[at])
		}
		at++
		runs = append(runs, [2][]int{rx, ry})
		rx, ry = nil, nil
	}
	return append(runs, [2][]int{rx, append(ry, ys[at:]...)})
}

// loose answers the free live blocks of places whose stand-ins the loose readings take away, with
// the live blocks of the edits it took them from for another candidate, and false where a place whose forced
// pairs stand out of order (stretch) edits a block in place, or where the share runs out.
func (a *readingAlign) loose(places [][2][]int) (map[int]bool, []int, bool) {
	r := a.r
	moved := map[int]bool{}
	var refused []int
	pair := func(x int) int {
		if found := a.partners[x]; len(found) == 1 {
			return found[0]
		}
		return -2
	}
	var visit func(xs, ys []int) bool
	visit = func(xs, ys []int) bool {
		if !a.ordered(xs, ys) {
			for _, x := range xs {
				for _, y := range a.partners[x] {
					if y >= 0 && r.live.key[x] != r.next.key[y] {
						return false
					}
				}
			}
			return true
		}
		for _, run := range r.runsOf(xs, ys) {
			if !r.looseRun(run[0], run[1], pair, a.orderedRival, a.assigned, a.charge, moved, &refused) {
				return false
			}
		}
		for _, x := range xs {
			y := pair(x)
			if y >= 0 && !moved[x] && r.forced[x] < 0 && r.live.key[x] != r.next.key[y] && len(r.live.children[x]) > 0 {
				if !visit(r.live.children[x], r.next.children[y]) {
					return false
				}
			}
		}
		return true
	}
	for _, place := range places {
		if !visit(place[0], place[1]) {
			return nil, nil, false
		}
	}
	return moved, refused, true
}

// rival reports whether the edit pair x2, y2 could keep as much below it as x, y does, where both
// are containers: none where a forced child of either pairs elsewhere, and else the most its
// descendants could keep (reach) against what x's and y's children keep in order (inOrder). Where
// the share runs out, it answers true, so the stand-in of x is taken away.
func (a *readingAlign) rival(x2, y2, x, y int) bool {
	r := a.r
	if len(r.live.children[x]) == 0 && len(r.next.children[y]) == 0 {
		return true
	}
	if !a.childrenPairWithin(x2, y2) {
		return false
	}
	own, ok := a.inOrder(r.live.children[x], r.next.children[y])
	if !ok {
		return true
	}
	reach, ok := a.reach(x2, y2)
	return !ok || reach >= own
}

// assigned is looseRun's assign for a part whose strict readings keep every pair in order
// (sorted): whether some best assignment of x and rows to y and columns, each pair that may be an
// edit in place worth its edit with what the readings with the free order keep below it
// (editedValue), does not hold x at y. Where that value is a bound, x at y takes what its children
// keep in order, which those readings keep at least, and every other pair the bound, so a reading
// that ties x at y elsewhere is never missed. It answers true where the share runs out.
func (a *readingAlign) assigned(x, y int, rows, columns []int) bool {
	r := a.r
	rows, columns = append([]int{x}, rows...), append([]int{y}, columns...)
	size := len(rows) + len(columns)
	if !a.charge(size * size * size) {
		return true
	}
	var edges []readingLink
	for i, u := range rows {
		for j, v := range columns {
			if !r.editable(u, v) {
				continue
			}
			below, exact, ok := a.editedValue(u, v)
			if ok && !exact && i == 0 && j == 0 {
				below, ok = a.inOrder(r.live.children[u], r.next.children[v])
			}
			if !ok {
				return true
			}
			edges = append(edges, readingLink{i: i, j: j, weight: 1 + below})
		}
	}
	_, partners := readingBestAssignments(len(rows), len(columns), edges)
	return len(partners[0]) != 1 || partners[0][0] != 0
}

// orderedRival is rival for a part whose strict readings keep every pair in order (sorted): its
// readings with the free order reach as many edits, which is the most its counts allow, so they
// move nothing either, and the edit pair x2, y2 keeps below it what an alignment in order of their
// children keeps, which reach, read in no order, can pass.
func (a *readingAlign) orderedRival(x2, y2, x, y int) bool {
	r := a.r
	if len(r.live.children[x]) == 0 && len(r.next.children[y]) == 0 {
		return true
	}
	if !a.childrenPairWithin(x2, y2) {
		return false
	}
	own, ok := a.inOrder(r.live.children[x], r.next.children[y])
	if !ok {
		return true
	}
	other, ok := a.inOrder(r.live.children[x2], r.next.children[y2])
	return !ok || other >= own
}

// inOrder is the most an alignment in order of the children xs and ys keeps: a pair of one
// content keeps its whole subtree unchanged, and a pair that may be an edit in place keeps one
// edit and the alignment of its own children. Each cell is charged one.
func (a *readingAlign) inOrder(xs, ys []int) (readingValue, bool) {
	r := a.r
	width := len(ys) + 1
	if !a.charge((len(xs) + 1) * width) {
		return 0, false
	}
	best := make([]readingValue, (len(xs)+1)*width)
	for i := 1; i <= len(xs); i++ {
		for j := 1; j <= len(ys); j++ {
			x, y := xs[i-1], ys[j-1]
			value := max(best[(i-1)*width+j], best[i*width+j-1])
			switch {
			case r.live.key[x] == r.next.key[y]:
				value = max(value, best[(i-1)*width+j-1]+readingValue(r.live.end[x]-x)*a.weight)
			case r.editable(x, y):
				below, ok := a.inOrder(r.live.children[x], r.next.children[y])
				if !ok {
					return 0, false
				}
				value = max(value, best[(i-1)*width+j-1]+1+below)
			}
			best[i*width+j] = value
		}
	}
	return best[len(xs)*width+len(ys)], true
}

// editedBound bounds what keeping live x at uploaded y as an edit in place keeps below them in the
// readings with the free order, by the smaller of two bounds: the longest run in order of their
// children's unchanged pairs, each worth its subtree, with the best assignment of their children's
// pairs that may be an edit in place, each worth one and its own bound below it; and the best
// assignment of all those pairs at once, in any order. Each cell is charged one, and each
// assignment the cube of its blocks.
func (a *readingAlign) editedBound(x, y int) (readingValue, bool) {
	r := a.r
	xs, ys := r.live.children[x], r.next.children[y]
	width := len(ys) + 1
	if !a.charge((len(xs) + 1) * width) {
		return 0, false
	}
	best := make([]readingValue, (len(xs)+1)*width)
	var edits, pairs []readingLink
	for i := 1; i <= len(xs); i++ {
		for j := 1; j <= len(ys); j++ {
			u, v := xs[i-1], ys[j-1]
			value := max(best[(i-1)*width+j], best[i*width+j-1])
			switch {
			case r.live.key[u] == r.next.key[v]:
				value = max(value, best[(i-1)*width+j-1]+readingValue(r.live.end[u]-u)*a.weight)
				pairs = append(pairs, readingLink{i: i - 1, j: j - 1, weight: readingValue(r.live.end[u]-u) * a.weight})
			case r.editable(u, v):
				below, ok := a.editedBound(u, v)
				if !ok {
					return 0, false
				}
				edits = append(edits, readingLink{i: i - 1, j: j - 1, weight: 1 + below})
				pairs = append(pairs, edits[len(edits)-1])
			}
			best[i*width+j] = value
		}
	}
	kept := best[len(xs)*width+len(ys)]
	if len(edits) == 0 {
		return kept, true
	}
	size := len(xs) + len(ys)
	if !a.charge(2 * size * size * size) {
		return 0, false
	}
	edited, _ := readingBestAssignments(len(xs), len(ys), edits)
	whole, _ := readingBestAssignments(len(xs), len(ys), pairs)
	return min(kept+edited, whole), true
}

// editedValue is what keeping live x at uploaded y as an edit in place keeps below them in the
// readings with the free order, where an edit crosses the unchanged pairs of its run at no cost:
// a longest run in order of their children's unchanged pairs, each worth its subtree, and among
// the runs that long, the most the children it leaves can keep as edits in place, in any order,
// each worth one and its own value below it. Where more of those runs tie than readingEditedRuns,
// here or below, it answers the bound editedBound, which no reading passes, and exact false. Each
// cell is charged one, and each assignment the cube of its blocks.
func (a *readingAlign) editedValue(x, y int) (value readingValue, exact, ok bool) {
	r := a.r
	xs, ys := r.live.children[x], r.next.children[y]
	if len(xs) == 0 || len(ys) == 0 {
		return 0, true, true
	}
	width := len(ys) + 1
	if !a.charge((len(xs) + 1) * width) {
		return 0, false, false
	}
	// longest[i][j] is the longest run of unchanged pairs of xs[i:] and ys[j:], by subtree.
	longest := make([]readingValue, (len(xs)+1)*width)
	same := func(i, j int) bool { return r.live.key[xs[i]] == r.next.key[ys[j]] }
	worth := func(i int) readingValue { return readingValue(r.live.end[xs[i]]-xs[i]) * a.weight }
	for i := len(xs) - 1; i >= 0; i-- {
		for j := len(ys) - 1; j >= 0; j-- {
			value := max(longest[(i+1)*width+j], longest[i*width+j+1])
			if same(i, j) {
				value = max(value, longest[(i+1)*width+j+1]+worth(i))
			}
			longest[i*width+j] = value
		}
	}
	type edge struct {
		i, j  int
		value readingValue
	}
	var edits []edge
	exact = true
	for i, u := range xs {
		for j, v := range ys {
			if !same(i, j) && r.editable(u, v) {
				below, belowExact, ok := a.editedValue(u, v)
				if !ok {
					return 0, false, false
				}
				exact = exact && belowExact
				edits = append(edits, edge{i: i, j: j, value: 1 + below})
			}
		}
	}
	kept := longest[0]
	if len(edits) == 0 {
		return kept, exact, true
	}
	usedX, usedY := make([]bool, len(xs)), make([]bool, len(ys))
	best, runs := readingValue(-1), 0
	size := len(xs) + len(ys)
	// walk reads each longest run once, by the first pair it holds from i and j on.
	var walk func(i, j int) bool
	walk = func(i, j int) bool {
		here := readingValue(0)
		if i < len(xs) && j < len(ys) {
			here = longest[i*width+j]
		}
		if here == 0 {
			if runs++; runs > readingEditedRuns || !a.charge(size*size*size) {
				return false
			}
			var links []readingLink
			for _, e := range edits {
				if !usedX[e.i] && !usedY[e.j] {
					links = append(links, readingLink{i: e.i, j: e.j, weight: e.value})
				}
			}
			edited, _ := readingBestAssignments(len(xs), len(ys), links)
			best = max(best, edited)
			return true
		}
		if !a.charge((len(xs) - i) * (len(ys) - j)) {
			return false
		}
		for at := i; at < len(xs); at++ {
			for to := j; to < len(ys); to++ {
				if !same(at, to) || longest[(at+1)*width+to+1]+worth(at) != here {
					continue
				}
				usedX[at], usedY[to] = true, true
				ok := walk(at+1, to+1)
				usedX[at], usedY[to] = false, false
				if !ok {
					return false
				}
			}
		}
		return true
	}
	if !walk(0, 0) {
		if a.spent {
			return 0, false, false
		}
		bound, ok := a.editedBound(x, y)
		return bound, false, ok
	}
	return kept + best, exact, true
}

// readingEditedRuns is the most tied longest runs editedValue reads before it answers a bound.
const readingEditedRuns = 64

// reach bounds what keeping live x at uploaded y keeps below them: each content their descendants
// both hold, as many times as the side with fewer holds it, kept unchanged, and the rest of the
// side with fewer edited in place. Each descendant read is charged one.
func (a *readingAlign) reach(x, y int) (readingValue, bool) {
	r := a.r
	liveBelow, nextBelow := r.live.end[x]-x-1, r.next.end[y]-y-1
	if !a.charge(liveBelow + nextBelow) {
		return 0, false
	}
	counts := map[int]int{}
	for i := x + 1; i < r.live.end[x]; i++ {
		counts[r.live.key[i]]++
	}
	unchanged := 0
	for j := y + 1; j < r.next.end[y]; j++ {
		if key := r.next.key[j]; counts[key] > 0 {
			counts[key]--
			unchanged++
		}
	}
	return readingValue(unchanged)*a.weight + readingValue(min(liveBelow, nextBelow)-unchanged), true
}
