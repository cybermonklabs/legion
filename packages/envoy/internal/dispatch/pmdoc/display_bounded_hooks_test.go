//go:build testhooks

package pmdoc

import "testing"

const displayWorkCounted = true

func displayWorkSoFar() displayWork {
	return displayWork{nodes: int(displayNodes.Load()), bytes: int(displayBytes.Load())}
}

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
		if got, fits := DisplayJSONBounded(markdown, mode, exactBytes-1); fits || got != nil {
			t.Fatalf("mode %d cold refusal: got %s, fits %v", mode, got, fits)
		}
		if _, held := HeldDisplayTreeUnder(ServedSchema(), sum, mode); held {
			t.Fatalf("mode %d cached a refused tree", mode)
		}
		got, fits := DisplayJSONBounded(markdown, mode, exactBytes)
		if !fits || string(got) != want || len(got) != exactBytes {
			t.Fatalf("mode %d exact fit: got %s (%d bytes), fits %v", mode, got, len(got), fits)
		}
		held, ok := HeldDisplayTreeUnder(ServedSchema(), sum, mode)
		if !ok || len(held) != exactBytes || &held[0] != &got[0] {
			t.Fatalf("mode %d did not cache the complete fitting tree", mode)
		}
		builds := DisplayTreeBuilds()
		if got, fits := DisplayJSONBounded(markdown, mode, exactBytes-1); fits || got != nil {
			t.Fatalf("mode %d warm refusal: got %s, fits %v", mode, got, fits)
		}
		if DisplayTreeBuilds() != builds {
			t.Fatalf("mode %d rebuilt an oversized cached tree", mode)
		}
		again, fits := DisplayJSONBounded(markdown, mode, exactBytes)
		if !fits || &again[0] != &held[0] {
			t.Fatalf("mode %d did not reuse the fitting cached tree", mode)
		}
		if normal := DisplayJSONWithout(markdown, mode, nil); string(normal) != want {
			t.Fatalf("mode %d refusal changed unbounded output: %s", mode, normal)
		}
		const storedMarkdown = markdown + "\n"
		storedSum := TextSum(storedMarkdown)
		PutStoredDisplayTreeUnder(ServedSchema(), storedSum, mode, held)
		if got, fits := DisplayJSONBounded(storedMarkdown, mode, exactBytes-1); fits || got != nil {
			t.Fatalf("mode %d oversized stored cache entry: got %s, fits %v", mode, got, fits)
		}
		if got, fits := DisplayJSONBounded(storedMarkdown, mode, exactBytes); !fits || &got[0] != &held[0] {
			t.Fatalf("mode %d did not reuse a fitting stored cache entry", mode)
		}
	}
}
