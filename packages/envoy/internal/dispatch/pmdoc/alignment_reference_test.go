package pmdoc

import "slices"

// referenceKeysEqual reports whether a and b, two nodes of live or next, hold one content class:
// one type, text, attributes but for a block's id and a typed block's server state
// (unchangedContentAttrs), marks with their attributes, children of one class each in order, and
// at each typed node one id term. A typed node's id term is, in the upload, the id its markdown
// names, and in live its own id where some uploaded block names that id. That class is the key
// of every block not keyed id:X.
func referenceKeysEqual(live, next *Node, written map[string]string, a, b *Node) bool {
	return newAlignRef(live, next, written).sameClass(a, b)
}

// unchangedNode reports whether next, a block of an upload, leaves live as it is, but for the ids
// a block may be given and a typed block's server attributes (unchangedAttrs): the equality the
// content classes are held to. A text run equal node for node is equal as a normalized run, so
// the children need no normalizing to be compared.
func unchangedNode(next, live *Node) bool {
	return equalNode(next, live, unchangedAttrs)
}

// unchangedAttrs compares a block's attributes in next and live: an untyped block's but for its
// id; a typed block's whose markdown names an id, the one that markdown wrote and so part of what
// the block is, but for the server attributes an upload resets, the answer itself apart
// (attrsEqualOutsideServerState); and a typed block's that names no id as unchangedContentAttrs
// compares it, its id and the whole of its server state left out.
func unchangedAttrs(next, live *Node) bool {
	typ, typed := typedBlock(next.Type)
	if !typed {
		return attrsEqualButBlockID(next.Attrs, live.Attrs)
	}
	return attrsEqualButServerState(next.Attrs, live.Attrs, typ.Attributes, next.ID() == "")
}

// alignRef is the keys of an upload's two trees worked out the slow way, so alignUpload's classes
// and the ids it carries can be held to them: every equality is a deep read of two subtrees, and
// every count compares a block with every block. One alignRef reads two trees once
// (newAlignRef).
type alignRef struct {
	liveRoot, nextRoot     *Node
	written                map[string]string
	liveBlocks, nextBlocks []*Node
	// path, parent and index place each block of both trees, and liveAt and nextAt are the block
	// of each tree at each path.
	path           map[*Node]string
	parent         map[*Node]*Node
	index          map[*Node]int
	liveAt, nextAt map[string]*Node
	// term is each typed node's id term; named is the id each uploaded typed block's markdown
	// names, and namedIDs every id the upload names.
	term     map[*Node]string
	named    map[*Node]string
	namedIDs map[string]bool
	// idKey is X for each block keyed id:X, in both trees: an uploaded typed block naming X where
	// exactly one live block holds X, a typed block of its type, and no other uploaded block
	// names X, and that live block.
	idKey map[*Node]string
	// partner is the other block of each block's unique pair, in both directions.
	partner map[*Node]*Node
	// writtenOf is each node's copy as an upload can write it (writtenCopy), and original each
	// copy's node.
	writtenOf, original map[*Node]*Node
}

// alignRefPlace is a pair of blocks by their indexes in two runs.
type alignRefPlace struct{ next, live int }

// newAlignRef readies a run over live, the live document as the upload writes it
// (StripAnchorMarks), next, the upload as parsed before any id is given (parseUnstamped), and
// written, the id the upload's markdown names for each block, by path (writtenBlockIDs).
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

// alignRefWalk calls visit on node and every node under it, inline nodes included.
func alignRefWalk(node *Node, visit func(*Node)) {
	visit(node)
	for _, child := range node.Children {
		alignRefWalk(child, visit)
	}
}

// sameClass is the deep form of the content class: the whole of both subtrees is read.
func (r *alignRef) sameClass(a, b *Node) bool {
	return equalNode(a, b, func(x, y *Node) bool {
		return r.term[x] == r.term[y] && unchangedContentAttrs(x, y)
	})
}

// sameKey reports whether two blocks share a key: one written id X for two blocks keyed id:X, or
// one content class for two blocks keyed by their content.
func (r *alignRef) sameKey(a, b *Node) bool {
	idA, keyedA := r.idKey[a]
	idB, keyedB := r.idKey[b]
	if keyedA || keyedB {
		return keyedA && keyedB && idA == idB
	}
	return r.sameClass(a, b)
}

// inOrder is an alignment of the two trees that keeps every pair in order and moves nothing: from
// the two roots down, the longest common subsequence of each pair of parents' children by their
// keys as an upload can write them (alignRefSubsequence), as the plan's Myers alignment keys
// blocks, each pair of one written content keeping every block below it at its own
// place and the children of an id:X pair aligned the same way, and between two such pairs, from
// the front, each live block paired with the uploaded block at its place where both are untyped
// containers of one type, whose children align the same way. It answers its pairs, keyed by the
// live block.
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

// sameWritten reports whether two blocks share a key as an upload can write them: one written id
// X for two blocks keyed id:X, or one content with every attribute value outside the schema left
// out, of each node and each mark (writtenCopy).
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

// writtenCopy copies node and every node under it as an upload can write them, with the attribute
// values outside the schema left out, of each node and each mark, and records each copy beside
// its node.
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

// alignRefSubsequence is the longest common subsequence of next and live by the keys an upload can
// write (sameWritten) that a walk of the table of suffix values takes from the start, among the
// longest ones one that pairs the fewest blocks of equal whole content, a pair's subtree counted
// (equalBelow): two copies of one written content may differ in a value no markdown writes, and
// the floor counts only what every longest alignment keeps of whole content. A step pairs the two
// blocks where that keeps the best value, else passes the uploaded block where that does, else
// the live block. The places are indexes into next and live.
func (r *alignRef) alignRefSubsequence(next, live []*Node) (places []alignRefPlace) {
	n, m := len(next), len(live)
	// A pair is worth more than every count of equal blocks below the pairs of either list.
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

// equalBelow is how many blocks of the pairing of held's subtree with uploaded's, the two
// included, hold equal whole content (sameClass).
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

// carriedIDs is the live id each uploaded block takes over pairs: each pair's carry takes the
// live block's id. No id goes onto a block whose markdown names one, nor is any id carried that
// the upload names anywhere or that no row could store (storedBlockID). Where two pairs would
// carry one id - a repeat the live document holds - the first block in the upload's order keeps
// it, as EnsureBlockIDs keeps it.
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

// expectedIDs is the id each uploaded block ends with after the parse over pairs, by path: the
// id its markdown names, the live id carried to it, or "" for a fresh one.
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
