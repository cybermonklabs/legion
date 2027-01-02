package pmdoc

import (
	"math"
	"slices"
)

func (r *readings) everyLCS(part *readingPart, left *int) [][2]int {
	parent, uploaded, flat := r.flatPart(part)
	if !flat || !r.sharesFreeKeys(part) {
		return nil
	}
	live, next := r.live.siblingsOf(parent), r.next.siblingsOf(uploaded)
	meter := readingMeter{left: *left, readingCounts: r.readingCounts}
	var walk readingWalk
	charge := func(width int) bool {
		var ok bool
		walk, ok = meter.chargeWalk(3, len(live)+1, width)
		return ok
	}
	every := lcsInEvery(len(live), len(next), func(x, y int) bool {
		walk.visit()
		return r.live.key[live[x]] == r.next.key[next[y]]
	}, charge)
	*left = meter.left
	var pairs [][2]int
	for _, pair := range every {
		i, j := live[pair[0]], next[pair[1]]
		if r.forced[i] < 0 && r.forcedBy[j] < 0 && r.scope[i] == part.id && r.nextScope[j] == part.id && r.same(i, j) {
			pairs = append(pairs, [2]int{i, j})
		}
	}
	return pairs
}

func (r *readings) flatPart(part *readingPart) (parent, uploaded int, flat bool) {
	if len(part.live) == 0 || len(part.next) == 0 {
		return 0, 0, false
	}
	parent, uploaded = r.live.parent[part.live[0]], r.next.parent[part.next[0]]
	if (parent < 0) != (uploaded < 0) || parent >= 0 && r.forced[parent] != uploaded {
		return 0, 0, false
	}
	for _, i := range part.live {
		if r.live.parent[i] != parent || !flatBlock(r.live.blocks[i]) {
			return 0, 0, false
		}
	}
	for _, j := range part.next {
		if r.next.parent[j] != uploaded || !flatBlock(r.next.blocks[j]) {
			return 0, 0, false
		}
	}
	return parent, uploaded, true
}

func flatBlock(block *Node) bool {
	switch block.Type {
	case "paragraph", "heading", "code_block":
		return true
	}
	return false
}

func (r *readings) sharesFreeKeys(part *readingPart) bool {
	keys := make(map[int]struct{}, len(part.live))
	for _, i := range part.live {
		keys[r.live.key[i]] = struct{}{}
	}
	for _, j := range part.next {
		if _, shared := keys[r.next.key[j]]; shared {
			return true
		}
	}
	return false
}

func (r *readings) standInEveryLCS(pairs [][2]int) {
	for _, pair := range pairs {
		i, j := pair[0], pair[1]
		switch {
		case !r.undecided[i] && r.chosen[i] == j:
			r.standing[i], r.withheld[i] = true, false
		case r.undecided[i] && r.chosen[i] < 0:
			r.standsAlone[i] = j
		}
	}
}

func lcsInEvery(n, m int, equal func(x, y int) bool, charge func(width int) bool) [][2]int {
	if n == 0 || m == 0 {
		return nil
	}
	d := max(n-m, m-n) + 2
	for {
		band := newLCSBand(n, m, d)
		if !charge(band.width) {
			return nil
		}
		total, checkpoints := band.forward(equal)
		if left := n + m - 2*int(total); left > d {
			d = left
			continue
		}
		return band.every(equal, total, checkpoints)
	}
}

const lcsNone = math.MinInt32 / 2

type lcsBand struct {
	n, m, low, high, width, step int
}

func newLCSBand(n, m, d int) lcsBand {
	low, high := (m-n-d)/2, (m-n+d)/2
	b := lcsBand{n: n, m: m, low: low, high: high}
	b.width = min(high-low+1, m+1)
	b.step = max(1, int(math.Sqrt(float64(n))))
	return b
}

func (b lcsBand) first(x int) int { return max(0, x+b.low) }

func (b lcsBand) last(x int) int { return min(b.m, x+b.high) }

func (b lcsBand) at(row []int32, x, y int) int32 {
	if y < b.first(x) || y > b.last(x) {
		return lcsNone
	}
	return row[y-b.first(x)]
}

func (b lcsBand) prefixes(from []int32, x int, to []int32, equal func(x, y int) bool) {
	for y := b.first(x + 1); y <= b.last(x+1); y++ {
		at := y - b.first(x+1)
		switch {
		case y == 0:
			to[at] = 0
		case equal(x, y-1):
			to[at] = b.at(from, x, y-1) + 1
		default:
			to[at] = max(b.at(from, x, y), b.at(to, x+1, y-1))
		}
	}
}

func (b lcsBand) forward(equal func(x, y int) bool) (int32, [][]int32) {
	checkpoints := make([][]int32, b.n/b.step+1)
	row, spare := make([]int32, b.width), make([]int32, b.width)
	for y := b.first(0); y <= b.last(0); y++ {
		row[y-b.first(0)] = 0
	}
	for x := range b.n + 1 {
		if x%b.step == 0 {
			checkpoints[x/b.step] = slices.Clone(row)
		}
		if x < b.n {
			b.prefixes(row, x, spare, equal)
			row, spare = spare, row
		}
	}
	return b.at(row, b.n, b.m), checkpoints
}

func (b lcsBand) every(equal func(x, y int) bool, total int32, checkpoints [][]int32) [][2]int {
	if total <= 0 {
		return nil
	}
	counts, found := make([]int32, total), make([][2]int, total)
	block := make([][]int32, b.step)
	for at := range block {
		block[at] = make([]int32, b.width)
	}
	after, before := make([]int32, b.width), make([]int32, b.width)
	for y := b.first(b.n); y <= b.last(b.n); y++ {
		after[y-b.first(b.n)] = 0
	}
	for chunk := (b.n - 1) / b.step; chunk >= 0; chunk-- {
		start := chunk * b.step
		copy(block[0], checkpoints[chunk])
		rows := min(b.step, b.n-start)
		for at := 1; at < rows; at++ {
			b.prefixes(block[at-1], start+at-1, block[at], equal)
		}
		for at := rows - 1; at >= 0; at-- {
			x, prefix := start+at, block[at]
			for y := b.last(x); y >= b.first(x); y-- {
				cell := y - b.first(x)
				switch {
				case y == b.m:
					before[cell] = 0
				case equal(x, y):
					suffix := b.at(after, x+1, y+1)
					before[cell] = suffix + 1
					if level := b.at(prefix, x, y); level+1+suffix == total {
						counts[level]++
						found[level] = [2]int{x, y}
					}
				default:
					before[cell] = max(b.at(after, x+1, y), b.at(before, x, y+1))
				}
			}
			after, before = before, after
		}
	}
	var every [][2]int
	for level, count := range counts {
		if count == 1 {
			every = append(every, found[level])
		}
	}
	return every
}
