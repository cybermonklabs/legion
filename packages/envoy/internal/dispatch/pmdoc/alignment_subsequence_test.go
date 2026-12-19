package pmdoc

import (
	"math/rand/v2"
	"slices"
	"testing"
)

// tableSubsequence is the longest common subsequence of next and live that a walk of the table of
// suffix lengths takes from the start, over the keys both hold: pair two equal keys, else step
// past next's key where that keeps the longest length, else past live's.
func tableSubsequence(next, live []int) []anchorPlace {
	var nextAt, liveAt []int
	for index, key := range next {
		if slices.Contains(live, key) {
			nextAt = append(nextAt, index)
		}
	}
	for index, key := range live {
		if slices.Contains(next, key) {
			liveAt = append(liveAt, index)
		}
	}
	n, m := len(nextAt), len(liveAt)
	longest := make([][]int, n+1)
	for i := range longest {
		longest[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if next[nextAt[i]] == live[liveAt[j]] {
				longest[i][j] = longest[i+1][j+1] + 1
			} else {
				longest[i][j] = max(longest[i+1][j], longest[i][j+1])
			}
		}
	}
	var pairs []anchorPlace
	for i, j := 0, 0; i < n && j < m; {
		switch {
		case next[nextAt[i]] == live[liveAt[j]]:
			pairs = append(pairs, anchorPlace{next: nextAt[i], live: liveAt[j]})
			i, j = i+1, j+1
		case longest[i+1][j] >= longest[i][j+1]:
			i++
		default:
			j++
		}
	}
	return pairs
}

// The front walk over Myers' layers takes the very pairs the table walk takes, on runs drawn from
// few keys, where ties are the rule, on long runs of two keys, where the distance is large and the
// layers are recomputed from their checkpoints many times, and on runs that share few keys.
func TestTheFrontSubsequenceTakesTheTableWalksPairs(t *testing.T) {
	rng := rand.New(rand.NewPCG(7439, 3))
	draw := func(length, keys int) []int {
		run := make([]int, length)
		for index := range run {
			run[index] = rng.IntN(keys)
		}
		return run
	}
	check := func(next, live []int) {
		t.Helper()
		if got, want := frontSubsequence(next, live), tableSubsequence(next, live); !slices.Equal(got, want) {
			t.Fatalf("frontSubsequence(%v, %v) = %v, want the table walk's %v", next, live, got, want)
		}
	}
	for range 20_000 {
		check(draw(rng.IntN(12), 1+rng.IntN(3)), draw(rng.IntN(12), 1+rng.IntN(3)))
	}
	for range 200 {
		check(draw(150+rng.IntN(100), 2), draw(150+rng.IntN(100), 2))
		check(draw(200, 40), draw(200, 40))
	}
}
