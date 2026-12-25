package pmdoc

import "slices"

func (r *readings) carryFallback() {
	if !slices.Contains(r.undecided, true) {
		return
	}
	live, next, pairs := r.live, r.next, r.a.pairs
	liveAt, nextAt := make(map[*Node]int, len(live.blocks)), make(map[*Node]int, len(next.blocks))
	for i, block := range live.blocks {
		liveAt[block] = i
	}
	for j, block := range next.blocks {
		nextAt[block] = j
	}
	held := make([]bool, len(next.blocks))
	for _, pair := range pairs {
		held[nextAt[pair.next]] = true
		if pair.carry != nil {
			held[nextAt[pair.carry]] = true
		}
	}
	places := [][2]*Node{{live.root, next.root}}
	for _, block := range live.blocks {
		if pair, paired := pairs[block]; paired && len(block.Children) > 0 {
			places = append(places, [2]*Node{block, pair.next})
		}
	}
	carrier := make(map[int]int)
	pass := func(block, uploaded *Node) {
		x, xok := liveAt[block]
		y, yok := nextAt[uploaded]
		if !xok || !yok || !r.undecided[x] || held[y] || pairs[block].carry != nil || !r.carries(x, y) {
			return
		}
		pairs[block] = alignedPair{next: uploaded, carry: uploaded}
		held[y], carrier[y] = true, x
	}
	same := func(uploaded, block *Node) bool {
		return equalNode(uploaded, block, func(uploaded, block *Node) bool {
			typ, typed := typedBlock(uploaded.Type)
			if !typed {
				return attrsEqualButBlockID(uploaded.Attrs, block.Attrs)
			}
			return attrsEqualButServerState(uploaded.Attrs, block.Attrs, typ.Attributes, uploaded.ID() == "")
		})
	}
	equal := func(uploaded, block normalizedChild) bool {
		if uploaded.isText() || block.isText() {
			return uploaded.isText() && block.isText() && slices.EqualFunc(uploaded.text, block.text, same)
		}
		return same(uploaded.element, block.element)
	}
	ends := func(n, m int, equal func(x, y int) bool) (left, right int) {
		limit := min(n, m)
		for left < limit && equal(left, left) {
			left++
		}
		for left+right < limit && equal(n-right-1, m-right-1) {
			right++
		}
		return left, right
	}
	common := func(xs, ys []normalizedChild) (left, right int) {
		return ends(len(xs), len(ys), func(x, y int) bool { return equal(ys[y], xs[x]) })
	}
	kind := func(x, y normalizedChild) bool {
		if x.isText() || y.isText() {
			return x.isText() && y.isText()
		}
		return x.element.Type == y.element.Type
	}
	factor := func(block, uploaded *Node) int {
		var liveBuffer, nextBuffer [8]normalizedChild
		xs := appendPNodeContent(liveBuffer[:0], block.Children)
		ys := appendPNodeContent(nextBuffer[:0], uploaded.Children)
		left, right := common(xs, ys)
		return left + right
	}
	var whole func(block, uploaded *Node)
	whole = func(block, uploaded *Node) {
		pass(block, uploaded)
		for at, child := range block.Children {
			whole(child, uploaded.Children[at])
		}
	}
	var read func(block, uploaded *Node)
	keep := func(block, uploaded *Node) {
		if same(uploaded, block) {
			whole(block, uploaded)
			return
		}
		if IsTypedBlock(uploaded.Type) {
			if id, named := storedBlockID(uploaded); !named || id != block.ID() {
				return
			}
		} else if isUntypedContainer(uploaded.Type) {
			pass(block, uploaded)
		}
		read(block, uploaded)
	}
	read = func(block, uploaded *Node) {
		var liveBuffer, nextBuffer [8]normalizedChild
		xs := appendPNodeContent(liveBuffer[:0], block.Children)
		ys := appendPNodeContent(nextBuffer[:0], uploaded.Children)
		left, right := common(xs, ys)
		for k := range left {
			if !xs[k].isText() {
				whole(xs[k].element, ys[k].element)
			}
		}
		for k := 1; k <= right; k++ {
			x, y := xs[len(xs)-k], ys[len(ys)-k]
			if !x.isText() {
				whole(x.element, y.element)
			}
		}
		leftAt, rightAt := -1, -1
		var leftFactor, rightFactor int
		for len(xs)-left-right > 0 && len(ys)-left-right > 0 {
			lx, ly := xs[left], ys[left]
			rx, ry := xs[len(xs)-right-1], ys[len(ys)-right-1]
			if lx.isText() && ly.isText() {
				left++
				continue
			}
			leftMatches := !lx.isText() && kind(lx, ly)
			rightMatches := !rx.isText() && kind(rx, ry)
			if leftMatches && rightMatches {
				if leftAt != left {
					leftFactor, leftAt = factor(lx.element, ly.element), left
				}
				if rightAt != right {
					rightFactor, rightAt = factor(rx.element, ry.element), right
				}
				if leftFactor < rightFactor {
					leftMatches = false
				} else {
					rightMatches = false
				}
			}
			switch {
			case leftMatches:
				keep(lx.element, ly.element)
				left++
			case rightMatches:
				keep(rx.element, ry.element)
				right++
			default:
				run := 1
				for left+run < len(xs)-right && left+run < len(ys)-right && !kind(xs[left+run], ys[left+run]) {
					run++
				}
				left += run
			}
		}
	}
	for _, place := range places {
		read(place[0], place[1])
	}
	gap := make(map[int]int)
	run := func(x, y int) {
		block, uploaded := live.blocks[x], next.blocks[y]
		whole(block, uploaded)
		if len(live.children[x]) == 0 && len(next.children[y]) == 0 && live.class[x] == next.class[y] {
			gap[x] = y
		}
	}
	forcedBefore := make([]int, len(next.blocks))
	for q := -1; q < len(next.blocks); q++ {
		count := 0
		for _, y := range next.siblingsOf(q) {
			forcedBefore[y] = count
			if r.forcedBy[y] >= 0 {
				count++
			}
		}
	}
	for p := -1; p < len(live.blocks); p++ {
		siblings, from := live.siblingsOf(p), -1
		for at, x := range siblings {
			y := r.forced[x]
			if y < 0 {
				continue
			}
			before := from
			from = at
			if before < 0 {
				continue
			}
			first := r.forced[siblings[before]]
			if next.parent[first] != next.parent[y] || next.sibling[first] >= next.sibling[y] || forcedBefore[y] != forcedBefore[first]+1 {
				continue
			}
			uploaded := next.siblingsOf(next.parent[y])
			xs, ys := siblings[before+1:at], uploaded[next.sibling[first]+1:next.sibling[y]]
			left, right := ends(len(xs), len(ys), func(x, y int) bool { return same(next.blocks[ys[y]], live.blocks[xs[x]]) })
			for k := range left {
				run(xs[k], ys[k])
			}
			for k := 1; k <= right; k++ {
				run(xs[len(xs)-k], ys[len(ys)-k])
			}
		}
	}
	r.growGapCarries(gap, carrier, held)
}

func (r *readings) growGapCarries(gap, carrier map[int]int, held []bool) {
	live, next, pairs := r.live, r.next, r.a.pairs
	var path [][2]int
	for x := range live.blocks {
		if _, paired := gap[x]; !paired || !r.undecided[x] || pairs[live.blocks[x]].carry != nil {
			continue
		}
		path = path[:0]
		for v := x; len(path) <= len(gap); {
			y, paired := gap[v]
			if carry := pairs[live.blocks[v]].carry; !paired || carry != nil && carry == next.blocks[y] || !r.carries(v, y) {
				break
			}
			path = append(path, [2]int{v, y})
			if !held[y] {
				held[y] = true
				for _, step := range path {
					uploaded := next.blocks[step[1]]
					pairs[live.blocks[step[0]]] = alignedPair{next: uploaded, carry: uploaded}
					carrier[step[1]] = step[0]
				}
				break
			}
			w, movable := carrier[y]
			if !movable {
				break
			}
			v = w
		}
	}
}
