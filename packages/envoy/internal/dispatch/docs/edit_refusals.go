package docs

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type opIndex struct{ operation *int }

func (o *opIndex) setOperation(index int) { o.operation = &index }

func (o opIndex) prefix() string {
	if o.operation == nil {
		return ""
	}
	return fmt.Sprintf("operation %d: ", *o.operation)
}

type operationStamped interface {
	error
	setOperation(int)
}

type ErrInvalidOp struct {
	opIndex
	Field  string
	Reason string
	Err    error
}

func (e *ErrInvalidOp) Error() string {
	return fmt.Sprintf("%sinvalid document operation field %q: %s", e.prefix(), e.Field, e.Reason)
}

func (e *ErrInvalidOp) Unwrap() error { return e.Err }

func invalidOp(field string) error {
	return &ErrInvalidOp{Field: field}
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

func invalidTableIndex(tree *pmdoc.Node, blockID, axis, supplied, problem string) error {
	return invalidTableIndexOp(pmdoc.TableIndexErrorFor(tree, blockID, axis, supplied, problem))
}

func invalidMarkdownOp(field string, err error) error {
	if errors.Is(err, ErrInvalidMarkdown) {
		return &ErrInvalidOp{Field: field, Reason: err.Error(), Err: err}
	}
	return err
}

type ErrQuoteNotFound struct {
	opIndex
	Quote   string
	Nearest []string
	Matches int
	Cells   []string
	Field   string
}

func (e *ErrQuoteNotFound) Error() string {
	if e.Matches > 0 {
		return fmt.Sprintf(
			"%squote %q matches %d %s, so that occurrence is out of range; occurrence is zero-based; nearest blocks: %s",
			e.prefix(), e.Quote, e.Matches, plural(e.Matches, "place"), pmdoc.QuoteBlocks(e.Nearest),
		)
	}
	if len(e.Cells) > 0 {
		return fmt.Sprintf(
			`%squote %q not found: it runs across table cells, and " | " is the boundary markdown writes between two cells, not text either cell holds; a quote matches inside one table cell; %s`,
			e.prefix(), e.Quote, oneCellAdvice(e.Field, e.Cells),
		)
	}
	if item := pmdoc.ParseListItemQuote(e.Quote); strings.TrimSpace(item.Text) != "" {
		list := "a bullet list"
		if item.Kind == pmdoc.MarkerOrdered {
			list = "an ordered list"
		}
		selects := "an item of " + list
		if item.Checked != nil {
			selects = "an unchecked task item of " + list
			if *item.Checked {
				selects = "a checked task item of " + list
			}
		}
		return fmt.Sprintf(
			"%squote %q not found; a leading list marker is no text the item holds: it selects %s, its number not matched, whose text starts with the rest; quote the item's text without the marker (%q) to match it anywhere; nearest blocks: %s",
			e.prefix(), e.Quote, selects, strings.TrimSpace(item.Text), pmdoc.QuoteBlocks(e.Nearest),
		)
	}
	return fmt.Sprintf(`%squote %q not found; quotes match the block text as rendered (inline markdown is tolerated; use "heading:<title>", "block:<id>", "start", or "end" as insert and move anchors); nearest blocks: %s`, e.prefix(), e.Quote, pmdoc.QuoteBlocks(e.Nearest))
}

func (e *ErrQuoteNotFound) Unwrap() error { return pmdoc.ErrTargetNotFound }

type ErrBlockNotFound struct {
	opIndex
	Block   string
	Op      string
	Field   string
	Quote   string
	Current string
}

func (e *ErrBlockNotFound) Error() string {
	current := ""
	if e.Current != "" {
		current = fmt.Sprintf(" The block whose text is %q now has the id %q.", e.Quote, e.Current)
	}
	return fmt.Sprintf("%sblock %q is not in the document.%s%s", e.prefix(), e.Block, current, e.quoteForm())
}

func (e *ErrBlockNotFound) quoteForm() string {
	switch {
	case e.Field == "after" || e.Field == "before":
		return fmt.Sprintf(" Anchor by quote instead: write the text of that block in %s, in place of \"block:%s\".", e.Field, e.Block)
	case e.Op == "delete":
		return " Name the block by its text instead: write that text in find."
	}
	return ""
}

func (e *ErrBlockNotFound) Unwrap() error { return pmdoc.ErrTargetNotFound }

func blockNotFound(tree *batchTree, op model.EditOp, field, blockID string, err error) error {
	if !errors.Is(err, pmdoc.ErrTargetNotFound) {
		return err
	}
	missing := &ErrBlockNotFound{Block: blockID, Op: op.Op, Field: field}
	if current, named := blockHoldingText(tree, op.Find); named {
		missing.Quote, missing.Current = op.Find, current
	}
	return missing
}

func blockHoldingText(tree *batchTree, quote string) (string, bool) {
	if quote == "" {
		return "", false
	}
	finder, err := tree.finder()
	if err != nil {
		return "", false
	}
	matches, err := finder.Matches(quote)
	if err != nil {
		return "", false
	}
	current := ""
	for _, match := range matches {
		blockID, err := pmdoc.BlockIDForRange(tree.node, match)
		if err != nil || blockID == "" {
			return "", false
		}
		if current != "" && current != blockID {
			return "", false
		}
		current = blockID
	}
	return current, current != ""
}

type ErrAnchorAmbiguous struct {
	opIndex
	Kind       string
	Target     string
	Candidates []pmdoc.Candidate
}

func (e *ErrAnchorAmbiguous) Error() string {
	advice := "pass a zero-based occurrence to choose one"
	if e.Kind == "quote" {
		advice = "pass a zero-based occurrence, or quote more of the surrounding text"
	}
	return fmt.Sprintf("%s%s %q matches %d places; %s", e.prefix(), e.Kind, e.Target, len(e.Candidates), advice)
}

type ErrQuoteSpansBlocks struct {
	opIndex
	Quote string
	Cells []string
	Field string
}

func (e *ErrQuoteSpansBlocks) Error() string {
	if len(e.Cells) > 0 {
		return fmt.Sprintf(
			"%squote %q spans more than one block, reaching from one table cell into another; a quote matches inside one table cell; %s",
			e.prefix(), e.Quote, oneCellAdvice(e.Field, e.Cells),
		)
	}
	return fmt.Sprintf(
		"%squote %q spans more than one block; a quote-anchored edit stays inside one block, so quote text from a single block, or address whole blocks by id",
		e.prefix(), e.Quote,
	)
}

func oneCellAdvice(field string, cells []string) string {
	quoted := make([]string, len(cells))
	for index, cell := range cells {
		quoted[index] = strconv.Quote(cell)
	}
	list := strings.Join(quoted, ", ")
	if field == "after" || field == "before" {
		return fmt.Sprintf("anchor on one cell's own text, one of %s", list)
	}
	return fmt.Sprintf("quote one cell's own text in each operation, one operation per cell in the same batch; the cells are %s", list)
}

func (e *ErrQuoteSpansBlocks) Unwrap() error { return pmdoc.ErrTargetSpansBlocks }

type ErrFindCrossesSpan struct {
	opIndex
	Quote           string
	Span            pmdoc.Span
	Crossing        pmdoc.Crossing
	Cut             []pmdoc.Span
	Own             NamedFind
	OwnSpellsMarkup bool
	Another         pmdoc.Span
	Blocked         pmdoc.Span
	Blocking        pmdoc.Crossing
	Kept            []string
	Writes          bool
}

type NamedFind struct {
	Quote      string
	Occurrence *int
}

func (n NamedFind) written() string {
	if n.Occurrence == nil {
		return fmt.Sprintf(" (%q)", n.Quote)
	}
	return fmt.Sprintf(" (%q) with occurrence %d", n.Quote, *n.Occurrence)
}

func spanKind(markType string) string {
	switch markType {
	case "strong":
		return "bold"
	case "emphasis":
		return "italic"
	case "strike_through":
		return "strikethrough"
	case "inlineCode":
		return "code"
	}
	return markType
}

func spanNoun(markType string) string {
	if markType == "link" {
		return "link"
	}
	return spanKind(markType) + " span"
}

const replacesMarkup = ", which then replaces the markup too, so with decides that formatting"

const (
	writesNewAddress   = ", and the whole new address in with"
	writesNewAddresses = ", and the whole new addresses in with"
)

const narrowInsideStrikethrough = "narrow find to the text inside the strikethrough span, and replace the text outside it in an operation of its own, since a find cannot spell strikethrough's markup"

func leavesOnSpace(noun string, kept []string) string {
	parts, spaces := "part", "that space"
	if len(kept) > 1 {
		parts, spaces = "parts", "those spaces"
	}
	quoted := make([]string, len(kept))
	for index, part := range kept {
		quoted[index] = strconv.Quote(part)
	}
	return fmt.Sprintf("the %s of the %s it leaves, %s, would meet the text written over it at a space, "+
		"where markdown cannot write the %s's delimiters; move %s out of the %s", parts, noun, strings.Join(quoted, " and "), noun, spaces, noun)
}

func (e *ErrFindCrossesSpan) Error() string {
	noun := spanNoun(e.Span.Mark.Type)
	crossesEdge := fmt.Sprintf("%sfind %q crosses the edge of the %s %q: it covers text inside the %s and text outside it, and ",
		e.prefix(), e.Quote, noun, e.Span.Text, noun)
	spellsAnother := fmt.Sprintf("%sfind %q spells the link %q with another URL or title than the one it has; ", e.prefix(), e.Quote, e.Span.Text)
	switch e.Crossing {
	case pmdoc.SpellsAnotherLinkAlone:
		return spellsAnother + e.named("write the link as it is in find", replacesMarkup)
	case pmdoc.SpellsAnotherLink:
		return crossesEdge + "it spells the link with another URL or title than the one it has; " +
			e.named("write the whole link as it is in find", replacesMarkup)
	case pmdoc.RemovesAnotherLink:
		removes := fmt.Sprintf("%sfind %q selects a list item, which the delete removes whole with the link %q", e.prefix(), e.Quote, e.Span.Text)
		if e.Writes {
			removes = fmt.Sprintf("%sfind %q covers part of the link %q, whose rest is whitespace beside find that a with of blocks drops, so the replace removes the link whole", e.prefix(), e.Quote, e.Span.Text)
		}
		return removes + ", and find spells that link with another URL or title than the one it has; " +
			e.named("write the link as it is in find", replacesMarkup)
	case pmdoc.CutsLinkWrittenAsItsText:
		edit := "delete"
		if e.Writes {
			edit = "replace"
		}
		cuts := fmt.Sprintf("the link %q, which is written as its own text, so the %s would leave a link that shows one address and goes to another", e.Span.Text, edit)
		fix, writesNew := "write the whole link in find", writesNewAddress
		if len(e.Cut) > 1 {
			cuts = fmt.Sprintf("the links %q and %q, which are written as their own text, so the %s would leave links that show one address and go to another",
				e.Cut[0].Text, e.Cut[1].Text, edit)
			fix, writesNew = "write the whole links in find", writesNewAddresses
		}
		if e.Another.Mark.Type != "" {
			cuts += fmt.Sprintf(", and find spells the link %q with another URL or title than the one it has, which the %s removes whole", e.Another.Text, edit)
			fix += fmt.Sprintf(", and the link %q as it is", e.Another.Text)
		}
		if e.OwnSpellsMarkup {
			writesNew = replacesMarkup + writesNew
		}
		return fmt.Sprintf("%sfind %q covers part of %s; ", e.prefix(), e.Quote, cuts) + e.named(fix, writesNew)
	case pmdoc.LeavesEdgeOnSpace:
		return crossesEdge + leavesOnSpace(noun, e.Kept)
	case pmdoc.SplitsOnSpace:
		return fmt.Sprintf("%sfind %q lies inside the %s %q and spells its markup, so text written over it lands outside the %s, and ",
			e.prefix(), e.Quote, noun, e.Span.Text, noun) + leavesOnSpace(noun, e.Kept)
	}
	return crossesEdge + "text written over both would not keep the " + noun + " whole; " +
		e.named("to keep the text find names, spell the "+noun+"'s markup over the part of it find covers", replacesMarkup)
}

func (e *ErrFindCrossesSpan) named(fix, ownWrites string) string {
	if e.Own.Quote != "" {
		named := fix + e.Own.written()
		if e.Writes {
			named += ownWrites
		}
		return named
	}
	noun := spanNoun(e.Blocked.Mark.Type)
	another := ""
	if e.Blocked.Range != e.Span.Range || e.Blocked.Mark.Type != e.Span.Mark.Type {
		another = fmt.Sprintf("it crosses the edge of the %s %q too", noun, e.Blocked.Text)
		if e.Blocking == pmdoc.SplitsOnSpace {
			another = fmt.Sprintf("it lies inside the %s %q too and spells its markup", noun, e.Blocked.Text)
		}
	}
	switch {
	case e.Blocked.Mark.Type == "strike_through" && another == "":
		return narrowInsideStrikethrough
	case e.Blocked.Mark.Type == "strike_through":
		return "no find keeps the text find names, since " + another + ": " + narrowInsideStrikethrough
	case len(e.Kept) > 0 && another == "":
		return "no find keeps the text find names, since " + leavesOnSpace(noun, e.Kept)
	case len(e.Kept) > 0:
		return "no find keeps the text find names, since " + another + ", and " + leavesOnSpace(noun, e.Kept)
	}
	return "no find written from the document's text covers the text find names and is taken there: read the document again and quote what it holds"
}

type ErrInsertDoesNotFit struct {
	opIndex
	Op, Field, Anchor string
	pmdoc.RuleBreak
	pmdoc.OuterBlock
	AheadRefused, OutsideRefused error
	aheadRetry, outsideRetry     *placementRetry
	aheadEdit, outsideEdit       *editorEdit
	tried                        bool
	StandsInside                 string
}

func (e *ErrInsertDoesNotFit) Error() string {
	holder, outside := pmdoc.BlockNoun(e.HolderType)+" block", "beside it"
	switch e.HolderType {
	case "list_item":
		holder, outside = "list item", e.Field+" the list holding it"
	case "blockquote":
		holder = "blockquote"
	}
	writes, rewrite := "write the markdown", "write what that rule holds there"
	if e.Op == "move" {
		writes, rewrite = "land the block", ""
	}
	refusal := fmt.Sprintf("%s%s %s %q lands inside the %s %q, %s", e.prefix(), e.Op, e.Field, e.Anchor, holder, e.HolderID, e.Clause())
	if !e.tried {
		return refusal
	}
	field, outsideID := e.outsideAnchor()
	var outsideFix, outsideCause string
	switch {
	case outsideID == "":
	case e.ReadingType == "" && e.OuterType != "" && e.OutsideRefused == nil:
		outsideFix = fmt.Sprintf("anchor the %s on the %s block holding it%s to %s beside that block",
			e.Op, pmdoc.BlockNoun(e.OuterType), blockAnchor(field, outsideID), writes)
	case e.ReadingType == "" && e.OuterType != "":
		outsideCause = fmt.Sprintf("beside the %s block holding it, %v", pmdoc.BlockNoun(e.OuterType), e.OutsideRefused)
	case e.OutsideRefused == nil:
		outsideFix = fmt.Sprintf("anchor the %s on the %s itself%s to %s %s", e.Op, holder, blockAnchor(field, outsideID), writes, outside)
	default:
		outsideCause = fmt.Sprintf("%s, %v", outside, e.OutsideRefused)
	}
	var fixes []string
	switch {
	case e.ReadingType != "" && e.AheadRefused == nil:
		fixes = append(fixes, fmt.Sprintf("anchor the %s on that %s%s to %s ahead of them",
			e.Op, pmdoc.BlockNoun(e.ReadingType), blockAnchor("before", e.ReadingID), writes))
		if outsideFix != "" {
			fixes[0] += ", or " + outsideFix
		}
	case e.ReadingType != "":
		fixes = append(fixes, fmt.Sprintf("ahead of them, %v", e.AheadRefused))
		if outsideFix != "" {
			fixes = append(fixes, outsideFix)
		}
	case outsideFix != "" && rewrite != "":
		fixes = append(fixes, rewrite+", or "+outsideFix)
	case outsideFix != "":
		fixes = append(fixes, outsideFix)
	case e.StandsInside != "":
		fixes = append(fixes, fmt.Sprintf("write what that rule holds there; a %s stands only at the end of the %s, after its content, and nowhere outside it",
			pmdoc.BlockNoun(e.StandsInside), holder))
	default:
		if rewrite != "" {
			fixes = append(fixes, rewrite)
		}
		if outsideCause != "" {
			fixes = append(fixes, outsideCause)
		}
	}
	if len(fixes) == 0 {
		return refusal
	}
	return refusal + "; " + strings.Join(fixes, "; ")
}

func (e *ErrInsertDoesNotFit) outsideAnchor() (field, id string) {
	switch {
	case e.ReadingType == "" && e.OuterType != "":
		return e.Field, e.OuterID
	case e.StandsInside == "":
		return e.Field, e.HolderID
	}
	return "", ""
}

func blockAnchor(field, id string) string {
	if id == "" {
		return ""
	}
	return fmt.Sprintf(" (%s: %q)", field, "block:"+id)
}

func insertDoesNotFit(boundary pmdoc.Boundary, fragment *pmdoc.Node, field, anchor string) error {
	holder := boundary.Holder
	rule, broken := pmdoc.IntroducedContentBreak(holder, func() []*pmdoc.Node {
		return slices.Concat(holder.Children[:boundary.Index], fragment.Children, holder.Children[boundary.Index:])
	})
	if broken == "" {
		return nil
	}
	return &ErrInsertDoesNotFit{
		Op: "insert", Field: field, Anchor: anchor,
		RuleBreak:    pmdoc.BreakOf(holder, rule, broken, holder.Children[:boundary.Index], fragment.Children, holder.Children[boundary.Index:]),
		OuterBlock:   pmdoc.OuterOf(boundary),
		StandsInside: standsInside(holder, fragment),
	}
}

func standsInside(holder, fragment *pmdoc.Node) string {
	if holder == nil {
		return ""
	}
	for _, block := range fragment.Children {
		if pmdoc.AdmitsAfterContent(holder.Type, block.Type) {
			return block.Type
		}
	}
	return ""
}

func stampOperation(index int, err error) error {
	var stamped operationStamped
	if errors.As(err, &stamped) {
		stamped.setOperation(index)
		return err
	}
	return fmt.Errorf("operation %d: %w", index, err)
}

func isEditRefusal(err error) bool {
	var invalid *ErrInvalidOp
	var ambiguous *ErrAnchorAmbiguous
	var ciCheck *ErrInvalidCICheck
	var branches *ErrInvalidCheckBranches
	var crossed *ErrFindCrossesSpan
	var doesNotFit *ErrInsertDoesNotFit
	var missing *ErrPreconditionMissing
	return errors.Is(err, pmdoc.ErrTargetNotFound) ||
		errors.Is(err, pmdoc.ErrTargetSpansBlocks) ||
		errors.Is(err, pmdoc.ErrTableWidth) ||
		IsTooLarge(err) ||
		errors.As(err, &invalid) ||
		errors.As(err, &ambiguous) ||
		errors.As(err, &ciCheck) ||
		errors.As(err, &branches) ||
		errors.As(err, &crossed) ||
		errors.As(err, &doesNotFit) ||
		errors.As(err, &missing)
}

func IsProposalRefusal(err error) bool {
	var malformed *ErrInvalidPrecondition
	var stale *ErrPreconditionFailed
	var ambiguous *pmdoc.ErrTargetAmbiguous
	return isEditRefusal(err) || errors.Is(err, ErrInvalidMarkdown) ||
		errors.As(err, &malformed) || errors.As(err, &stale) || errors.As(err, &ambiguous)
}
