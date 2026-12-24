package pmdoc

import (
	"math/rand/v2"
	"testing"
	"time"
)

func TestZZChainCosts(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for _, columns := range []int{4, 16, 64, 256, 1024, 4096} {
		var links []readingLink
		for i := range columns {
			for range 4 {
				links = append(links, readingLink{i: i, j: random.IntN(columns), weight: readingValue(1 + random.IntN(3))})
			}
		}
		order := readingRowOrder(links, make([]int, len(links)))
		sorted := make([]readingLink, len(links))
		for at, index := range order {
			sorted[at] = links[index]
		}
		local, _ := readingLocalize(sorted, readingCaps{}, 1, func(...int) bool { return true })
		carry, boundary, prior, fixed := make([]int, len(sorted)), make([]int, len(sorted)), make([][]int, len(sorted)), make([]bool, len(sorted))
		repeats := max(1, 400_000/len(sorted))
		started := time.Now()
		for range repeats {
			readingReadChains(columns, columns, sorted, local)
		}
		read := time.Since(started)
		started = time.Now()
		for range repeats {
			readingChooseChains(columns, sorted, carry, prior, local, fixed, boundary)
		}
		choose := time.Since(started)
		perLink := func(d time.Duration) float64 { return float64(d.Nanoseconds()) / float64(repeats*len(sorted)) }
		t.Logf("columns %5d links %6d: read %.1f ns/link, choose %.1f ns/link", columns, len(sorted), perLink(read), perLink(choose))
	}
}
