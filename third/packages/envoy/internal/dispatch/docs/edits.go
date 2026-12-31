package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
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
		places := "places"
		if e.Matches == 1 {
			places = "place"
		}
		return fmt.Sprintf(
			"%squote %q matches %d %s, so that occurrence is out of range; occurrence is zero-based; nearest blocks: %s",
			e.prefix(), e.Quote, e.Matches, places, pmdoc.QuoteBlocks(e.Nearest),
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
	matches, err := finder.NearestFirst(quote, 0)
	if err != nil {
		return "", false
	}
	current := ""
	for _, match := range matches {
		blockID, err := tree.doc.BlockIDForRange(match)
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

func (e *ErrFindCrossesSpan) Kind() string {
	return spanKind(e.Span.Mark.Type)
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

func landInsert(valid pmdoc.ValidSparseDocument, boundary pmdoc.Boundary, at pmdoc.Range, with *pmdoc.Node) (*pmdoc.SparseDocument, error) {
	if standsInside(boundary.Holder, with) == "" {
		return valid.Splice(at, with)
	}
	return valid.InsertAt(boundary, with)
}

func (t *batchTree) writeInsert(valid pmdoc.ValidSparseDocument, boundary pmdoc.Boundary, at pmdoc.Range, with *pmdoc.Node, backs blockReadBacks, kept *pmdoc.WrittenReadBack) (*pmdoc.SparseDocument, error) {
	out, err := landInsert(valid, boundary, at, with)
	if err != nil {
		return nil, invalidSchemaOp("markdown", err)
	}
	if boundary.Holder != nil && boundary.Holder.Type == "list_item" {
		index, _, err := valid.BlockIndexes(at)
		if err != nil {
			return nil, err
		}
		out = t.agreeWithReadBack(valid, out, matchBlocks{first: index, last: index, blocks: t.doc.Blocks()}, "", kept)
	}
	if err := t.repeatedBlockID(out, with); err != nil {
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
	return errors.Is(err, pmdoc.ErrTargetNotFound) ||
		errors.Is(err, pmdoc.ErrTargetSpansBlocks) ||
		errors.Is(err, pmdoc.ErrTableWidth) ||
		IsTooLarge(err) ||
		errors.As(err, &invalid) ||
		errors.As(err, &ambiguous) ||
		errors.As(err, &ciCheck) ||
		errors.As(err, &branches) ||
		errors.As(err, &crossed) ||
		errors.As(err, &doesNotFit)
}

func IsProposalRefusal(err error) bool {
	var malformed *ErrInvalidPrecondition
	var stale *ErrPreconditionFailed
	var ambiguous *pmdoc.ErrTargetAmbiguous
	return isEditRefusal(err) || errors.Is(err, ErrInvalidMarkdown) ||
		errors.As(err, &malformed) || errors.As(err, &stale) || errors.As(err, &ambiguous)
}

type ErrInvalidPrecondition struct {
	Reason string
}

func (e *ErrInvalidPrecondition) Error() string {
	return "invalid document edit precondition: " + e.Reason
}

var ErrPreconditionBusy = errors.New("document conditional edit queue is full")

var ErrPreconditionUnavailable = errors.New("an upload repairing a document outside the Proof schema must name no token, since such a document has none")

type ErrPreconditionFailed struct {
	CurrentDocument string
	Mismatches      []model.EditPreconditionMismatch
	Advice          string
	Unguarded       []model.EditBlockPrecondition
}

func (e *ErrPreconditionFailed) Error() string {
	reasons := make([]string, 0, len(e.Mismatches))
	for _, mismatch := range e.Mismatches {
		if mismatch.Scope == "document" {
			reasons = append(reasons, "document changed")
			continue
		}
		if mismatch.Current == nil {
			reasons = append(reasons, fmt.Sprintf("block %q was removed", mismatch.BlockID))
			continue
		}
		reasons = append(reasons, fmt.Sprintf("block %q changed", mismatch.BlockID))
	}
	if len(e.Unguarded) > 0 {
		reasons = append(reasons, unguardedReason(e.Unguarded))
	}
	return "document edit precondition failed: " + strings.Join(reasons, ", ") + e.Advice
}

func unguardedReason(blocks []model.EditBlockPrecondition) string {
	ids := make([]string, len(blocks))
	for index, block := range blocks {
		ids[index] = strconv.Quote(block.ID)
	}
	if len(ids) == 1 {
		return fmt.Sprintf("the edit removes block %s, which the block guard does not cover; "+
			"compare the token this refusal gives it with the token your own read listed for it: "+
			"if they match, name it in the guard at the token you read and send the edit again; "+
			"if they differ, or your read listed no token for it, "+
			"another writer changed or added it since your read, "+
			"so read the document again before you remove it", ids[0])
	}
	return fmt.Sprintf("the edit removes blocks %s, which the block guard does not cover; "+
		"compare the token this refusal gives each with the token your own read listed for it: "+
		"if all match, name them in the guard at the tokens you read and send the edit again; "+
		"if one differs, or your read listed no token for one, "+
		"another writer changed or added that block since your read, "+
		"so read the document again before you remove it", strings.Join(ids, ", "))
}

func adviseRemovedPreconditionBlock(tree *batchTree, ops []model.EditOp, err error) error {
	var failed *ErrPreconditionFailed
	if !errors.As(err, &failed) || failed.Advice != "" {
		return err
	}
	removed := false
	for _, mismatch := range failed.Mismatches {
		removed = removed || (mismatch.Scope == "block" && mismatch.Current == nil)
	}
	if !removed {
		return err
	}
	failed.Advice = " A block the document no longer holds took a fresh id when another session" +
		" changed it: read the document's blocks again, and name each block by its text."
	for _, op := range ops {
		current, named := blockHoldingText(tree, op.Find)
		if !named {
			continue
		}
		failed.Advice += fmt.Sprintf(" The block whose text is %q now has the id %q.", op.Find, current)
		break
	}
	return failed
}

func nodeToken(node *pmdoc.Node) (string, error) {
	encoded, err := node.TokenJSON()
	if err != nil {
		return "", err
	}
	return tokenHash(encoded), nil
}

func validToken(tree pmdoc.ValidDocument) (string, error) {
	encoded, err := tree.TokenJSON(nil)
	if err != nil {
		return "", err
	}
	return tokenHash(encoded), nil
}

func tokenHash(encoded []byte) string {
	const prefix = "sha256:"
	sum := sha256.Sum256(encoded)
	var buf [len(prefix) + 2*sha256.Size]byte
	copy(buf[:], prefix)
	hex.Encode(buf[len(prefix):], sum[:])
	return string(buf[:])
}

func encodedTokens(tree *pmdoc.Node) (document string, blocks map[string]string, err error) {
	var spans []pmdoc.TokenSpan
	encoded, err := pmdoc.EncodeTokenJSON(tree, &spans)
	if err != nil {
		return "", nil, err
	}
	document, blocks = spanTokens(encoded, spans)
	return document, blocks, nil
}

func spanTokens(encoded []byte, spans []pmdoc.TokenSpan) (document string, blocks map[string]string) {
	blocks = make(map[string]string, len(spans))
	for _, span := range spans {
		blocks[span.ID] = tokenHash(encoded[span.Start:span.End])
	}
	return tokenHash(encoded), blocks
}

type treeTokens struct {
	document    string
	documentErr error
	blocks      map[string]string
	blocksErr   error
}

func documentTokens(tree pmdoc.ValidDocument) treeTokens {
	var spans []pmdoc.TokenSpan
	encoded, err := tree.TokenJSON(&spans)
	if err == nil {
		document, blocks := spanTokens(encoded, spans)
		return treeTokens{document: document, blocks: blocks}
	}
	tokens := treeTokens{documentErr: err, blocks: make(map[string]string)}
	pmdoc.Walk(tree.Node(), func(node *pmdoc.Node) bool {
		id := node.ID()
		if id == "" {
			return true
		}
		token, err := nodeToken(node)
		if err != nil {
			tokens.blocks, tokens.blocksErr = nil, err
			return false
		}
		tokens.blocks[id] = token
		return true
	})
	return tokens
}

// ValidateEditPrecondition is the refusal of a malformed precondition.
func ValidateEditPrecondition(precondition model.EditPrecondition) error {
	return validateEditPrecondition(precondition)
}

func validateEditPrecondition(precondition model.EditPrecondition) error {
	hasDocument := precondition.Document != ""
	hasBlocks := len(precondition.Blocks) > 0
	if hasDocument == hasBlocks {
		return &ErrInvalidPrecondition{Reason: "provide exactly one of document or blocks"}
	}
	if hasDocument {
		return nil
	}
	seen := make(map[string]struct{}, len(precondition.Blocks))
	for _, block := range precondition.Blocks {
		if block.ID == "" || block.Token == "" {
			return &ErrInvalidPrecondition{Reason: "each block needs id and token"}
		}
		if _, duplicate := seen[block.ID]; duplicate {
			return &ErrInvalidPrecondition{Reason: fmt.Sprintf("block %q appears more than once", block.ID)}
		}
		seen[block.ID] = struct{}{}
	}
	return nil
}

func ValidateUploadPrecondition(precondition model.EditPrecondition) error {
	if len(precondition.Blocks) > 0 {
		return &ErrInvalidPrecondition{Reason: "an upload's precondition names the document token and nothing else"}
	}
	if precondition.Document == "" {
		return &ErrInvalidPrecondition{Reason: "an upload's precondition names the token of the version it replaces as document"}
	}
	return nil
}

func checkEditPrecondition(tree *pmdoc.Node, precondition model.EditPrecondition) (string, error) {
	if err := validateEditPrecondition(precondition); err != nil {
		return "", err
	}
	var currentDocument string
	var current map[string]string
	var err error
	if precondition.Document != "" {
		currentDocument, err = nodeToken(tree)
	} else {
		currentDocument, current, err = encodedTokens(tree)
	}
	if err != nil {
		return "", err
	}
	return compareEditPrecondition(currentDocument, current, precondition)
}

func compareEditPrecondition(currentDocument string, current map[string]string, precondition model.EditPrecondition) (string, error) {
	if precondition.Document != "" {
		if precondition.Document == currentDocument {
			return currentDocument, nil
		}
		return "", &ErrPreconditionFailed{
			CurrentDocument: currentDocument,
			Mismatches: []model.EditPreconditionMismatch{{
				Scope: "document", Expected: precondition.Document, Current: &currentDocument,
			}},
		}
	}
	mismatches := make([]model.EditPreconditionMismatch, 0)
	for _, expected := range precondition.Blocks {
		token, found := current[expected.ID]
		if !found {
			mismatches = append(mismatches, model.EditPreconditionMismatch{
				Scope: "block", BlockID: expected.ID, Expected: expected.Token,
			})
			continue
		}
		if expected.Token != token {
			currentToken := token
			mismatches = append(mismatches, model.EditPreconditionMismatch{
				Scope: "block", BlockID: expected.ID, Expected: expected.Token, Current: &currentToken,
			})
		}
	}
	if len(mismatches) == 0 {
		return currentDocument, nil
	}
	return "", &ErrPreconditionFailed{CurrentDocument: currentDocument, Mismatches: mismatches}
}

type guardCoverage struct {
	covered, required, uncovered, rewritten map[string]struct{}
}

func newGuardCoverage(precondition model.EditPrecondition) *guardCoverage {
	covered := make(map[string]struct{}, len(precondition.Blocks))
	for _, block := range precondition.Blocks {
		covered[block.ID] = struct{}{}
	}
	return &guardCoverage{
		covered: covered, required: make(map[string]struct{}), uncovered: make(map[string]struct{}), rewritten: make(map[string]struct{}),
	}
}

func (g *guardCoverage) collect(current *batchTree, op model.EditOp) error {
	names, removed, rewrites, err := operationPreconditionBlocks(current, op)
	if err != nil {
		return err
	}
	for _, id := range names {
		g.required[id] = struct{}{}
	}
	if len(removed) > 0 {
		valid, err := current.validated("UncoveredBlocks")
		if err != nil {
			return err
		}
		for _, block := range valid.UncoveredBlocks(removed, g.covered) {
			g.uncovered[block] = struct{}{}
		}
	}
	for _, id := range rewrites {
		g.rewritten[id] = struct{}{}
	}
	return nil
}

func (g *guardCoverage) unguarded(start *batchTree, before string) ([]model.EditBlockPrecondition, error) {
	if missing := unnamedBlocks(g.required, g.covered); len(missing) > 0 {
		return nil, &ErrInvalidPrecondition{Reason: "blocks must include tokens for resolved blocks: " + strings.Join(missing, ", ")}
	}
	unremoved, unrewritten := unnamedBlocks(g.uncovered, g.covered), unnamedBlocks(g.rewritten, g.covered)
	if len(unremoved) == 0 && len(unrewritten) == 0 {
		return nil, nil
	}
	tokens, err := start.blockTokens()
	if err != nil {
		return nil, err
	}
	if refused := readBlockTokens(unremoved, tokens.blocks); len(refused) > 0 {
		return nil, &ErrPreconditionFailed{CurrentDocument: before, Mismatches: []model.EditPreconditionMismatch{}, Unguarded: refused}
	}
	return readBlockTokens(unrewritten, tokens.blocks), nil
}

func requirePreconditionCoverage(tree *batchTree, ops []model.EditOp, precondition model.EditPrecondition, before string, working stillWorking) (unguarded []model.EditBlockPrecondition, err error) {
	if precondition.Document != "" {
		return nil, nil
	}
	coverage := newGuardCoverage(precondition)
	if _, err := runBatch(tree, ops, coverage.collect, before, nil, working); err != nil {
		return nil, err
	}
	return coverage.unguarded(tree, before)
}

func applyGuardedBatch(start *batchTree, ops []model.EditOp, precondition model.EditPrecondition, validate operationValidator, before string, working stillWorking) (batch editBatch, unguarded []model.EditBlockPrecondition, err error) {
	if precondition.Document != "" {
		batch, err = applyBatch(start, ops, validate, before, working)
		return batch, nil, err
	}
	coverage := newGuardCoverage(precondition)
	var refused error
	operation := -1
	batch, err = applyBatch(start, ops, func(current *batchTree, op model.EditOp) error {
		if validate != nil {
			if err := validate(current, op); err != nil {
				return err
			}
		}
		operation++
		if refused == nil {
			if err := coverage.collect(current, op); err != nil {
				refused = stampOperation(operation, err)
			}
		}
		return nil
	}, before, working)
	if err == nil {
		err = refused
	}
	if err != nil {
		return editBatch{}, nil, err
	}
	unguarded, err = coverage.unguarded(start.restart(), before)
	return batch, unguarded, err
}

func unnamedBlocks(blocks, covered map[string]struct{}) []string {
	unnamed := make([]string, 0, len(blocks))
	for id := range blocks {
		if _, found := covered[id]; !found {
			unnamed = append(unnamed, id)
		}
	}
	sort.Strings(unnamed)
	return unnamed
}

func readBlockTokens(ids []string, tokens map[string]string) []model.EditBlockPrecondition {
	var read []model.EditBlockPrecondition
	for _, id := range ids {
		if token, found := tokens[id]; found {
			read = append(read, model.EditBlockPrecondition{ID: id, Token: token})
		}
	}
	return read
}

func operationPreconditionBlocks(tree *batchTree, op model.EditOp) (required []string, removed []int, rewritten []string, err error) {
	into, inside, err := intoBlock(op)
	switch {
	case err != nil:
		return nil, nil, nil, err
	case inside:
		if err := requireBlock(tree, op, "into", into); err != nil {
			return nil, nil, nil, err
		}
		return []string{into}, nil, nil, nil
	}
	switch op.Op {
	case "replace":
		r, at, _, byMarker, err := findEditQuote(tree, op)
		if err != nil {
			return nil, nil, nil, err
		}
		if required, err = rangePreconditionBlock(tree, r); err != nil {
			return nil, nil, nil, err
		}
		typed, err := rewrittenTypedBlock(tree, at, r, op, byMarker)
		if err != nil {
			return nil, nil, nil, err
		}
		if typed != nil && typed.ID() != "" {
			rewritten = []string{typed.ID()}
		}
		return required, nil, rewritten, nil
	case "delete":
		target, err := resolveDelete(tree, op)
		if err != nil {
			return nil, nil, nil, err
		}
		if op.Block != "" {
			required = []string{op.Block}
		} else if required, err = rangePreconditionBlock(tree, target.text); err != nil {
			return nil, nil, nil, err
		}
		removed, err = deletePreconditionBlocks(tree, target)
		return required, removed, nil, err
	case "retype", "delete_row", "delete_column":
		if err := requireBlock(tree, op, "block", op.Block); err != nil {
			return nil, nil, nil, err
		}
		return []string{op.Block}, nil, nil, nil
	case "insert", "move":
		required, removed, err = anchoredPreconditionBlocks(tree, op)
		return required, removed, nil, err
	default:
		return nil, nil, nil, nil
	}
}

func removalPreconditionBlocks(tree *batchTree, id string, held map[string]struct{}) ([]int, error) {
	valid, err := tree.validated("BlockRemoval")
	if err != nil {
		return nil, err
	}
	return valid.BlockRemoval(id, held)
}

func deletePreconditionBlocks(tree *batchTree, target deleteTarget) ([]int, error) {
	if target.block != "" {
		return removalPreconditionBlocks(tree, target.block, target.held)
	}
	valid, err := tree.validated("TextblockRemoval")
	if err != nil {
		return nil, invalidSchemaOp("find", err)
	}
	removed, err := valid.TextblockRemoval(target.text)
	if err != nil {
		return nil, invalidSchemaOp("find", err)
	}
	return removed, nil
}

func rewrittenTypedBlock(tree *batchTree, at pmdoc.TextblockAt, r pmdoc.Range, op model.EditOp, byMarker bool) (*pmdoc.Node, error) {
	if at.Node.Type != "paragraph" || len(at.Ancestors) == 0 || !pmdoc.IsTypedBlock(at.Ancestors[0].Type) {
		return nil, nil
	}
	with, err := readReplacementWith(tree, at, r, op, byMarker)
	if err != nil || !with.blocks {
		return nil, err
	}
	var rewritten *pmdoc.Node
	for _, ancestor := range at.Ancestors {
		if !pmdoc.IsTypedBlock(ancestor.Type) || !pmdoc.RewritesBlock(with.parsed.Children, ancestor) {
			break
		}
		rewritten = ancestor
	}
	return rewritten, nil
}

func anchoredPreconditionBlocks(tree *batchTree, op model.EditOp) (required []string, taken []int, err error) {
	required = make([]string, 0, 2)
	if op.Op == "move" && op.Block != "" {
		if err := requireBlock(tree, op, "block", op.Block); err != nil {
			return nil, nil, err
		}
		required = append(required, op.Block)
		if taken, err = removalPreconditionBlocks(tree, op.Block, nil); err != nil {
			return nil, nil, err
		}
	}
	anchor, after, err := anchorOf(op)
	if err != nil {
		return nil, nil, err
	}
	field := anchorField(after)
	if blockID, ok := strings.CutPrefix(anchor, "block:"); ok {
		if blockID == "" {
			return nil, nil, invalidOp("block")
		}
		if err := requireBlock(tree, op, field, blockID); err != nil {
			return nil, nil, err
		}
		required = append(required, blockID)
	} else if anchor != "start" && anchor != "end" && !strings.HasPrefix(anchor, "heading:") {
		anchored, err := quotePreconditionBlock(tree, field, anchor, op.Occurrence)
		if err != nil {
			return nil, nil, err
		}
		required = append(required, anchored...)
	}
	if len(required) == 0 {
		return nil, nil, &ErrInvalidPrecondition{Reason: fmt.Sprintf(
			"%s anchored on %q names no block to guard. The document token guards that operation.", op.Op, anchor,
		)}
	}
	return required, taken, nil
}

func quotePreconditionBlock(tree *batchTree, field, quote string, occurrence *int) ([]string, error) {
	range_, _, _, err := quoteInOneTextblock(tree, field, quote, occurrence)
	if err != nil {
		return nil, err
	}
	return rangePreconditionBlock(tree, range_)
}

func rangePreconditionBlock(tree *batchTree, r pmdoc.Range) ([]string, error) {
	blockID, err := tree.doc.BlockIDForRange(r)
	if err != nil {
		return nil, err
	}
	if blockID == "" {
		return nil, &ErrInvalidPrecondition{Reason: "document token is required for a quote spanning blocks"}
	}
	return []string{blockID}, nil
}

func requireBlock(tree *batchTree, op model.EditOp, field, blockID string) error {
	valid, err := tree.validated("BlockRange")
	if err != nil {
		return err
	}
	if err := tree.needBlock(blockID, false); err != nil {
		return blockNotFound(tree, op, field, blockID, err)
	}
	if _, err = valid.BlockRange(blockID); err != nil {
		return blockNotFound(tree, op, field, blockID, err)
	}
	return nil
}

type batchRemoval struct {
	operation int
	parent    string
	cascaded  bool
}

type operationValidator func(*batchTree, model.EditOp) error

// stillWorking is called between two steps of work that computes inside a write's transaction. Postgres ends a session that
// sits idle in a transaction (store.IdleTransactionTimeout), and cannot tell a server that computes from a frozen one. So once
// stillWorkingEvery has passed since its first call or since it last did so, it lets the transaction sit idle as a document's
// load does, from then to its end: each later step has that time, also one that calls nothing. So the first call comes after
// the waits for the document, which have limits of their own and leave the 15 seconds in place. The computing has no limit of
// its own and may outlast its session, because it writes to a copy that is stored only by the commit. Once a statement failed,
// every call answers its error, so no caller goes on without the transaction.
type stillWorking func() error

const stillWorkingEvery = time.Second

func notInTransaction() error { return nil }

func (s *Service) stillWorkingIn(ctx context.Context) stillWorking {
	tx, joined := txFromContext(ctx)
	if !joined {
		return notInTransaction
	}
	var said time.Time
	var lost error
	return func() error {
		if said.IsZero() {
			said = time.Now()
		}
		if s.whileComputing != nil {
			s.whileComputing()
		}
		if lost != nil || time.Since(said) < stillWorkingEvery {
			return lost
		}
		if err := store.AllowIdle(ctx, tx, coldReadTimeout); err != nil {
			lost = fmt.Errorf("keep the session of a write that computes: %w", err)
		}
		said = time.Now()
		return lost
	}
}

func removedBlockError(blockID string, removal batchRemoval) error {
	reason := fmt.Sprintf(`block %q was removed by operation %d with delete {block:%q}`, blockID, removal.operation, removal.parent)
	if removal.cascaded {
		reason = fmt.Sprintf(`block %q was removed by operation %d as a cascade of delete {block:%q}`, blockID, removal.operation, removal.parent)
	}
	return &ErrInvalidOp{Field: "block", Reason: reason + "; remove it from the atomic batch"}
}

type editBatch struct {
	tree         *pmdoc.SparseDocument
	beforeTree   *pmdoc.SparseDocument
	before       string
	after        string
	sparse       *sparseBatch
	write        *liveWrite
	unchanged    []int
	operations   int
	written      []operationWrite
	moveBlocks   map[string]bool
	backs        blockReadBacks
	linked       bool
	kept         *pmdoc.WrittenReadBack
	removedMarks map[pmdoc.MarkRef]markRecord
	stagedLinks  int
}

type operationWrite struct {
	ids []string
}

func (b editBatch) writes(candidates map[string]struct{}) []map[string]struct{} {
	if b.operations == 1 {
		return []map[string]struct{}{candidates}
	}
	written := make([]map[string]struct{}, len(b.written))
	claimed := map[string]struct{}{}
	for index, write := range b.written {
		written[index] = make(map[string]struct{}, len(write.ids))
		for _, id := range write.ids {
			if _, wanted := candidates[id]; !wanted {
				continue
			}
			written[index][id] = struct{}{}
			claimed[id] = struct{}{}
		}
	}
	for id := range candidates {
		if _, named := claimed[id]; named {
			continue
		}
		for index := range written {
			written[index][id] = struct{}{}
		}
	}
	return written
}

func (b editBatch) outcome(applied int) (EditOutcome, pmdoc.ValidSparseDocument, error) {
	var valid pmdoc.ValidSparseDocument
	var err error
	if b.sparse != nil && b.sparse.layout != nil {
		valid, err = b.sparse.layout.ValidateSparseDocument(b.tree, "EncodeTokenJSON")
	} else {
		valid, err = pmdoc.ValidateSparseDocument(b.tree, "EncodeTokenJSON")
	}
	if err != nil {
		return EditOutcome{}, pmdoc.ValidSparseDocument{}, err
	}
	after := b.after
	if after == "" {
		whole, err := valid.Whole()
		if err != nil {
			return EditOutcome{}, pmdoc.ValidSparseDocument{}, err
		}
		after, err = validToken(whole)
		if err != nil {
			return EditOutcome{}, pmdoc.ValidSparseDocument{}, err
		}
	}
	return EditOutcome{
		Applied:        applied,
		Changed:        after != b.before,
		Unchanged:      b.unchanged,
		Token:          after,
		AddedAskBlocks: addedAskBlocksSparse(b.beforeTree, b.tree),
	}, valid, nil
}

func (b editBatch) storedRefusal(ops []model.EditOp, written pmdoc.ValidSparseDocument, verdict pmdoc.StoredVerdict) error {
	index := b.operationWriting(written, verdict.Block)
	if index < 0 {
		return &ErrInvalidOp{Field: "ops", Reason: verdict.Refusal.Error()}
	}
	return stampOperation(index, &ErrInvalidOp{Field: writtenField(ops[index]), Reason: verdict.Refusal.Error()})
}

func (b editBatch) operationWriting(written pmdoc.ValidSparseDocument, blockID string) int {
	if b.operations == 1 {
		return 0
	}
	if blockID == "" {
		return -1
	}
	ids, err := written.BlockDescendantIDs(blockID)
	if err != nil {
		return -1
	}
	inside := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		inside[id] = struct{}{}
	}
	for index, write := range b.written {
		for _, id := range write.ids {
			if _, held := inside[id]; held {
				return index
			}
		}
	}
	return -1
}

func writtenField(op model.EditOp) string {
	switch {
	case op.Op == "replace":
		return "with"
	case op.Op == "insert":
		return "markdown"
	case op.Op == "retype":
		return "type"
	case op.Op == "delete" && op.Block == "":
		return "find"
	}
	return "block"
}

const editReadBackBound = 2000

func (b editBatch) readBack(written *pmdoc.SparseDocument, markdown string, offsets []pmdoc.BlockOffset) string {
	name := func(doc *pmdoc.SparseDocument, index int) string {
		if block, read := doc.Block(index); read && block.ID() != "" {
			return block.ID()
		}
		if b.sparse != nil {
			return b.sparse.blockIDOfStandIn(doc, index)
		}
		return ""
	}
	within := movesBelowTheRoot(b.beforeTree, written, b.moveBlocks)
	inPlace := b.beforeTree != nil && written != nil && b.beforeTree.Blocks() == written.Blocks()
	if inPlace {
		for index := range written.Blocks() {
			id := name(written, index)
			if id == "" || id != name(b.beforeTree, index) {
				inPlace = false
				break
			}
		}
	}
	var after []documentBlock
	var held map[string]*pmdoc.Node
	var nested map[string]*pmdoc.Node
	var moved map[string]bool
	var first []readBackEntry
	var gone map[string][]readBackEntry
	if !inPlace {
		before := documentBlockNodes(b.beforeTree, name)
		after = documentBlockNodes(written, name)
		held = make(map[string]*pmdoc.Node, len(before))
		for _, block := range before {
			held[block.id] = block.node
		}
		standing := make(map[string]struct{}, len(after))
		arrived := map[string]struct{}{}
		for _, block := range after {
			standing[block.id] = struct{}{}
			if _, kept := held[block.id]; !kept {
				arrived[block.id] = struct{}{}
			}
		}
		nested = nestedBlockParents(b.beforeTree, arrived)
		first, gone = goneDocumentBlocks(before, standing, written)
		moved = movedDocumentBlocks(before, after, b.moveBlocks)
	}
	count := len(after)
	if inPlace {
		count = written.Blocks()
	}
	at := func(index int) (block documentBlock, prior *pmdoc.Node, kept, wasNested bool) {
		if inPlace {
			node, _ := written.Block(index)
			prior, _ = b.beforeTree.Block(index)
			return documentBlock{id: name(written, index), node: node}, prior, true, false
		}
		block = after[index]
		if prior, kept = held[block.id]; kept {
			return block, prior, true, false
		}
		if parent, found := nested[block.id]; found {
			return block, lastChildWithID(parent, block.id), false, true
		}
		return block, nil, false, false
	}
	var printed []int
	spans := map[string]pmdoc.BlockOffset{}
	for index := range count {
		block, prior, kept, wasNested := at(index)
		if (kept || wasNested) && (prior == block.node || block.node.Equal(prior)) {
			continue
		}
		printed = append(printed, index)
		spans[block.id] = pmdoc.BlockOffset{From: -1}
	}
	left := len(spans)
	for _, offset := range offsets {
		if left == 0 {
			break
		}
		if span, named := spans[offset.ID]; named && span.From < 0 {
			spans[offset.ID] = offset
			left--
		}
	}
	entries := slices.Clone(first)
	printAt, previous := 0, ""
	for index := range count {
		block, _, kept, wasNested := at(index)
		switch {
		case printAt < len(printed) && printed[printAt] == index:
			printAt++
			text := ""
			if span := spans[block.id]; span.From >= 0 {
				text = strings.TrimRight(markdown[span.From:span.To], "\n")
			}
			switch {
			case strings.TrimSpace(text) != "":
				entries = append(entries, readBackEntry{text: text})
			case kept || wasNested:
				entries = append(entries, block.named("emptied"))
			default:
				entries = append(entries, block.named("empty"))
			}
		case wasNested || moved[block.id]:
			if previous == "" {
				entries = append(entries, block.named("moved to the start of the document"))
			} else {
				entries = append(entries, block.named("moved after "+previous))
			}
		}
		entries = append(entries, gone[block.id]...)
		entries = append(entries, within[block.id]...)
		previous = block.id
	}
	return boundedReadBack(entries)
}

func nestedBlockParents(tree *pmdoc.SparseDocument, wanted map[string]struct{}) map[string]*pmdoc.Node {
	if len(wanted) == 0 {
		return nil
	}
	parents := make(map[string]*pmdoc.Node, len(wanted))
	var walk func(parent *pmdoc.Node)
	walk = func(parent *pmdoc.Node) {
		for _, child := range parent.Children {
			id := child.ID()
			if _, asked := wanted[id]; asked {
				parents[id] = parent
			}
			walk(child)
		}
	}
	for index := range tree.Blocks() {
		if block, read := tree.Block(index); read {
			walk(block)
		}
	}
	return parents
}

func lastChildWithID(parent *pmdoc.Node, id string) *pmdoc.Node {
	var found *pmdoc.Node
	for _, child := range parent.Children {
		if child.ID() == id {
			found = child
		}
	}
	return found
}

func movesBelowTheRoot(before, written *pmdoc.SparseDocument, moveBlocks map[string]bool) map[string][]readBackEntry {
	if len(moveBlocks) == 0 || written == nil {
		return nil
	}
	wanted := make(map[string]struct{}, len(moveBlocks))
	for id := range moveBlocks {
		wanted[id] = struct{}{}
	}
	was := nestedBlockParents(before, wanted)
	if len(was) == 0 {
		return nil
	}
	lines := map[string][]readBackEntry{}
	var walk func(top, holder *pmdoc.Node)
	walk = func(top, holder *pmdoc.Node) {
		for _, child := range holder.Children {
			id := child.ID()
			if earlier, nested := was[id]; nested && moveBlocks[id] && holder.ID() != "" && earlier.ID() != holder.ID() {
				lines[top.ID()] = append(lines[top.ID()], documentBlock{id: id, node: child}.named("moved into "+holder.Type+" "+holder.ID()))
			}
			walk(top, child)
		}
	}
	for index := range written.Blocks() {
		if top, read := written.Block(index); read {
			walk(top, top)
		}
	}
	return lines
}

type documentBlock struct {
	id   string
	node *pmdoc.Node
}

func (b documentBlock) named(did string) readBackEntry {
	kind := "block"
	if b.node != nil {
		kind = b.node.Type
	}
	return readBackEntry{text: b.id + " " + kind + ": " + did, named: true}
}

type readBackEntry struct {
	text  string
	named bool
}

func documentBlockNodes(tree *pmdoc.SparseDocument, name func(*pmdoc.SparseDocument, int) string) []documentBlock {
	if tree == nil {
		return nil
	}
	blocks := make([]documentBlock, 0, tree.Blocks())
	for index := range tree.Blocks() {
		if id := name(tree, index); id != "" {
			block, _ := tree.Block(index)
			blocks = append(blocks, documentBlock{id: id, node: block})
		}
	}
	return blocks
}

func goneDocumentBlocks(before []documentBlock, standing map[string]struct{}, written *pmdoc.SparseDocument) (first []readBackEntry, after map[string][]readBackEntry) {
	after = map[string][]readBackEntry{}
	var gone map[string]struct{}
	for _, block := range before {
		if _, stands := standing[block.id]; !stands {
			if gone == nil {
				gone = map[string]struct{}{}
			}
			gone[block.id] = struct{}{}
		}
	}
	nested := nestedBlockParents(written, gone)
	anchor := ""
	for _, block := range before {
		if _, stands := standing[block.id]; stands {
			anchor = block.id
			continue
		}
		entry := block.named("removed")
		if parent, held := nested[block.id]; held {
			entry = block.named("moved into " + parent.Type + " " + parent.ID())
		}
		if anchor == "" {
			first = append(first, entry)
			continue
		}
		after[anchor] = append(after[anchor], entry)
	}
	return first, after
}

func movedDocumentBlocks(before, after []documentBlock, moveBlocks map[string]bool) map[string]bool {
	order := make(map[string]int, len(before))
	for index, block := range before {
		order[block.id] = index
	}
	places := make([]int, 0, len(after))
	ids := make([]string, 0, len(after))
	moved := map[string]bool{}
	for index, block := range after {
		place, kept := order[block.id]
		if !kept {
			continue
		}
		if moveBlocks[block.id] {
			previous, previousBefore := "", ""
			if index > 0 {
				previous = after[index-1].id
			}
			if place > 0 {
				previousBefore = before[place-1].id
			}
			moved[block.id] = previous != previousBefore
			continue
		}
		places = append(places, place)
		ids = append(ids, block.id)
	}
	stayed := longestRunInOrder(places)
	for position, id := range ids {
		if !stayed[position] {
			moved[id] = true
		}
	}
	return moved
}

func longestRunInOrder(places []int) map[int]bool {
	var tails, back []int
	for position, place := range places {
		back = append(back, -1)
		length := sort.Search(len(tails), func(index int) bool { return places[tails[index]] >= place })
		if length > 0 {
			back[position] = tails[length-1]
		}
		if length == len(tails) {
			tails = append(tails, position)
			continue
		}
		tails[length] = position
	}
	run := make(map[int]bool, len(tails))
	if len(tails) == 0 {
		return run
	}
	for position := tails[len(tails)-1]; position >= 0; position = back[position] {
		run[position] = true
	}
	return run
}

func boundedReadBack(entries []readBackEntry) string {
	size, length, characters, blocks := 0, 0, 0, 0
	for index, entry := range entries {
		if index > 0 {
			size += 2
			length += 2
		}
		count := utf8.RuneCountInString(entry.text)
		size += len(entry.text)
		length += count
		if !entry.named {
			blocks++
			characters += count
		}
	}
	lines := len(entries) - blocks
	if length <= editReadBackBound {
		var out strings.Builder
		out.Grow(size)
		for index, entry := range entries {
			if index > 0 {
				out.WriteString("\n\n")
			}
			out.WriteString(entry.text)
		}
		return out.String()
	}
	budget := editReadBackBound - 2 - utf8.RuneCountInString(ReadBackCutLine(characters, blocks, lines))
	kept, used := make([]string, 0, len(entries)+1), 0
	for index, entry := range entries {
		separator := 0
		if index > 0 {
			separator = 2
		}
		count := utf8.RuneCountInString(entry.text)
		if used+separator+count <= budget {
			kept = append(kept, entry.text)
			used += separator + count
			if entry.named {
				lines--
			} else {
				blocks--
				characters -= count
			}
			continue
		}
		if room := budget - used - separator; room > 0 && !entry.named {
			kept = append(kept, text.HeadRunes(entry.text, room))
			characters -= room
		}
		break
	}
	return strings.Join(append(kept, ReadBackCutLine(characters, blocks, lines)), "\n\n")
}

func ReadBackCutLine(characters, blocks, lines int) string {
	opening := fmt.Sprintf("the read-back shows at most %d characters; ", editReadBackBound)
	named := fmt.Sprintf("%d %s naming blocks the edit removed, left empty or moved %s not shown", lines, plural(lines, "line"), agree(lines, "is", "are"))
	if blocks == 0 {
		return opening + named + " here"
	}
	markdown := fmt.Sprintf(
		"%d %s of %d %s %s not shown here, and the document holds %s",
		characters, plural(characters, "character"), blocks, plural(blocks, "block"), agree(characters, "is", "are"), agree(characters, "it", "them"),
	)
	if lines == 0 {
		return opening + markdown
	}
	return opening + markdown + "; " + named + " either"
}

func plural(count int, noun string) string {
	if count == 1 {
		return noun
	}
	return noun + "s"
}

func agree(count int, one, other string) string {
	if count == 1 {
		return one
	}
	return other
}

type batchTree struct {
	doc              *pmdoc.SparseDocument
	valid            pmdoc.ValidSparseDocument
	err              error
	done             bool
	quotes           *pmdoc.QuoteFinder
	sparse           *sparseBatch
	write            *liveWrite
	footnotes        []string
	deferredReadBack string
	wrote            map[string]struct{}
}

func newBatchTree(node *pmdoc.Node) *batchTree {
	return &batchTree{doc: pmdoc.WholeDocument(node)}
}

func sparseBatchTree(sparse *sparseBatch) *batchTree {
	return &batchTree{doc: sparse.doc, sparse: sparse, write: sparse.write}
}

func (t *batchTree) restart() *batchTree {
	return &batchTree{doc: t.doc, sparse: t.sparse, write: t.write}
}

func (t *batchTree) census() pmdoc.BlockIDCensus {
	if t.sparse == nil {
		return pmdoc.BlockIDCensus{}
	}
	return t.sparse.census
}

func (t *batchTree) footnoteLabels(markdown string) []string {
	if !strings.Contains(markdown, "[^") {
		return nil
	}
	var labels []string
	if t.sparse != nil {
		labels = slices.Clone(t.sparse.layout.FootnoteLabels())
	}
	labels = appendFootnoteLabels(labels, readFootnoteLabels(t.doc))
	for _, label := range t.footnotes {
		if !slices.Contains(labels, label) {
			labels = append(labels, label)
		}
	}
	return labels
}

func (t *batchTree) inlineFootnoteLabels(markdown string, r pmdoc.Range, spelled pmdoc.Spelling) []string {
	labels := t.footnoteLabels(markdown)
	if len(labels) == 0 {
		return nil
	}
	anchors, spans := t.doc.MarksCovering(r)
	for _, mark := range slices.Concat(anchors, t.doc.WithoutWholeLinkWrittenAsItsText(pmdoc.WithoutQuotedMarkup(spans, spelled), r)) {
		if mark.Type == "inlineCode" {
			return nil
		}
	}
	return labels
}

func replacementTargetsCode(tree *batchTree, op model.EditOp) bool {
	_, at, _, _, err := findEditQuote(tree, op)
	return err == nil && at.Node.Type == "code_block"
}

func readFootnoteLabels(doc *pmdoc.SparseDocument) []string {
	var labels []string
	for _, block := range readBlocksOf(doc).Children {
		labels = appendFootnoteLabels(labels, pmdoc.FootnoteDefinitionLabels(block))
	}
	return labels
}

func readBlocksOf(doc *pmdoc.SparseDocument) *pmdoc.Node {
	read := &pmdoc.Node{Type: "doc"}
	for index := range doc.Blocks() {
		if block, held := doc.Block(index); held {
			read.Children = append(read.Children, block)
		}
	}
	return read
}

func appendFootnoteLabels(labels, more []string) []string {
	for _, label := range more {
		if !slices.Contains(labels, label) {
			labels = append(labels, label)
		}
	}
	return labels
}

func (t *batchTree) refuseMisreadWrite(field string, out *pmdoc.SparseDocument, fragment *pmdoc.Node, kept *pmdoc.WrittenReadBack) error {
	if t.deferReadBack(field, out, fragment) {
		return nil
	}
	if t.sparse != nil {
		runs, _ := t.sparse.runs(out)
		if t.sparse.layout.WriteReadsBackFromBlocks(t.sparse.doc, out, runs) {
			return nil
		}
		if err := t.sparse.fillAll(); err != nil {
			return err
		}
		done := t.write.wholeRenderAt("RefuseMisreadWrite", wholeCauseBlocksUndecided)
		defer done()
	}
	before, err := t.doc.Whole()
	if err != nil {
		return err
	}
	after, err := out.Whole()
	if err != nil {
		return err
	}
	return invalidSchemaOp(field, pmdoc.RefuseMisreadWrite(before, after, kept))
}

const wholeCauseBlocksUndecided = "the blocks do not decide the read-back"

func (t *batchTree) deferReadBack(field string, out *pmdoc.SparseDocument, fragment *pmdoc.Node) bool {
	if !refersAhead(fragment, out, t.footnotes) {
		return false
	}
	t.deferredReadBack = field
	return true
}

func refersAhead(fragment *pmdoc.Node, out *pmdoc.SparseDocument, footnotes []string) bool {
	if len(footnotes) == 0 {
		return false
	}
	referred := map[string]struct{}{}
	pmdoc.Walk(fragment, func(node *pmdoc.Node) bool {
		if footnote, ok := node.Attrs.Core.(pmdoc.FootnoteAttrs); ok && node.Type == "footnote_reference" {
			if label, held := footnote.Label.Get(); held {
				referred[pmdoc.FootnoteLabelKey(label)] = struct{}{}
			}
		}
		return true
	})
	if len(referred) == 0 {
		return false
	}
	for _, label := range readFootnoteLabels(out) {
		delete(referred, pmdoc.FootnoteLabelKey(label))
	}
	return slices.ContainsFunc(footnotes, func(label string) bool {
		_, ahead := referred[pmdoc.FootnoteLabelKey(label)]
		return ahead
	})
}

func (t *batchTree) next(doc *pmdoc.SparseDocument, ids []string) *batchTree {
	wrote := t.wrote
	if len(ids) > 0 {
		wrote = make(map[string]struct{}, len(t.wrote)+len(ids))
		maps.Copy(wrote, t.wrote)
		for _, id := range ids {
			wrote[id] = struct{}{}
		}
	}
	return &batchTree{doc: doc, sparse: t.sparse, write: t.write, wrote: wrote, footnotes: t.footnotes}
}

func (t *batchTree) validated(operation string) (pmdoc.ValidSparseDocument, error) {
	if !t.done {
		t.done = true
		if t.sparse != nil && t.sparse.layout != nil {
			t.valid, t.err = t.sparse.layout.ValidateSparseDocument(t.doc, operation)
		} else {
			t.valid, t.err = pmdoc.ValidateSparseDocument(t.doc, operation)
		}
	}
	return t.valid, t.err
}

func (t *batchTree) wholeNode() (*pmdoc.Node, error) {
	if t.sparse != nil {
		if err := t.sparse.fillAll(); err != nil {
			return nil, err
		}
	}
	return t.doc.Whole()
}

func (t *batchTree) finder() (*pmdoc.QuoteFinder, error) {
	if t.quotes == nil {
		node, err := t.wholeNode()
		if err != nil {
			return nil, err
		}
		valid, err := pmdoc.ValidateDocument(node, "FindQuote")
		if err != nil {
			return nil, err
		}
		t.quotes = valid.EditQuoteFinder()
	}
	return t.quotes, nil
}

func (t *batchTree) locator() (editLocator, error) {
	if t.sparse != nil {
		return t.sparse.locator(t.doc), nil
	}
	quotes, err := t.finder()
	if err != nil {
		return nil, err
	}
	valid, err := t.validated("FindHeading")
	if err != nil {
		return nil, err
	}
	whole, err := valid.Whole()
	if err != nil {
		return nil, err
	}
	return wholeLocator{valid: whole, quotes: quotes}, nil
}

func (t *batchTree) located(r pmdoc.Range) error {
	if t.sparse == nil {
		return nil
	}
	return t.sparse.fillRange(t.doc, r)
}

func (t *batchTree) needBlock(id string, last bool) error {
	if t.sparse == nil {
		return nil
	}
	return t.sparse.fillBlock(t.doc, id, last)
}

func (t *batchTree) blockRange(id string) (pmdoc.Range, error) {
	if err := t.needBlock(id, false); err != nil {
		return pmdoc.Range{}, err
	}
	valid, err := t.validated("BlockRange")
	if err != nil {
		return pmdoc.Range{}, err
	}
	return valid.BlockRange(id)
}

func (t *batchTree) tableIndexOf(id, axis string, raw json.RawMessage) (int, error) {
	if err := t.needBlock(id, false); err != nil {
		return 0, err
	}
	valid, err := t.validated("TableIndexErrorFor")
	if err != nil {
		return 0, err
	}
	return tableIndex(valid, id, axis, raw)
}

func (t *batchTree) empty() (bool, error) {
	empty, read := t.doc.Empty()
	if read {
		return empty, nil
	}
	live, _ := t.doc.LiveIndex(0)
	if err := t.sparse.fill(live); err != nil {
		return false, err
	}
	empty, _ = t.doc.Empty()
	return empty, nil
}

func (t *batchTree) repeatedBlockID(next *pmdoc.SparseDocument, named *pmdoc.Node) error {
	if t.sparse != nil {
		return pmdoc.RepeatedBlockIDSparse(t.doc, next, named, t.sparse.census)
	}
	before, err := t.doc.Whole()
	if err != nil {
		return err
	}
	after, err := next.Whole()
	if err != nil {
		return err
	}
	return pmdoc.RepeatedBlockID(before, after, named)
}

func (t *batchTree) parseFragment(markdown string, opens bool, parent string, budget *pmdoc.WriteBudget) (*pmdoc.Node, bool, error) {
	if t.sparse != nil && t.sparse.layout != nil {
		return t.sparse.layout.ParseSparseFragmentReferring(markdown, opens, parent, t.footnoteLabels(markdown), budget, t.doc)
	}
	node, err := t.doc.Whole()
	if err != nil {
		return nil, false, err
	}
	if parent != "" {
		parsed, err := pmdoc.ParseFragmentIntoReferring(markdown, parent, t.footnoteLabels(markdown), budget, node)
		return parsed, budget.ReadLinkDefinition(), err
	}
	parsed, err := pmdoc.ParseFragmentReferring(markdown, opens, t.footnoteLabels(markdown), budget, node)
	return parsed, budget.ReadLinkDefinition(), err
}

func (t *batchTree) parseInline(markdown string, footnotes []string, budget *pmdoc.WriteBudget) ([]*pmdoc.Node, error) {
	if t.sparse != nil && t.sparse.layout != nil {
		return t.sparse.layout.ParseSparseInlineReferring(markdown, footnotes, budget, t.doc)
	}
	node, err := t.doc.Whole()
	if err != nil {
		return nil, err
	}
	return pmdoc.ParseInlineReferring(markdown, footnotes, budget, node)
}

func (t *batchTree) uploadedFragment(markdown string, opens bool, parent string, budget *pmdoc.WriteBudget) (*pmdoc.Node, error) {
	parsed, _, err := t.parseFragment(markdown, opens, parent, budget)
	return uploadedInput(parsed, err)
}

func (t *batchTree) sameMoveContent(next *pmdoc.SparseDocument) (bool, error) {
	if next.Blocks() != t.doc.Blocks() {
		return false, nil
	}
	for index := range next.Blocks() {
		_, beforeRead := t.doc.Block(index)
		_, afterRead := next.Block(index)
		if !beforeRead && !afterRead {
			beforeLive, _ := t.doc.LiveIndex(index)
			afterLive, _ := next.LiveIndex(index)
			if beforeLive == afterLive {
				continue
			}
		}
		for _, doc := range [2]*pmdoc.SparseDocument{t.doc, next} {
			if _, read := doc.Block(index); !read {
				live, _ := doc.LiveIndex(index)
				if err := t.sparse.fill(live); err != nil {
					return false, err
				}
			}
		}
		before, _ := t.doc.Block(index)
		after, _ := next.Block(index)
		if before != after && !before.Equal(after) {
			return false, nil
		}
	}
	return true, nil
}

func (t *batchTree) blockTokens() (treeTokens, error) {
	valid, err := t.validated("EncodeTokenJSON")
	if err != nil {
		return treeTokens{}, err
	}
	if whole, err := valid.Whole(); err == nil {
		tokens := documentTokens(whole)
		return tokens, tokens.blocksErr
	}
	tokens := treeTokens{blocks: map[string]string{}}
	t.doc.WalkRead(func(node *pmdoc.Node) bool {
		if id := node.ID(); id != "" {
			token, err := nodeToken(node)
			if err != nil {
				tokens.blocksErr = err
				return false
			}
			tokens.blocks[id] = token
		}
		return true
	})
	return tokens, tokens.blocksErr
}

func (t *batchTree) agreeWithReadBack(before pmdoc.ValidSparseDocument, after *pmdoc.SparseDocument, found matchBlocks, with string, kept *pmdoc.WrittenReadBack) *pmdoc.SparseDocument {
	return t.agreeBetween(before, after, found.first, found.lastAfter(after.Blocks()), with != "", kept)
}

func (t *batchTree) moveBlock(before pmdoc.ValidSparseDocument, id string, target pmdoc.Range, after bool, kept *pmdoc.WrittenReadBack) (*pmdoc.SparseDocument, error) {
	moved, first, last, err := before.MoveBlock(id, target, after)
	if err != nil || last < first {
		return moved, err
	}
	if t.sparse != nil {
		if err := t.sparse.fillBetween(moved, first, last); err != nil {
			return nil, err
		}
	}
	return t.agreeBetween(before, moved, first, last, false, kept), nil
}

func (t *batchTree) agreeBetween(before pmdoc.ValidSparseDocument, after *pmdoc.SparseDocument, first, last int, halves bool, kept *pmdoc.WrittenReadBack) *pmdoc.SparseDocument {
	if t.sparse != nil {
		if out, decided := t.sparse.layout.AgreeWithReadBackFromBlocks(before.Document(), after, first, last, halves); decided {
			return out
		}
		if err := t.sparse.fillAll(); err != nil {
			return after
		}
		done := t.write.wholeRenderAt("AgreeWithReadBack", wholeCauseBlocksUndecided)
		defer done()
	}
	wholeBefore, err := before.Whole()
	if err != nil {
		return after
	}
	wholeAfter, err := after.Whole()
	if err != nil {
		return after
	}
	return pmdoc.WholeDocument(pmdoc.AgreeWithReadBack(wholeBefore.Node(), wholeAfter, first, last, halves, kept))
}

func applyBatch(start *batchTree, ops []model.EditOp, validate operationValidator, before string, working stillWorking) (editBatch, error) {
	batch, err := runBatch(start, ops, validate, before, blockReadBacks{}, working)
	if err == nil {
		return batch, nil
	}
	var refusal *ErrInsertDoesNotFit
	if errors.As(err, &refusal) && refusal.operation != nil {
		refusal.tryPlacementRetries(start, ops, *refusal.operation, before, working)
		if lost := working(); lost != nil {
			return editBatch{}, lost
		}
	}
	return batch, err
}

type placementRetry struct {
	ops   []model.EditOp
	batch editBatch
	valid pmdoc.ValidDocument
}

func (e *ErrInsertDoesNotFit) tryPlacementRetries(start *batchTree, ops []model.EditOp, index int, before string, working stillWorking) {
	if start.sparse != nil {
		if err := start.sparse.fillAll(); err != nil {
			return
		}
	}
	e.tried = true
	try := func(field, id string) (*placementRetry, error) {
		retry := slices.Clone(ops)
		retry[index].Before, retry[index].After = "", ""
		if field == "before" {
			retry[index].Before = "block:" + id
		} else {
			retry[index].After = "block:" + id
		}
		batch, err := runBatch(start.restart(), retry, nil, before, blockReadBacks{}, working)
		if err != nil {
			return nil, err
		}
		if err := working(); err != nil {
			return nil, err
		}
		if batch, err = settleBatchTree(batch); err != nil {
			return nil, err
		}
		whole, err := batch.tree.Whole()
		if err != nil {
			return nil, err
		}
		valid, err := pmdoc.ValidateDocument(whole, "EncodeTokenJSON")
		if err != nil {
			return nil, err
		}
		return &placementRetry{ops: retry, batch: batch, valid: valid}, nil
	}
	if e.ReadingID != "" {
		e.aheadRetry, e.AheadRefused = try("before", e.ReadingID)
	}
	if field, id := e.outsideAnchor(); id != "" {
		e.outsideRetry, e.OutsideRefused = try(field, id)
	}
}

func settleBatchTree(batch editBatch) (editBatch, error) {
	batch.tree = pmdoc.SettleDerivedSparse(batch.beforeTree, batch.tree, batch.backs.edited(batch.beforeTree, batch.tree))
	if batch.sparse != nil {
		var err error
		batch.tree, _, err = pmdoc.EnsureBlockIDsSparse(batch.tree, batch.sparse.census)
		if err != nil {
			return editBatch{}, err
		}
	} else {
		whole, err := batch.tree.Whole()
		if err != nil {
			return editBatch{}, err
		}
		batch.tree = pmdoc.WholeDocument(pmdoc.WithBlockIDs(whole))
	}
	if err := validateEditedAskBlocksSparse(batch.beforeTree, batch.tree); err != nil {
		return editBatch{}, &ErrInvalidAskBlock{Reason: err}
	}
	return batch, nil
}

func runBatch(start *batchTree, ops []model.EditOp, validate operationValidator, before string, backs blockReadBacks, working stillWorking) (editBatch, error) {
	var labels []string
	var replacements map[int][]string
	for index, op := range ops {
		labels = appendFootnoteLabels(labels, pmdoc.DefinedFootnoteLabels(op.Markdown))
		with := pmdoc.DefinedFootnoteLabels(op.With)
		if len(with) == 0 {
			continue
		}
		switch {
		case op.Op != "replace":
			labels = appendFootnoteLabels(labels, with)
		case index == 0:
			if !replacementTargetsCode(start, withLineFeeds(op)) {
				labels = appendFootnoteLabels(labels, with)
			}
		default:
			if replacements == nil {
				replacements = make(map[int][]string)
			}
			replacements[index] = with
		}
	}
	if len(replacements) != 0 {
		predicted := slices.Clone(labels)
		for index := range ops {
			predicted = appendFootnoteLabels(predicted, replacements[index])
		}
		_, _ = runBatchWithFootnotes(start.restart(), ops, nil, before, nil, nil, predicted, replacements, working)
		for index := range ops {
			labels = appendFootnoteLabels(labels, replacements[index])
		}
	}
	if mayDefineFootnotesBesideLinks(ops) {
		if first, err := runBatchWithFootnotes(start.restart(), ops, nil, before, nil, nil, labels, nil, working); err == nil && first.linked {
			labels = appendFootnoteLabels(labels, readFootnoteLabels(first.tree))
		}
	}
	var kept *pmdoc.WrittenReadBack
	if backs != nil {
		kept = &pmdoc.WrittenReadBack{}
	}
	return runBatchWithFootnotes(start, ops, validate, before, backs, kept, labels, nil, working)
}

var linkDefinitionLabel = regexp.MustCompile(`(?s)\[(?:[^\]\\^]|\\.)(?:[^\]\\]|\\.)*\]:`)

func mayDefineFootnotesBesideLinks(ops []model.EditOp) bool {
	footnotes, links := false, false
	for _, op := range ops {
		for _, written := range []string{op.Markdown, op.With} {
			footnotes = footnotes || strings.Contains(written, "[^")
			links = links || linkDefinitionLabel.MatchString(written)
		}
	}
	return footnotes && links
}

func runBatchWithFootnotes(start *batchTree, ops []model.EditOp, validate operationValidator, before string, backs blockReadBacks, kept *pmdoc.WrittenReadBack, labels []string, replacements map[int][]string, working stillWorking) (editBatch, error) {
	tree := start
	tree.footnotes = labels
	beforeTree := start.doc
	budget := pmdoc.NewWriteBudget()
	if before == "" {
		valid, err := tree.validated("EncodeTokenJSON")
		if err != nil {
			return editBatch{}, err
		}
		whole, err := valid.Whole()
		if err != nil {
			return editBatch{}, err
		}
		if before, err = validToken(whole); err != nil {
			return editBatch{}, err
		}
	}
	removed := make(map[string]batchRemoval)
	var unchanged []int
	written := make([]operationWrite, len(ops))
	tellOperationsApart := len(ops) > 1
	var blockText map[string]string
	if tellOperationsApart {
		blockText = tree.doc.BlockText()
	}
	markedBefore := tree.doc.AnchorMarkSplits(tree.census())
	var removedMarks map[pmdoc.MarkRef]markRecord
	deferredAt, deferredField := -1, ""
	for index, op := range ops {
		if err := working(); err != nil {
			return editBatch{}, err
		}
		op = withLineFeeds(op)
		if removal, alreadyRemoved := removed[op.Block]; op.Block != "" && alreadyRemoved {
			return editBatch{}, stampOperation(index, removedBlockError(op.Block, removal))
		}
		if validate != nil {
			if err := validate(tree, op); err != nil {
				return editBatch{}, stampOperation(index, err)
			}
		}
		if _, candidate := replacements[index]; candidate && replacementTargetsCode(tree, op) {
			delete(replacements, index)
		}
		var deleted deleteTarget
		var next *pmdoc.SparseDocument
		var err error
		if op.Op == "delete" {
			deleted, next, err = deleteOperation(tree, op)
		} else {
			next, err = applyOperation(tree, op, budget, backs, kept)
		}
		if err != nil {
			return editBatch{}, stampOperation(index, err)
		}
		if replacements != nil && budget.ReadLinkDefinition() {
			return editBatch{}, nil
		}
		if field := tree.deferredReadBack; field != "" {
			tree.deferredReadBack = ""
			if deferredAt < 0 {
				deferredAt, deferredField = index, field
			}
		}
		equal := next.Equal(tree.doc)
		if !equal && op.Op == "move" && tree.sparse != nil {
			equal, err = tree.sameMoveContent(next)
			if err != nil {
				return editBatch{}, stampOperation(index, err)
			}
		}
		if equal {
			unchanged = append(unchanged, index)
		}
		var wrote []string
		if tellOperationsApart {
			if tree.sparse != nil {
				blockText = tree.doc.BlockText()
			}
			prior := blockText
			written[index].ids, blockText = next.BlocksGainingText(blockText)
			switch {
			case index+1 == len(ops):
			case op.Op == "insert":
				for id := range blockText {
					if _, held := prior[id]; !held {
						wrote = append(wrote, id)
					}
				}
			case op.Op == "move":
				valid, err := tree.validated("BlockDescendantIDs")
				if err == nil {
					wrote, err = valid.BlockDescendantIDs(op.Block)
				}
				if err != nil {
					return editBatch{}, stampOperation(index, err)
				}
			}
		}
		if len(markedBefore) > 0 {
			markedAfter := next.AnchorMarkSplits(tree.census())
			if removedMarks, err = recordRemovedMarks(removedMarks, markedBefore, markedAfter, func(gone []pmdoc.MarkRef) (pmdoc.MarkPlaces, error) {
				return tree.doc.PlaceReadMarks(tree.census(), gone)
			}); err != nil {
				return editBatch{}, stampOperation(index, err)
			}
			markedBefore = markedAfter
		}
		if op.Op == "delete" && op.Block != "" {
			for blockID := range deleted.held {
				removed[blockID] = batchRemoval{
					operation: index,
					parent:    op.Block,
					cascaded:  blockID != op.Block,
				}
			}
		}
		if tree.sparse != nil {
			if err := tree.sparse.fillWritten(next); err != nil {
				return editBatch{}, stampOperation(index, err)
			}
		}
		tree = tree.next(next, wrote)
	}
	if deferredAt >= 0 {
		if err := start.refuseMisreadWrite(deferredField, tree.doc, nil, kept); err != nil {
			return editBatch{}, stampOperation(deferredAt, invalidSchemaOp(deferredField, err))
		}
	}
	moveBlocks := map[string]bool{}
	for _, op := range ops {
		if op.Op == "move" && op.Block != "" {
			moveBlocks[op.Block] = true
		}
	}
	return editBatch{
		tree:         tree.doc,
		beforeTree:   beforeTree,
		before:       before,
		unchanged:    unchanged,
		operations:   len(ops),
		written:      written,
		moveBlocks:   moveBlocks,
		backs:        backs,
		sparse:       start.sparse,
		write:        start.write,
		linked:       budget.ReadLinkDefinition(),
		kept:         kept,
		removedMarks: removedMarks,
		stagedLinks:  budget.DroppedImageLinks(),
	}, nil
}

// HasTableAnchorMutation is whether ops delete a table's row or column, whose anchors ApplyOps
// checks before it checks the precondition.
func HasTableAnchorMutation(ops []model.EditOp) bool {
	for _, op := range ops {
		if op.Op == "delete_row" || op.Op == "delete_column" {
			return true
		}
	}
	return false
}

type tableAnchorSnapshot struct {
	signature string
	axis      string
	index     int
	markIDs   []string
}

func tableRowMarks(tree *batchTree, blockID string, index int) ([]pmdoc.MarkRef, error) {
	valid, err := tree.validated("TableRowMarks")
	if err != nil {
		return nil, err
	}
	return valid.TableRowMarks(blockID, index)
}

func tableColumnMarks(tree *batchTree, blockID string, index int) ([]pmdoc.MarkRef, error) {
	valid, err := tree.validated("TableColumnMarks")
	if err != nil {
		return nil, err
	}
	return valid.TableColumnMarks(blockID, index)
}

func tableAnchorCheck(tree *batchTree, op model.EditOp) (tableAnchorSnapshot, []pmdoc.MarkRef, bool, error) {
	var (
		axis  string
		index int
		marks []pmdoc.MarkRef
		err   error
	)
	switch op.Op {
	case "delete_row":
		if op.Block == "" {
			return tableAnchorSnapshot{}, nil, false, nil
		}
		index, err = tree.tableIndexOf(op.Block, "row", op.Index)
		if err == nil {
			marks, err = tableRowMarks(tree, op.Block, index)
		}
		axis = "row"
	case "delete_column":
		if op.Block == "" {
			return tableAnchorSnapshot{}, nil, false, nil
		}
		index, err = tree.tableIndexOf(op.Block, "column", op.Index)
		if err == nil {
			marks, err = tableColumnMarks(tree, op.Block, index)
		}
		axis = "column"
	default:
		return tableAnchorSnapshot{}, nil, false, nil
	}
	if err != nil {
		return tableAnchorSnapshot{}, nil, true, invalidTableIndexOp(err)
	}
	refs := make([]string, len(marks))
	markIDs := make([]string, 0, len(marks))
	for index, mark := range marks {
		refs[index] = mark.Type + ":" + mark.ID
		switch mark.Type {
		case string(MarkAsk), string(MarkComment), string(MarkSuggestion):
			markIDs = append(markIDs, mark.ID)
		}
	}
	sort.Strings(refs)
	sort.Strings(markIDs)
	return tableAnchorSnapshot{
		signature: axis + ":" + op.Block + ":" + strconv.Itoa(index) + ":" + strings.Join(refs, ", "),
		axis:      axis,
		index:     index,
		markIDs:   markIDs,
	}, marks, true, nil
}

func (s *Service) prevalidateOperations(ctx context.Context, artifactID string, tree *pmdoc.Node, ops []model.EditOp, working stillWorking) ([]tableAnchorSnapshot, error) {
	snapshots := make([]tableAnchorSnapshot, 0)
	_, err := applyBatch(newBatchTree(tree), ops, func(current *batchTree, op model.EditOp) error {
		snapshot, table, err := s.prevalidateTableEditAnchor(ctx, artifactID, current, op)
		if err != nil || !table {
			return err
		}
		snapshots = append(snapshots, snapshot)
		return nil
	}, "", working)
	if err != nil {
		return nil, err
	}
	return snapshots, nil
}

func (s *Service) prevalidateTableEditAnchor(ctx context.Context, artifactID string, tree *batchTree, op model.EditOp) (tableAnchorSnapshot, bool, error) {
	snapshot, marks, table, err := tableAnchorCheck(tree, op)
	if err != nil || !table {
		return snapshot, table, err
	}
	if err := s.rejectLiveTableAnchors(ctx, artifactID, snapshot.axis, snapshot.index, marks); err != nil {
		return snapshot, true, err
	}
	return snapshot, true, s.rejectUnindexedTableMarks(ctx, artifactID, snapshot.axis, snapshot.index, marks)
}

var tableAnchorRecordsQuery = `
		select anchor->>'mark_id' from ` + asksAnchorTarget.from + `
		where ` + asksAnchorTarget.anchoredOn() + ` and anchor->>'mark_id' = any($2::text[])
		union
		select anchor->>'mark_id' from comments
		where ` + commentsAnchorTarget.anchoredOn() + ` and anchor->>'mark_id' = any($2::text[])
	`

func tableAnchorMarkIDs(marks []pmdoc.MarkRef) []string {
	markIDs := make([]string, 0, len(marks))
	for _, mark := range marks {
		switch mark.Type {
		case string(MarkAsk), string(MarkComment), string(MarkSuggestion):
			markIDs = append(markIDs, mark.ID)
		}
	}
	return markIDs
}

func (s *Service) rejectUnindexedTableMarks(ctx context.Context, artifactID, axis string, index int, marks []pmdoc.MarkRef) error {
	markIDs := tableAnchorMarkIDs(marks)
	if len(markIDs) == 0 {
		return nil
	}
	rows, err := s.queryFrom(ctx).Query(ctx, tableAnchorRecordsQuery, artifactID, markIDs)
	if err != nil {
		return fmt.Errorf("list table anchor records: %w", err)
	}
	defer rows.Close()
	indexed := make(map[string]struct{}, len(markIDs))
	for rows.Next() {
		var markID string
		if err := rows.Scan(&markID); err != nil {
			return fmt.Errorf("scan table anchor record: %w", err)
		}
		indexed[markID] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate table anchor records: %w", err)
	}
	var missing []string
	for _, markID := range markIDs {
		if _, found := indexed[markID]; !found {
			missing = append(missing, markID)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	sort.Strings(missing)
	return &ErrInvalidOp{Field: "index", Reason: fmt.Sprintf("%s index %d has unindexed anchor marks: %s", axis, index, strings.Join(missing, ", "))}
}

func (s *Service) validateTableEditAnchors(ctx context.Context, artifactID string, tree *batchTree, op model.EditOp) error {
	var (
		axis  string
		index int
		marks []pmdoc.MarkRef
		err   error
	)
	switch op.Op {
	case "delete_row":
		if op.Block == "" {
			return nil
		}
		index, err = tree.tableIndexOf(op.Block, "row", op.Index)
		if err == nil {
			marks, err = tableRowMarks(tree, op.Block, index)
		}
		axis = "row"
	case "delete_column":
		if op.Block == "" {
			return nil
		}
		index, err = tree.tableIndexOf(op.Block, "column", op.Index)
		if err == nil {
			marks, err = tableColumnMarks(tree, op.Block, index)
		}
		axis = "column"
	default:
		return nil
	}
	if err != nil {
		return invalidTableIndexOp(err)
	}
	return s.rejectLiveTableAnchors(ctx, artifactID, axis, index, marks)
}

var activeTableAnchorsQuery = `
		select 'ask', id::text, anchor->>'mark_id'
		from ` + asksAnchorTarget.from + `
		where ` + asksAnchorTarget.anchoredOn() + ` and ` + asksAnchorTarget.open + ` and anchor->>'mark_id' = any($2::text[])
		union all
		select 'comment', id::text, anchor->>'mark_id'
		from comments
		where ` + commentsAnchorTarget.anchoredOn() + ` and ` + commentsAnchorTarget.open + ` and anchor->>'mark_id' = any($2::text[])
		order by 1, 2
	`

func (s *Service) rejectLiveTableAnchors(ctx context.Context, artifactID, axis string, index int, marks []pmdoc.MarkRef) error {
	markIDs := tableAnchorMarkIDs(marks)
	if len(markIDs) == 0 {
		return nil
	}
	rows, err := s.queryFrom(ctx).Query(ctx, activeTableAnchorsQuery, artifactID, markIDs)
	if err != nil {
		return fmt.Errorf("list active table anchors: %w", err)
	}
	defer rows.Close()
	var anchors []string
	for rows.Next() {
		var kind, id, markID string
		if err := rows.Scan(&kind, &id, &markID); err != nil {
			return fmt.Errorf("scan active table anchor: %w", err)
		}
		anchors = append(anchors, fmt.Sprintf("%s %s (anchor %s)", kind, id, markID))
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate active table anchors: %w", err)
	}
	if len(anchors) == 0 {
		return nil
	}
	return &ErrInvalidOp{
		Field:  "index",
		Reason: fmt.Sprintf("%s index %d would remove active anchors: %s", axis, index, strings.Join(anchors, ", ")),
	}
}

func withLineFeeds(op model.EditOp) model.EditOp {
	op.With = lineending.ToLF(op.With)
	op.Markdown = lineending.ToLF(op.Markdown)
	return op
}

func applyOperation(tree *batchTree, op model.EditOp, budget *pmdoc.WriteBudget, backs blockReadBacks, kept *pmdoc.WrittenReadBack) (*pmdoc.SparseDocument, error) {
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
				if err := tree.refuseMisreadWrite("markdown", out, readBlocksOf(out), kept); err != nil {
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
		empty, err := tree.empty()
		if err != nil {
			return nil, err
		}
		at := pmdoc.Range{From: position, To: position}
		if empty {
			at = pmdoc.Range{From: 0, To: tree.doc.Size()}
		}
		var with *pmdoc.Node
		if boundary.Holder != nil && pmdoc.IsTypedBlock(boundary.Holder.Type) {
			with, err = tree.uploadedFragment(op.Markdown, false, boundary.Holder.Type, budget)
		} else {
			with, err = tree.uploadedFragment(op.Markdown, sparseOpensDocument(tree.doc, at.From), "", budget)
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
			if err := tree.repeatedBlockID(tree.doc.Appending(with.Children), with); err != nil {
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
		index, err := tree.tableIndexOf(op.Block, "row", op.Index)
		if err != nil {
			return nil, err
		}
		valid, err := tree.validated("DeleteTableRow")
		var out *pmdoc.SparseDocument
		if err == nil {
			out, err = valid.DeleteTableRow(op.Block, index)
		}
		return out, invalidTableIndexOp(err)
	case "delete_column":
		if op.Block == "" {
			return nil, invalidOp("block")
		}
		index, err := tree.tableIndexOf(op.Block, "column", op.Index)
		if err != nil {
			return nil, err
		}
		valid, err := tree.validated("DeleteTableColumn")
		var out *pmdoc.SparseDocument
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
		var out *pmdoc.SparseDocument
		if err == nil {
			if err = tree.needBlock(op.Block, false); err == nil {
				out, err = tree.moveBlock(valid, op.Block, target, after, kept)
			}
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
		return out, refuseOptionMovedOutOfOpenAsk(tree.doc, out, op.Block)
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
		if err := tree.needBlock(op.Block, false); err != nil {
			return nil, blockNotFound(tree, op, "block", op.Block, err)
		}
		valid, err := tree.validated("RetypeBlock")
		if err != nil {
			return nil, err
		}
		out, err := valid.RetypeBlock(op.Block, op.Type, pmdoc.LineFeedAttrs(attributes))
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

func refuseOptionMovedOutOfOpenAsk(before, after *pmdoc.SparseDocument, id string) error {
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

func openAskHolding(tree *pmdoc.SparseDocument, id string) *pmdoc.Node {
	owner := optionOwner(tree, id)
	if owner == nil {
		return nil
	}
	if state, _ := pmdoc.AskOf(owner).State(); state != "" && state != asks.StateOpen {
		return nil
	}
	return owner
}

func optionOwner(tree *pmdoc.SparseDocument, id string) *pmdoc.Node {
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

func pathToBlock(tree *pmdoc.SparseDocument, id string) []*pmdoc.Node {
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
	if id != "" {
		for index := range tree.Blocks() {
			if block, read := tree.Block(index); read && walk(block) {
				return path
			}
		}
	}
	return nil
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

func deleteOperation(tree *batchTree, op model.EditOp) (deleteTarget, *pmdoc.SparseDocument, error) {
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
	if err := tree.needBlock(blockID, false); err != nil {
		return deleteTarget{}, blockNotFound(tree, op, field, blockID, err)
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

func applyDelete(tree *batchTree, op model.EditOp, target deleteTarget) (*pmdoc.SparseDocument, error) {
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
	return out, refuseCodePipeInTableCell(valid.Document(), out, found, "find", "deleting find", op.Find, "")
}

func deleteHeldBlock(tree *batchTree, op model.EditOp, target deleteTarget) (*pmdoc.SparseDocument, error) {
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

func insertInto(tree *batchTree, op model.EditOp, blockID string, budget *pmdoc.WriteBudget, backs blockReadBacks, kept *pmdoc.WrittenReadBack) (*pmdoc.SparseDocument, error) {
	valid, err := tree.validated("InsertInto")
	if err != nil {
		return nil, invalidSchemaOp("markdown", err)
	}
	if err := tree.needBlock(blockID, false); err != nil {
		return nil, blockNotFound(tree, op, "into", blockID, err)
	}
	out, with, err := valid.InsertInto(blockID, func(parent string) (*pmdoc.Node, error) {
		fragment, err := tree.uploadedFragment(op.Markdown, false, parent, budget)
		return fragment, invalidMarkdownOp("markdown", err)
	})
	if errors.Is(err, pmdoc.ErrHoldsNoBlocks) {
		return nil, &ErrInvalidOp{Field: "into", Reason: err.Error() + `: into names a block that holds others, such as a decision or an ask, and the markdown closes it; write beside this one with after or before`}
	}
	if err != nil {
		return nil, invalidSchemaOp("markdown", blockNotFound(tree, op, "into", blockID, err))
	}
	if err := tree.repeatedBlockID(out, with); err != nil {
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

func replacementMarkdown(tree *pmdoc.SparseDocument, read func(int) error, r pmdoc.Range, find, with string, byMarker bool) (text string, level int, err error) {
	own, ok, err := tree.MarkerAt(r.From, read)
	if err != nil {
		return "", 0, err
	}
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
		if _, found, boxWidth := pmdoc.LeadingTaskCheckbox(text); found && tree.TaskItemAt(r.From) {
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

func tableIndex(tree pmdoc.ValidSparseDocument, blockID, axis string, raw json.RawMessage) (int, error) {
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

func invalidTableIndex(tree pmdoc.ValidSparseDocument, blockID, axis, supplied, problem string) error {
	return invalidTableIndexOp(tree.TableIndexErrorFor(blockID, axis, supplied, problem))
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
	if err := tree.located(r); err != nil {
		return pmdoc.Range{}, pmdoc.Spelling{}, false, err
	}
	at, contained := tree.doc.ContainingTextblock(r.From)
	if !contained || r.To > at.Content.To {
		return pmdoc.Range{}, pmdoc.Spelling{}, false, quoteSpansBlocks(tree, field, quote, r)
	}
	return r, spelled, byMarker, nil
}

func findEditQuote(tree *batchTree, op model.EditOp) (r pmdoc.Range, at pmdoc.TextblockAt, spelled pmdoc.Spelling, byMarker bool, err error) {
	r, spelled, byMarker, err = quoteInOneTextblock(tree, "find", op.Find, op.Occurrence)
	if err != nil {
		return pmdoc.Range{}, pmdoc.TextblockAt{}, pmdoc.Spelling{}, false, err
	}
	at, _ = tree.doc.ContainingTextblock(r.From)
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
	first, startsInCell := tableCellAt(tree.doc, r.From)
	last, endsInCell := tableCellAt(tree.doc, r.To)
	if startsInCell && endsInCell && first != last {
		refusal.Cells = []string{pmdoc.TextContent(first), pmdoc.TextContent(last)}
	}
	return refusal
}

func resolveEditQuote(tree *batchTree, field, quote string, occurrence *int) (r pmdoc.Range, spelled pmdoc.Spelling, byMarker bool, err error) {
	finder, err := tree.locator()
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
	node, nodeErr := tree.wholeNode()
	if nodeErr != nil {
		return err
	}
	var missing *pmdoc.ErrQuoteNotFound
	if errors.As(err, &missing) {
		if delimiter, unbalanced := pmdoc.UnbalancedInlineMark(quote); unbalanced {
			return &ErrInvalidOp{Field: field, Reason: fmt.Sprintf(
				"inline marks in %s must be balanced: %q opens a span the quote never closes, so it cannot match the text as rendered; quote the whole marked span or none of it; nearest blocks: %s",
				field, delimiter, pmdoc.QuoteBlocks(missing.Nearest),
			)}
		}
		if missing.Matches == 0 {
			if cells := tableRowQuoted(node, quote); len(cells) > 0 {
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

func tableCellAt(doc *pmdoc.SparseDocument, position int) (*pmdoc.Node, bool) {
	at, ok := doc.ContainingTextblock(position)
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
		position := tree.doc.Size()
		return pmdoc.Range{From: position, To: position}, nil
	}
	if title, ok := strings.CutPrefix(anchor, "heading:"); ok {
		if title == "" {
			return pmdoc.Range{}, invalidOp("heading")
		}
		locator, err := tree.locator()
		if err != nil {
			return pmdoc.Range{}, err
		}
		r, err := locator.Heading(title, occurrence)
		var ambiguous *pmdoc.ErrTargetAmbiguous
		if errors.As(err, &ambiguous) {
			return pmdoc.Range{}, &ErrAnchorAmbiguous{
				Kind: "heading anchor", Target: title, Candidates: ambiguous.Candidates,
			}
		}
		if err != nil {
			return r, err
		}
		return r, tree.located(r)
	}
	if blockID, ok := strings.CutPrefix(anchor, "block:"); ok {
		if blockID == "" {
			return pmdoc.Range{}, invalidOp("block")
		}
		r, err := tree.blockRange(blockID)
		if err != nil {
			return pmdoc.Range{}, blockNotFound(tree, op, field, blockID, err)
		}
		return r, nil
	}
	r, _, _, err := quoteInOneTextblock(tree, field, anchor, occurrence)
	return r, err
}

func refuseUnreadableReplacement(before pmdoc.ValidSparseDocument, after *pmdoc.SparseDocument, found matchBlocks, with string, backs blockReadBacks) error {
	_, unreadable, err := replacementBroke(before.Document(), after, found, backs.replaced(before.Document(), after, found).read)
	if err != nil || unreadable == nil {
		return err
	}
	return &ErrInvalidOp{Field: "with", Reason: unreadableReason(with, unreadable)}
}

func refuseReshapedReplacement(before pmdoc.ValidSparseDocument, after *pmdoc.SparseDocument, found matchBlocks, with string, backs blockReadBacks) error {
	_, reshaped, err := replacementBroke(before.Document(), after, found, backs.replaced(before.Document(), after, found).shape)
	if err != nil || reshaped == nil {
		return err
	}
	return &ErrInvalidOp{Field: "with", Reason: fmt.Sprintf(
		"with %q is text the document reads back as another block where it lands (%v); write it inside a line of text",
		with, reshaped,
	)}
}

func refuseCodePipeInTableCell(before, after *pmdoc.SparseDocument, found matchBlocks, field, opening, value, advice string) error {
	first, last, lastAfter := found.first, found.last, found.lastAfter(after.Blocks())
	var held map[string]int
	for index := first; index <= last; index++ {
		block, read := before.Block(index)
		if !read {
			return fmt.Errorf("%w: changed block %d was not read", pmdoc.ErrStandIn, index)
		}
		cells, err := pmdoc.TableCodePipes(block)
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
		block, read := after.Block(index)
		if !read {
			return fmt.Errorf("%w: changed block %d was not read", pmdoc.ErrStandIn, index)
		}
		cells, err := pmdoc.TableCodePipes(block)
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

func applyReplace(tree *batchTree, op model.EditOp, budget *pmdoc.WriteBudget, backs blockReadBacks, kept *pmdoc.WrittenReadBack) (*pmdoc.SparseDocument, error) {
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
			if with, err = tree.uploadedFragment(read.markdown, sparseOpensDocument(tree.doc, r.From), "", budget); err != nil {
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
		anchors, _ := tree.doc.MarksCovering(r)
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
	var next *pmdoc.SparseDocument
	if blocks {
		if next, err = blockReplacement(valid, at, r, with, op.With); err != nil {
			return nil, err
		}
	} else {
		next, err = valid.Splice(r, with)
		err = invalidSchemaOp("with", err)
		if err == nil && level != 0 {
			changed, checkErr := tree.next(next, nil).validated("SetHeadingLevel")
			if checkErr != nil {
				return nil, checkErr
			}
			next, err = changed.SetHeadingLevel(r.From, level)
		}
		if err != nil {
			return nil, err
		}
	}
	if tick != nil {
		changed, checkErr := tree.next(next, nil).validated("SetTaskChecked")
		if checkErr != nil {
			return nil, checkErr
		}
		if next, err = changed.SetTaskChecked(r.From, *tick); err != nil {
			return nil, err
		}
	}
	found, err := matchedBlocks(valid, r)
	if err != nil {
		return nil, err
	}
	if blocks {
		if backs != nil {
			if err := refuseRepeatedWrittenBlockID(tree, next, with); err != nil {
				return nil, err
			}
		}
		next = settleBlockReplacement(tree, valid, next, found, at, r, removed, with, op.With, kept)
	}
	if backs == nil {
		return next, nil
	}
	if code {
		return next, refuseCodeThatReshapesItsBlock(valid, next, found, at, "with", op.With, backs)
	}
	if err := refuseCodePipeInTableCell(valid.Document(), next, found, "with", "with", op.With, ""); err != nil {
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
	anchors, spans := tree.doc.MarksCovering(r)
	pmdoc.AddMarks(with, anchors)
	pmdoc.AddSpanMarks(with, tree.doc.WithoutWholeLinkWrittenAsItsText(pmdoc.WithoutQuotedMarkup(spans, spelled), r))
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
		inline, err := tree.parseInline(read.markdown, footnotes, budget)
		return inlineReplacement(read.markdown, edgesOf(at, r), inline, err)
	}
	with, err := tree.uploadedFragment(read.markdown, sparseOpensDocument(tree.doc, r.From), "", budget)
	if err == nil && isInlineDocument(with) {
		continueText(with.Children[0], read.edges, edgesOf(at, r))
	}
	return with, invalidMarkdownOp("with", err)
}

func readReplacementWith(tree *batchTree, at pmdoc.TextblockAt, r pmdoc.Range, op model.EditOp, byMarker bool) (replacementWith, error) {
	written := withoutDroppedEdgeSpace(op.Find, op.With, at, r)
	var fill func(int) error
	if tree.sparse != nil {
		fill = tree.sparse.fill
	}
	replacement, level, err := replacementMarkdown(tree.doc, fill, r, op.Find, written, byMarker)
	if err != nil {
		return replacementWith{}, err
	}
	read := replacementWith{level: level}
	if r.From == at.Content.From && tree.doc.TaskItemAt(r.From) {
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
	parsed, definitions, err := tree.parseFragment(replacement, sparseOpensDocument(tree.doc, r.From), "", pmdoc.NewWriteBudget())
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

func inlineReplacement(markdown string, edges textEdges, inline []*pmdoc.Node, err error) (*pmdoc.Node, error) {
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

func blockReplacement(valid pmdoc.ValidSparseDocument, at pmdoc.TextblockAt, r pmdoc.Range, fragment *pmdoc.Node, with string) (*pmdoc.SparseDocument, error) {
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

func refuseRepeatedWrittenBlockID(tree *batchTree, next *pmdoc.SparseDocument, fragment *pmdoc.Node) error {
	if err := tree.repeatedBlockID(next, fragment); err != nil {
		return &ErrInvalidOp{Field: "with", Reason: err.Error()}
	}
	return nil
}

func settleBlockReplacement(tree *batchTree, valid pmdoc.ValidSparseDocument, next *pmdoc.SparseDocument, found matchBlocks, at pmdoc.TextblockAt, r, removed pmdoc.Range, fragment *pmdoc.Node, with string, kept *pmdoc.WrittenReadBack) *pmdoc.SparseDocument {
	trimSplitEdges(splitHalves(valid.Document(), next, writtenBlockOrder(next), at, r, fragment), r, removed)
	next = tree.agreeWithReadBack(valid, next, found, with, kept)
	carryReplacedBlockIDs(next, tree.census(), at, r, fragment)
	return next
}

func splitHalves(before, next *pmdoc.SparseDocument, blocks []*pmdoc.Node, at pmdoc.TextblockAt, r pmdoc.Range, fragment *pmdoc.Node) []*pmdoc.Node {
	if held := at.Node.ID(); held != "" {
		return heldHalves(blocks, held, at, r, fragment)
	}
	half := func(position int) *pmdoc.Node {
		block, ok := next.ContainingTextblock(position)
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
		last := half(at.Content.To + next.Size() - before.Size())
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

func writtenBlockOrder(doc *pmdoc.SparseDocument) []*pmdoc.Node {
	var blocks []*pmdoc.Node
	doc.WalkRead(func(node *pmdoc.Node) bool {
		if node.Type == "text" || isInlineLeaf(node) {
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

func carryReplacedBlockIDs(next *pmdoc.SparseDocument, census pmdoc.BlockIDCensus, at pmdoc.TextblockAt, r pmdoc.Range, fragment *pmdoc.Node) {
	held := at.Node.ID()
	if held == "" {
		return
	}
	blocks := writtenBlockOrder(next)
	if halves := heldHalves(blocks, held, at, r, fragment); len(halves) > 0 {
		next.StampFreshBlockIDs(census, halves[1:]...)
		return
	}
	if at.Node.Type != "paragraph" || len(fragment.Children) == 0 || fragment.Children[0].Type != "paragraph" {
		return
	}
	if next.HoldsBlockID(census, held) {
		return
	}
	if written := readBlockWithID(next, fragment.Children[0].ID(), "paragraph"); written != nil {
		written.SetID(held)
	}
}

func stampWrittenBlockIDs(before, after *pmdoc.Node) {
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

func holdsWrittenBlocks(next *pmdoc.SparseDocument, holder, fragment *pmdoc.Node) bool {
	held := readBlockWithID(next, holder.ID(), holder.Type)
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

func readBlockWithID(tree *pmdoc.SparseDocument, id, nodeType string) *pmdoc.Node {
	for index := range tree.Blocks() {
		if block, read := tree.Block(index); read {
			if found := blockWithID(block, id, nodeType); found != nil {
				return found
			}
		}
	}
	return nil
}

func sparseOpensDocument(tree *pmdoc.SparseDocument, position int) bool {
	if position == 0 {
		return true
	}
	if position != 1 {
		return false
	}
	at, ok := tree.ContainingTextblock(position)
	return ok && len(at.Ancestors) == 1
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

func refuseCodeThatReshapesItsBlock(before pmdoc.ValidSparseDocument, after *pmdoc.SparseDocument, found matchBlocks, at pmdoc.TextblockAt, field, with string, backs blockReadBacks) error {
	_, reshaped, err := replacementBroke(before.Document(), after, found, backs.replaced(before.Document(), after, found).shape)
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
