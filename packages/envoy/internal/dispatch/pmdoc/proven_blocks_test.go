package pmdoc

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

func readsBlocksOfAnyLengthOf(start *Node, rendered *RenderedDocument) *WrittenReadBack {
	linesOfNoBlock := strings.Repeat("\n", 2*len(rendered.Markdown))
	longer := *rendered
	longer.Markdown += linesOfNoBlock
	return ReadBacksOf(start, &longer)
}

func sharingUnchangedBlocks(before, after *Node) *Node {
	held := map[string]*Node{}
	for _, block := range before.Children {
		held[block.ID()] = block
	}
	shared := &Node{Type: after.Type, Attrs: after.Attrs, Children: slices.Clone(after.Children)}
	for index, block := range shared.Children {
		if same := held[block.ID()]; same != nil && same.EqualWithBlockIDs(block) {
			shared.Children[index] = same
		}
	}
	return shared
}

//nolint:paralleltest // it replaces the default logger with logtest.SetDefault.
func TestTheChangedBlocksAnswerForTheOperationsOfAnEdit(t *testing.T) {
	logtest.SetDefault(t, &logtest.Recorder{})
	editor := &blockEditor{t: t, random: rand.New(rand.NewPCG(7430, 1))}
	taken, refused, byBlocks := 0, 0, 0
	for index, before := range joinedCorpora(t, editor.mint) {
		start, rendered := readWhole(t, fmt.Sprintf("corpus %d", index), before)
		if !rendered || !start.Layout.reading.Known() {
			continue
		}
		kept := readsBlocksOfAnyLengthOf(before, start)
		for step := range 5 {
			edited, kinds := editor.edit(before, 1+editor.random.IntN(2))
			after := sharingUnchangedBlocks(before, edited)
			if after.Validate() != nil {
				break
			}
			kept.Tree = nil
			got, want := RefuseMisreadWrite(before, after, kept), RefuseMisreadWrite(before, after, nil)
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("corpus %d, step %d, %v: the changed blocks answer %v, the whole document %v", index, step, kinds, got, want)
			}
			if want != nil {
				refused++
				continue
			}
			taken++
			if kept.Tree == nil {
				byBlocks++
			}
			before = after
		}
	}
	t.Logf("%d operations taken, %d of them by their changed blocks, and %d refused", taken, byBlocks, refused)
	if taken < 500 || 3*byBlocks < taken || refused < 10 {
		t.Errorf("%d operations were taken, %d of them by their changed blocks, and %d refused; want at least 500, a third of them, and 10", taken, byBlocks, refused)
	}
}
