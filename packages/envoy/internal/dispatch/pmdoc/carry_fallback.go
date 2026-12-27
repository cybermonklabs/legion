package pmdoc

import "slices"

type fallbackCarry struct {
	r              *readings
	liveAt, nextAt map[*Node]int
	held           []bool
	named          map[string]int
	carrier, gap   map[int]int
}

func (r *readings) carryFallback() {
	if !slices.Contains(r.undecided, true) {
		return
	}
	live, next := r.live, r.next
	f := &fallbackCarry{
		r: r, liveAt: make(map[*Node]int, len(live.blocks)), nextAt: make(map[*Node]int, len(next.blocks)),
		held: make([]bool, len(next.blocks)), named: blockIDCounts(next.root), carrier: map[int]int{}, gap: map[int]int{},
	}
	for i, block := range live.blocks {
		f.liveAt[block] = i
	}
	for j, block := range next.blocks {
		f.nextAt[block] = j
	}
	pairs := r.a.pairs
	for _, pair := range pairs {
		f.held[f.nextAt[pair.next]] = true
		if pair.carry != nil {
			f.held[f.nextAt[pair.carry]] = true
		}
	}
	places := [][2]*Node{{live.root, next.root}}
	for _, block := range live.blocks {
		if pair, paired := pairs[block]; paired && len(block.Children) > 0 {
			places = append(places, [2]*Node{block, pair.next})
		}
	}
	for _, place := range places {
		f.read(place[0], place[1])
	}
	f.runs()
	f.grow()
}

func unchangedNode(next, live *Node) bool {
	return equalNode(next, live, unchangedAttrs)
}

func unchangedAttrs(next, live *Node) bool {
	typ, typed := typedBlock(next.Type)
	if !typed {
		return attrsEqualButBlockID(next.Attrs, live.Attrs)
	}
	return attrsEqualButServerState(next.Attrs, live.Attrs, typ.Attributes, next.ID() == "")
}

func (f *fallbackCarry) canCarryID(x, y int) bool {
	if _, holds := storedBlockID(f.r.next.blocks[y]); holds {
		return false
	}
	id, storable := storedBlockID(f.r.live.blocks[x])
	return storable && f.named[id] == 0
}

func (f *fallbackCarry) pass(block, uploaded *Node) {
	r := f.r
	x, xok := f.liveAt[block]
	y, yok := f.nextAt[uploaded]
	if !xok || !yok || !r.undecided[x] || f.held[y] || r.a.pairs[block].carry != nil || !r.carries(x, y) || !f.canCarryID(x, y) {
		return
	}
	r.a.pairs[block] = alignedPair{next: uploaded, carry: uploaded}
	f.held[y], f.carrier[y] = true, x
}

func (f *fallbackCarry) equal(uploaded, block normalizedChild) bool {
	if uploaded.isText() || block.isText() {
		return uploaded.isText() && block.isText() && slices.EqualFunc(uploaded.text, block.text, unchangedNode)
	}
	return unchangedNode(uploaded.element, block.element)
}

func fallbackEnds(n, m int, equal func(x, y int) bool) (left, right int) {
	limit := min(n, m)
	for left < limit && equal(left, left) {
		left++
	}
	for left+right < limit && equal(n-right-1, m-right-1) {
		right++
	}
	return left, right
}

func (f *fallbackCarry) common(xs, ys []normalizedChild) (left, right int) {
	return fallbackEnds(len(xs), len(ys), func(x, y int) bool { return f.equal(ys[y], xs[x]) })
}

func fallbackKind(x, y normalizedChild) bool {
	if x.isText() || y.isText() {
		return x.isText() && y.isText()
	}
	return x.element.Type == y.element.Type
}

func (f *fallbackCarry) factor(block, uploaded *Node) int {
	var liveBuffer, nextBuffer [8]normalizedChild
	xs := appendPNodeContent(liveBuffer[:0], block.Children)
	ys := appendPNodeContent(nextBuffer[:0], uploaded.Children)
	left, right := f.common(xs, ys)
	return left + right
}

func (f *fallbackCarry) whole(block, uploaded *Node) {
	f.pass(block, uploaded)
	for at, child := range block.Children {
		f.whole(child, uploaded.Children[at])
	}
}

func (f *fallbackCarry) keep(block, uploaded *Node) {
	if unchangedNode(uploaded, block) {
		f.whole(block, uploaded)
		return
	}
	if IsTypedBlock(uploaded.Type) {
		if id, named := storedBlockID(uploaded); !named || id != block.ID() {
			return
		}
	} else if isUntypedContainer(uploaded.Type) {
		f.pass(block, uploaded)
	}
	f.read(block, uploaded)
}

func (f *fallbackCarry) read(block, uploaded *Node) {
	var liveBuffer, nextBuffer [8]normalizedChild
	xs := appendPNodeContent(liveBuffer[:0], block.Children)
	ys := appendPNodeContent(nextBuffer[:0], uploaded.Children)
	left, right := f.common(xs, ys)
	for k := range left {
		if !xs[k].isText() {
			f.whole(xs[k].element, ys[k].element)
		}
	}
	for k := 1; k <= right; k++ {
		x, y := xs[len(xs)-k], ys[len(ys)-k]
		if !x.isText() {
			f.whole(x.element, y.element)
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
		leftMatches := !lx.isText() && fallbackKind(lx, ly)
		rightMatches := !rx.isText() && fallbackKind(rx, ry)
		if leftMatches && rightMatches {
			if leftAt != left {
				leftFactor, leftAt = f.factor(lx.element, ly.element), left
			}
			if rightAt != right {
				rightFactor, rightAt = f.factor(rx.element, ry.element), right
			}
			if leftFactor < rightFactor {
				leftMatches = false
			} else {
				rightMatches = false
			}
		}
		switch {
		case leftMatches:
			f.keep(lx.element, ly.element)
			left++
		case rightMatches:
			f.keep(rx.element, ry.element)
			right++
		default:
			run := 1
			for left+run < len(xs)-right && left+run < len(ys)-right && !fallbackKind(xs[left+run], ys[left+run]) {
				run++
			}
			left += run
		}
	}
}

func (f *fallbackCarry) run(x, y int) {
	r := f.r
	f.whole(r.live.blocks[x], r.next.blocks[y])
	if len(r.live.children[x]) == 0 && len(r.next.children[y]) == 0 && r.live.class[x] == r.next.class[y] {
		f.gap[x] = y
	}
}

func (f *fallbackCarry) runs() {
	r := f.r
	live, next := r.live, r.next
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
			left, right := fallbackEnds(len(xs), len(ys), func(x, y int) bool { return unchangedNode(next.blocks[ys[y]], live.blocks[xs[x]]) })
			for k := range left {
				f.run(xs[k], ys[k])
			}
			for k := 1; k <= right; k++ {
				f.run(xs[len(xs)-k], ys[len(ys)-k])
			}
		}
	}
}

func (f *fallbackCarry) grow() {
	r := f.r
	live, next, pairs := r.live, r.next, r.a.pairs
	var path [][2]int
	for x := range live.blocks {
		if _, paired := f.gap[x]; !paired || !r.undecided[x] || pairs[live.blocks[x]].carry != nil {
			continue
		}
		path = path[:0]
		for v := x; len(path) <= len(f.gap); {
			y, paired := f.gap[v]
			if carry := pairs[live.blocks[v]].carry; !paired || carry != nil && carry == next.blocks[y] || !r.carries(v, y) || !f.canCarryID(v, y) {
				break
			}
			path = append(path, [2]int{v, y})
			if !f.held[y] {
				f.held[y] = true
				for _, step := range path {
					uploaded := next.blocks[step[1]]
					pairs[live.blocks[step[0]]] = alignedPair{next: uploaded, carry: uploaded}
					f.carrier[step[1]] = step[0]
				}
				break
			}
			w, movable := f.carrier[y]
			if !movable {
				break
			}
			v = w
		}
	}
}
