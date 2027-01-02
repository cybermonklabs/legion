package itemblocks

import (
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestZZ(t *testing.T) {
	alphabet := []string{" ", "  ", "    ", "\t", "\r", "\r", "\n", "\n", "\n\n", "\r\n", "\f", "\v", "\x00", "\ufeff", "\u0085", "\u00a0", "\u2028", "-", "- ", "1. ", "> ", "# ", "#", "`", "```", "~~~", "| a |", "|---|", ":", "::", ":::", ":::ask{#q1}", "::::callout{#k}", "[1]:", " /u", "[^1]: ", "x", "y", "<!--", "-->", "<div>", "</div>", "\\", "=", "===", "---", "&nbsp;", "{", "}", "*", "_", "\x80", "$$"}
	deadline := time.Now().Add(9 * time.Minute)
	var guard sync.Mutex
	var failed []string
	total := 0
	var group sync.WaitGroup
	for worker := range 8 {
		group.Go(func() {
			draw := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), uint64(worker)))
			count := 0
			for time.Now().Before(deadline) {
				count++
				var made strings.Builder
				for range 1 + draw.IntN(10) {
					made.WriteString(alphabet[draw.IntN(len(alphabet))])
				}
				body := made.String()
				var hashes []string
				var want []Span
				for _, block := range Split(body) {
					hashes, want = append(hashes, block.Hash), append(want, Span{From: block.From, To: block.To})
				}
				starts := firstLines(body)[:1]
				if strings.HasPrefix(body, "\ufeff") {
					starts = firstLines(body)[:2]
				}
				found := false
				for _, start := range starts {
					if spans, ok := placeFrom(body, start, hashes); ok {
						found = slices.Equal(spans, want)
						break
					}
				}
				if !found {
					guard.Lock()
					failed = append(failed, body)
					guard.Unlock()
				}
			}
			guard.Lock()
			total += count
			guard.Unlock()
		})
	}
	group.Wait()
	slices.SortFunc(failed, func(a, b string) int { return len(a) - len(b) })
	t.Logf("ZZ %d texts, %d not found", total, len(failed))
	for index, body := range failed {
		if index == 25 {
			break
		}
		t.Errorf("ZZ not found: %q, want %v", body, Split(body))
	}
}
