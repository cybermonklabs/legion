package docs

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

//carry:part edit_refusals.go

func landInsert(valid pmdoc.ValidDocument, boundary pmdoc.Boundary, at pmdoc.Range, with *pmdoc.Node) (*pmdoc.Node, error) {
	if standsInside(boundary.Holder, with) == "" {
		return valid.Splice(at, with)
	}
	return valid.InsertAt(boundary, with)
}

func (t *batchTree) writeInsert(valid pmdoc.ValidDocument, boundary pmdoc.Boundary, at pmdoc.Range, with *pmdoc.Node, backs *blockReadBacks, kept *pmdoc.WrittenReadBack) (*pmdoc.Node, error) {
	tree := valid.Node()
	out, err := landInsert(valid, boundary, at, with)
	if err != nil {
		return nil, invalidSchemaOp("markdown", err)
	}
	if boundary.Holder != nil && boundary.Holder.Type == "list_item" {
		index, _, err := valid.BlockIndexes(at)
		if err != nil {
			return nil, err
		}
		out = pmdoc.AgreeWithReadBack(tree, out, index, index, false, kept)
	}
	if err := valid.RepeatedBlockID(out, with); err != nil {
		return nil, &ErrInvalidOp{Field: "markdown", Reason: err.Error()}
	}
	if backs == nil {
		return out, nil
	}
	if err := t.refuseMisreadWrite("markdown", out, with, kept); err != nil {
		return nil, err
	}
	return out, nil
}

//carry:part edit_refusals.go

//carry:part edit_preconditions.go

//carry:part batch_tree.go

//carry:part edit_table_anchors.go

func withLineFeeds(op model.EditOp) model.EditOp {
	op.With = lineending.ToLF(op.With)
	op.Markdown = lineending.ToLF(op.Markdown)
	return op
}

func applyOperation(tree *batchTree, op model.EditOp, budget *pmdoc.WriteBudget, backs *blockReadBacks, kept *pmdoc.WrittenReadBack) (*pmdoc.Node, error) {
	into, inside, err := intoBlock(op)
	if err != nil {
		return nil, err
	}
	switch op.Op {
	case "replace":
		return applyReplace(tree, op, budget, backs, kept)
	case "insert":
		if op.Markdown == "" {
			return nil, invalidOp("markdown")
		}
		if inside {
			return insertInto(tree, op, into, budget, backs, kept)
		}
		anchor, after, err := anchorOf(op)
		if err != nil {
			return nil, err
		}
		target, err := insertTarget(tree, op, anchorField(after), anchor, op.Occurrence)
		if err != nil {
			return nil, err
		}
		valid, err := tree.validated("InsertTableRows")
		if err != nil {
			return nil, invalidSchemaOp("markdown", err)
		}
		if out, inserted, err := valid.InsertTableRows(target, op.Markdown, after, tree.footnoteLabels(op.Markdown), budget); err != nil || inserted {
			if err != nil {
				return nil, invalidSchemaOp("markdown", err)
			}
			if backs != nil {
				if err := tree.refuseMisreadWrite("markdown", out, out, kept); err != nil {
					return nil, err
				}
			}
			return out, nil
		}
		position := target.From
		if after {
			position = target.To
		}
		var boundary pmdoc.Boundary
		if anchor != "start" && anchor != "end" {
			if boundary, err = valid.BlockBoundary(target, after); err != nil {
				return nil, err
			}
			position = boundary.Position
		}
		empty := pmdoc.EmptyDocument(tree.node)
		at := pmdoc.Range{From: position, To: position}
		if empty {
			at = pmdoc.Range{From: 0, To: pmdoc.Size(tree.node)}
		}
		footnotes := tree.footnoteLabels(op.Markdown)
		var with *pmdoc.Node
		if boundary.Holder != nil && pmdoc.IsTypedBlock(boundary.Holder.Type) {
			with, err = parseFragmentIntoInputReferring(op.Markdown, boundary.Holder.Type, footnotes, budget, tree.node)
		} else {
			with, err = parseFragmentInputReferring(op.Markdown, opensDocument(valid, at.From), footnotes, budget, tree.node)
		}
		if err != nil {
			return nil, invalidMarkdownOp("markdown", err)
		}
		if anchor != "start" && anchor != "end" && pmdoc.ListContent(with) {
			if boundary, err = valid.ListBoundary(target, after); err != nil {
				return nil, err
			}
			if !empty {
				at = pmdoc.Range{From: boundary.Position, To: boundary.Position}
			}
		}
		if !empty {
			if err := valid.RepeatedBlockID(&pmdoc.Node{Type: "doc", Children: slices.Concat(tree.node.Children, with.Children)}, with); err != nil {
				return nil, &ErrInvalidOp{Field: "markdown", Reason: err.Error()}
			}
		}
		if err := insertDoesNotFit(boundary, with, anchorField(after), anchor); err != nil {
			return nil, err
		}
		return tree.writeInsert(valid, boundary, at, with, backs, kept)
	case "delete_row":
		if op.Block == "" {
			return nil, invalidOp("block")
		}
		index, err := tableIndex(tree.node, op.Block, "row", op.Index)
		if err != nil {
			return nil, err
		}
		valid, err := tree.validated("DeleteTableRow")
		var out *pmdoc.Node
		if err == nil {
			out, err = valid.DeleteTableRow(op.Block, index)
		}
		return out, invalidTableIndexOp(err)
	case "delete_column":
		if op.Block == "" {
			return nil, invalidOp("block")
		}
		index, err := tableIndex(tree.node, op.Block, "column", op.Index)
		if err != nil {
			return nil, err
		}
		valid, err := tree.validated("DeleteTableColumn")
		var out *pmdoc.Node
		if err == nil {
			out, err = valid.DeleteTableColumn(op.Block, index)
		}
		return out, invalidTableIndexOp(err)
	case "move":
		if op.Block == "" {
			return nil, invalidOp("block")
		}
		anchor, after, err := anchorOf(op)
		if err != nil {
			return nil, err
		}
		field := anchorField(after)
		target, err := insertTarget(tree, op, field, anchor, op.Occurrence)
		if err != nil {
			return nil, err
		}
		switch anchor {
		case "start":
			after = false
		case "end":
			after = true
		}
		valid, err := tree.validated("MoveBlock")
		var out *pmdoc.Node
		if err == nil {
			out, err = valid.MoveBlock(op.Block, target, after, kept)
		}
		err = blockNotFound(tree, op, "block", op.Block, err)
		var doesNotFit *pmdoc.MoveDoesNotFitError
		if errors.As(err, &doesNotFit) {
			refusal := &ErrInsertDoesNotFit{
				Op: "move", Field: field, Anchor: anchor, RuleBreak: doesNotFit.RuleBreak, OuterBlock: doesNotFit.OuterBlock,
			}
			return nil, refusal
		}
		if errors.Is(err, pmdoc.ErrMoveInsideItself) {
			return nil, &ErrInvalidOp{Field: field, Reason: err.Error()}
		}
		if errors.Is(err, pmdoc.ErrSchema) {
			return nil, &ErrInvalidOp{Field: "block", Reason: err.Error()}
		}
		if err != nil {
			return out, err
		}
		return out, refuseOptionMovedOutOfOpenAsk(tree.node, out, op.Block)
	case "retype":
		if op.Block == "" {
			return nil, invalidOp("block")
		}
		if op.Type == "" {
			return nil, invalidOp("type")
		}
		attributes, err := blockValuesOf(op.Attributes)
		if err != nil {
			return nil, &ErrInvalidOp{Field: "attributes", Reason: err.Error(), Err: err}
		}
		out, err := pmdoc.RetypeBlock(tree.node, op.Block, op.Type, pmdoc.LineFeedAttrs(attributes))
		err = blockNotFound(tree, op, "block", op.Block, err)
		if errors.Is(err, pmdoc.ErrSchema) {
			field := "attributes"
			switch {
			case errors.Is(err, pmdoc.ErrUnknownBlockType):
				field = "type"
			case errors.Is(err, pmdoc.ErrBlockNotRetypable):
				field = "block"
			}
			return nil, &ErrInvalidOp{Field: field, Reason: err.Error()}
		}
		return out, err
	default:
		return nil, invalidOp("op")
	}
}

func blockValuesOf(attributes model.EditAttributes) (pmdoc.BlockValues, error) {
	values := make(pmdoc.BlockValues, len(attributes))
	for name, raw := range attributes {
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, fmt.Errorf("decode the attribute %s: %w", name, err)
		}
		values[name] = value
	}
	return values, nil
}

func refuseOptionMovedOutOfOpenAsk(before, after *pmdoc.Node, id string) error {
	ask := openAskHolding(before, id)
	if ask == nil {
		return nil
	}
	askID := ask.ID()
	if owner := optionOwner(after, id); owner != nil && owner.ID() == askID && owner.Type == ask.Type && keepsDirectOptions(ask, owner) {
		return nil
	}
	return &ErrInvalidOp{Field: "block", Reason: fmt.Sprintf(
		"block %q is an option of the open ask %q, and moving it out of the ask would take it from the options a person answers from; move it within the ask's options, or edit the ask's options with dispatch edit-ask",
		id, askID,
	)}
}

func keepsDirectOptions(before, after *pmdoc.Node) bool {
	kept := directOptions(after)
	for _, id := range directOptions(before) {
		if !slices.Contains(kept, id) {
			return false
		}
	}
	return true
}

func directOptions(block *pmdoc.Node) []string {
	var ids []string
	for _, child := range block.Children {
		if child.Type != "bullet_list" {
			continue
		}
		for _, item := range child.Children {
			if id := item.ID(); id != "" {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

func openAskHolding(tree *pmdoc.Node, id string) *pmdoc.Node {
	owner := optionOwner(tree, id)
	if owner == nil {
		return nil
	}
	if state, _ := pmdoc.AskOf(owner).State(); state != "" && state != asks.StateOpen {
		return nil
	}
	return owner
}

func optionOwner(tree *pmdoc.Node, id string) *pmdoc.Node {
	path := pathToBlock(tree, id)
	for at := len(path) - 2; at >= 0; at-- {
		if !pmdoc.TypeWaitsOnPerson(path[at].Type) {
			continue
		}
		if slices.ContainsFunc(path[at+1:], func(node *pmdoc.Node) bool { return node.Type == "bullet_list" }) {
			return path[at]
		}
	}
	return nil
}

func pathToBlock(tree *pmdoc.Node, id string) []*pmdoc.Node {
	var path []*pmdoc.Node
	var walk func(node *pmdoc.Node) bool
	walk = func(node *pmdoc.Node) bool {
		path = append(path, node)
		if node.ID() == id {
			return true
		}
		for _, child := range node.Children {
			if walk(child) {
				return true
			}
		}
		path = path[:len(path)-1]
		return false
	}
	if id == "" || !walk(tree) {
		return nil
	}
	return path
}

func listItemSelected(at pmdoc.TextblockAt, r pmdoc.Range) (string, error) {
	if len(at.Ancestors) == 0 || at.Ancestors[0].Type != "list_item" || at.Ancestors[0].ID() == "" {
		return "", fmt.Errorf("%w: no list item carrying a block id holds the text a list marker selected at %d", pmdoc.ErrSchema, r.From)
	}
	return at.Ancestors[0].ID(), nil
}

type deleteTarget struct {
	field string
	block string
	held  map[string]struct{}
	text  pmdoc.Range
}

func deleteOperation(tree *batchTree, op model.EditOp) (deleteTarget, *pmdoc.Node, error) {
	if _, _, err := intoBlock(op); err != nil {
		return deleteTarget{}, nil, err
	}
	if op.Block != "" && op.Find != "" {
		return deleteTarget{}, nil, &ErrInvalidOp{Field: "find", Reason: "delete takes find or block, not both"}
	}
	target, err := resolveDelete(tree, op)
	if err != nil {
		return deleteTarget{}, nil, err
	}
	next, err := applyDelete(tree, op, target)
	return target, next, err
}

func resolveDelete(tree *batchTree, op model.EditOp) (deleteTarget, error) {
	if op.Block != "" {
		return heldDelete(tree, op, "block", op.Block)
	}
	if op.Find == "" {
		return deleteTarget{}, invalidOp("find or block")
	}
	r, at, _, byMarker, err := findEditQuote(tree, op)
	if err != nil {
		return deleteTarget{}, err
	}
	if byMarker {
		item, err := listItemSelected(at, r)
		if err != nil {
			return deleteTarget{}, err
		}
		target, err := heldDelete(tree, op, "find", item)
		target.text = r
		return target, err
	}
	return deleteTarget{field: "find", text: r}, nil
}

func heldDelete(tree *batchTree, op model.EditOp, field, blockID string) (deleteTarget, error) {
	valid, err := tree.validated("BlockDescendantIDs")
	if err != nil {
		return deleteTarget{}, invalidSchemaOp(field, err)
	}
	ids, err := valid.BlockDescendantIDs(blockID)
	if err != nil {
		return deleteTarget{}, invalidSchemaOp(field, blockNotFound(tree, op, field, blockID, err))
	}
	_, written := tree.wrote[blockID]
	held := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, kept := tree.wrote[id]; kept && !written {
			continue
		}
		held[id] = struct{}{}
	}
	return deleteTarget{field: field, block: blockID, held: held}, nil
}

func applyDelete(tree *batchTree, op model.EditOp, target deleteTarget) (*pmdoc.Node, error) {
	if target.block != "" {
		return deleteHeldBlock(tree, op, target)
	}
	valid, err := tree.validated("DeleteTextblock")
	if err != nil {
		return nil, invalidSchemaOp("find", err)
	}
	if out, removed, err := valid.DeleteTextblock(target.text); err != nil || removed {
		return out, invalidSchemaOp("find", err)
	}
	empty, err := parseInput("")
	if err != nil {
		return nil, err
	}
	out, err := valid.Splice(target.text, empty)
	if err != nil {
		return nil, invalidSchemaOp("find", err)
	}
	found, err := matchedBlocks(valid, target.text)
	if err != nil {
		return nil, err
	}
	return out, refuseCodePipeInTableCell(valid, out, found, "find", "deleting find", op.Find, "")
}

func deleteHeldBlock(tree *batchTree, op model.EditOp, target deleteTarget) (*pmdoc.Node, error) {
	valid, err := tree.validated("DeleteBlock")
	if err != nil {
		return nil, invalidSchemaOp(target.field, err)
	}
	out, err := valid.DeleteBlockKeeping(target.block, target.held)
	var kept *pmdoc.KeptBlocksDoNotFitError
	if errors.As(err, &kept) {
		advice := "delete those blocks by an operation of their own, or write them outside that block"
		if kept.StandsInside {
			advice = "delete those blocks by an operation of their own"
		}
		return nil, &ErrInvalidOp{Field: target.field, Reason: fmt.Sprintf(
			"block %q holds blocks an earlier insert or move of this edit wrote inside it, which its delete keeps where it stood, and %v; %s",
			target.block, err, advice,
		)}
	}
	return out, invalidSchemaOp(target.field, blockNotFound(tree, op, target.field, target.block, err))
}

func anchorOf(op model.EditOp) (anchor string, after bool, err error) {
	if (op.After == "" && op.Before == "") || (op.After != "" && op.Before != "") {
		if op.Op == "insert" {
			return "", false, &ErrInvalidOp{Field: "after, before or into", Reason: "an insert names exactly one of after, before and into"}
		}
		return "", false, invalidOp("after or before")
	}
	if op.After != "" {
		return op.After, true, nil
	}
	return op.Before, false, nil
}

func intoBlock(op model.EditOp) (blockID string, inside bool, err error) {
	if op.Into == "" {
		return "", false, nil
	}
	if op.Op != "insert" {
		return "", false, &ErrInvalidOp{Field: "into", Reason: "into is an insert's alone: it names the block the insert's markdown goes inside"}
	}
	if op.After != "" || op.Before != "" {
		return "", false, &ErrInvalidOp{Field: "into", Reason: "an insert names exactly one of after, before and into: into writes inside a block, after and before beside one"}
	}
	blockID, named := strings.CutPrefix(op.Into, "block:")
	if !named || blockID == "" {
		return "", false, &ErrInvalidOp{Field: "into", Reason: fmt.Sprintf(
			`%q names no block: into takes "block:<id>" alone, the block the markdown goes inside; a quote, a heading: anchor, start and end name places beside blocks, which after and before take`, op.Into)}
	}
	return blockID, true, nil
}

func insertInto(tree *batchTree, op model.EditOp, blockID string, budget *pmdoc.WriteBudget, backs *blockReadBacks, kept *pmdoc.WrittenReadBack) (*pmdoc.Node, error) {
	valid, err := tree.validated("InsertInto")
	if err != nil {
		return nil, invalidSchemaOp("markdown", err)
	}
	out, with, err := valid.InsertInto(blockID, func(parent string) (*pmdoc.Node, error) {
		fragment, err := parseFragmentIntoInputReferring(op.Markdown, parent, tree.footnoteLabels(op.Markdown), budget, tree.node)
		return fragment, invalidMarkdownOp("markdown", err)
	})
	if errors.Is(err, pmdoc.ErrHoldsNoBlocks) {
		return nil, &ErrInvalidOp{Field: "into", Reason: err.Error() + `: into names a block that holds others, such as a decision or an ask, and the markdown closes it; write beside this one with after or before`}
	}
	if err != nil {
		return nil, invalidSchemaOp("markdown", blockNotFound(tree, op, "into", blockID, err))
	}
	if err := valid.RepeatedBlockID(out, with); err != nil {
		return nil, &ErrInvalidOp{Field: "markdown", Reason: err.Error()}
	}
	if backs == nil {
		return out, nil
	}
	if err := tree.refuseMisreadWrite("markdown", out, with, kept); err != nil {
		return nil, err
	}
	return out, nil
}

func anchorField(after bool) string {
	if after {
		return "after"
	}
	return "before"
}

func replacementMarkdown(valid pmdoc.ValidDocument, r pmdoc.Range, find, with string, byMarker bool) (text string, level int, err error) {
	own, ok := valid.MarkerAt(r.From)
	if !ok || own.Kind == pmdoc.MarkerNone {
		return with, 0, nil
	}
	written, width := pmdoc.LeadingBlockMarker(with)
	if written.Kind != own.Kind {
		return with, 0, nil
	}
	if own.Kind == pmdoc.MarkerHeading && pmdoc.HeadingMarker(find) != "" {
		selector, _ := pmdoc.LeadingBlockMarker(find)
		if selector.Level == own.Level && written.Level != own.Level {
			return with[width:], written.Level, nil
		}
		return with[width:], 0, nil
	}
	if byMarker {
		text := with[width:]
		bare := text
		if _, found, boxWidth := pmdoc.LeadingTaskCheckbox(text); found && valid.TaskItemAt(r.From) {
			bare = text[boxWidth:]
		}
		if strings.TrimSpace(bare) == "" {
			return "", 0, &ErrInvalidOp{Field: "with", Reason: fmt.Sprintf(
				"with %q is the selected item's marker with no text after it, which would empty the item; give the item's new text after the marker, or pass an empty with to delete the item's text on purpose",
				with,
			)}
		}
		return text, 0, nil
	}
	return "", 0, &ErrInvalidOp{Field: "with", Reason: fmt.Sprintf(
		"with begins with a marker of the same kind as the matched block's own (%s, which the block renders as %q), so the result would carry it twice; omit the marker to replace the block's text, backslash-escape it (%s) to keep prose that merely looks like a marker, or write the block's new text on the first line and the new blocks on the lines under it (`p\\n- q` gives the block the text `p` and writes the list under it)",
		written.Kind, own.Markdown(), escapedMarkerExample(with, width),
	)}
}

func escapedMarkerExample(with string, width int) string {
	marker := with[:width]
	cut := strings.IndexAny(marker, "#-*+")
	if punctuation := strings.IndexAny(marker, ".)"); punctuation >= 0 {
		cut = punctuation
	}
	if cut < 0 {
		return "`" + with + "`"
	}
	return "`" + marker[:cut] + `\` + marker[cut:] + with[width:] + "`"
}

func invalidSchemaOp(field string, err error) error {
	if errors.Is(err, pmdoc.ErrSchema) {
		return &ErrInvalidOp{Field: field, Reason: err.Error()}
	}
	return err
}

func invalidBlockPointerOp(err error) error {
	if errors.Is(err, pmdoc.ErrBlockPointer) {
		return &ErrInvalidOp{Field: "attributes", Reason: err.Error(), Err: err}
	}
	return err
}

func invalidTableIndexOp(err error) error {
	var invalidIndex *pmdoc.TableIndexError
	if errors.As(err, &invalidIndex) {
		return &ErrInvalidOp{Field: "index", Reason: err.Error()}
	}
	return invalidSchemaOp("block", err)
}

func tableIndex(tree *pmdoc.Node, blockID, axis string, raw json.RawMessage) (int, error) {
	supplied := strings.TrimSpace(string(raw))
	if supplied == "" {
		return 0, invalidTableIndex(tree, blockID, axis, "missing", "index is required")
	}
	if supplied == "0" {
		return 0, nil
	}
	if supplied[0] < '1' || supplied[0] > '9' {
		return 0, invalidTableIndex(tree, blockID, axis, supplied, fmt.Sprintf("index %s must be a non-negative integer", supplied))
	}
	for _, character := range supplied[1:] {
		if character < '0' || character > '9' {
			return 0, invalidTableIndex(tree, blockID, axis, supplied, fmt.Sprintf("index %s must be a non-negative integer", supplied))
		}
	}
	index, err := strconv.Atoi(supplied)
	if err != nil {
		return 0, invalidTableIndex(tree, blockID, axis, supplied, fmt.Sprintf("index %s must be a non-negative integer", supplied))
	}
	return index, nil
}

func invalidTableIndex(tree *pmdoc.Node, blockID, axis, supplied, problem string) error {
	return invalidTableIndexOp(pmdoc.TableIndexErrorFor(tree, blockID, axis, supplied, problem))
}

func invalidMarkdownOp(field string, err error) error {
	if errors.Is(err, ErrInvalidMarkdown) {
		return &ErrInvalidOp{Field: field, Reason: err.Error(), Err: err}
	}
	return err
}

func quoteInOneTextblock(tree *batchTree, field, quote string, occurrence *int) (r pmdoc.Range, spelled pmdoc.Spelling, byMarker bool, err error) {
	r, spelled, byMarker, err = resolveEditQuote(tree, field, quote, occurrence)
	if err != nil {
		return pmdoc.Range{}, pmdoc.Spelling{}, false, err
	}
	finder, err := tree.finder()
	if err != nil {
		return pmdoc.Range{}, pmdoc.Spelling{}, false, err
	}
	if finder.SpansBlocks(r) {
		return pmdoc.Range{}, pmdoc.Spelling{}, false, quoteSpansBlocks(tree, field, quote, r)
	}
	return r, spelled, byMarker, nil
}

func findEditQuote(tree *batchTree, op model.EditOp) (r pmdoc.Range, at pmdoc.TextblockAt, spelled pmdoc.Spelling, byMarker bool, err error) {
	r, spelled, byMarker, err = quoteInOneTextblock(tree, "find", op.Find, op.Occurrence)
	if err != nil {
		return pmdoc.Range{}, pmdoc.TextblockAt{}, pmdoc.Spelling{}, false, err
	}
	at, _ = tree.valid.ContainingTextblock(r.From)
	if err := refuseCrossing(tree, at, op, r, removedText(at, r, op.Op == "replace", byMarker), spelled, byMarker); err != nil {
		return pmdoc.Range{}, pmdoc.TextblockAt{}, pmdoc.Spelling{}, false, err
	}
	return r, at, spelled, byMarker, nil
}

func refuseCrossing(tree *batchTree, at pmdoc.TextblockAt, op model.EditOp, r, removed pmdoc.Range, spelled pmdoc.Spelling, byMarker bool) error {
	writes := op.Op == "replace"
	span, crossing, written := crossedSpan(tree, at, op, r, removed, spelled, byMarker)
	if crossing == pmdoc.CrossesNoSpan {
		return nil
	}
	refusal := &ErrFindCrossesSpan{Quote: op.Find, Writes: writes}
	cut := at.CutLinksWrittenAsItsText(r, removed)
	if len(cut) > 0 {
		if another, found := at.AnotherLink(r, removed, spelled); found {
			refusal.Another = another
		}
		span, crossing = cut[0], pmdoc.CutsLinkWrittenAsItsText
	}
	refusal.Span, refusal.Crossing, refusal.Cut = span, crossing, cut
	named, kept := r, removed
	for _, link := range cut {
		named = pmdoc.Range{From: min(named.From, link.Range.From), To: max(named.To, link.Range.To)}
		kept = pmdoc.Range{From: min(kept.From, link.Range.From), To: max(kept.To, link.Range.To)}
	}
	own, err := at.FindOver(span.Mark, named, r, spelled)
	if err != nil {
		return err
	}
	quotes := []string{own}
	if len(cut) > 0 && refusal.Another.Mark.Type == "" {
		text, err := at.TextOver(named)
		if err != nil {
			return err
		}
		if text != own {
			quotes = []string{text, own}
		}
	}
	var blocked pmdoc.Span
	var blocking pmdoc.Crossing
	var blockedWritten pmdoc.Written
	for index, quote := range quotes {
		if byMarker && quote != "" {
			quote = strings.TrimSuffix(op.Find, pmdoc.ParseListItemQuote(op.Find).Text) + quote
		}
		if refusal.Own, blocked, blocking, blockedWritten = findKeepingRange(tree, at, op, quote, named, kept, byMarker); refusal.Own.Quote != "" {
			refusal.OwnSpellsMarkup = index > 0 || refusal.Another.Mark.Type != ""
			return refusal
		}
	}
	if blocked.Mark.Type == "" {
		blocked, blocking, blockedWritten = span, crossing, written
	}
	refusal.Blocked, refusal.Blocking = blocked, blocking
	if writes {
		refusal.Kept = at.KeptOnSpace(blocked.Mark, blocked.Range, named, blockedWritten)
	}
	return refusal
}

func crossedSpan(tree *batchTree, at pmdoc.TextblockAt, op model.EditOp, r, removed pmdoc.Range, spelled pmdoc.Spelling, byMarker bool) (span pmdoc.Span, crossing pmdoc.Crossing, written pmdoc.Written) {
	if op.Op != "replace" {
		span, crossing = at.CrossedSpan(r, removed, spelled, nil)
		return span, crossing, pmdoc.Written{}
	}
	if span, crossing = at.CrossedSpan(r, removed, spelled, &written); crossing == pmdoc.CrossesNoSpan {
		return span, crossing, written
	}
	written = writtenOver(tree, at, r, op, spelled, byMarker)
	if crossing == pmdoc.LeavesEdgeOnSpace || crossing == pmdoc.SplitsOnSpace {
		span, crossing = at.CrossedSpan(r, removed, spelled, &written)
	}
	return span, crossing, written
}

func writtenOver(tree *batchTree, at pmdoc.TextblockAt, r pmdoc.Range, op model.EditOp, spelled pmdoc.Spelling, byMarker bool) pmdoc.Written {
	read, err := readReplacementWith(tree, at, r, op, byMarker)
	if err != nil {
		return pmdoc.Written{}
	}
	if read.blocks {
		removed, err := blockReplacementRemoves(at, r)
		if err != nil {
			return pmdoc.Written{}
		}
		return pmdoc.BlocksOver(removed)
	}
	with, err := read.textOf(tree, at, r, spelled, pmdoc.NewWriteBudget())
	if err != nil {
		return pmdoc.Written{}
	}
	markInlineReplacement(tree, r, with, spelled)
	return at.WrittenBy(with.Children[0].Children)
}

func removedText(at pmdoc.TextblockAt, r pmdoc.Range, writes, byMarker bool) pmdoc.Range {
	if byMarker && !writes {
		return at.Content
	}
	return r
}

func blockReplacementRemoves(at pmdoc.TextblockAt, r pmdoc.Range) (pmdoc.Range, error) {
	return at.SpaceBeside(r, markdownSpace)
}

func findKeepingRange(tree *batchTree, at pmdoc.TextblockAt, op model.EditOp, quote string, r, removed pmdoc.Range, byMarker bool) (named NamedFind, blocked pmdoc.Span, blocking pmdoc.Crossing, written pmdoc.Written) {
	if quote == "" {
		return NamedFind{}, pmdoc.Span{}, pmdoc.CrossesNoSpan, pmdoc.Written{}
	}
	finder, err := tree.finder()
	if err != nil {
		return NamedFind{}, pmdoc.Span{}, pmdoc.CrossesNoSpan, pmdoc.Written{}
	}
	occurrenceOf := finder.OccurrenceOf
	if byMarker {
		occurrenceOf = finder.ListItemOccurrenceOf
	}
	index, matches, found := occurrenceOf(quote, r)
	if !found {
		return NamedFind{}, pmdoc.Span{}, pmdoc.CrossesNoSpan, pmdoc.Written{}
	}
	named = NamedFind{Quote: quote}
	if op.Occurrence != nil || matches > 1 {
		named.Occurrence = &index
	}
	resolved, spelled, selects, err := resolveEditQuote(tree, "find", named.Quote, named.Occurrence)
	if err != nil || resolved != r || selects != byMarker {
		return NamedFind{}, pmdoc.Span{}, pmdoc.CrossesNoSpan, pmdoc.Written{}
	}
	own := op
	own.Find, own.Occurrence = named.Quote, named.Occurrence
	if crossed, crossing, written := crossedSpan(tree, at, own, r, removed, spelled, selects); crossing != pmdoc.CrossesNoSpan {
		return NamedFind{}, crossed, crossing, written
	}
	return named, pmdoc.Span{}, pmdoc.CrossesNoSpan, pmdoc.Written{}
}

func quoteSpansBlocks(tree *batchTree, field, quote string, r pmdoc.Range) error {
	refusal := &ErrQuoteSpansBlocks{Quote: quote, Field: field}
	first, startsInCell := tableCellAt(tree.valid, r.From)
	last, endsInCell := tableCellAt(tree.valid, r.To)
	if startsInCell && endsInCell && first != last {
		refusal.Cells = []string{pmdoc.TextContent(first), pmdoc.TextContent(last)}
	}
	return refusal
}

func resolveEditQuote(tree *batchTree, field, quote string, occurrence *int) (r pmdoc.Range, spelled pmdoc.Spelling, byMarker bool, err error) {
	finder, err := tree.finder()
	if err != nil {
		return pmdoc.Range{}, pmdoc.Spelling{}, false, err
	}
	if pmdoc.ParseListItemQuote(quote).Text != "" {
		if r, err = finder.FindWritten(quote, occurrence); err == nil {
			return r, pmdoc.Spelling{}, false, nil
		}
		if !matchedNothing(err) {
			return pmdoc.Range{}, pmdoc.Spelling{}, false, describeQuoteError(tree, field, quote, err)
		}
		selected, selectedSpelling, selectErr := finder.FindListItem(quote, occurrence)
		if selectErr == nil {
			return selected, selectedSpelling, true, nil
		}
		if !matchedNothing(selectErr) {
			return pmdoc.Range{}, pmdoc.Spelling{}, false, describeQuoteError(tree, field, quote, selectErr)
		}
	}
	if r, spelled, err = finder.FindSpelling(quote, occurrence, nil); err == nil {
		return r, spelled, false, nil
	}
	return pmdoc.Range{}, pmdoc.Spelling{}, false, describeQuoteError(tree, field, quote, err)
}

func matchedNothing(err error) bool {
	var missing *pmdoc.ErrQuoteNotFound
	return errors.As(err, &missing) && missing.Matches == 0
}

func describeQuoteError(tree *batchTree, field, quote string, err error) error {
	var missing *pmdoc.ErrQuoteNotFound
	if errors.As(err, &missing) {
		if delimiter, unbalanced := pmdoc.UnbalancedInlineMark(quote); unbalanced {
			return &ErrInvalidOp{Field: field, Reason: fmt.Sprintf(
				"inline marks in %s must be balanced: %q opens a span the quote never closes, so it cannot match the text as rendered; quote the whole marked span or none of it; nearest blocks: %s",
				field, delimiter, pmdoc.QuoteBlocks(missing.Nearest),
			)}
		}
		if missing.Matches == 0 {
			if cells := tableRowQuoted(tree.node, quote); len(cells) > 0 {
				return &ErrQuoteNotFound{Quote: quote, Field: field, Cells: cells}
			}
		}
		return &ErrQuoteNotFound{Quote: quote, Nearest: missing.Nearest, Matches: missing.Matches}
	}
	var ambiguous *pmdoc.ErrTargetAmbiguous
	if errors.As(err, &ambiguous) {
		return &ErrAnchorAmbiguous{Kind: "quote", Target: quote, Candidates: ambiguous.Candidates}
	}
	if errors.Is(err, pmdoc.ErrTargetSpansBlocks) {
		return &ErrQuoteSpansBlocks{Quote: quote, Field: field}
	}
	return err
}

func tableRowQuoted(doc *pmdoc.Node, quote string) []string {
	parts := cellQuoteParts(quote)
	if len(parts) < 2 {
		return nil
	}
	shown := make([]string, len(parts))
	for index, part := range parts {
		shown[index] = renderedInlineText(part)
	}
	var cells []string
	pmdoc.Walk(doc, func(node *pmdoc.Node) bool {
		if node.Type != "table_row" && node.Type != "table_header_row" {
			return true
		}
		texts := make([]string, len(node.Children))
		for index, cell := range node.Children {
			texts[index] = pmdoc.TextContent(cell)
		}
		for start := range len(texts) - len(parts) + 1 {
			run := texts[start : start+len(parts)]
			matched := true
			for index, part := range parts {
				if !cellHolds(run[index], part, shown[index]) {
					matched = false
					break
				}
			}
			if matched {
				cells = run
				return false
			}
		}
		return true
	})
	return cells
}

func cellHolds(text, part, shown string) bool {
	text = strings.Join(strings.Fields(text), " ")
	if part == "" {
		return text == ""
	}
	for _, piece := range []string{part, shown} {
		piece = strings.Join(strings.Fields(piece), " ")
		if piece != "" && strings.Contains(text, piece) {
			return true
		}
	}
	return false
}

func renderedInlineText(markdown string) string {
	nodes, err := pmdoc.ParseInline(markdown, pmdoc.NewWriteBudget())
	if err != nil {
		return markdown
	}
	var text strings.Builder
	for _, node := range nodes {
		text.WriteString(pmdoc.TextContent(node))
	}
	return text.String()
}

func cellQuoteParts(quote string) []string {
	var parts []string
	var part strings.Builder
	split := false
	flush := func() {
		parts = append(parts, strings.TrimSpace(part.String()))
		part.Reset()
	}
	for index := 0; index < len(quote); index++ {
		if quote[index] != '\\' && quote[index] != '|' {
			part.WriteByte(quote[index])
			continue
		}
		run := 0
		for index < len(quote) && quote[index] == '\\' {
			run++
			index++
		}
		if index == len(quote) || quote[index] != '|' {
			part.WriteString(strings.Repeat(`\`, run))
			index--
			continue
		}
		if run%2 == 1 {
			part.WriteString(strings.Repeat(`\`, run-1))
			part.WriteByte('|')
			continue
		}
		part.WriteString(strings.Repeat(`\`, run))
		split = true
		flush()
	}
	flush()
	if !split {
		return nil
	}
	if parts[0] == "" {
		parts = parts[1:]
	}
	if len(parts) > 0 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	return parts
}

func tableCellAt(valid pmdoc.ValidDocument, position int) (*pmdoc.Node, bool) {
	at, ok := valid.ContainingTextblock(position)
	if !ok || len(at.Ancestors) == 0 {
		return nil, false
	}
	if parent := at.Ancestors[0].Type; parent != "table_cell" && parent != "table_header" {
		return nil, false
	}
	return at.Node, true
}

func insertTarget(tree *batchTree, op model.EditOp, field, anchor string, occurrence *int) (pmdoc.Range, error) {
	switch anchor {
	case "start":
		return pmdoc.Range{}, nil
	case "end":
		position := pmdoc.Size(tree.node)
		return pmdoc.Range{From: position, To: position}, nil
	}
	if title, ok := strings.CutPrefix(anchor, "heading:"); ok {
		if title == "" {
			return pmdoc.Range{}, invalidOp("heading")
		}
		valid, err := tree.validated("FindHeading")
		if err != nil {
			return pmdoc.Range{}, err
		}
		r, err := valid.FindHeading(title, occurrence)
		var ambiguous *pmdoc.ErrTargetAmbiguous
		if errors.As(err, &ambiguous) {
			return pmdoc.Range{}, &ErrAnchorAmbiguous{
				Kind: "heading anchor", Target: title, Candidates: ambiguous.Candidates,
			}
		}
		return r, err
	}
	if blockID, ok := strings.CutPrefix(anchor, "block:"); ok {
		if blockID == "" {
			return pmdoc.Range{}, invalidOp("block")
		}
		valid, err := tree.validated("BlockRange")
		if err != nil {
			return pmdoc.Range{}, err
		}
		r, err := valid.BlockRange(blockID)
		if err != nil {
			return pmdoc.Range{}, blockNotFound(tree, op, field, blockID, err)
		}
		return r, nil
	}
	r, _, _, err := quoteInOneTextblock(tree, field, anchor, occurrence)
	return r, err
}

func refuseUnreadableReplacement(before pmdoc.ValidDocument, after *pmdoc.Node, found matchBlocks, with string, backs *blockReadBacks) error {
	_, unreadable, err := replacementBroke(before.Node(), after, found, backs.replaced(before.Node(), after, found).read)
	if err != nil || unreadable == nil {
		return err
	}
	return &ErrInvalidOp{Field: "with", Reason: unreadableReason(with, unreadable)}
}

func refuseReshapedReplacement(before pmdoc.ValidDocument, after *pmdoc.Node, found matchBlocks, with string, backs *blockReadBacks) error {
	_, reshaped, err := replacementBroke(before.Node(), after, found, backs.replaced(before.Node(), after, found).shape)
	if err != nil || reshaped == nil {
		return err
	}
	return &ErrInvalidOp{Field: "with", Reason: fmt.Sprintf(
		"with %q is text the document reads back as another block where it lands (%v); write it inside a line of text",
		with, reshaped,
	)}
}

func refuseCodePipeInTableCell(before pmdoc.ValidDocument, after *pmdoc.Node, found matchBlocks, field, opening, value, advice string) error {
	beforeTree := before.Node()
	first, last, lastAfter := found.first, found.last, found.lastAfter(after)
	if gains, err := pmdoc.GainsTableCodePipe(beforeTree.Children[first:last+1], after.Children[first:lastAfter+1]); err != nil || !gains {
		return err
	}
	var held map[string]int
	for index := first; index <= last; index++ {
		cells, err := pmdoc.TableCodePipes(beforeTree.Children[index])
		if err != nil {
			return err
		}
		for _, cell := range cells {
			if held == nil {
				held = map[string]int{}
			}
			held[cell.Code]++
		}
	}
	for index := first; index <= lastAfter; index++ {
		cells, err := pmdoc.TableCodePipes(after.Children[index])
		if err != nil {
			return err
		}
		for _, cell := range cells {
			if held[cell.Code] > 0 {
				held[cell.Code]--
				continue
			}
			reason := fmt.Sprintf("%s %q leaves code the document cannot store where it lands: %v", opening, value, cell)
			if advice != "" {
				reason += "; " + advice
			}
			return &ErrInvalidOp{Field: field, Reason: reason}
		}
	}
	return nil
}

func unreadableReason(with string, unreadable error) string {
	if errors.Is(unreadable, pmdoc.ErrBlockHTML) {
		return fmt.Sprintf(
			"with %q is HTML that opens a block where it lands, and the Proof schema carries no block HTML; keep the HTML inside a line, where it opens no block",
			with,
		)
	}
	return fmt.Sprintf("with %q leaves markdown the document cannot read back where it lands (%v); write it inside a line of text, or insert the block you mean as its own block", with, unreadable)
}

func withoutDroppedEdgeSpace(find, with string, at pmdoc.TextblockAt, r pmdoc.Range) string {
	if strings.TrimSpace(with) == "" {
		return with
	}
	opening := func(value string) string {
		return value[:len(value)-len(strings.TrimLeftFunc(value, unicode.IsSpace))]
	}
	ending := func(value string) string {
		return value[len(strings.TrimRightFunc(value, unicode.IsSpace)):]
	}
	open, end := opening(find), ending(find)
	if open != opening(with) {
		open = ""
	}
	if end != ending(with) {
		end = ""
	}
	if open == "" && end == "" {
		return with
	}
	matched := matchedText(at, r)
	if open != "" && !strings.HasPrefix(matched, open) {
		with = with[len(open):]
	}
	if end != "" && !strings.HasSuffix(matched, end) {
		with = with[:len(with)-len(end)]
	}
	return with
}

func matchedText(at pmdoc.TextblockAt, r pmdoc.Range) string {
	var matched strings.Builder
	pos := at.Content.From
	for _, child := range at.Node.Children {
		if pos >= r.To {
			break
		}
		if child.Type != "text" {
			if pos >= r.From {
				matched.WriteRune('\uFFFC')
			}
			pos++
			continue
		}
		for _, char := range child.Text {
			if pos >= r.To {
				break
			}
			if pos >= r.From {
				matched.WriteRune(char)
			}
			pos += text.RuneUnits16(char)
		}
	}
	return matched.String()
}

func applyReplace(tree *batchTree, op model.EditOp, budget *pmdoc.WriteBudget, backs *blockReadBacks, kept *pmdoc.WrittenReadBack) (*pmdoc.Node, error) {
	if op.Find == "" {
		return nil, invalidOp("find")
	}
	r, at, spelled, byMarker, err := findEditQuote(tree, op)
	if err != nil {
		return nil, err
	}
	code := at.Node.Type == "code_block"
	var with *pmdoc.Node
	blocks := false
	level := 0
	var tick *bool
	var removed pmdoc.Range
	if code {
		with = codeReplacement(withoutDroppedEdgeSpace(op.Find, op.With, at, r))
	} else {
		read, err := readReplacementWith(tree, at, r, op, byMarker)
		if err != nil {
			return nil, err
		}
		blocks, level, tick = read.blocks, read.level, read.tick
		if blocks {
			if removed, err = blockReplacementRemoves(at, r); err != nil {
				return nil, err
			}
			if err := refuseCrossing(tree, at, op, r, removed, spelled, byMarker); err != nil {
				return nil, err
			}
			if with, err = parseFragmentInputReferring(read.markdown, opensDocument(tree.valid, r.From), tree.footnoteLabels(read.markdown), budget, tree.node); err != nil {
				return nil, invalidMarkdownOp("with", err)
			}
		} else if with, err = read.textOf(tree, at, r, spelled, budget); err != nil {
			return nil, err
		}
	}
	if !blocks && hasHardBreak(with) && at.OneLine() {
		return nil, &ErrInvalidOp{Field: "with", Reason: fmt.Sprintf(
			"with %q carries a hard break, which a heading or a table cell cannot hold: it is written on one line, so the break would end the block there; write the text without the break, or insert a new block after this one",
			op.With,
		)}
	}
	if blocks {
		anchors, _ := tree.valid.MarksCovering(r)
		if err := markBlockReplacement(with, anchors, op.With); err != nil {
			return nil, err
		}
	} else {
		markInlineReplacement(tree, r, with, spelled)
	}
	valid, err := tree.validated("Splice")
	if err != nil {
		return nil, err
	}
	var next *pmdoc.Node
	if blocks {
		if next, err = blockReplacement(valid, at, r, with, op.With); err != nil {
			return nil, err
		}
	} else {
		next, err = valid.Splice(r, with)
		err = invalidSchemaOp("with", err)
		if err == nil && level != 0 {
			next, err = setHeadingLevel(valid, next, r.From, level)
		}
		if err != nil {
			return nil, err
		}
	}
	if tick != nil {
		if next, err = setTaskChecked(valid, next, r.From, *tick); err != nil {
			return nil, err
		}
	}
	found, err := matchedBlocks(valid, r)
	if err != nil {
		return nil, err
	}
	if blocks {
		if backs != nil {
			if err := refuseRepeatedWrittenBlockID(valid, next, with); err != nil {
				return nil, err
			}
		}
		next = settleBlockReplacement(valid, next, found, at, r, removed, with, op.With, kept)
	}
	if backs == nil {
		return next, nil
	}
	if code {
		return next, refuseCodeThatReshapesItsBlock(valid, next, found, at, "with", op.With, backs)
	}
	if err := refuseCodePipeInTableCell(valid, next, found, "with", "with", op.With, ""); err != nil {
		return nil, err
	}
	if err := refuseUnreadableReplacement(valid, next, found, op.With, backs); err != nil {
		return nil, err
	}
	if err := refuseReshapedReplacement(valid, next, found, op.With, backs); err != nil {
		return nil, err
	}
	if !blocks {
		tree.deferReadBack("with", next, with)
		return next, nil
	}
	return next, tree.refuseMisreadWrite("with", next, with, kept)
}

func markInlineReplacement(tree *batchTree, r pmdoc.Range, with *pmdoc.Node, spelled pmdoc.Spelling) {
	anchors, spans := tree.valid.MarksCovering(r)
	pmdoc.AddMarks(with, anchors)
	pmdoc.AddSpanMarks(with, tree.valid.WithoutWholeLinkWrittenAsItsText(pmdoc.WithoutQuotedMarkup(spans, spelled), r))
}

func setHeadingLevel(before pmdoc.ValidDocument, spliced *pmdoc.Node, position, level int) (*pmdoc.Node, error) {
	valid, err := before.Edited(spliced, "SetHeadingLevel")
	if err != nil {
		return nil, err
	}
	return valid.SetHeadingLevel(position, level)
}

func setTaskChecked(before pmdoc.ValidDocument, spliced *pmdoc.Node, position int, checked bool) (*pmdoc.Node, error) {
	valid, err := before.Edited(spliced, "SetTaskChecked")
	if err != nil {
		return nil, err
	}
	return valid.SetTaskChecked(position, checked)
}

type replacementWith struct {
	markdown    string
	level       int
	tick        *bool
	blocks      bool
	definitions bool
	edges       string
	parsed      *pmdoc.Node
}

func (read replacementWith) textOf(tree *batchTree, at pmdoc.TextblockAt, r pmdoc.Range, spelled pmdoc.Spelling, budget *pmdoc.WriteBudget) (*pmdoc.Node, error) {
	footnotes := tree.inlineFootnoteLabels(read.markdown, r, spelled)
	if !read.definitions {
		return inlineReplacement(read.markdown, edgesOf(at, r), footnotes, budget)
	}
	with, err := inlineAware(read.markdown, read.edges, edgesOf(at, r), opensDocument(tree.valid, r.From), footnotes, budget, tree.node)
	return with, invalidMarkdownOp("with", err)
}

func readReplacementWith(tree *batchTree, at pmdoc.TextblockAt, r pmdoc.Range, op model.EditOp, byMarker bool) (replacementWith, error) {
	written := withoutDroppedEdgeSpace(op.Find, op.With, at, r)
	replacement, level, err := replacementMarkdown(tree.valid, r, op.Find, written, byMarker)
	if err != nil {
		return replacementWith{}, err
	}
	read := replacementWith{level: level}
	if r.From == at.Content.From && tree.valid.TaskItemAt(r.From) {
		if checked, found, width := pmdoc.LeadingTaskCheckbox(replacement); found {
			if strings.TrimSpace(replacement[width:]) == "" {
				return replacementWith{}, &ErrInvalidOp{Field: "with", Reason: fmt.Sprintf(
					"with %q sets the item's checkbox but leaves it no text, and an empty task item is written as a plain item; write the box and the item's text, or pass an empty with to delete the text",
					op.With,
				)}
			}
			replacement = replacement[width:]
			read.tick = &checked
		}
	}
	read.markdown = replacement
	parsed, definitions, err := pmdoc.ParseFragmentReadingDefinitions(replacement, opensDocument(tree.valid, r.From), pmdoc.NewWriteBudget(), tree.node)
	switch {
	case err == nil:
		read.blocks = !pmdoc.EmptyDocument(parsed) && !isInlineDocument(parsed)
		if read.definitions = definitions; definitions {
			read.edges = withoutDroppedEdgeSpace(op.Find, strings.Trim(pmdoc.WithoutLinkDefinitions(replacement), "\n"), at, r)
		}
		read.parsed = parsed
	case definitions || !errors.Is(err, pmdoc.ErrBlockHTML):
		_, refusal := uploadedInput(parsed, err)
		return replacementWith{}, invalidMarkdownOp("with", refusal)
	}
	return read, nil
}

func inlineReplacement(markdown string, edges textEdges, footnotes []string, budget *pmdoc.WriteBudget) (*pmdoc.Node, error) {
	inline, err := pmdoc.ParseInlineReferring(markdown, footnotes, budget)
	if err != nil {
		if errors.Is(err, pmdoc.ErrSchema) {
			return nil, &ErrInvalidOp{Field: "with", Reason: fmt.Sprintf(
				"with %q is HTML that opens a block where it lands, and the Proof schema carries no block HTML, so the with writes one textblock's text, which the text beside the HTML is more than (%v); keep the HTML inside a line, where it opens no block, or insert the blocks you mean as blocks of their own",
				markdown, err,
			)}
		}
		return nil, err
	}
	if len(inline) == 0 && markdown != "" {
		return nil, &ErrInvalidOp{Field: "with", Reason: fmt.Sprintf(
			"with %q is whitespace alone, which renders to no text, so there would be nothing to put in the match's place; write the new text, or pass an empty with to delete the matched text",
			markdown,
		)}
	}
	paragraph := &pmdoc.Node{Type: "paragraph", Children: inline}
	continueText(paragraph, markdown, edges)
	return pmdoc.StripAnchorMarks(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{paragraph}}), nil
}

func blockReplacement(valid pmdoc.ValidDocument, at pmdoc.TextblockAt, r pmdoc.Range, fragment *pmdoc.Node, with string) (*pmdoc.Node, error) {
	written := pmdoc.BlockNames(fragment.Children)
	if at.Node.Type == "heading" {
		return nil, &ErrInvalidOp{Field: "with", Reason: fmt.Sprintf(
			"with %q writes %s, and the match is in a heading, which holds one line of text and no block of its own; write the heading's new text alone, or insert the blocks after the heading",
			with, written,
		)}
	}
	for _, ancestor := range at.Ancestors {
		if ancestor.Type == "table_cell" || ancestor.Type == "table_header" {
			return nil, &ErrInvalidOp{Field: "with", Reason: fmt.Sprintf(
				"with %q writes %s, and the match is in a table cell, which holds one paragraph of text; write the cell's new text alone, or insert the blocks after the table",
				with, written,
			)}
		}
	}
	next, err := valid.Splice(r, fragment)
	if err != nil {
		return nil, blockSpliceRefusal(with, written, err)
	}
	holder := typedBlockHolder(at)
	if holder != nil && !pmdoc.RewritesBlock(fragment.Children, holder) && !holdsWrittenBlocks(next, holder, fragment) {
		return nil, &ErrInvalidOp{Field: "with", Reason: fmt.Sprintf(
			"with %q writes %s, and the %s holding the match cannot hold them, so they would stand outside it; write the new text as paragraphs, which the %s holds, or insert the blocks after it",
			with, written, holderName(holder), holderName(holder),
		)}
	}
	return next, nil
}

func markBlockReplacement(fragment *pmdoc.Node, covering []pmdoc.Mark, with string) error {
	if len(covering) == 0 {
		return nil
	}
	anchored := anchoredBlock(fragment)
	if anchored == nil {
		written := pmdoc.BlockNames(fragment.Children)
		return &ErrInvalidOp{Field: "with", Reason: fmt.Sprintf(
			"with %q writes %s, and the match is inside an open comment or ask, which quotes the words being rewritten; %s holds no line of text to carry that quote; write a line of text with the blocks, or insert the blocks beside this block and leave the quoted text alone",
			with, written, written,
		)}
	}
	pmdoc.AddMarks(anchored, covering)
	return nil
}

func anchoredBlock(node *pmdoc.Node) *pmdoc.Node {
	for _, child := range node.Children {
		if child.Type == "table" {
			continue
		}
		if (child.Type == "paragraph" || child.Type == "heading") && holdsTextRun(child) {
			return child
		}
		if found := anchoredBlock(child); found != nil {
			return found
		}
	}
	return nil
}

func holdsTextRun(node *pmdoc.Node) bool {
	held := false
	pmdoc.Walk(node, func(child *pmdoc.Node) bool {
		if child.Type != "text" {
			return true
		}
		held = true
		return false
	})
	return held
}

func refuseRepeatedWrittenBlockID(before pmdoc.ValidDocument, spliced, fragment *pmdoc.Node) error {
	if err := before.RepeatedBlockID(spliced, fragment); err != nil {
		return &ErrInvalidOp{Field: "with", Reason: err.Error()}
	}
	return nil
}

func settleBlockReplacement(valid pmdoc.ValidDocument, next *pmdoc.Node, found matchBlocks, at pmdoc.TextblockAt, r, removed pmdoc.Range, fragment *pmdoc.Node, with string, kept *pmdoc.WrittenReadBack) *pmdoc.Node {
	named := []string{at.Node.ID()}
	if len(fragment.Children) > 0 {
		named = append(named, fragment.Children[0].ID())
	}
	next = ownBlocksNamed(next, named)
	trimSplitEdges(splitHalves(valid.Node(), next, writtenBlockOrder(next), at, r, fragment), r, removed)
	next = settleAccepted(valid, next, found, with, kept)
	carryReplacedBlockIDs(next, at, r, fragment)
	return next
}

func ownBlocksNamed(tree *pmdoc.Node, ids []string) *pmdoc.Node {
	own := *tree
	own.Children = slices.Clone(tree.Children)
	for index, block := range tree.Children {
		if holdsBlockNamed(block, ids) {
			own.Children[index] = block.Clone()
		}
	}
	return &own
}

func holdsBlockNamed(block *pmdoc.Node, ids []string) bool {
	holds := false
	pmdoc.Walk(block, func(node *pmdoc.Node) bool {
		id := node.ID()
		holds = holds || id != "" && slices.Contains(ids, id)
		return !holds
	})
	return holds
}

func splitHalves(before, next *pmdoc.Node, blocks []*pmdoc.Node, at pmdoc.TextblockAt, r pmdoc.Range, fragment *pmdoc.Node) []*pmdoc.Node {
	if held := at.Node.ID(); held != "" {
		return heldHalves(blocks, held, at, r, fragment)
	}
	half := func(position int) *pmdoc.Node {
		block, ok := pmdoc.ContainingTextblock(next, position)
		if !ok || block.Node.Type != at.Node.Type || block.Node.ID() != "" {
			return nil
		}
		return block.Node
	}
	var halves []*pmdoc.Node
	if r.From > at.Content.From {
		first := half(at.Content.From)
		if first == nil {
			return nil
		}
		halves = append(halves, first)
	}
	if r.To < at.Content.To {
		last := half(at.Content.To + pmdoc.Size(next) - pmdoc.Size(before))
		if last == nil {
			return nil
		}
		if len(halves) == 0 || halves[0] != last {
			halves = append(halves, last)
		}
	}
	return halves
}

func heldHalves(blocks []*pmdoc.Node, held string, at pmdoc.TextblockAt, r pmdoc.Range, fragment *pmdoc.Node) []*pmdoc.Node {
	if len(fragment.Children) == 0 {
		return nil
	}
	first := blockIndexUnderID(blocks, fragment.Children[0].ID())
	last := blockIndexUnderID(blocks, fragment.Children[len(fragment.Children)-1].ID())
	if first < 0 || last < 0 {
		return nil
	}
	var halves []*pmdoc.Node
	if r.From > at.Content.From {
		for index := first - 1; index >= 0; index-- {
			if blocks[index].ID() == held {
				halves = append(halves, blocks[index])
				break
			}
		}
	}
	if r.To < at.Content.To {
		for index := last + 1; index < len(blocks); index++ {
			if blocks[index].ID() == held {
				halves = append(halves, blocks[index])
				break
			}
		}
	}
	return halves
}

func writtenBlockOrder(tree *pmdoc.Node) []*pmdoc.Node {
	var blocks []*pmdoc.Node
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "doc" || node.Type == "text" || isInlineLeaf(node) {
			return true
		}
		blocks = append(blocks, node)
		return true
	})
	return blocks
}

func blockIndexUnderID(blocks []*pmdoc.Node, id string) int {
	if id == "" {
		return -1
	}
	for index, block := range blocks {
		if block.ID() == id {
			return index
		}
	}
	return -1
}

func trimSplitEdges(halves []*pmdoc.Node, r, removed pmdoc.Range) {
	if len(halves) == 0 {
		return
	}
	if units := r.From - removed.From; units > 0 {
		trimTextEnd(halves[0], units)
	}
	if units := removed.To - r.To; units > 0 {
		trimTextStart(halves[len(halves)-1], units)
	}
}

func trimTextEnd(textblock *pmdoc.Node, units int) {
	children := textblock.Children
	for units > 0 && len(children) > 0 {
		last := children[len(children)-1]
		if last.Type != "text" {
			break
		}
		for units > 0 && last.Text != "" {
			char, size := utf8.DecodeLastRuneInString(last.Text)
			last.Text = last.Text[:len(last.Text)-size]
			units -= text.RuneUnits16(char)
		}
		if last.Text == "" {
			children = children[:len(children)-1]
		}
	}
	textblock.Children = children
}

func trimTextStart(textblock *pmdoc.Node, units int) {
	children := textblock.Children
	for units > 0 && len(children) > 0 {
		first := children[0]
		if first.Type != "text" {
			break
		}
		for units > 0 && first.Text != "" {
			char, size := utf8.DecodeRuneInString(first.Text)
			first.Text = first.Text[size:]
			units -= text.RuneUnits16(char)
		}
		if first.Text == "" {
			children = children[1:]
		}
	}
	textblock.Children = children
}

func carryReplacedBlockIDs(next *pmdoc.Node, at pmdoc.TextblockAt, r pmdoc.Range, fragment *pmdoc.Node) {
	held := at.Node.ID()
	if held == "" {
		return
	}
	blocks := writtenBlockOrder(next)
	if halves := heldHalves(blocks, held, at, r, fragment); len(halves) > 0 {
		pmdoc.StampFreshBlockIDs(next, halves[1:]...)
		return
	}
	if at.Node.Type != "paragraph" || len(fragment.Children) == 0 || fragment.Children[0].Type != "paragraph" {
		return
	}
	if blockIndexUnderID(blocks, held) >= 0 {
		return
	}
	if written := blockWithID(next, fragment.Children[0].ID(), "paragraph"); written != nil {
		written.SetID(held)
	}
}

func withWrittenBlockIDs(before, after *pmdoc.Node) *pmdoc.Node {
	after = after.Clone()
	first := 0
	for first < len(before.Children) && first < len(after.Children) &&
		before.Children[first].EqualWithBlockIDs(after.Children[first]) {
		first++
	}
	last, behind := len(after.Children)-1, len(before.Children)-1
	for last >= first && behind >= first && before.Children[behind].EqualWithBlockIDs(after.Children[last]) {
		last, behind = last-1, behind-1
	}
	pmdoc.StampMissingBlockIDs(after, after.Children[first:last+1]...)
	return after
}

func blockSpliceRefusal(with, written string, err error) error {
	switch {
	case errors.Is(err, pmdoc.ErrJoinEmptiesTypedBlock):
		return &ErrInvalidOp{Field: "with", Reason: fmt.Sprintf(
			"with %q replaces a match running into an ask or a callout from the text before it, and writing it would join the two and leave the ask or the callout empty; match text inside one of them",
			with,
		)}
	case errors.Is(err, pmdoc.ErrReplacementDoesNotFit):
		return &ErrInvalidOp{Field: "with", Reason: fmt.Sprintf(
			"with %q writes %s, which no part of the document can hold where the match sits; write the match's new text alone, or insert the blocks beside the block the match is in",
			with, written,
		)}
	case errors.Is(err, pmdoc.ErrSchema):
		return &ErrInvalidOp{Field: "with", Reason: fmt.Sprintf(
			"with %q replaces a match running across blocks that writing it would join, which the document cannot hold together (%v); match text inside one block",
			with, err,
		)}
	}
	return err
}

func typedBlockHolder(at pmdoc.TextblockAt) *pmdoc.Node {
	for _, ancestor := range at.Ancestors {
		if pmdoc.IsTypedBlock(ancestor.Type) {
			return ancestor
		}
	}
	return nil
}

func holdsWrittenBlocks(next, holder, fragment *pmdoc.Node) bool {
	held := blockWithID(next, holder.ID(), holder.Type)
	if held == nil {
		return false
	}
	inside := map[string]bool{}
	pmdoc.Walk(held, func(node *pmdoc.Node) bool {
		inside[node.ID()] = true
		return true
	})
	for _, block := range fragment.Children {
		if id := block.ID(); id != "" && !inside[id] {
			return false
		}
	}
	return true
}

func blockWithID(tree *pmdoc.Node, id, nodeType string) *pmdoc.Node {
	if id == "" {
		return nil
	}
	var found *pmdoc.Node
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == nodeType && node.ID() == id {
			found = node
		}
		return found == nil
	})
	return found
}

func hasHardBreak(with *pmdoc.Node) bool {
	for _, paragraph := range with.Children {
		for _, node := range paragraph.Children {
			if node.Type == "hardbreak" {
				return true
			}
		}
	}
	return false
}

func inlineAware(markdown, written string, edges textEdges, opensDocument bool, footnotes []string, budget *pmdoc.WriteBudget, live *pmdoc.Node) (*pmdoc.Node, error) {
	tree, err := parseFragmentInputReferring(markdown, opensDocument, footnotes, budget, live)
	if err != nil {
		return nil, err
	}
	if isInlineDocument(tree) {
		continueText(tree.Children[0], written, edges)
	}
	return tree, nil
}

func refuseCodeThatReshapesItsBlock(before pmdoc.ValidDocument, after *pmdoc.Node, found matchBlocks, at pmdoc.TextblockAt, field, with string, backs *blockReadBacks) error {
	_, reshaped, err := replacementBroke(before.Node(), after, found, backs.replaced(before.Node(), after, found).shape)
	if err != nil || reshaped == nil {
		return err
	}
	holder := "block"
	if typed := typedBlockHolder(at); typed != nil {
		holder = typed.Type
	}
	return &ErrInvalidOp{Field: field, Reason: fmt.Sprintf(
		"%s %q changes how the %s holding this code block reads back (%v); move the code block out of the %s",
		field, with, holder, reshaped, holder,
	)}
}

func codeReplacement(text string) *pmdoc.Node {
	paragraph := &pmdoc.Node{Type: "paragraph"}
	if text != "" {
		paragraph.Children = []*pmdoc.Node{{Type: "text", Text: text}}
	}
	return &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{paragraph}}
}

type textEdges struct{ start, end bool }

func edgesOf(at pmdoc.TextblockAt, r pmdoc.Range) textEdges {
	return textEdges{start: r.From == at.Content.From, end: r.To == at.Content.To}
}

func continueText(paragraph *pmdoc.Node, markdown string, edges textEdges) {
	if len(paragraph.Children) == 0 {
		return
	}
	if leading := edgeSpace(markdown[:len(markdown)-len(strings.TrimLeft(markdown, markdownSpace))]); leading != "" && !edges.start {
		if first := paragraph.Children[0]; first.Type == "text" && len(first.Marks) == 0 {
			first.Text = leading + first.Text
		} else {
			paragraph.Children = append([]*pmdoc.Node{{Type: "text", Text: leading}}, paragraph.Children...)
		}
	}
	if trailing := edgeSpace(markdown[len(strings.TrimRight(markdown, markdownSpace)):]); trailing != "" && !edges.end {
		if last := paragraph.Children[len(paragraph.Children)-1]; last.Type == "text" && len(last.Marks) == 0 {
			last.Text += trailing
		} else {
			paragraph.Children = append(paragraph.Children, &pmdoc.Node{Type: "text", Text: trailing})
		}
	}
}

const markdownSpace = " \t\n"

func edgeSpace(run string) string {
	return strings.ReplaceAll(run, "\n", "")
}

func isInlineLeaf(node *pmdoc.Node) bool {
	switch node.Type {
	case "hardbreak", "image", "html", "footnote_reference":
		return true
	default:
		return false
	}
}

func isInlineDocument(tree *pmdoc.Node) bool {
	if len(tree.Children) != 1 || tree.Children[0].Type != "paragraph" {
		return false
	}
	for _, child := range tree.Children[0].Children {
		if child.Type != "text" && !isInlineLeaf(child) {
			return false
		}
	}
	return true
}
