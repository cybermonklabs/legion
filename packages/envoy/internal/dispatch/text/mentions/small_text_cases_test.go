package mentions

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text/smalltextcases"
)

func TestLinkRangesReadTheLinksOfTheSmallTexts(t *testing.T) {
	for _, c := range smalltextcases.Read(t, "../testdata/cases/small-texts.json") {
		want := c.GoCopy
		var read []string
		for _, link := range linkRanges(c.Text) {
			read = append(read, c.Text[link.open:link.close])
		}
		if !slices.Equal(read, want.Links) {
			t.Errorf("%s: linkRanges(%q) reads the links %q, want %q", c.Name, c.Text, read, want.Links)
		}
	}
}
