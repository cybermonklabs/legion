package itemblocks

import (
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text/smalltextcases"
)

func TestSplitAndCheckReadTheSmallTexts(t *testing.T) {
	for _, c := range smalltextcases.Read(t, "../text/testdata/cases/small-texts.json") {
		want := c.GoCopy
		var blocks [][2]string
		for _, block := range splitOf(t, c.Text) {
			blocks = append(blocks, [2]string{block.Type, block.Text})
		}
		if !slices.Equal(blocks, want.Blocks) {
			t.Errorf("%s: Split(%q) reads the blocks %q, want %q", c.Name, c.Text, blocks, want.Blocks)
		}
		var decision [2]string
		var held *DecisionBlock
		if err := Check(t.Context(), nil, "body", c.Text); errors.As(err, &held) {
			decision = [2]string{strconv.Itoa(held.Position), held.Type}
		} else if err != nil {
			t.Errorf("%s: Check(%q) = %v, want no error but one for an ask block", c.Name, c.Text, err)
		}
		if decision != want.Decision {
			t.Errorf("%s: Check(%q) finds an ask block in %q, want %q", c.Name, c.Text, decision, want.Decision)
		}
	}
}
