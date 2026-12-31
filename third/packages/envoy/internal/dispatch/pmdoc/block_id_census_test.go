package pmdoc

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func liveBlockIDCensus(t *testing.T, tree *Node) (*Node, BlockIDCensus) {
	t.Helper()
	doc, fragment := writeTree(t, tree)
	var whole *Node
	var census BlockIDCensus
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		var err error
		whole, err = ReadInTransaction(txn, fragment)
		if err != nil {
			return err
		}
		finder := NewLiveFinder(txn, fragment)
		census, err = finder.BlockIDCensus()
		if finder.WholeReads() != 0 {
			t.Fatal("the streamed census read the whole tree")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return whole, census
}

func TestBlockIDCensusMatchesWholeCountsAndRepairs(t *testing.T) {
	t.Parallel()
	for _, fixture := range corpusMarkdown(t) {
		t.Run(fixture.name, func(t *testing.T) {
			tree, err := Parse(fixture.markdown)
			if err != nil {
				t.Fatal(err)
			}
			ensureBlockIDs(tree, counterBlockIDs())
			for index, block := range tree.Children {
				switch index % 3 {
				case 0:
					block.SetID("repeated")
				case 1:
					block.SetID("")
				}
			}
			whole, census := liveBlockIDCensus(t, tree)
			if census.Blocks() != len(whole.Children) || census.Count("absent") != 0 {
				t.Fatalf("blocks=%d absent=%d", census.Blocks(), census.Count("absent"))
			}
			stored := 0
			for id, count := range blockIDCounts(whole) {
				if got := census.Count(id); got != count {
					t.Errorf("ID %q has %d carriers; whole tree has %d", id, got, count)
				}
				stored += count
			}
			if census.held != stored {
				t.Errorf("census IDs=%d; whole IDs=%d", census.held, stored)
			}
			stamped := cloneNode(whole)
			ensureBlockIDs(stamped, counterBlockIDs())
			var repairs []int
			for index, block := range whole.Children {
				if !block.EqualWithBlockIDs(stamped.Children[index]) {
					repairs = append(repairs, index)
				}
			}
			if !slices.Equal(census.RepairBlocks(), repairs) {
				t.Errorf("repair blocks=%v; whole stamp changes=%v", census.RepairBlocks(), repairs)
			}
		})
	}
}

func TestSparseBlockIDRepairsPreserveBeforeTreeAndAccounting(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		ids         []string
		wantRepairs []int
	}{
		{name: "untouched ID-less block", ids: []string{"first", "", "last"}, wantRepairs: []int{1}},
		{name: "untouched later duplicate", ids: []string{"same", "middle", "same"}, wantRepairs: []int{2}},
	} {
		t.Run(row.name, func(t *testing.T) {
			tree := &Node{Type: "doc", Children: []*Node{paragraph("First."), paragraph("Middle."), paragraph("Last.")}}
			for index, id := range row.ids {
				tree.Children[index].SetID(id)
			}
			whole, census := liveBlockIDCensus(t, tree)
			if !slices.Equal(census.RepairBlocks(), row.wantRepairs) {
				t.Fatalf("repair blocks=%v; want %v", census.RepairBlocks(), row.wantRepairs)
			}
			before := sparseValidationDocument(t, whole, append([]int{0}, row.wantRepairs...)...)
			saved := cloneNode(before.node())
			changed := cloneNode(before.node().Children[0])
			changed.Children[0].Text = "First changed."
			candidate := before.Replacing(map[int]*Node{0: changed})
			candidateSaved := cloneNode(candidate.node())
			want := cloneNode(whole)
			want.Children[0] = cloneNode(changed)
			wantCount := ensureBlockIDs(want, counterBlockIDs())
			got, count, err := ensureBlockIDsSparse(candidate, census, counterBlockIDs())
			if err != nil {
				t.Fatal(err)
			}
			unread := make(map[int]*Node)
			for index, block := range whole.Children {
				unread[index] = block
			}
			gotWhole, err := got.WithBlocks(unread)
			if err != nil || count != wantCount || !gotWhole.EqualWithBlockIDs(want) {
				t.Fatalf("stamp count=%d want=%d error=%v", count, wantCount, err)
			}
			if !before.node().EqualWithBlockIDs(saved) || !candidate.node().EqualWithBlockIDs(candidateSaved) {
				t.Fatal("the stamp mutated a shared before tree or its input candidate")
			}
			for index, block := range candidate.node().Children {
				if slices.Contains(row.wantRepairs, index) {
					if got.node().Children[index] == block {
						t.Fatalf("repaired block %d still aliases the candidate", index)
					}
				} else if got.node().Children[index] != block {
					t.Fatalf("unchanged block %d was copied", index)
				}
			}
			runs, written := got.Runs(census.Blocks())
			var wantRuns []BlockRun
			var wantWritten []*Node
			for index, block := range want.Children {
				edit := BlockKept
				if !block.EqualWithBlockIDs(whole.Children[index]) {
					edit = BlockChanged
					wantWritten = append(wantWritten, block)
				}
				wantRuns = AppendBlockRun(wantRuns, edit, 1)
			}
			if !slices.Equal(runs, wantRuns) || !reflect.DeepEqual(written, wantWritten) {
				t.Fatalf("runs=%v written=%v; whole change runs=%v written=%v", runs, blockIDs(&Node{Type: "doc", Children: written}), wantRuns, blockIDs(&Node{Type: "doc", Children: wantWritten}))
			}
			compareBlockReadback(t, whole, gotWhole, runs)
			live, fragment := writeTree(t, whole)
			valid, err := ValidateDocument(gotWhole, "stamp test")
			if err != nil {
				t.Fatal(err)
			}
			if err := live.TransactE(func(txn *crdt.Transaction) error {
				return UpdateDocument(txn, fragment, valid, whole)
			}); err != nil {
				t.Fatal(err)
			}
			stored, err := ReadUnshared(fragment)
			if err != nil || !stored.Node().EqualWithBlockIDs(want) {
				t.Fatalf("stored repaired blocks differ from whole stamp: %v", err)
			}
		})
	}
}

func TestSparseBlockIDStampCopiesOnlyRepairedNestedPaths(t *testing.T) {
	t.Parallel()
	block := &Node{Type: "blockquote", Attrs: Attrs{BlockID: Some("quote")}, Children: []*Node{paragraph("Missing."), paragraph("Kept.")}}
	block.Children[1].SetID("kept")
	whole, census := liveBlockIDCensus(t, &Node{Type: "doc", Children: []*Node{paragraph("Opening."), block}})
	before := sparseValidationDocument(t, whole, 0, 1)
	saved := cloneNode(before.node())
	after, count, err := ensureBlockIDsSparse(before, census, counterBlockIDs())
	if err != nil || count != 2 || !before.node().EqualWithBlockIDs(saved) {
		t.Fatalf("count=%d error=%v; before tree changed=%t", count, err, !before.node().EqualWithBlockIDs(saved))
	}
	oldQuote, newQuote := before.node().Children[1], after.node().Children[1]
	if oldQuote == newQuote || oldQuote.Children[0] == newQuote.Children[0] || oldQuote.Children[1] != newQuote.Children[1] {
		t.Fatal("the repair did not copy only its ancestor path")
	}
}

func TestSparseBlockIDStampRejectsUnreadRepairWithoutMutation(t *testing.T) {
	t.Parallel()
	first, second := paragraph("First."), paragraph("Second.")
	first.SetID("same")
	second.SetID("same")
	whole, census := liveBlockIDCensus(t, &Node{Type: "doc", Children: []*Node{first, second}})
	before := sparseValidationDocument(t, whole, 0)
	saved := cloneNode(before.node())
	if _, _, err := ensureBlockIDsSparse(before, census, counterBlockIDs()); !errors.Is(err, ErrStandIn) {
		t.Fatalf("unread duplicate repair error=%v; want ErrStandIn", err)
	}
	if !before.node().EqualWithBlockIDs(saved) {
		t.Fatal("a refused stamp changed its input")
	}
}

func TestSparseBlockIDStampPreservesUnreadFirstCarrier(t *testing.T) {
	t.Parallel()
	first, second := paragraph("Unread."), paragraph("Read.")
	first.SetID("same")
	second.SetID("second")
	whole, census := liveBlockIDCensus(t, &Node{Type: "doc", Children: []*Node{first, second}})
	before := sparseValidationDocument(t, whole)
	inserted := paragraph("New.")
	inserted.SetID("same")
	for _, ahead := range []bool{false, true} {
		candidate := before.Appending([]*Node{inserted})
		if ahead {
			candidate = before.derived(&Node{Type: "doc", Children: slices.Concat([]*Node{inserted}, before.node().Children)})
		}
		got, count, err := ensureBlockIDsSparse(candidate, census, counterBlockIDs())
		if ahead {
			if !errors.Is(err, ErrStandIn) {
				t.Fatalf("insertion stealing an unread later ID: %v", err)
			}
			continue
		}
		if err != nil || count != 1 || got.node().Children[2].ID() == "same" || inserted.ID() != "same" {
			t.Fatalf("later insertion count=%d error=%v", count, err)
		}
	}
}

func TestRepeatedBlockIDSparseMatchesWholeNamedVerdict(t *testing.T) {
	t.Parallel()
	first, second := paragraph("First."), paragraph("Second.")
	first.SetID("first")
	second.SetID("second")
	whole, census := liveBlockIDCensus(t, &Node{Type: "doc", Children: []*Node{first, second}})
	before := sparseValidationDocument(t, whole)
	for _, id := range []string{"fresh", "first", "second"} {
		inserted := paragraph("Inserted.")
		inserted.SetID(id)
		after := before.Appending([]*Node{inserted})
		want := RepeatedBlockID(whole, &Node{Type: "doc", Children: slices.Concat(whole.Children, []*Node{inserted})}, inserted)
		if got := RepeatedBlockIDSparse(before, after, inserted, census); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("ID %q: sparse=%v whole=%v", id, got, want)
		}
	}
}
