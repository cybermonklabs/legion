//go:build testhooks

package mentions

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

func headWork() uint64 { return headBytes.Load() }

func TestHeadRefsCostsTheSameOnABodyOfAnyLength(t *testing.T) {
	keys := strings.Repeat("CORE-1 ", (1<<20)/len("CORE-1 "))
	const link = "[x](dispatch://CORE-1)"
	links := strings.Repeat(link, (1<<20)/len(link))
	if got, want := HeadRefs(links, 160, "…", text.Origins{}), strings.Repeat(link, 7)+"…"; got != want {
		t.Fatalf("the first cut of a line of links = %q, want %q: the cut did not read the links", got, want)
	}
	origins := text.NewOrigins("https://dispatch.example")
	for _, body := range []struct{ name, text string }{{"links", links}, {"link tails", linkTails}, {"keys", keys}} {
		short := body.text[:4<<10]
		for cut := range 50 {
			limit, ellipsis := 160+cut*7, []string{"…", ""}[cut%2]
			before := headWork()
			HeadRefs(short, limit, ellipsis, origins)
			want := headWork() - before
			before = headWork()
			HeadRefs(body.text, limit, ellipsis, origins)
			read := headWork() - before
			if read != want {
				t.Fatalf("a line of %d bytes of %s cut at %d runes: the cut read %d bytes, where the same cut of its first %d bytes read %d; want the same",
					len(body.text), body.name, limit, read, len(short), want)
			}
			if window := uint64(len(text.HeadRunes(body.text, limit+longestWholeReferenceRunes))); read < 2*window {
				t.Fatalf("a line of %d bytes of %s cut at %d runes: the cut read %d bytes; want at least %d, its %d-byte window twice over: a read the cut made is not counted",
					len(body.text), body.name, limit, read, 2*window, window)
			}
		}
	}
}
