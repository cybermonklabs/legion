//go:build testhooks

package pmdoc

import (
	"fmt"
	"sync/atomic"
	"testing"
)

//nolint:paralleltest // it reads DisplayTreeBuilds, the whole process's count of display trees built, which a parallel test's read would add to.
func TestDisplayTreeBuildsCountsTheReadsAndNotTheSnippets(t *testing.T) {
	markdown := fmt.Sprintf("A line counted by the display tree build counter and read nowhere else, run %d.\n",
		displayTreeBuildsRuns.Add(1))
	before := DisplayTreeBuilds()
	DisplayJSONWithout(markdown, DisplayLatest, nil)
	if built := DisplayTreeBuilds() - before; built != 1 {
		t.Errorf("a text no cache held was built %d times, want 1", built)
	}
	DisplayJSONWithout(markdown, DisplayLatest, nil)
	if built := DisplayTreeBuilds() - before; built != 1 {
		t.Errorf("a second read of one text left the count at %d builds, want 1", built)
	}
	DisplaySnippetJSON("A snippet of the same kind of line", "\uE000", "\uE001", DisplayLatest)
	if built := DisplayTreeBuilds() - before; built != 1 {
		t.Errorf("a snippet left the count at %d builds, want the 1 the text cost", built)
	}
}

var displayTreeBuildsRuns atomic.Int64

//nolint:paralleltest // useEmptyDisplayCache replaces the process's display cache.
func TestDisplayJSONBoundedColdAndWarmLimits(t *testing.T) {
	useEmptyDisplayCache(t, 1<<20)
	const markdown = "[**x**](https://example.test/?a=1&b=2)"
	const want = `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"x","marks":[{"type":"link","attrs":{"href":"https://example.test/?a=1\u0026b=2"}},{"type":"strong","attrs":{"marker":"*"}}]}]}]}`
	const exactBytes = 207
	for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion, DisplayBody} {
		sum := TextSum(markdown)
		if _, held := HeldDisplayTreeUnder(ServedSchema(), sum, mode); held {
			t.Fatalf("mode %d started warm", mode)
		}
		if got, fits := keptBoundedDisplay(markdown, mode, exactBytes-1); fits || got != nil {
			t.Fatalf("mode %d cold refusal: got %s, fits %v", mode, got, fits)
		}
		if _, held := HeldDisplayTreeUnder(ServedSchema(), sum, mode); held {
			t.Fatalf("mode %d cached a refused tree", mode)
		}
		got, fits := keptBoundedDisplay(markdown, mode, exactBytes)
		if !fits || string(got) != want || len(got) != exactBytes {
			t.Fatalf("mode %d exact fit: got %s (%d bytes), fits %v", mode, got, len(got), fits)
		}
		held, ok := HeldDisplayTreeUnder(ServedSchema(), sum, mode)
		if !ok || len(held) != exactBytes || &held[0] != &got[0] {
			t.Fatalf("mode %d did not cache the complete fitting tree", mode)
		}
		builds := DisplayTreeBuilds()
		if got, fits := keptBoundedDisplay(markdown, mode, exactBytes-1); fits || got != nil {
			t.Fatalf("mode %d warm refusal: got %s, fits %v", mode, got, fits)
		}
		if DisplayTreeBuilds() != builds {
			t.Fatalf("mode %d rebuilt an oversized cached tree", mode)
		}
		again, fits := keptBoundedDisplay(markdown, mode, exactBytes)
		if !fits || &again[0] != &held[0] {
			t.Fatalf("mode %d did not reuse the fitting cached tree", mode)
		}
		if normal := DisplayJSONWithout(markdown, mode, nil); string(normal) != want {
			t.Fatalf("mode %d refusal changed unbounded output: %s", mode, normal)
		}
		const storedMarkdown = markdown + "\n"
		storedSum := TextSum(storedMarkdown)
		PutStoredDisplayTreeUnder(ServedSchema(), storedSum, mode, held)
		if got, fits := keptBoundedDisplay(storedMarkdown, mode, exactBytes-1); fits || got != nil {
			t.Fatalf("mode %d oversized stored cache entry: got %s, fits %v", mode, got, fits)
		}
		if got, fits := keptBoundedDisplay(storedMarkdown, mode, exactBytes); !fits || &got[0] != &held[0] {
			t.Fatalf("mode %d did not reuse a fitting stored cache entry", mode)
		}
	}
}
