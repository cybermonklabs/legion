package pmdoc

import (
	"fmt"
	"maps"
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
	return ValidDocument{doc: start}.ReadBacksOf(&longer)
}

func placesChanged(before, after []*Node) []changedPlace {
	places, _ := changedPlaces(before, after, blockRuns(before, after), nil)
	return places
}

func checksWhatItsOperationRead(t *testing.T, name string, end *RenderedDocument, kept *WrittenReadBack) bool {
	t.Helper()
	start := kept.proven.rendered
	if kept.Tree != nil || kept.refused != nil || start == nil || !end.Layout.reading.Known() {
		return false
	}
	places := placesChanged(start.Tree.Children, end.Tree.Children)
	read := maps.Clone(kept.proven.read)
	if !start.ReadChanges(end, start.RunsTo(end.Tree), kept).Known() {
		t.Errorf("%s: the changed blocks decide the operation and not the check of the edit", name)
	}
	more := 0
	for text := range kept.proven.read {
		if _, held := read[text]; !held {
			more++
		}
	}
	if more > len(places) {
		t.Errorf("%s: after the operation has read its parts, the check of the edit reads %d more, want at most the old text of each of the %d changed places", name, more, len(places))
	}
	return true
}

func TestAPartThatFailsToReadLeavesNoOlderOneHeld(t *testing.T) {
	t.Parallel()
	proven := &provenBlocks{rendered: &RenderedDocument{Markdown: "A short text.\n"}}
	failing := documentText{markdown: "It names nothing.\n", standIns: []string{"named"}}
	for at := range 20 {
		text := documentText{markdown: fmt.Sprintf("The text of operation %d.\n", at)}
		if _, ok := proven.partsOf([]documentText{text, failing}); ok {
			t.Fatal("a part whose stand-ins no mark names is read, want none")
		}
		if proven.held != len(text.markdown) || len(proven.read) != 1 {
			t.Fatalf("after operation %d, %d texts of %d bytes are held, want its own text alone", at, len(proven.read), proven.held)
		}
	}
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
			after, kinds := editor.edit(before, 1+editor.random.IntN(2))
			if step%2 == 0 {
				after = sharingUnchangedBlocks(before, after)
			}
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

func TestTheMarkersBeforeABlockAreCountedOnFromTheLastOne(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(7430, 9))
	kinds := []string{"bullet_list", "ordered_list", "paragraph", "heading"}
	compared := 0
	for range 200 {
		blocks := make([]*Node, 1+random.IntN(40))
		for index := range blocks {
			kind := kinds[random.IntN(len(kinds))]
			if kind == "heading" && random.IntN(3) > 0 {
				kind = "bullet_list"
			}
			blocks[index] = &Node{Type: kind}
		}
		running := markersOf{blocks: blocks}
		var whole listMarkers
		asked := 0
		for index, block := range blocks {
			if random.IntN(3) == 0 {
				if got := running.before(index); got != whole {
					t.Fatalf("before block %d of %d, asked %d times, the markers are %+v, want %+v", index, len(blocks), asked, got, whole)
				}
				asked++
				compared++
			}
			whole.next(writtenClass(block))
		}
	}
	if compared < 500 {
		t.Errorf("compared %d places, want 500", compared)
	}
}
