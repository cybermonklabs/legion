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
		carry, led, prior := make([]int, len(links)), make([]bool, len(links)), make([][]int, len(links))
		for at, link := range links {
			carry[at], led[at] = random.IntN(2), random.IntN(3) == 0
			for before, other := range links {
				if other.i == link.i-1 && other.j == link.j-1 && !led[at] && random.IntN(2) == 0 {
					prior[at] = append(prior[at], before)
				}
			}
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
		table := readingReadChains(rows, columns, links, local)
		choice := readingChooseChains(columns, links, carry, led, prior, local)
		less := func(a, b []int) bool {
			for at := range min(len(a), len(b)) {
				if x, y := links[a[at]], links[b[at]]; x.i != y.i || x.j != y.j || a[at] != b[at] {
					return x.i < y.i || x.i == y.i && (x.j < y.j || x.j == y.j && a[at] < b[at])
				}
			}
			return len(a) < len(b)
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
			rank := readingRank{weight: value}
			for _, at := range chain {
				rank.carry += carry[at]
				if led[at] || slices.ContainsFunc(prior[at], func(before int) bool { return set&(1<<before) != 0 }) {
					rank.adjacent++
				}
			}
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
			if got := choice.chain(state); !slices.Equal(got, chosen[state]) || choice.rank(state) != chosenRank[state] {
				t.Fatalf("draw %d, links %v, uses %v, limits %v, carry %v, led %v, prior %v: state %d chose %v (%v), want %v (%v)",
					draw, links, uses, limits, carry, led, prior, state, got, choice.rank(state), chosen[state], chosenRank[state])
			}
			got := table.at(state)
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
			if !slices.Equal(got.on, on) || !slices.Equal(got.skipped, skipped) || !slices.Equal(got.passed, passed) {
				t.Fatalf("draw %d, links %v, uses %v, limits %v: state %d: on %v skipped %v passed %v, want %v %v %v",
					draw, links, uses, limits, state, got.on, got.skipped, got.passed, on, skipped, passed)
			}
		}
	}
}

func TestTheBestAssignmentsOfARunAreThoseOfEveryAssignmentOfItsEdges(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(7439, 3))
	for draw := range 3_000 {
		rows, columns := random.IntN(5), random.IntN(5)
		var edges []readingLink
		for i := range rows {
			for j := range columns {
				if random.IntN(3) > 0 {
					edges = append(edges, readingLink{i: i, j: j, weight: readingValue(1 + random.IntN(4))})
				}
			}
		}
		optimum, partners := readingBestAssignments(rows, columns, edges)
		want, wantPartners := readingValue(-1), make([]map[int]bool, rows)
		var walk func(at int, used int, value readingValue, taken []int)
		walk = func(at int, used int, value readingValue, taken []int) {
			if at == len(edges) {
				if value > want {
					want = value
					for i := range wantPartners {
						wantPartners[i] = map[int]bool{}
					}
				}
				if value == want {
					for i := range rows {
						wantPartners[i][taken[i]] = true
					}
				}
				return
			}
			walk(at+1, used, value, taken)
			edge := edges[at]
			if taken[edge.i] < 0 && used&(1<<edge.j) == 0 {
				taken[edge.i] = edge.j
				walk(at+1, used|(1<<edge.j), value+edge.weight, taken)
				taken[edge.i] = -1
			}
		}
		taken := make([]int, rows)
		for i := range taken {
			taken[i] = -1
		}
		walk(0, 0, 0, taken)
		if optimum != want {
			t.Fatalf("draw %d, edges %v: optimum %d, want %d", draw, edges, optimum, want)
		}
		for i := range rows {
			got := map[int]bool{}
			for _, column := range partners[i] {
				got[column] = true
			}
			if len(got) != len(wantPartners[i]) {
				t.Fatalf("draw %d, edges %v: row %d takes %v in best assignments, want %v", draw, edges, i, got, wantPartners[i])
			}
			for column := range wantPartners[i] {
				if !got[column] {
					t.Fatalf("draw %d, edges %v: row %d takes %v in best assignments, want %v", draw, edges, i, got, wantPartners[i])
				}
			}
		}
	}
}
