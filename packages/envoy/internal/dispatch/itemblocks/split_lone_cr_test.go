package itemblocks

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// storedCut is what a reader takes from one of Split's blocks: its type, its text, and the bytes
// of the stored body it was cut from.
type storedCut struct {
	Type, Text string
	From, To   int
}

func storedCuts(blocks []Block) []storedCut {
	cuts := make([]storedCut, len(blocks))
	for index, block := range blocks {
		cuts[index] = storedCut{block.Type, block.Text, block.From, block.To}
	}
	return cuts
}

// loneCRsAsLineFeeds is text with each carriage return that no line feed follows written as a
// line feed. Both are one byte, so every offset into text stands at the same place in the copy,
// and a CR LF stays the two bytes it is.
func loneCRsAsLineFeeds(text string) string {
	copied := []byte(text)
	for index, char := range copied {
		if char == '\r' && (index+1 == len(copied) || copied[index+1] != '\n') {
			copied[index] = '\n'
		}
	}
	return string(copied)
}

// A lone carriage return ends a line, as it does in CommonMark and in the browser's reader, so
// Split cuts a stored body that holds one into the blocks of its line-feed reading: the same types
// at the same bytes. Each block is still the stored body's own slice, its lone CRs included, and a
// CR LF counts as the two bytes it is, so a block after one starts where the stored body has it.
// A body that pmdoc refuses with its lone CRs read as text and with them read as line feeds splits
// at its blank lines, and a line that only a lone CR ends is one of them.
func TestSplitReadsLoneCREndingsWithoutMovingStoredBytes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, body string
		refused    bool
		want       []storedCut
	}{
		{
			name: "a paragraph and a heading", body: "a\r\r# h\r",
			want: []storedCut{{"paragraph", "a", 0, 1}, {"heading", "# h", 3, 6}},
		},
		{
			// The CR LF before the heading and the one before the quote are two bytes each.
			name: "lone CRs beside CR LFs", body: "a\r\n\r# h\r\n\r> q\r",
			want: []storedCut{{"paragraph", "a", 0, 1}, {"heading", "# h", 4, 7}, {"blockquote", "> q", 10, 13}},
		},
		{
			name: "a block of HTML pmdoc refuses", body: "<div>\rfirst\r\rAfter\r", refused: true,
			want: []storedCut{{"text", "<div>\rfirst", 0, 11}, {"text", "After", 13, 18}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			lineFeeds := loneCRsAsLineFeeds(row.body)
			wantLineFeeds := make([]storedCut, len(row.want))
			for index, cut := range row.want {
				if row.body[cut.From:cut.To] != cut.Text {
					t.Fatalf("%q[%d:%d] is %q, not the text %q the row names", row.body, cut.From, cut.To, row.body[cut.From:cut.To], cut.Text)
				}
				cut.Text = loneCRsAsLineFeeds(cut.Text)
				wantLineFeeds[index] = cut
			}
			if row.refused {
				for _, text := range []string{row.body, lineFeeds} {
					_, parseErr := pmdoc.Parse(text)
					_, _, startsErr := pmdoc.ParseWithSourceStarts(text)
					if parseErr == nil || startsErr == nil {
						t.Fatalf("pmdoc.Parse(%q) = %v and pmdoc.ParseWithSourceStarts = %v, want both to refuse the text", text, parseErr, startsErr)
					}
				}
			}
			if got := storedCuts(mustSplit(t, row.body)); !reflect.DeepEqual(got, row.want) {
				t.Errorf("Split(%q)\n got: %#v\nwant: %#v", row.body, got, row.want)
			}
			if got := storedCuts(mustSplit(t, lineFeeds)); !reflect.DeepEqual(got, wantLineFeeds) {
				t.Errorf("Split(%q), the line-feed reading\n got: %#v\nwant: %#v", lineFeeds, got, wantLineFeeds)
			}
		})
	}
}
