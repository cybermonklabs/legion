package pmdoc

import (
	"fmt"
	"strings"
	"testing"
)

// longProse is a long design document of many small blocks - a heading, a paragraph and a short
// list in each section - of about 256 KiB: the largest such document the parser's element limit
// reads, which the review of cut 4 (#10402) measured RenderWithLayout on.
func longProse(tb testing.TB) *Node {
	tb.Helper()
	var markdown strings.Builder
	for section := 0; markdown.Len() < 256<<10; section++ {
		fmt.Fprintf(&markdown, "## Section %d\n\nThis is paragraph %d with *emphasis*, `code` and a [link](https://example.com/%d). It runs on for a while to look like prose in a long design document.\n\n- first item %d\n- second item %d\n\n", section, section, section, section, section)
	}
	doc, err := Parse(markdown.String())
	if err != nil {
		tb.Fatalf("parse the long prose: %v", err)
	}
	return doc
}

// BenchmarkRenderWithLayoutOfLongProse is what a room's load and every whole render of a write
// pay for a long document: the render alone, and the render with its layout, which records no
// block's measure (Layout.MeasureBlocks) and so costs what the render costs.
func BenchmarkRenderWithLayoutOfLongProse(b *testing.B) {
	doc := longProse(b)
	b.Run("Render", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := Render(doc); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("RenderWithLayout", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, _, _, err := RenderWithLayout(doc); err != nil {
				b.Fatal(err)
			}
		}
	})
}
