package doctext

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// ErrWriteWhole says that changed blocks cannot stand beside the stored text of the others. The
// caller writes the whole document instead.
var ErrWriteWhole = errors.New("doctext: this change needs the whole document written")

// ErrNeedBlocks says that a reader lacks blocks. The error is a NeedBlocks then, which names them.
var ErrNeedBlocks = errors.New("doctext: the caller's readers lack blocks")

// NeedBlocks names the blocks that SpliceBlocks asked for and a reader answered with ErrNeedBlocks:
// Now by their places in the document after the changes, and Was by those before. No Codec was called.
// The caller makes the same call again with readers that hold them.
type NeedBlocks struct{ Now, Was []int }

// Error names the places.
func (e *NeedBlocks) Error() string {
	return fmt.Sprintf("%v: %v of the new document and %v of the earlier one", ErrNeedBlocks, e.Now, e.Was)
}

// Unwrap is ErrNeedBlocks.
func (e *NeedBlocks) Unwrap() error { return ErrNeedBlocks }

// Change puts Blocks in the place of the top-level blocks From to To of a document. From and To are
// equal for an insertion, and Blocks is empty for a deletion.
//
// Written is the finished Markdown of Blocks. Splice uses it as it is and asks the Codec for nothing.
// Its Offsets name the blocks by their ids, so a path of Reading.Written has to be replaced before.
// Grew then says how much more it counts than the text whose place it takes. Without Written, Splice
// writes and counts the blocks.
//
// Inside says that only a part of one block changed. To is From+1, Blocks holds the whole new block,
// and the rest of the block's text stays. Written is then the text that takes the part's place, with
// the line ends that it needs, and its Offsets count from its own start. Without Written, Units names
// the new rows or children of that place, and Splice writes them and sets the line ends. An empty
// Units that is not nil deletes the part. Several changes of one block hold the same new block, and
// stand in the order of its text.
type Change struct {
	From, To int
	Blocks   []*pmdoc.Node
	Written  *Writing
	Inside   *Within
	Units    []int
	Grew     Counts
}

// Within is the bytes From to To of the earlier text of one top-level block, from its start.
// RenderedDocument.UnitRange gives those of a row or a child.
type Within struct{ From, To int }

// Splice is the document that changes make of before. A block that stays keeps its stored bytes,
// whichever Codec wrote them. It is written again only where they would read otherwise in the new
// document: a list beside another list, a block that names a footnote whose definition came or went,
// and a block that now opens the document. All that codec has to write goes to it in one call.
//
// The Layout of the answer has a reading where the one of before has: it says that the text reads as
// the document. It has none where a part reads back otherwise, and the caller then reads the whole.
// ByEditor of its blocks holds what the editor's code writes, and stays for the rest.
func Splice(ctx context.Context, codec Codec, before *pmdoc.RenderedDocument, changes []Change) (*pmdoc.RenderedDocument, error) {
	if before == nil || before.Tree == nil {
		return nil, fmt.Errorf("%w: Splice needs the tree of the earlier document", ErrRequest)
	}
	was := before.Tree.Children
	if err := checkChanges(len(was), changes); err != nil {
		return nil, err
	}
	return SpliceBlocks(ctx, codec, before, changes, blocksOf(childrenAfter(was, changes)), blocksOf(was))
}

func blocksOf(blocks []*pmdoc.Node) func(int) (*pmdoc.Node, error) {
	return func(index int) (*pmdoc.Node, error) { return blocks[index], nil }
}

func childrenAfter(was []*pmdoc.Node, changes []Change) []*pmdoc.Node {
	now := make([]*pmdoc.Node, 0, len(was)+len(changes))
	at := 0
	for _, change := range changes {
		if change.From >= at {
			now = append(append(now, was[at:change.From]...), change.Blocks...)
		}
		at = change.To
	}
	return append(now, was[at:]...)
}

// SpliceBlocks is Splice for a caller that has no tree of the document. read answers a block of the
// document after the changes, and was one of before, each by its place. A reader that lacks a block
// answers ErrNeedBlocks. Only blocks that stay are asked for. The answer has a Tree where before has.
func SpliceBlocks(ctx context.Context, codec Codec, before *pmdoc.RenderedDocument, changes []Change, read, was func(int) (*pmdoc.Node, error)) (*pmdoc.RenderedDocument, error) {
	if before == nil || before.Layout == nil {
		return nil, ErrWriteWhole
	}
	blocks := before.Layout.Blocks()
	if err := checkChanges(len(blocks), changes); err != nil {
		return nil, err
	}
	if len(changes) == 0 {
		return before, nil
	}
	if err := checkParts(before, blocks, changes); err != nil {
		return nil, err
	}
	if _, ours := codec.(goCopy); ours && !slices.ContainsFunc(changes, func(change Change) bool { return change.Written != nil }) {
		return spliceGo(before, len(blocks), changes, read, was)
	}
	_, byEditor := codec.Editor()
	made := splice{before: before, old: blocks, byEditor: byEditor}
	made.layOut(changes)
	made.followFootnotes()
	made.followFrames()
	made.followLists()
	made.followStart()
	if err := made.readKept(read); err != nil {
		return nil, err
	}
	return made.write(ctx, codec)
}

func checkChanges(blocks int, changes []Change) error {
	left := blocks
	for index, change := range changes {
		from := 0
		shared := false
		if index > 0 {
			last := changes[index-1]
			from = last.To
			shared = change.Inside != nil && last.Inside != nil && change.From == last.From
			if shared && (len(change.Blocks) != 1 || len(last.Blocks) != 1 || change.Blocks[0] != last.Blocks[0]) {
				return fmt.Errorf("%w: two changes of block %d hold different new blocks", ErrRequest, change.From)
			}
		}
		if change.From < from && !shared || change.To < change.From || change.To > blocks {
			return fmt.Errorf("%w: a change of the blocks %d to %d of %d comes after one that ends at %d", ErrRequest, change.From, change.To, blocks, from)
		}
		if change.From == change.To && len(change.Blocks) == 0 || slices.Contains(change.Blocks, nil) {
			return fmt.Errorf("%w: a change at block %d changes nothing, or holds an absent block", ErrRequest, change.From)
		}
		if change.Inside == nil && change.Units != nil || change.Written != nil && change.Units != nil {
			return fmt.Errorf("%w: a change of block %d names units beside its text, or outside a block", ErrRequest, change.From)
		}
		if change.Inside != nil && (change.To != change.From+1 || len(change.Blocks) != 1 || change.Written == nil && change.Units == nil) {
			return fmt.Errorf("%w: a change inside block %d needs that one block anew, and a text or units", ErrRequest, change.From)
		}
		if !shared {
			left += len(change.Blocks) - (change.To - change.From)
		}
	}
	if left == 0 {
		return fmt.Errorf("%w: the changes leave no block", ErrRequest)
	}
	return nil
}

func checkParts(before *pmdoc.RenderedDocument, blocks []pmdoc.LaidOutBlock, changes []Change) error {
	for index, change := range changes {
		if change.Inside == nil {
			if change.Written != nil {
				if _, err := eachWritten(change.Blocks, *change.Written); err != nil {
					return err
				}
			}
			continue
		}
		stored := before.Markdown[blocks[change.From].From:blocks[change.From].To]
		from, to, free := change.Inside.From, change.Inside.To, 0
		if index > 0 && changes[index-1].Inside != nil && changes[index-1].From == change.From {
			free = changes[index-1].Inside.To
		}
		if from < free || to < from || to > len(stored) || !startsCharacter(stored, from) || !startsCharacter(stored, to) {
			return fmt.Errorf("%w: a change of the bytes %d to %d of the %d of block %d comes after one that ends at %d", ErrRequest, from, to, len(stored), change.From, free)
		}
		if written := change.Written; written != nil {
			if !utf8.ValidString(written.Markdown) || slices.ContainsFunc(written.Offsets, func(offset pmdoc.BlockOffset) bool {
				return offset.From < 0 || offset.To < offset.From || offset.To > len(written.Markdown)
			}) {
				return fmt.Errorf("%w: the text for a part of block %d does not hold its offsets", ErrRequest, change.From)
			}
			continue
		}
		children := change.Blocks[0].Children
		for at, unit := range change.Units {
			if unit < 0 || unit >= len(children) || unit != change.Units[0]+at {
				return fmt.Errorf("%w: the units %v are no stretch of the %d in block %d", ErrRequest, change.Units, len(children), change.From)
			}
		}
	}
	return nil
}

func startsCharacter(text string, at int) bool { return at == len(text) || utf8.RuneStart(text[at]) }

func eachWritten(blocks []*pmdoc.Node, written Writing) ([]pmdoc.Stretch, error) {
	misfit := func() ([]pmdoc.Stretch, error) {
		return nil, fmt.Errorf("%w: a text of %d bytes with starts at %v does not fit its %d blocks", ErrRequest, len(written.Markdown), written.Starts, len(blocks))
	}
	if len(written.Starts) != len(blocks) || written.Refused != nil && !readsOtherwise(written.Refused) {
		return misfit()
	}
	markdown := strings.TrimSuffix(written.Markdown, "\n")
	each := make([]pmdoc.Stretch, len(blocks))
	for index, block := range blocks {
		from, to := written.Starts[index], len(markdown)
		if index+1 < len(blocks) {
			to = written.Starts[index+1] - len("\n\n")
		}
		if index == 0 && from != 0 || to < from || index+1 < len(blocks) && !strings.HasPrefix(markdown[to:], "\n\n") {
			return misfit()
		}
		each[index] = pmdoc.Stretch{Blocks: []*pmdoc.Node{block}, Markdown: markdown[from:to], Starts: []int{0}, ByEditor: writtenBytes(written.Same, to-from)}
		if !utf8.ValidString(each[index].Markdown) || (from == to) != pmdoc.ShapeOf(block).Unwritten {
			return misfit()
		}
		orders, _ := orderOf(block)
		placed := block.ID() == ""
		for _, offset := range written.Offsets {
			if offset.From < from || offset.From > to {
				continue
			}
			if _, stands := orders[offset.ID]; !stands {
				return nil, fmt.Errorf("%w: a text has a place for the block %q, which its blocks do not hold", ErrRequest, offset.ID)
			}
			placed = placed || offset.ID == block.ID()
			each[index].Offsets = append(each[index].Offsets, moved(offset, -from))
		}
		if !placed {
			return nil, fmt.Errorf("%w: a text has no place for its block %q", ErrRequest, block.ID())
		}
	}
	return each, nil
}

func moved(offset pmdoc.BlockOffset, by int) pmdoc.BlockOffset {
	offset.From, offset.To = offset.From+by, offset.To+by
	return offset
}

func readsOtherwise(refused error) bool {
	return errors.Is(refused, pmdoc.ErrMisreadRendering) || errors.Is(refused, pmdoc.ErrRenderingRefused)
}

func spliceGo(before *pmdoc.RenderedDocument, blocks int, changes []Change, read, was func(int) (*pmdoc.Node, error)) (*pmdoc.RenderedDocument, error) {
	var runs []pmdoc.BlockRun
	given := map[int]*pmdoc.Node{}
	old, now := 0, 0
	add := func(edit pmdoc.BlockEdit, count int) {
		if count > 0 {
			runs = pmdoc.AppendBlockRun(runs, edit, count)
		}
	}
	for _, change := range changes {
		if change.From < old {
			continue
		}
		add(pmdoc.BlockKept, change.From-old)
		now += change.From - old
		for _, block := range change.Blocks {
			given[now] = block
			now++
		}
		both := min(change.To-change.From, len(change.Blocks))
		add(pmdoc.BlockChanged, both)
		add(pmdoc.BlockDeleted, change.To-change.From-both)
		add(pmdoc.BlockInserted, len(change.Blocks)-both)
		old = change.To
	}
	add(pmdoc.BlockKept, blocks-old)
	var missing NeedBlocks
	noting := func(reader func(int) (*pmdoc.Node, error), lacks *[]int) func(int) (*pmdoc.Node, error) {
		if reader == nil {
			return nil
		}
		return func(index int) (*pmdoc.Node, error) {
			block, err := reader(index)
			if errors.Is(err, ErrNeedBlocks) {
				*lacks = append(*lacks, index)
			}
			return block, err
		}
	}
	kept := noting(read, &missing.Now)
	markdown, offsets, layout, ok := before.Layout.Splice(before.Markdown, before.Offsets, runs, func(index int) (*pmdoc.Node, error) {
		if block, found := given[index]; found {
			return block, nil
		}
		return kept(index)
	}, noting(was, &missing.Was))
	if len(missing.Now)+len(missing.Was) > 0 {
		return nil, &missing
	}
	if !ok {
		return nil, ErrWriteWhole
	}
	after := &pmdoc.RenderedDocument{Markdown: markdown, Offsets: offsets, Layout: layout, Schema: before.Schema}
	if before.Tree != nil {
		after.Tree = &pmdoc.Node{Type: before.Tree.Type, Attrs: before.Tree.Attrs, Children: childrenAfter(before.Tree.Children, changes)}
		after.Layout = layout.WithReading(before.ReadChanges(after, runs, nil))
	}
	return after, nil
}
