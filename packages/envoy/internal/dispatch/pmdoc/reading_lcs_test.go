package pmdoc

import (
	"math/rand/v2"
	"slices"
	"testing"
)

func lcsLength(n, m int, equal func(x, y int) bool) int {
	table := make([][]int, n+1)
	for x := range table {
		table[x] = make([]int, m+1)
	}
	for x := n - 1; x >= 0; x-- {
		for y := m - 1; y >= 0; y-- {
			if equal(x, y) {
				table[x][y] = table[x+1][y+1] + 1
			} else {
				table[x][y] = max(table[x+1][y], table[x][y+1])
			}
		}
	}
	return table[0][0]
}

func TestThePairsInEveryLongestCommonSubsequenceAreTheOnesNoLongestOneLeavesOut(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(7439, 1))
	compared, retried := 0, 0
	for range 20_000 {
		alphabet := 1 + rng.IntN(3)
		draw := func() []int {
			list := make([]int, rng.IntN(10))
			for at := range list {
				list[at] = rng.IntN(alphabet)
			}
			return list
		}
		a, b := draw(), draw()
		equal := func(x, y int) bool { return a[x] == b[y] }
		total := lcsLength(len(a), len(b), equal)
		var want [][2]int
		for x := range a {
			for y := range b {
				without := func(i, j int) bool { return equal(i, j) && (i != x || j != y) }
				if equal(x, y) && lcsLength(len(a), len(b), without) < total {
					want = append(want, [2]int{x, y})
				}
			}
		}
		bands := 0
		got := lcsInEvery(len(a), len(b), equal, func(int) bool {
			bands++
			return true
		})
		if !slices.Equal(got, want) {
			t.Fatalf("%v and %v: every longest common subsequence holds %v, want %v", a, b, got, want)
		}
		if len(want) > 0 {
			if refused := lcsInEvery(len(a), len(b), equal, func(int) bool { return false }); refused != nil {
				t.Fatalf("%v and %v: with every band refused the pairs are %v, want none", a, b, refused)
			}
		}
		compared++
		if bands > 1 {
			retried++
		}
	}
	if retried == 0 {
		t.Fatalf("none of the %d pairs of lists read a second band, so the wider band is untested", compared)
	}
}
