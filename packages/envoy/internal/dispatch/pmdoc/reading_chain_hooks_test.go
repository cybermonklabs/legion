//go:build testhooks

package pmdoc

import "testing"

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
		meter := &readingMeter{left: left, readingCounts: readingCounts{walks: walks}}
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
