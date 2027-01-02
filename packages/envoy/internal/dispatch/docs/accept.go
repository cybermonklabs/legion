package docs

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func acceptedSuggestionTree(valid pmdoc.ValidDocument, match pmdoc.Range, id, with string) (*pmdoc.Node, error) {
	tree := valid.Node()
	budget := pmdoc.NewWriteBudget()
	at, ok := pmdoc.ContainingTextblock(tree, match.From)
	if !ok {
		return nil, &ErrInvalidOp{Field: "quote", Reason: "the quote must start in a text block"}
	}
	if err := refuseCutLink(tree, at, match, with); err != nil {
		return nil, err
	}
	code := at.Node.Type == "code_block"
	var replacement *pmdoc.Node
	var err error
	if code {
		replacement = codeReplacement(acceptedCode(tree, with, at, match))
	} else if replacement, err = inlineAware(with, pmdoc.WithoutLinkDefinitions(with), edgesOf(at, match), opensDocument(valid, match.From), nil, budget, tree); err != nil {
		return nil, err
	}
	inline := code || isInlineDocument(replacement)
	if inline {
		anchors, spans := pmdoc.MarksCovering(tree, match)
		if id != "" {
			anchors = pmdoc.AnchorsOnTextOf(tree, match, pmdoc.MarkRef{Type: string(MarkSuggestion), ID: id})
		}
		pmdoc.AddMarks(replacement, slices.DeleteFunc(anchors, func(mark pmdoc.Mark) bool {
			markID, held := mark.Attrs.ID().Get()
			return mark.Type == string(MarkSuggestion) && held && markID == id
		}))
		pmdoc.AddSpanMarks(replacement, pmdoc.WithoutWholeLinkWrittenAsItsText(tree, spans, match))
	}
	next, cut, err := valid.SpliceCut(match, replacement)
	if err != nil {
		return nil, acceptSpliceRefusal(err)
	}
	found, err := matchedBlocks(valid, match)
	if err != nil {
		return nil, err
	}
	if padsLikeTheBrowser(tree, match, at, inline) {
		if next, err = padCutTables(next, found, cut, budget); err != nil {
			return nil, acceptSpliceRefusal(err)
		}
	}
	backs := newBlockReadBacks()
	if code {
		if err := refuseAcceptedCodeThatReshapes(valid, next, found, at, with, backs); err != nil {
			return nil, err
		}
	}
	next = settleAccepted(valid, next, found, with, nil)
	if err := refuseCodePipeInTableCell(valid, next, found, "replace_with", "replace_with", with, "reject the suggestion, or reply asking for text the cell can hold"); err != nil {
		return nil, err
	}
	if !insideAsk(at) {
		if err := refuseUnreadableAccept(valid, next, found, match, at, with, replacement, backs); err != nil {
			return nil, err
		}
		if err := refuseReshapedAccept(valid, next, found, match, at, with, replacement, backs); err != nil {
			return nil, err
		}
	}
	if err := pmdoc.RepeatedBlockID(tree, next, replacement); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidMarkdown, err)
	}
	if !inline {
		next = next.Clone()
		carryReplacedBlockIDs(valid, next, writtenBlockOrder(next), at, match, replacement)
	}
	if err := refuseBrokenAsks(tree, next); err != nil {
		return nil, err
	}
	if err := refuseMisreadAccept(tree, next, with); err != nil {
		return nil, err
	}
	return next, nil
}

func refuseCutLink(tree *pmdoc.Node, at pmdoc.TextblockAt, match pmdoc.Range, with string) error {
	link, cut := at.CutLinkWrittenAsItsText(match)
	if end, ok := pmdoc.ContainingTextblock(tree, match.To); !cut && ok && end.Node != at.Node {
		link, cut = end.CutLinkWrittenAsItsText(match)
	}
	if !cut {
		return nil
	}
	return &ErrInvalidOp{Field: "replace_with", Reason: fmt.Sprintf(
		"replace_with %q replaces part of the link %q, which is written as its own text, so accepting it would leave a link that shows one address and goes to another; reject the suggestion, or reply asking for a suggestion over the whole link (%q)",
		with, link.Text, link.Text,
	)}
}

func settleAccepted(before pmdoc.ValidDocument, after *pmdoc.Node, found matchBlocks, with string, kept *pmdoc.WrittenReadBack) *pmdoc.Node {
	return pmdoc.AgreeWithReadBack(before.Node(), after, found.first, found.lastAfter(after), with != "", kept)
}

func acceptedCode(tree *pmdoc.Node, with string, at pmdoc.TextblockAt, match pmdoc.Range) string {
	if match.To > at.Content.To {
		if end, _ := pmdoc.ContainingTextblock(tree, match.To); match.To != end.Content.To {
			return with
		}
	}
	var written strings.Builder
	for _, child := range at.Node.Children {
		written.WriteString(child.Text)
	}
	code := text.Encode16(written.String())
	to := min(match.To, at.Content.To) - at.Content.From
	if !slices.ContainsFunc(code[to:], func(unit uint16) bool { return unit != '\n' }) {
		with = strings.TrimRight(with, "\n")
	}
	return with
}

func insideAsk(at pmdoc.TextblockAt) bool {
	for _, ancestor := range at.Ancestors {
		if pmdoc.TypeWaitsOnPerson(ancestor.Type) {
			return true
		}
	}
	return false
}

func refuseUnreadableAccept(before pmdoc.ValidDocument, after *pmdoc.Node, found matchBlocks, match pmdoc.Range, at pmdoc.TextblockAt, with string, replacement *pmdoc.Node, backs *blockReadBacks) error {
	return refuseAcceptBy(before, after, found, match, at, with, replacement, backs.replaced(before.Node(), after, found).read)
}

func refuseReshapedAccept(before pmdoc.ValidDocument, after *pmdoc.Node, found matchBlocks, match pmdoc.Range, at pmdoc.TextblockAt, with string, replacement *pmdoc.Node, backs *blockReadBacks) error {
	return refuseAcceptBy(before, after, found, match, at, with, replacement, backs.replaced(before.Node(), after, found).shape)
}

func refuseAcceptBy(before pmdoc.ValidDocument, after *pmdoc.Node, found matchBlocks, match pmdoc.Range, at pmdoc.TextblockAt, with string, replacement *pmdoc.Node, check func(*pmdoc.Node) error) error {
	_, broke, err := replacementBroke(before.Node(), after, found, check)
	if err != nil || broke == nil {
		return err
	}
	return &ErrInvalidOp{Field: "replace_with", Reason: acceptRefusal(before.Node(), after, match, at, with, replacement, broke)}
}

func refuseMisreadAccept(before, after *pmdoc.Node, with string) error {
	misread, err := pmdoc.NewMisread(before, after)
	if err != nil {
		return err
	}
	if misread == "" {
		return nil
	}
	return &ErrInvalidOp{Field: "replace_with", Reason: fmt.Sprintf(
		"replace_with %q leaves blocks the document reads back otherwise (%s); reject the suggestion", with, misread,
	)}
}

func acceptRefusal(before, after *pmdoc.Node, match pmdoc.Range, at pmdoc.TextblockAt, with string, replacement *pmdoc.Node, broke error) string {
	holder := holderName(at.Ancestors[0])
	landed, found := pmdoc.ContainingTextblock(after, match.From)
	emptied := found && emptyTextblock(landed.Node)
	if !isInlineDocument(replacement) {
		parent := at.Ancestors[0]
		for index := 1; index < len(at.Ancestors) && pmdoc.IsTypedBlock(parent.Type) && pmdoc.RewritesBlock(replacement.Children, parent); index++ {
			parent = at.Ancestors[index]
		}
		holder = holderName(parent)
		where, ask := "in this "+holder, "text the "+holder+" can hold"
		if holder == "list item" && emptied {
			where, ask = "at the start of this list item", "the block to follow text on the item's line"
		}
		return fmt.Sprintf(
			"replace_with %q writes %s %s, which the document cannot read back there (%v); reject the suggestion, or reply asking for %s",
			with, pmdoc.BlockNames(replacement.Children), where, broke, ask,
		)
	}
	if emptyTextblock(replacement.Children[0]) && (!found || emptied) {
		advice := "reject the suggestion, or delete the " + holder + " in the document"
		if len(at.Ancestors[0].Children) > 1 {
			advice = "reject the suggestion, since the rest of the " + holder + " cannot be written without this paragraph"
			if _, err := pmdoc.DeleteBlock(before, at.Node.ID()); err == nil {
				advice = "reject the suggestion, or delete the paragraph in the document, which leaves the rest of the " + holder
			}
		}
		return fmt.Sprintf(
			"replace_with %q empties the paragraph this %s holds, and the %s cannot be written with it empty; %s",
			with, holder, holder, advice,
		)
	}
	return fmt.Sprintf(
		"replace_with %q leaves text the document reads back as another block where it lands (%v); reject the suggestion, or reply asking for the text inside a line",
		with, broke,
	)
}

func padCutTables(after *pmdoc.Node, found matchBlocks, cut pmdoc.CutRows, budget *pmdoc.WriteBudget) (*pmdoc.Node, error) {
	return pmdoc.PadTables(after, found.first, found.lastAfter(after), cut, budget)
}

func padsLikeTheBrowser(tree *pmdoc.Node, match pmdoc.Range, at pmdoc.TextblockAt, inline bool) bool {
	end, _ := pmdoc.ContainingTextblock(tree, match.To)
	if joinsTwo(at, end, "table") || joinsTwo(at, end, "table_row") {
		return false
	}
	if inline {
		return true
	}
	blocks, ok := pmdoc.MultiblockRange(tree, match)
	return ok && blocks == match && len(at.Ancestors) == 1
}

func acceptSpliceRefusal(err error) error {
	switch {
	case errors.Is(err, pmdoc.ErrJoinEmptiesTypedBlock):
		return &ErrInvalidOp{Field: "anchor", Reason: "the suggestion runs into an ask or callout from the text before it, " +
			"and replacing it would join the two and leave the ask or callout empty; suggest a change inside one of them"}
	case errors.Is(err, pmdoc.ErrReplacementDoesNotFit):
		return &ErrInvalidOp{Field: "replace_with", Reason: "no part of the document can hold it where the suggestion sits " +
			"(a table cell's whole text, for one, can only be replaced by inline text)"}
	case errors.Is(err, pmdoc.ErrTablePadding):
		return &ErrInvalidOp{Field: "replace_with", Reason: fmt.Sprintf("padding the tables the suggestion cuts back to their "+
			"width would pad past the limit (%v); reject the suggestion, or suggest a change inside one table row", err)}
	case errors.Is(err, pmdoc.ErrSchema):
		return &ErrInvalidOp{Field: "anchor", Reason: fmt.Sprintf("the suggestion runs across blocks that replacing it "+
			"would join, which the document cannot hold together (%v); reject the suggestion, or suggest a change inside one block", err)}
	}
	return err
}

func refuseAcceptedCodeThatReshapes(before pmdoc.ValidDocument, after *pmdoc.Node, found matchBlocks, at pmdoc.TextblockAt, with string, backs *blockReadBacks) error {
	broken, reshaped, err := replacementBroke(before.Node(), after, found, backs.replaced(before.Node(), after, found).shape)
	if err != nil || reshaped == nil {
		return err
	}
	holding := found.first
	if broken == holding {
		for _, ancestor := range at.Ancestors {
			if pmdoc.IsTypedBlock(ancestor.Type) {
				holder := holderName(ancestor)
				return &ErrInvalidOp{Field: "replace_with", Reason: fmt.Sprintf(
					"replace_with %q changes how the %s holding this code block reads back (%v); reject the suggestion, or reply asking for code the %s can hold",
					with, holder, reshaped, holder,
				)}
			}
		}
	}
	return &ErrInvalidOp{Field: "replace_with", Reason: fmt.Sprintf(
		"replace_with %q changes how the %s reads back (%v); reject the suggestion, or reply asking for a change that stays inside the code block",
		with, holderName(after.Children[broken]), reshaped,
	)}
}

func holderName(parent *pmdoc.Node) string {
	if parent.Type == "doc" {
		return "document"
	}
	return strings.ReplaceAll(parent.Type, "_", " ")
}

func emptyTextblock(textblock *pmdoc.Node) bool {
	for _, child := range textblock.Children {
		if child.Type != "text" || strings.TrimSpace(child.Text) != "" {
			return false
		}
	}
	return true
}

type matchBlocks struct {
	first  int
	last   int
	blocks int
}

func matchedBlocks(before pmdoc.ValidDocument, match pmdoc.Range) (matchBlocks, error) {
	first, last, err := before.BlockIndexes(match)
	if err != nil {
		return matchBlocks{}, err
	}
	return matchBlocks{first: first, last: last, blocks: len(before.Node().Children)}, nil
}

func (m matchBlocks) lastAfter(after *pmdoc.Node) int {
	return max(m.first, m.last+len(after.Children)-m.blocks)
}

type blockReadBacks struct {
	read   map[readBackKey]pmdoc.BlockReadBack
	before map[*pmdoc.Node]*pmdoc.Node
	reads  *pmdoc.NodeReads
}

func newBlockReadBacks() *blockReadBacks {
	return &blockReadBacks{read: map[readBackKey]pmdoc.BlockReadBack{}, before: map[*pmdoc.Node]*pmdoc.Node{}}
}

type readBackKey struct{ block, beside *pmdoc.Node }

type blockReader func(*pmdoc.Node) pmdoc.BlockReadBack

func (read blockReader) read(block *pmdoc.Node) error { return read(block).Read }

func (read blockReader) shape(block *pmdoc.Node) error { return read(block).Shape }

func (backs *blockReadBacks) of(block *pmdoc.Node) pmdoc.BlockReadBack {
	key := readBackKey{block: block}
	if back, read := backs.read[key]; read {
		return back
	}
	back := pmdoc.ReadBackBlock(block)
	countBlockReadBack()
	backs.read[key] = back
	return back
}

func (backs *blockReadBacks) ofPair(pair pmdoc.TablePair) (pmdoc.BlockReadBack, pmdoc.BlockReadBack) {
	before := readBackKey{block: pair.Before, beside: pair.After}
	after := readBackKey{block: pair.After, beside: pair.Before}
	if _, read := backs.read[before]; !read {
		backs.dropBefore(pair.Before)
		backs.read[before], backs.read[after] = pmdoc.ReadBackBlockPair(pair.Before, pair.After, backs.reads, backs.of)
		backs.before[pair.After] = pair.Before
	}
	return backs.read[before], backs.read[after]
}

func (backs *blockReadBacks) dropBefore(block *pmdoc.Node) {
	previous, follows := backs.before[block]
	if !follows {
		return
	}
	delete(backs.read, readBackKey{block: previous, beside: block})
	delete(backs.read, readBackKey{block: block, beside: previous})
	if _, isNotTheFirst := backs.before[previous]; isNotTheFirst {
		delete(backs.read, readBackKey{block: previous})
		delete(backs.before, previous)
	}
}

func (backs *blockReadBacks) remarked(tree, next *pmdoc.Node) *pmdoc.Node {
	if backs == nil {
		return next
	}
	first, end := pmdoc.ChangedBlocks(tree.Children, next.Children)
	for index := first; index < end; index++ {
		backs.rename(tree.Children[index], next.Children[index])
	}
	return next
}

func (backs *blockReadBacks) rename(was, now *pmdoc.Node) {
	if was == now {
		return
	}
	keys := map[readBackKey]readBackKey{{block: was}: {block: now}}
	if previous, follows := backs.before[was]; follows {
		backs.before[now] = previous
		delete(backs.before, was)
		keys[readBackKey{block: previous, beside: was}] = readBackKey{block: previous, beside: now}
		keys[readBackKey{block: was, beside: previous}] = readBackKey{block: now, beside: previous}
	}
	for old, key := range keys {
		if back, read := backs.read[old]; read {
			backs.read[key] = back
			delete(backs.read, old)
		}
	}
}

func (backs *blockReadBacks) across(pairs ...pmdoc.TablePair) blockReader {
	paired := make(map[*pmdoc.Node]pmdoc.TablePair, 2*len(pairs))
	for _, pair := range pairs {
		paired[pair.Before], paired[pair.After] = pair, pair
	}
	return func(block *pmdoc.Node) pmdoc.BlockReadBack {
		pair, found := paired[block]
		if !found {
			return backs.of(block)
		}
		before, after := backs.ofPair(pair)
		if block == pair.Before {
			return before
		}
		return after
	}
}

func (backs *blockReadBacks) replaced(before, after *pmdoc.Node, found matchBlocks) blockReader {
	if found.first != found.last || len(after.Children) != found.blocks {
		return backs.of
	}
	pair := pmdoc.TablePair{Before: before.Children[found.first], After: after.Children[found.first]}
	if pair.Before.Type != pair.After.Type || !pmdoc.ReadsInParts(pair.After) {
		return backs.of
	}
	return backs.across(pair)
}

func (backs *blockReadBacks) edited(before, after *pmdoc.Node, distinct bool) blockReader {
	return backs.across(pmdoc.TablePairs(before, after, distinct)...)
}

func replacementBroke(before, after *pmdoc.Node, found matchBlocks, check func(*pmdoc.Node) error) (block int, broke, err error) {
	for index := found.first; index <= found.last; index++ {
		if err := check(before.Children[index]); err != nil {
			if !errors.Is(err, pmdoc.ErrSchema) {
				return -1, nil, err
			}
			if errors.Is(err, pmdoc.ErrTablePadding) {
				return found.first, err, nil
			}
			return -1, nil, nil
		}
	}
	lastAfter := found.lastAfter(after)
	for index := found.first; index <= lastAfter; index++ {
		if broke = check(after.Children[index]); broke != nil {
			if !errors.Is(broke, pmdoc.ErrSchema) {
				return -1, nil, broke
			}
			return index, broke, nil
		}
	}
	return -1, nil, nil
}
