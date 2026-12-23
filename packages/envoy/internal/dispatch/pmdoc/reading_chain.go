package pmdoc

import "slices"

// readingLink is one pair a chain of a place's children may hold: the live child at index i and
// the uploaded child at index j, worth weight, which is above zero.
type readingLink struct {
	i, j   int
	weight readingValue
}

// readingChains is what the best chains of a place's links share: a chain holds links increasing
// in both indexes, and a best one has the most weight (optimum). on marks each link some best
// chain holds, skipped each live index some best chain holds no link of, and passed each uploaded
// index the same.
type readingChains struct {
	optimum readingValue
	on      []bool
	skipped []bool
	passed  []bool
}

// readingBest is the best value of a chain's prefix or suffix ending at an uploaded index, and
// from and fromColumn the least live and uploaded indexes of the links that reach it, which mark
// the rows and the columns the next link skips.
type readingBest struct {
	value            readingValue
	from, fromColumn int
}

func (b readingBest) above(other readingBest) bool {
	return b.value > other.value || b.value == other.value && b.from < other.from
}

// join is the best of two, taking the least indexes of the links that reach an equal value.
func (b readingBest) join(other readingBest) readingBest {
	switch {
	case b.value > other.value:
		return b
	case other.value > b.value:
		return other
	}
	return readingBest{value: b.value, from: min(b.from, other.from), fromColumn: min(b.fromColumn, other.fromColumn)}
}

// readingMaxTree is a Fenwick tree of readingBest over a prefix of indexes.
type readingMaxTree []readingBest

func newReadingMaxTree(size int) readingMaxTree {
	tree := make(readingMaxTree, size+1)
	for at := range tree {
		tree[at] = readingBest{value: readingNone, from: -1, fromColumn: -1}
	}
	return tree
}

// raise records best at index at.
func (t readingMaxTree) raise(at int, best readingBest) {
	for at++; at < len(t); at += at & -at {
		t[at] = t[at].join(best)
	}
}

// before is the best recorded at an index below at.
func (t readingMaxTree) before(at int) readingBest {
	best := readingBest{value: readingNone, from: -1, fromColumn: -1}
	for ; at > 0; at -= at & -at {
		best = best.join(t[at])
	}
	return best
}

// readingLimits is the caps of one part: for each capped content, the most edits of its copies a
// reading may hold. A state is the uses held of each, numbered in mixed radix, so the states are
// the product of the limits, each plus one; no caps make one state.
type readingLimits []int

func (l readingLimits) states() int {
	states := 1
	for _, limit := range l {
		states *= limit + 1
	}
	return states
}

// within reports whether the states number at most bound, read before the product could wrap.
func (l readingLimits) within(bound int) bool {
	states := 1
	for _, limit := range l {
		if limit+1 > bound/states {
			return false
		}
		states *= limit + 1
	}
	return true
}

// sum is the state that holds the uses of a and of b, or -1 where it passes a limit.
func (l readingLimits) sum(a, b int) int {
	result, radix := 0, 1
	for _, limit := range l {
		digit := a%(limit+1) + b%(limit+1)
		if digit > limit {
			return -1
		}
		result += digit * radix
		a /= limit + 1
		b /= limit + 1
		radix *= limit + 1
	}
	return result
}

// difference is state a less state b, or -1 where b holds more of a content.
func (l readingLimits) difference(a, b int) int {
	result, radix := 0, 1
	for _, limit := range l {
		digit := a%(limit+1) - b%(limit+1)
		if digit < 0 {
			return -1
		}
		result += digit * radix
		a /= limit + 1
		b /= limit + 1
		radix *= limit + 1
	}
	return result
}

// readingCaps is the caps of one place's links: the part's limits, and the uses of each link, the
// state it holds itself (an edit of a capped copy with what its children's chain holds).
type readingCaps struct {
	limits readingLimits
	uses   []int
}

// readingLocal is the states a place's chains can hold: a chain holds one link of a row at most,
// so it uses at most, of each content, the most one link of each row uses, summed over the rows,
// and no more than the limit. The place's tables read those states alone (caps, its local limits
// and the links' uses in them), and global is the part's limits, toGlobal the part's state of each
// local one.
type readingLocal struct {
	caps     readingCaps
	global   readingLimits
	toGlobal []int
}

func readingLocalize(links []readingLink, caps readingCaps) readingLocal {
	if len(caps.limits) == 0 {
		return readingLocal{caps: caps, toGlobal: []int{0}}
	}
	digit := func(limits readingLimits, state, at int) int {
		for _, limit := range limits[:at] {
			state /= limit + 1
		}
		return state % (limits[at] + 1)
	}
	encode := func(limits readingLimits, digits func(at int) int) int {
		state, radix := 0, 1
		for at, limit := range limits {
			state += digits(at) * radix
			radix *= limit + 1
		}
		return state
	}
	limits := make(readingLimits, len(caps.limits))
	for at, limit := range caps.limits {
		most := map[int]int{}
		for link, use := range caps.uses {
			most[links[link].i] = max(most[links[link].i], digit(caps.limits, use, at))
		}
		total := 0
		for _, row := range most {
			total += row
		}
		limits[at] = min(limit, total)
	}
	uses := make([]int, len(caps.uses))
	for link, use := range caps.uses {
		uses[link] = encode(limits, func(at int) int { return digit(caps.limits, use, at) })
	}
	toGlobal := make([]int, limits.states())
	for state := range toGlobal {
		toGlobal[state] = encode(caps.limits, func(at int) int { return digit(limits, state, at) })
	}
	return readingLocal{caps: readingCaps{limits: limits, uses: uses}, global: caps.limits, toGlobal: toGlobal}
}

func (l readingLocal) states() int { return len(l.toGlobal) }

// toLocal is the local state of the part's state, or -1 where the place cannot hold it.
func (l readingLocal) toLocal(state int) int {
	result, radix := 0, 1
	for at, limit := range l.global {
		digit := state % (limit + 1)
		state /= limit + 1
		if digit > l.caps.limits[at] {
			return -1
		}
		result += digit * radix
		radix *= l.caps.limits[at] + 1
	}
	return result
}

// globalProfile is values, by local state, by the part's state, readingNone where the place
// holds none.
func (l readingLocal) globalProfile(values []readingValue) []readingValue {
	profile := make([]readingValue, max(1, l.global.states()))
	for state := range profile {
		profile[state] = readingNone
	}
	for state, value := range values {
		profile[l.toGlobal[state]] = value
	}
	return profile
}

// readingChainTable is the best chains of a place's links over rows live indexes and columns
// uploaded ones, by the state of the caps they hold, in time that follows the links and the
// states, not the rows times the columns. A link's best prefix value in a state is its weight with
// the best prefix value of a link before it in both indexes, in the state less its own uses
// (forward); its best suffix value is the same after it (backward); and profile is, for each
// state, the best value of a chain that holds exactly that state, 0 for the empty chain in the
// state that holds nothing.
type readingChainTable struct {
	rows, columns int
	links         []readingLink
	local         readingLocal
	caps          readingCaps
	states        int
	forward       []readingValue
	from          []int
	fromColumn    []int
	backward      []readingValue
	// profile is the best value by the part's state.
	profile []readingValue
}

func readingReadChains(rows, columns int, links []readingLink, local readingLocal) *readingChainTable {
	caps := local.caps
	states := local.states()
	t := &readingChainTable{rows: rows, columns: columns, links: links, local: local, caps: caps, states: states, profile: make([]readingValue, states)}
	for state := range t.profile {
		t.profile[state] = readingNone
	}
	t.profile[0] = 0
	use := func(link int) int {
		if caps.uses == nil {
			return 0
		}
		return caps.uses[link]
	}
	// A link's prefix reads only links of earlier rows: within a row, the later columns go
	// first, and a column below another's never reads it.
	order := readingRowOrder(links, make([]int, len(links)))
	trees := func() []readingMaxTree {
		trees := make([]readingMaxTree, states)
		for state := range trees {
			trees[state] = newReadingMaxTree(columns)
		}
		return trees
	}
	t.forward, t.from, t.fromColumn = make([]readingValue, len(links)*states), make([]int, len(links)*states), make([]int, len(links)*states)
	prefixes := trees()
	for _, at := range order {
		link := links[at]
		for state := range states {
			cell := at*states + state
			t.forward[cell], t.from[cell], t.fromColumn[cell] = readingNone, -1, -1
			prior := caps.limits.difference(state, use(at))
			if prior < 0 {
				continue
			}
			if before := prefixes[prior].before(link.j); before.value > 0 {
				t.forward[cell], t.from[cell], t.fromColumn[cell] = link.weight+before.value, before.from, before.fromColumn
			} else if prior == 0 {
				t.forward[cell] = link.weight
			}
		}
		for state := range states {
			if value := t.forward[at*states+state]; value > 0 {
				prefixes[state].raise(link.j, readingBest{value: value, from: link.i, fromColumn: link.j})
				t.profile[state] = max(t.profile[state], value)
			}
		}
	}
	t.backward = make([]readingValue, len(links)*states)
	suffixes := trees()
	for index := len(order) - 1; index >= 0; index-- {
		at := order[index]
		link := links[at]
		for state := range states {
			cell := at*states + state
			t.backward[cell] = readingNone
			rest := caps.limits.difference(state, use(at))
			if rest < 0 {
				continue
			}
			if after := suffixes[rest].before(columns - 1 - link.j); after.value > 0 {
				t.backward[cell] = link.weight + after.value
			} else if rest == 0 {
				t.backward[cell] = link.weight
			}
		}
		for state := range states {
			if value := t.backward[at*states+state]; value > 0 {
				suffixes[state].raise(columns-1-link.j, readingBest{value: value})
			}
		}
	}
	t.profile = local.globalProfile(t.profile)
	return t
}

// at is the best chains that hold exactly state target, which every best reading of the place in
// that state takes: a link is on one where a prefix and a suffix through it, its uses counted
// once, hold target and reach its profile, its weight counted once. A best chain skips the rows
// strictly between two of its links that follow each other, and the rows before its first link and
// after its last, and passes the columns the same way. Two links follow each other in a best chain
// where the first is a best predecessor of the second, and the least row and the least column
// among those predecessors give the widest stretches they skip, so each link marks the rows
// between that row and its own, and the columns the same.
func (t *readingChainTable) at(target int) readingChains {
	chains := readingChains{optimum: t.profile[target], on: make([]bool, len(t.links)), skipped: make([]bool, t.rows), passed: make([]bool, t.columns)}
	target = t.local.toLocal(target)
	if chains.optimum <= 0 || target < 0 {
		for at := range chains.skipped {
			chains.skipped[at] = true
		}
		for at := range chains.passed {
			chains.passed[at] = true
		}
		return chains
	}
	rowMarks, columnMarks := make([]int, t.rows+1), make([]int, t.columns+1)
	mark := func(marks []int, low, high int) {
		if low < high {
			marks[low]++
			marks[high]--
		}
	}
	for at, link := range t.links {
		own := 0
		if t.caps.uses != nil {
			own = t.caps.uses[at]
		}
		for prefix := range t.states {
			cell := at*t.states + prefix
			if t.forward[cell] <= 0 {
				continue
			}
			rest := t.caps.limits.difference(prefix, own)
			if rest < 0 {
				continue
			}
			suffix := t.caps.limits.difference(target, rest)
			if suffix < 0 {
				continue
			}
			value := t.backward[at*t.states+suffix]
			if value <= 0 || t.forward[cell]+value-link.weight != chains.optimum {
				continue
			}
			chains.on[at] = true
			if t.from[cell] < 0 {
				mark(rowMarks, 0, link.i)
				mark(columnMarks, 0, link.j)
			} else {
				mark(rowMarks, t.from[cell]+1, link.i)
				mark(columnMarks, t.fromColumn[cell]+1, link.j)
			}
			if value == link.weight {
				mark(rowMarks, link.i+1, t.rows)
				mark(columnMarks, link.j+1, t.columns)
			}
		}
	}
	running := 0
	for at := range chains.skipped {
		running += rowMarks[at]
		chains.skipped[at] = running > 0
	}
	running = 0
	for at := range chains.passed {
		running += columnMarks[at]
		chains.passed[at] = running > 0
	}
	return chains
}

// readingRank is what a chain keeps as the ids follow it: its weight, then the ids its links
// carry, then how many of its links keep a pair adjacent.
type readingRank struct {
	weight          readingValue
	carry, adjacent int
}

func (a readingRank) above(b readingRank) bool {
	if a.weight != b.weight {
		return a.weight > b.weight
	}
	if a.carry != b.carry {
		return a.carry > b.carry
	}
	return a.adjacent > b.adjacent
}

func (a readingRank) plus(b readingRank) readingRank {
	return readingRank{weight: a.weight + b.weight, carry: a.carry + b.carry, adjacent: a.adjacent + b.adjacent}
}

// readingChoice is, for each state of the caps, one best chain of a place's links that holds
// exactly it (readingChainTable), and its rank (ranks, weight readingNone where none holds it).
type readingChoice struct {
	local     readingLocal
	limits    readingLimits
	uses      []int
	states    int
	ranks     []readingRank
	first     []int
	successor []int
}

// readingChooseChains chooses, for each state of the caps, a best chain of links that holds it,
// as the links of that chain in order: among the best ones, one whose links carry the most ids,
// carry giving each link's, then one that keeps the most pairs adjacent, and among those the
// least, comparing the links in order by row, then column, then their order among the links, so
// that the earliest rows keep the earliest columns, as the search finds its first reading. A link keeps a pair adjacent where led
// marks it, its blocks' previous siblings a pair every reading holds, or where the chain holds one
// of prior, the links of its blocks' previous siblings. It reads each link's best suffix
// in each state, rows from the last, with the least link that continues it best, so a chain that
// follows those links from the least best first link of a state is the least best chain of it.
func readingChooseChains(columns int, links []readingLink, carry []int, led []bool, prior [][]int, local readingLocal) *readingChoice {
	caps := local.caps
	states := local.states()
	c := &readingChoice{local: local, limits: caps.limits, uses: caps.uses, states: states, ranks: make([]readingRank, states), first: make([]int, states)}
	for state := range states {
		c.ranks[state], c.first[state] = readingRank{weight: readingNone}, -1
	}
	c.ranks[0] = readingRank{}
	type best struct {
		rank readingRank
		at   int
	}
	better := func(a, b best) bool {
		switch {
		case a.at < 0:
			return false
		case b.at < 0 || a.rank.above(b.rank):
			return true
		case b.rank.above(a.rank):
			return false
		}
		x, y := links[a.at], links[b.at]
		return x.i < y.i || x.i == y.i && (x.j < y.j || x.j == y.j && a.at < b.at)
	}
	followers := make([][]int, len(links))
	for index, before := range prior {
		for _, link := range before {
			followers[link] = append(followers[link], index)
		}
	}
	order := readingRowOrder(links, make([]int, len(links)))
	slices.Reverse(order)
	none := best{at: -1}
	trees := make([][]best, states)
	for state := range trees {
		trees[state] = make([]best, columns+1)
		for index := range trees[state] {
			trees[state][index] = none
		}
	}
	// suffix holds, by link and then state, the best rank of a chain from the link that holds
	// exactly that state, weight readingNone where none does.
	suffix := make([]readingRank, len(links)*states)
	c.successor = make([]int, len(links)*states)
	for start := 0; start < len(order); {
		end := start
		for end < len(order) && links[order[end]].i == links[order[start]].i {
			end++
		}
		for _, index := range order[start:end] {
			link := links[index]
			own := readingRank{weight: link.weight, carry: carry[index]}
			if led[index] {
				own.adjacent = 1
			}
			for state := range states {
				cell := index*states + state
				suffix[cell], c.successor[cell] = readingRank{weight: readingNone}, -1
				rest := caps.limits.difference(state, c.use(index))
				if rest < 0 {
					continue
				}
				after := none
				for column := columns - link.j - 1; column > 0; column -= column & -column {
					if better(trees[rest][column], after) {
						after = trees[rest][column]
					}
				}
				for _, next := range followers[index] {
					if suffix[next*states+rest].weight <= 0 {
						continue
					}
					if with := (best{rank: suffix[next*states+rest].plus(readingRank{adjacent: 1}), at: next}); better(with, after) {
						after = with
					}
				}
				switch {
				case after.at >= 0:
					suffix[cell], c.successor[cell] = own.plus(after.rank), after.at
				case rest == 0:
					suffix[cell] = own
				}
			}
		}
		for _, index := range order[start:end] {
			for state := range states {
				entry := best{rank: suffix[index*states+state], at: index}
				if entry.rank.weight <= 0 {
					continue
				}
				for column := columns - links[index].j; column <= columns; column += column & -column {
					if better(entry, trees[state][column]) {
						trees[state][column] = entry
					}
				}
			}
		}
		start = end
	}
	for state := range states {
		first := none
		for index := range links {
			if entry := (best{rank: suffix[index*states+state], at: index}); entry.rank.weight > 0 && better(entry, first) {
				first = entry
			}
		}
		if first.at >= 0 && (state != 0 || first.rank.above(c.ranks[0])) {
			c.ranks[state], c.first[state] = first.rank, first.at
		}
	}
	return c
}

func (c *readingChoice) use(link int) int {
	if c.uses == nil {
		return 0
	}
	return c.uses[link]
}

// rank is the rank of the chosen chain that holds exactly the part's state, weight readingNone
// where none does.
func (c *readingChoice) rank(state int) readingRank {
	if state = c.local.toLocal(state); state < 0 {
		return readingRank{weight: readingNone}
	}
	return c.ranks[state]
}

// chain is the chosen chain that holds exactly the part's state, as its links in order.
func (c *readingChoice) chain(state int) []int {
	if state = c.local.toLocal(state); state < 0 {
		return nil
	}
	var chain []int
	for index := c.first[state]; index >= 0; {
		chain = append(chain, index)
		next := c.successor[index*c.states+state]
		state = c.limits.difference(state, c.use(index))
		index = next
	}
	return chain
}

// readingBestAssignments reads the best assignments of edges over rows and columns: an
// assignment holds edges no two of which share a row or a column, and a best one has the most
// weight (optimum). partners is, for each row, the columns its edges in best assignments take,
// with -1 where a best assignment takes none. It solves the square problem of the rows and a
// stand-in row for each column against the columns and a stand-in column for each row, a
// stand-in pair worth nothing (Kuhn and Munkres, O(n^3) with n the rows and columns), whose best
// assignments are those whose every pair is tight under its optimal potentials; an edge of them
// lies in some best assignment where it closes an alternating cycle with the one found, its row
// and column in one strongly connected part of the tight edges, matched ones pointing back.
func readingBestAssignments(rows, columns int, edges []readingLink) (readingValue, [][]int) {
	n := rows + columns
	const forbidden = readingValue(1) << 60
	cost := make([][]readingValue, n)
	for i := range cost {
		cost[i] = make([]readingValue, n)
		for j := range cost[i] {
			switch {
			case i < rows && j < columns:
				cost[i][j] = forbidden
			case i < rows && j >= columns:
				if j-columns != i {
					cost[i][j] = forbidden
				}
			case i >= rows && j < columns:
				if i-rows != j {
					cost[i][j] = forbidden
				}
			}
		}
	}
	for _, edge := range edges {
		cost[edge.i][edge.j] = -edge.weight
	}
	// u and v are the potentials of rows and columns, from 1, and match[j] the row column j takes.
	u, v := make([]readingValue, n+1), make([]readingValue, n+1)
	match, way := make([]int, n+1), make([]int, n+1)
	for row := 1; row <= n; row++ {
		match[0] = row
		column := 0
		least, used := make([]readingValue, n+1), make([]bool, n+1)
		for j := range least {
			least[j] = forbidden * 4
		}
		for {
			used[column] = true
			i, delta, next := match[column], forbidden*4, 0
			for j := 1; j <= n; j++ {
				if used[j] {
					continue
				}
				if reduced := cost[i-1][j-1] - u[i] - v[j]; reduced < least[j] {
					least[j], way[j] = reduced, column
				}
				if least[j] < delta {
					delta, next = least[j], j
				}
			}
			for j := 0; j <= n; j++ {
				if used[j] {
					u[match[j]] += delta
					v[j] -= delta
				} else {
					least[j] -= delta
				}
			}
			column = next
			if match[column] == 0 {
				break
			}
		}
		for column != 0 {
			previous := way[column]
			match[column] = match[previous]
			column = previous
		}
	}
	rowOf := make([]int, n)
	optimum := readingValue(0)
	for j := 1; j <= n; j++ {
		rowOf[j-1] = match[j] - 1
		optimum -= cost[match[j]-1][j-1]
	}
	colOf := make([]int, n)
	for j, i := range rowOf {
		colOf[i] = j
	}
	// The tight graph: a row points to each column it is tight with but not matched to, a column
	// to the row it is matched to, nodes 0..n-1 rows and n..2n-1 columns.
	tight := func(i, j int) bool { return cost[i][j] < forbidden && cost[i][j]-u[i+1]-v[j+1] == 0 }
	out := make([][]int, 2*n)
	for i := range n {
		for j := range n {
			if j != colOf[i] && tight(i, j) {
				out[i] = append(out[i], n+j)
			}
		}
		out[n+colOf[i]] = append(out[n+colOf[i]], i)
	}
	component := readingComponents(out)
	partners := make([][]int, rows)
	for i := range rows {
		for j := range n {
			if j != colOf[i] && !(tight(i, j) && component[i] == component[n+j]) {
				continue
			}
			column := j
			if j >= columns {
				column = -1
			}
			if !slices.Contains(partners[i], column) {
				partners[i] = append(partners[i], column)
			}
		}
	}
	return optimum, partners
}

// readingComponents numbers the strongly connected parts of a graph given by each node's edges
// (Tarjan, without recursion).
func readingComponents(out [][]int) []int {
	n := len(out)
	index, low, component := make([]int, n), make([]int, n), make([]int, n)
	for at := range index {
		index[at], component[at] = -1, -1
	}
	onStack := make([]bool, n)
	var stack []int
	next, parts := 0, 0
	type frame struct{ node, edge int }
	for start := range n {
		if index[start] >= 0 {
			continue
		}
		calls := []frame{{node: start}}
		index[start], low[start] = next, next
		next++
		stack, onStack[start] = append(stack, start), true
		for len(calls) > 0 {
			top := &calls[len(calls)-1]
			if top.edge < len(out[top.node]) {
				to := out[top.node][top.edge]
				top.edge++
				switch {
				case index[to] < 0:
					index[to], low[to] = next, next
					next++
					stack, onStack[to] = append(stack, to), true
					calls = append(calls, frame{node: to})
				case onStack[to]:
					low[top.node] = min(low[top.node], index[to])
				}
				continue
			}
			node := top.node
			calls = calls[:len(calls)-1]
			if len(calls) > 0 {
				parent := calls[len(calls)-1].node
				low[parent] = min(low[parent], low[node])
			}
			if low[node] == index[node] {
				for {
					last := stack[len(stack)-1]
					stack, onStack[last] = stack[:len(stack)-1], false
					component[last] = parts
					if last == node {
						break
					}
				}
				parts++
			}
		}
	}
	return component
}

// readingRowOrder fills order with the links' indexes in the order of their rows, each row's
// from its last column, and answers it. Links built in the order of their rows and, in a row, of
// their columns, as a place's are, need only each row reversed; any other order is sorted.
func readingRowOrder(links []readingLink, order []int) []int {
	inRows := true
	for at := range links {
		order[at] = at
		if at > 0 && (links[at].i < links[at-1].i || links[at].i == links[at-1].i && links[at].j <= links[at-1].j) {
			inRows = false
		}
	}
	if !inRows {
		slices.SortFunc(order, func(a, b int) int {
			if links[a].i != links[b].i {
				return links[a].i - links[b].i
			}
			return links[b].j - links[a].j
		})
		return order
	}
	for from := 0; from < len(order); {
		to := from + 1
		for to < len(order) && links[to].i == links[from].i {
			to++
		}
		slices.Reverse(order[from:to])
		from = to
	}
	return order
}
