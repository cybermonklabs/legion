package pmdoc

import (
	"os"
	"testing"
)

func TestZZGapWhy(t *testing.T) {
	first, _ := os.ReadFile(os.Getenv("ZZ_REPLAY") + "/first.md")
	second, _ := os.ReadFile(os.Getenv("ZZ_REPLAY") + "/second.md")
	parsed, _ := Parse(string(first))
	_, _, live := writeLiveDocument(t, parsed)
	live = StripAnchorMarks(live)
	next, _ := parseUnstamped(LineFeeds(string(second)), NewWriteBudget())
	a := newAligner(live, next, writtenBlockIDs(next), alignBudget)
	r := a.align(live, next)
	xs, ys := live.Children, next.Children
	at := map[*Node]int{}
	for j, y := range ys {
		at[y] = j
	}
	liveAt := map[*Node]int{}
	for i, x := range xs {
		liveAt[x] = i
	}
	carriedBy := map[*Node]*Node{}
	for held, pair := range a.pairs {
		if pair.carry != nil {
			carriedBy[pair.carry] = held
		}
	}
	type anchor struct{ i, j int }
	var anchors []anchor
	for i, x := range xs {
		k, known := 0, false
		for index, block := range r.live.blocks {
			if block == x {
				k, known = index, true
				break
			}
		}
		if !known || r.forced[k] < 0 {
			continue
		}
		if j, inside := at[r.next.blocks[r.forced[k]]]; inside {
			anchors = append(anchors, anchor{i, j})
		}
	}
	bad := 0
	for k := 1; k < len(anchors); k++ {
		p, q := anchors[k-1], anchors[k]
		if q.i-p.i != q.j-p.j || q.j < p.j {
			continue
		}
		for offset := 1; offset < q.i-p.i; offset++ {
			x, y := xs[p.i+offset], ys[p.j+offset]
			if !unchangedNode(y, x) || a.pairs[x].carry == y {
				continue
			}
			bad++
			to := a.pairs[x].carry
			from := carriedBy[y]
			t.Logf("gap live %d / uploaded %d (%s): live carries to uploaded %d, uploaded takes live %d", p.i+offset, p.j+offset, x.Type, at[to], liveAt[from])
		}
	}
	t.Logf("%d in-place gap pairs without their carry; %d anchors", bad, len(anchors))
}
