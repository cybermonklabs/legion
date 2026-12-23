package pmdoc

import "slices"

func referenceKeysEqual(live, next *Node, written map[string]string, a, b *Node) bool {
	return newAlignRef(live, next, written).sameClass(a, b)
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

type alignRef struct {
	liveRoot, nextRoot     *Node
	written                map[string]string
	liveBlocks, nextBlocks []*Node
	path                   map[*Node]string
	parent                 map[*Node]*Node
	index                  map[*Node]int
	liveAt, nextAt         map[string]*Node
	term                   map[*Node]string
	named                  map[*Node]string
	namedIDs               map[string]bool
	idKey                  map[*Node]string
	partner                map[*Node]*Node
	writtenOf, original    map[*Node]*Node
}

type alignRefPlace struct{ next, live int }

func newAlignRef(live, next *Node, written map[string]string) *alignRef {
	r := &alignRef{
		liveRoot: live, nextRoot: next, written: written,
		path: map[*Node]string{}, parent: map[*Node]*Node{}, index: map[*Node]int{},
		liveAt: map[string]*Node{}, nextAt: map[string]*Node{},
		term: map[*Node]string{}, named: map[*Node]string{}, namedIDs: map[string]bool{},
		idKey: map[*Node]string{}, partner: map[*Node]*Node{},
		writtenOf: map[*Node]*Node{}, original: map[*Node]*Node{},
	}
	r.writtenCopy(live)
	r.writtenCopy(next)
	namers := map[string]int{}
	holders := map[string][]*Node{}
	var read func(node *Node, path string, live bool)
	read = func(node *Node, path string, live bool) {
		for index, block := range blockChildren(node) {
			key := blockPathKey(path, index)
			r.path[block], r.parent[block], r.index[block] = key, node, index
			if live {
				r.liveBlocks = append(r.liveBlocks, block)
				r.liveAt[key] = block
				if id, holds := storedBlockID(block); holds {
					holders[id] = append(holders[id], block)
				}
			} else {
				r.nextBlocks = append(r.nextBlocks, block)
				r.nextAt[key] = block
				if id, names := written[key]; names && IsTypedBlock(block.Type) {
					r.named[block] = id
					r.namedIDs[id] = true
					namers[id]++
				}
			}
			read(block, key, live)
		}
	}
	read(live, "", true)
	read(next, "", false)

	alignRefWalk(next, func(node *Node) {
		if IsTypedBlock(node.Type) {
			r.term[node] = r.named[node]
		}
	})
	alignRefWalk(live, func(node *Node) {
		if IsTypedBlock(node.Type) && r.namedIDs[node.ID()] {
			r.term[node] = node.ID()
		}
	})
	for _, block := range r.nextBlocks {
		id, names := r.named[block]
		if !names {
			continue
		}
		if held := holders[id]; namers[id] == 1 && len(held) == 1 && held[0].Type == block.Type {
			r.idKey[block], r.idKey[held[0]] = id, id
		}
	}

	for _, uploaded := range r.nextBlocks {
		var match *Node
		liveCount, nextCount := 0, 0
		for _, held := range r.liveBlocks {
			if r.sameKey(held, uploaded) {
				match = held
				liveCount++
			}
		}
		for _, other := range r.nextBlocks {
			if r.sameKey(other, uploaded) {
				nextCount++
			}
		}
		if liveCount == 1 && nextCount == 1 {
			r.partner[uploaded], r.partner[match] = match, uploaded
		}
	}
	return r
}

func alignRefWalk(node *Node, visit func(*Node)) {
	visit(node)
	for _, child := range node.Children {
		alignRefWalk(child, visit)
	}
}

func (r *alignRef) sameClass(a, b *Node) bool {
	return equalNode(a, b, func(x, y *Node) bool {
		return r.term[x] == r.term[y] && unchangedContentAttrs(x, y)
	})
}

func (r *alignRef) sameKey(a, b *Node) bool {
	idA, keyedA := r.idKey[a]
	idB, keyedB := r.idKey[b]
	if keyedA || keyedB {
		return keyedA && keyedB && idA == idB
	}
	return r.sameClass(a, b)
}

func (r *alignRef) inOrder() map[*Node]*Node {
	pairs := map[*Node]*Node{}
	var align func(liveParent, nextParent *Node)
	var keep func(held, uploaded *Node)
	keep = func(held, uploaded *Node) {
		pairs[held] = uploaded
		if _, keyed := r.idKey[held]; keyed {
			align(held, uploaded)
			return
		}
		nextKids := blockChildren(uploaded)
		for index, kid := range blockChildren(held) {
			keep(kid, nextKids[index])
		}
	}
	align = func(liveParent, nextParent *Node) {
		liveKids, nextKids := blockChildren(liveParent), blockChildren(nextParent)
		places := r.alignRefSubsequence(nextKids, liveKids)
		liveFrom, nextFrom := 0, 0
		for _, place := range append(places, alignRefPlace{next: len(nextKids), live: len(liveKids)}) {
			for offset := 0; liveFrom+offset < place.live && nextFrom+offset < place.next; offset++ {
				held, uploaded := liveKids[liveFrom+offset], nextKids[nextFrom+offset]
				if !isUntypedContainer(held.Type) || held.Type != uploaded.Type {
					break
				}
				pairs[held] = uploaded
				align(held, uploaded)
			}
			if place.live < len(liveKids) {
				keep(liveKids[place.live], nextKids[place.next])
			}
			liveFrom, nextFrom = place.live+1, place.next+1
		}
	}
	align(r.liveRoot, r.nextRoot)
	return pairs
}

func (r *alignRef) sameWritten(a, b *Node) bool {
	idA, keyedA := r.idKey[a]
	idB, keyedB := r.idKey[b]
	if keyedA || keyedB {
		return keyedA && keyedB && idA == idB
	}
	return equalNode(r.writtenOf[a], r.writtenOf[b], func(x, y *Node) bool {
		return r.term[r.original[x]] == r.term[r.original[y]] && unchangedContentAttrs(x, y)
	})
}

func (r *alignRef) writtenCopy(node *Node) *Node {
	out := &Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: slices.Clone(node.Marks)}
	out.Attrs.carried = nil
	for at := range out.Marks {
		out.Marks[at].Attrs.carried = nil
	}
	for _, child := range node.Children {
		out.Children = append(out.Children, r.writtenCopy(child))
	}
	r.writtenOf[node], r.original[out] = out, node
	return out
}

func (r *alignRef) alignRefSubsequence(next, live []*Node) (places []alignRefPlace) {
	n, m := len(next), len(live)
	pair := 1
	for _, run := range [][]*Node{next, live} {
		for _, block := range run {
			pair += len(blockPaths(block)) + 1
		}
	}
	weight := make([][]int, n)
	best := make([][]int, n+1)
	for i := range best {
		best[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		weight[i] = make([]int, m)
		for j := m - 1; j >= 0; j-- {
			best[i][j] = max(best[i+1][j], best[i][j+1])
			if r.sameWritten(next[i], live[j]) {
				weight[i][j] = pair - r.equalBelow(live[j], next[i])
				best[i][j] = max(best[i][j], weight[i][j]+best[i+1][j+1])
			}
		}
	}
	for i, j := 0, 0; i < n && j < m; {
		switch {
		case weight[i][j] > 0 && weight[i][j]+best[i+1][j+1] == best[i][j]:
			places = append(places, alignRefPlace{next: i, live: j})
			i, j = i+1, j+1
		case best[i+1][j] == best[i][j]:
			i++
		default:
			j++
		}
	}
	return places
}

func (r *alignRef) equalBelow(held, uploaded *Node) int {
	count := 0
	if r.sameClass(held, uploaded) {
		count++
	}
	nextKids := blockChildren(uploaded)
	for index, kid := range blockChildren(held) {
		if index < len(nextKids) {
			count += r.equalBelow(kid, nextKids[index])
		}
	}
	return count
}

func (r *alignRef) carriedIDs(pairs map[*Node]alignedPair) map[*Node]string {
	from := map[*Node]*Node{}
	for held, paired := range pairs {
		if paired.carry != nil {
			from[paired.carry] = held
		}
	}
	carried := map[*Node]string{}
	given := map[string]bool{}
	for _, uploaded := range r.nextBlocks {
		held := from[uploaded]
		if held == nil {
			continue
		}
		if _, names := r.written[r.path[uploaded]]; names {
			continue
		}
		id, storable := storedBlockID(held)
		if !storable || r.namedIDs[id] || given[id] {
			continue
		}
		carried[uploaded] = id
		given[id] = true
	}
	return carried
}

func (r *alignRef) expectedIDs(pairs map[*Node]alignedPair) map[string]string {
	carried := r.carriedIDs(pairs)
	ids := make(map[string]string, len(r.nextBlocks))
	for _, uploaded := range r.nextBlocks {
		path := r.path[uploaded]
		if id, names := r.written[path]; names {
			ids[path] = id
			continue
		}
		ids[path] = carried[uploaded]
	}
	return ids
}
