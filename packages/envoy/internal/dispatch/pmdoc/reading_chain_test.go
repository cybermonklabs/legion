package pmdoc

import (
	"math/rand/v2"
	"slices"
	"testing"
)

func TestCapStatesRefuseBeforeTheirProductPassesTheShare(t *testing.T) {
	t.Parallel()
	limits := make(readingLimits, 64)
	for at := range limits {
		limits[at] = 1
	}
	for _, row := range []struct {
		name   string
		limits readingLimits
		share  int
		states int
		ok     bool
	}{
		{name: "independent binding caps overflow an int", limits: limits, share: int(^uint(0) >> 1)},
		{name: "the next state passes the remaining share", limits: readingLimits{1, 1}, share: 3},
		{name: "the exact share fits", limits: readingLimits{1, 1}, share: 4, states: 4, ok: true},
		{name: "even the empty state needs a share", share: 0},
		{name: "a radix overflows an int", limits: readingLimits{int(^uint(0) >> 1)}, share: int(^uint(0) >> 1)},
		{name: "a negative limit refuses", limits: readingLimits{-1}, share: 4},
	} {
		t.Run(row.name, func(t *testing.T) {
			if states, ok := row.limits.states(row.share); states != row.states || ok != row.ok {
				t.Fatalf("states within %d = %d, %t; want %d, %t", row.share, states, ok, row.states, row.ok)
			}
		})
	}
}

func TestTheBestChainsOfAPlaceAreThoseOfEveryChainOfItsLinks(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(7439, 2))
	for draw := range 4_000 {
		rows, columns := 1+random.IntN(6), 1+random.IntN(6)
		var limits readingLimits
		if random.IntN(2) == 0 {
			for range 1 + random.IntN(2) {
				limits = append(limits, random.IntN(3))
			}
		}
		var links []readingLink
		var uses []int
		taken := map[[2]int]bool{}
		for range random.IntN(11) {
			i, j := random.IntN(rows), random.IntN(columns)
			if taken[[2]int{i, j}] && (len(limits) == 0 || random.IntN(2) == 0) {
				continue
			}
			taken[[2]int{i, j}] = true
			links = append(links, readingLink{i: i, j: j, weight: readingValue(1 + random.IntN(3))})
			use, radix := 0, 1
			for _, limit := range limits {
				use += random.IntN(limit+1) * random.IntN(2) * radix
				radix *= limit + 1
			}
			uses = append(uses, use)
		}
		if random.IntN(2) == 0 {
			order := make([]int, len(links))
			for at := range order {
				order[at] = at
			}
			slices.SortStableFunc(order, func(a, b int) int {
				if links[a].i != links[b].i {
					return links[a].i - links[b].i
				}
				return links[a].j - links[b].j
			})
			sortedLinks, sortedUses := make([]readingLink, len(links)), make([]int, len(links))
			for at, from := range order {
				sortedLinks[at], sortedUses[at] = links[from], uses[from]
			}
			links, uses = sortedLinks, sortedUses
		}
		carry, boundary, prior := make([]int, len(links)), make([]int, len(links)), make([][]int, len(links))
		fixed := make([]bool, len(links))
		for at := range links {
			fixed[at] = uses[at] == 0 && random.IntN(4) == 0
		}
		for at, link := range links {
			if fixed[at] {
				continue
			}
			carry[at] = random.IntN(2)
			if random.IntN(3) == 0 {
				boundary[at]++
			}
			if random.IntN(4) == 0 {
				boundary[at]++
				continue
			}
			for before, other := range links {
				if other.i == link.i-1 && other.j == link.j-1 && !fixed[before] && random.IntN(2) == 0 {
					prior[at] = append(prior[at], before)
				}
			}
		}
		free := func(chain []int) []int {
			return slices.DeleteFunc(slices.Clone(chain), func(at int) bool { return fixed[at] })
		}
		rankOf := func(chain []int) readingRank {
			var rank readingRank
			set := 0
			for _, at := range chain {
				set |= 1 << at
			}
			for _, at := range chain {
				rank.weight += links[at].weight
				rank.carry += carry[at]
				rank.adjacent += boundary[at]
				if slices.ContainsFunc(prior[at], func(before int) bool { return set&(1<<before) != 0 }) {
					rank.adjacent++
				}
			}
			return rank
		}
		caps := readingCaps{limits: limits, uses: uses}
		states, ok := limits.states(int(^uint(0) >> 1))
		if !ok {
			t.Fatal("the drawn place's states exceed int")
		}
		local, ok := readingLocalize(links, caps, states, func(...int) bool { return true })
		if !ok {
			t.Fatal("the drawn place's caps could not be localized")
		}
		table := readingReadChains(rows, columns, links, local, &readingRunningWalk{meter: &readingMeter{left: int(^uint(0) >> 1)}})
		choice := readingChooseChains(columns, links, carry, prior, local, fixed, boundary)
		less := func(a, b []int) bool {
			a, b = free(a), free(b)
			for at := range min(len(a), len(b)) {
				if x, y := links[a[at]], links[b[at]]; x.i != y.i || x.j != y.j || a[at] != b[at] {
					return x.i < y.i || x.i == y.i && (x.j < y.j || x.j == y.j && a[at] < b[at])
				}
			}
			return len(a) > len(b)
		}
		optimum := make([]readingValue, states)
		for state := range optimum {
			optimum[state] = readingNone
		}
		best, chosen, chosenRank := make([][]int, states), make([][]int, states), make([]readingRank, states)
		for set := range 1 << len(links) {
			var chain []int
			value, ok, state := readingValue(0), true, 0
			for at := range links {
				if set&(1<<at) == 0 {
					continue
				}
				for _, other := range chain {
					if (links[other].i < links[at].i) != (links[other].j < links[at].j) || links[other].i == links[at].i || links[other].j == links[at].j {
						ok = false
					}
				}
				chain = append(chain, at)
				value += links[at].weight
				if state = limits.sum(state, uses[at]); state < 0 {
					ok = false
					break
				}
			}
			if !ok || value < optimum[state] {
				continue
			}
			if value > optimum[state] {
				optimum[state], best[state], chosen[state] = value, nil, nil
			}
			best[state] = append(best[state], set)
			slices.SortFunc(chain, func(a, b int) int { return links[a].i - links[b].i })
			rank := rankOf(chain)
			if len(best[state]) == 1 || rank.above(chosenRank[state]) || !chosenRank[state].above(rank) && less(chain, chosen[state]) {
				chosen[state], chosenRank[state] = chain, rank
			}
		}
		for state := range states {
			if table.profile[state] != optimum[state] {
				t.Fatalf("draw %d, links %v, uses %v, limits %v: state %d's best value %d, want %d", draw, links, uses, limits, state, table.profile[state], optimum[state])
			}
			if optimum[state] < 0 {
				continue
			}
			got := choice.chain(state)
			set := 0
			for _, at := range got {
				set |= 1 << at
			}
			if !slices.Contains(best[state], set) || !slices.Equal(free(got), free(chosen[state])) || rankOf(got) != chosenRank[state] {
				t.Fatalf("draw %d, links %v, uses %v, limits %v, carry %v, boundary %v, prior %v, fixed %v: state %d chose %v (%v), want %v (%v)",
					draw, links, uses, limits, carry, boundary, prior, fixed, state, got, rankOf(got), chosen[state], chosenRank[state])
			}
			read := table.at(state)
			on, skipped, passed := make([]bool, len(links)), make([]bool, rows), make([]bool, columns)
			for _, set := range best[state] {
				held, crossed := make([]bool, rows), make([]bool, columns)
				for at := range links {
					if set&(1<<at) != 0 {
						on[at], held[links[at].i], crossed[links[at].j] = true, true, true
					}
				}
				for row := range rows {
					skipped[row] = skipped[row] || !held[row]
				}
				for column := range columns {
					passed[column] = passed[column] || !crossed[column]
				}
			}
			if !slices.Equal(read.on, on) || !slices.Equal(read.skipped, skipped) || !slices.Equal(read.passed, passed) {
				t.Fatalf("draw %d, links %v, uses %v, limits %v: state %d: on %v skipped %v passed %v, want %v %v %v",
					draw, links, uses, limits, state, read.on, read.skipped, read.passed, on, skipped, passed)
			}
		}
	}
}

func TestAWideTablesFenwickStepsPastItsCellsChargePayOneUnitEachAndStopTheTableAtTheSpentMeter(t *testing.T) {
	t.Parallel()
	const columns, count = 1 << 16, 64
	links := make([]readingLink, count)
	for at := range links {
		links[at] = readingLink{i: at, j: at, weight: 1}
	}
	local, ok := readingLocalize(links, readingCaps{}, 1, func(...int) bool { return true })
	if !ok {
		t.Fatal("the place's caps could not be localized")
	}
	read := func(left int) (*readingChainTable, *readingMeter, *readingWalks) {
		walks := &readingWalks{}
		meter := &readingMeter{left: left, walks: walks}
		fenwick, ok := meter.chargeRunningWalk(local.states(), len(links), readingReadCharge)
		if !ok {
			t.Fatalf("%d units do not hold the cells' charge", left)
		}
		return readingReadChains(count, columns, links, local, &fenwick), meter, walks
	}
	const plenty = 1 << 20
	paid := local.states() * count * readingReadCharge
	table, meter, walks := read(plenty)
	if table == nil {
		t.Fatalf("with %d units the table stopped after %d steps", plenty, walks.visited)
	}
	if walks.visited <= paid {
		t.Fatalf("the Fenwick walks took %d steps, want more than the %d units the cells pay", walks.visited, paid)
	}
	if spent := plenty - meter.left; spent != walks.visited || walks.charged != walks.visited || walks.overdrawn != 0 {
		t.Errorf("the Fenwick walks took %d steps and the table spent %d units, %d charged to the walks and %d steps past them; want one unit a step",
			walks.visited, spent, walks.charged, walks.overdrawn)
	}
	short := paid + (walks.visited-paid)/2
	if table, meter, walks := read(short); table != nil || !meter.spent || meter.left != 0 || walks.visited != short {
		t.Errorf("with %d units the table stood %t, the meter spent %t with %d units left, after %d steps; want the table stopped at the spent meter after one step a unit",
			short, table != nil, meter.spent, meter.left, walks.visited)
	}
}
