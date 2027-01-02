package text

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text/smalltextcases"
)

func TestCodeRangesHoldTheKeysInCodeOfTheSmallTexts(t *testing.T) {
	for _, c := range smalltextcases.Read(t, "testdata/cases/small-texts.json") {
		want := c.GoCopy
		var read []string
		ranges := CodeRanges(c.Text)
		for at := range len(c.Text) {
			if strings.HasPrefix(c.Text[at:], "CORE-") && InCode(ranges, at) {
				read = append(read, c.Text[at:at+len("CORE-1")])
			}
		}
		if !slices.Equal(read, want.Code) {
			t.Errorf("%s: CodeRanges(%q) holds the keys %q, want %q", c.Name, c.Text, read, want.Code)
		}
	}
}
