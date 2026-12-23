package pmdoc

import "slices"

type readingLink struct {
	i, j   int
	weight readingValue
}

type readingChains struct {
	optimum readingValue
	on      []bool
	skipped []bool
	passed  []bool
}

type readingBest struct {
	value            readingValue
	from, fromColumn int
}

func (b readingBest) above(other readingBest) bool {
	return b.value > other.value || b.value == other.value && b.from < other.from
}

func (b readingBest) join(other readingBest) readingBest {
	switch {
	case b.value > other.value:
		return b
	case other.value > b.value:
		return other
	}
	return readingBest{value: b.value, from: min(b.from, other.from), fromColumn: min(b.fromColumn, other.fromColumn)}
}

type readingMaxTree []readingBest

func newReadingMaxTree(size int) readingMaxTree {
	tree := make(readingMaxTree, size+1)
	for at := range tree {
		tree[at] = readingBest{value: readingNone, from: -1, fromColumn: -1}
	}
	return tree
}

func (t readingMaxTree) raise(at int, best readingBest) {
	for at++; at < len(t); at += at & -at {
		t[at] = t[at].join(best)
	}
}

func (t readingMaxTree) before(at int) readingBest {
	best := readingBest{value: readingNone, from: -1, fromColumn: -1}
	for ; at > 0; at -= at & -at {
		best = best.join(t[at])
	}
	return best
}

type readingLimits []int

func (l readingLimits) states(bound int) (int, bool) {
	if bound < 1 {
		return 0, false
	}
	states := 1
	for _, limit := range l {
		if limit < 0 || limit >= bound {
			return 0, false
		}
		var fits bool
		if states, fits = readingProduct(bound, states, limit+1); !fits {
			return 0, false
		}
	}
	return states, true
}

func (l readingLimits) sum(a, b int) int {
	result, radix := 0, 1
	for _, limit := range l {
		left, right := a%(limit+1), b%(limit+1)
		if right > limit-left {
			return -1
		}
		result += (left + right) * radix
		a /= limit + 1
		b /= limit + 1
		radix *= limit + 1
	}
	return result
}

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

type readingCaps struct {
	limits readingLimits
	uses   []int
}

type readingLocal struct {
	caps         readingCaps
	global       readingLimits
	globalStates int
	toGlobal     []int
}

func readingLocalize(links []readingLink, caps readingCaps, globalStates int, charge func(...int) bool) (readingLocal, bool) {
	if len(caps.limits) == 0 {
		if !charge(1) {
			return readingLocal{}, false
		}
		return readingLocal{caps: caps, globalStates: globalStates, toGlobal: []int{0}}, true
	}
	if !charge(len(caps.limits)) {
		return readingLocal{}, false
	}
	limits := make(readingLimits, len(caps.limits))
	for at, limit := range caps.limits {
		if !charge(len(caps.uses), at+4) {
			return readingLocal{}, false
		}
		most := map[int]int{}
		for link, use := range caps.uses {
			for _, radix := range caps.limits[:at] {
				use /= radix + 1
			}
			most[links[link].i] = max(most[links[link].i], use%(limit+1))
		}
		total := 0
		for _, row := range most {
			total += min(row, limit-total)
		}
		limits[at] = total
	}
	if !charge(len(caps.uses), len(caps.limits)+1) {
		return readingLocal{}, false
	}
	uses := make([]int, len(caps.uses))
	for link, use := range caps.uses {
		radix := 1
		for at, limit := range caps.limits {
			uses[link] += use % (limit + 1) * radix
			use /= limit + 1
			radix *= limits[at] + 1
		}
	}
	if !charge(len(limits)) {
		return readingLocal{}, false
	}
	states, fits := limits.states(globalStates)
	if !fits {
		charge(-1)
		return readingLocal{}, false
	}
	if !charge(states, len(caps.limits)+1) {
		return readingLocal{}, false
	}
	toGlobal := make([]int, states)
	for state := range toGlobal {
		value, radix := state, 1
		for at, limit := range caps.limits {
			toGlobal[state] += value % (limits[at] + 1) * radix
			value /= limits[at] + 1
			radix *= limit + 1
		}
	}
	return readingLocal{caps: readingCaps{limits: limits, uses: uses}, global: caps.limits, globalStates: globalStates, toGlobal: toGlobal}, true
}

func (l readingLocal) states() int { return len(l.toGlobal) }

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

func (l readingLocal) globalProfile(values []readingValue) []readingValue {
	profile := make([]readingValue, l.globalStates)
	for state := range profile {
		profile[state] = readingNone
	}
	for state, value := range values {
		profile[l.toGlobal[state]] = value
	}
	return profile
}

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
	profile       []readingValue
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

type readingChoice struct {
	local     readingLocal
	limits    readingLimits
	uses      []int
	states    int
	ranks     []readingRank
	first     []int
	successor []int
}

func readingChooseChains(columns int, links []readingLink, carry []int, led []bool, prior [][]int, local readingLocal) *readingChoice {
	return readingChooseChainsWithFixed(columns, links, carry, led, prior, local, nil, nil)
}

func readingChooseChainsWithFixed(columns int, links []readingLink, carry []int, led []bool, prior [][]int, local readingLocal, fixed []bool, boundary []int) *readingChoice {
	caps := local.caps
	states := local.states()
	c := &readingChoice{local: local, limits: caps.limits, uses: caps.uses, states: states, ranks: make([]readingRank, states), first: make([]int, states)}
	for state := range states {
		c.ranks[state], c.first[state] = readingRank{weight: readingNone}, -1
	}
	c.ranks[0] = readingRank{}
	type best struct {
		rank      readingRank
		at, least int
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
		if a.least < 0 || b.least < 0 {
			if a.least != b.least {
				return b.least < 0
			}
			return a.at < b.at
		}
		x, y := links[a.least], links[b.least]
		return x.i < y.i || x.i == y.i && (x.j < y.j || x.j == y.j && a.least < b.least)
	}
	followers := make([][]int, len(links))
	for index, before := range prior {
		for _, link := range before {
			followers[link] = append(followers[link], index)
		}
	}
	order := readingRowOrder(links, make([]int, len(links)))
	slices.Reverse(order)
	none := best{at: -1, least: -1}
	trees := make([][]best, states)
	for state := range trees {
		trees[state] = make([]best, columns+1)
		for index := range trees[state] {
			trees[state][index] = none
		}
	}
	suffix := make([]readingRank, len(links)*states)
	c.successor = make([]int, len(links)*states)
	least := make([]int, len(links)*states)
	for start := 0; start < len(order); {
		end := start
		for end < len(order) && links[order[end]].i == links[order[start]].i {
			end++
		}
		for _, index := range order[start:end] {
			link := links[index]
			own := readingRank{weight: link.weight, carry: carry[index]}
			if led != nil && led[index] {
				own.adjacent = 1
			}
			if boundary != nil {
				own.adjacent += boundary[index]
			}
			for state := range states {
				cell := index*states + state
				suffix[cell], c.successor[cell] = readingRank{weight: readingNone}, -1
				least[cell] = -1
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
					if with := (best{rank: suffix[next*states+rest].plus(readingRank{adjacent: 1}), at: next, least: least[next*states+rest]}); better(with, after) {
						after = with
					}
				}
				switch {
				case after.at >= 0:
					suffix[cell], c.successor[cell] = own.plus(after.rank), after.at
				case rest == 0:
					suffix[cell] = own
				}
				if suffix[cell].weight > 0 {
					if fixed == nil || !fixed[index] {
						least[cell] = index
					} else if after.at >= 0 {
						least[cell] = after.least
					}
				}
			}
		}
		for _, index := range order[start:end] {
			for state := range states {
				entry := best{rank: suffix[index*states+state], at: index, least: least[index*states+state]}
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
			if entry := (best{rank: suffix[index*states+state], at: index, least: least[index*states+state]}); entry.rank.weight > 0 && better(entry, first) {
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

func (c *readingChoice) rank(state int) readingRank {
	if state = c.local.toLocal(state); state < 0 {
		return readingRank{weight: readingNone}
	}
	return c.ranks[state]
}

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
