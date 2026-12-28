package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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

func insertDoesNotFit(schema pmdoc.SchemaContext, boundary pmdoc.Boundary, fragment *pmdoc.Node, field, anchor string) error {
	holder := boundary.Holder
	rule, broken := schema.IntroducedContentBreak(holder, func() []*pmdoc.Node {
		return slices.Concat(holder.Children[:boundary.Index], fragment.Children, holder.Children[boundary.Index:])
	})
	if broken == "" {
		return nil
	}
	return &ErrInsertDoesNotFit{
		Op: "insert", Field: field, Anchor: anchor,
		RuleBreak:    schema.BreakOf(holder, rule, broken, holder.Children[:boundary.Index], fragment.Children, holder.Children[boundary.Index:]),
		OuterBlock:   schema.OuterOf(boundary),
		StandsInside: standsInside(schema, holder, fragment),
	}
}

func standsInside(schema pmdoc.SchemaContext, holder, fragment *pmdoc.Node) string {
	if holder == nil {
		return ""
	}
	for _, block := range fragment.Children {
		if schema.AdmitsAfterContent(holder.Type, block.Type) {
			return block.Type
		}
	}
	return ""
}

func landInsert(valid pmdoc.ValidSparseDocument, boundary pmdoc.Boundary, at pmdoc.Range, with *pmdoc.Node) (*pmdoc.SparseDocument, error) {
	if standsInside(valid.SchemaContext(), boundary.Holder, with) == "" {
		return valid.Splice(at, with)
	}
	return valid.InsertAt(boundary, with)
}

func writeInsert(tree *batchTree, valid pmdoc.ValidSparseDocument, boundary pmdoc.Boundary, at pmdoc.Range, with *pmdoc.Node, backs blockReadBacks) (*pmdoc.SparseDocument, error) {
	out, err := landInsert(valid, boundary, at, with)
	if err != nil {
		return nil, invalidSchemaOp("markdown", err)
	}
	if boundary.Holder != nil && boundary.Holder.Type == "list_item" {
		index, _, err := valid.BlockIndexes(at)
		if err != nil {
			return nil, err
		}
		found := matchBlocks{first: index, last: index, blocks: tree.doc.Blocks()}
		out = tree.agreeWithReadBack(valid, out, found, "")
	}
	if err := tree.repeatedBlockID(out, with); err != nil {
		return nil, &ErrInvalidOp{Field: "markdown", Reason: err.Error()}
	}
	if backs.blocks == nil {
		return out, nil
	}
	if err := tree.refuseMisreadWrite(out); err != nil {
		return nil, invalidSchemaOp("markdown", err)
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

func nodeTokenSchema(schema pmdoc.SchemaContext, node *pmdoc.Node) (string, error) {
	encoded, err := schema.EncodeTokenJSON(node, nil)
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

func encodedTokensSchema(schema pmdoc.SchemaContext, tree *pmdoc.Node) (document string, blocks map[string]string, err error) {
	var spans []pmdoc.TokenSpan
	encoded, err := schema.EncodeTokenJSON(tree, &spans)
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
	tokens := treeTokens{documentErr: err}
	tokens.blocks, tokens.blocksErr = walkedBlockTokens(tree.SchemaContext(), func(visit func(*pmdoc.Node) bool) {
		pmdoc.Walk(tree.Node(), visit)
	})
	return tokens
}

// walkedBlockTokens is the token of each block carrying an id that walk visits.
func walkedBlockTokens(schema pmdoc.SchemaContext, walk func(visit func(*pmdoc.Node) bool)) (map[string]string, error) {
	blocks := make(map[string]string)
	var err error
	walk(func(node *pmdoc.Node) bool {
		id := node.ID()
		if id == "" {
			return true
		}
		token, tokenErr := nodeTokenSchema(schema, node)
		if tokenErr != nil {
			err = tokenErr
			return false
		}
		blocks[id] = token
		return true
	})
	if err != nil {
		return nil, err
	}
	return blocks, nil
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

func checkEditPreconditionSchema(schema pmdoc.SchemaContext, tree *pmdoc.Node, precondition model.EditPrecondition) (string, error) {
	if err := validateEditPrecondition(precondition); err != nil {
		return "", err
	}
	if precondition.Document != "" {
		currentDocument, err := nodeTokenSchema(schema, tree)
		if err != nil {
			return "", err
		}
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

	currentDocument, current, err := encodedTokensSchema(schema, tree)
	if err != nil {
		return "", err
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

// checkPrecondition is checkEditPrecondition over a live document the edit has not read: the
// document's own token is the one the batch already streamed, and each block token a blocks
// precondition names is the span of that block alone (pmdoc.StreamBlockToken), so a precondition
// reads the blocks it names and no other. The refusals are checkEditPrecondition's own.
func (b *sparseBatch) checkPrecondition(document string, precondition model.EditPrecondition) (string, error) {
	if err := validateEditPrecondition(precondition); err != nil {
		return "", err
	}
	if precondition.Document != "" {
		if precondition.Document == document {
			return document, nil
		}
		current := document
		return "", &ErrPreconditionFailed{
			CurrentDocument: document,
			Mismatches: []model.EditPreconditionMismatch{{
				Scope: "document", Expected: precondition.Document, Current: &current,
			}},
		}
	}
	mismatches := make([]model.EditPreconditionMismatch, 0)
	for _, expected := range precondition.Blocks {
		token, found, err := b.schema.StreamBlockToken(b.txn, b.fragment, expected.ID)
		if err != nil {
			return "", documentSchemaError(err)
		}
		b.write.blockWork().streamedPass("block token")
		if !found {
			mismatches = append(mismatches, model.EditPreconditionMismatch{
				Scope: "block", BlockID: expected.ID, Expected: expected.Token,
			})
			continue
		}
		if expected.Token != token {
			current := token
			mismatches = append(mismatches, model.EditPreconditionMismatch{
				Scope: "block", BlockID: expected.ID, Expected: expected.Token, Current: &current,
			})
		}
	}
	if len(mismatches) == 0 {
		return document, nil
	}
	return "", &ErrPreconditionFailed{CurrentDocument: document, Mismatches: mismatches}
}

func requirePreconditionCoverage(tree *batchTree, ops []model.EditOp, precondition model.EditPrecondition, before string) (unguarded []model.EditBlockPrecondition, err error) {
	if precondition.Document != "" {
		return nil, nil
	}
	covered := make(map[string]struct{}, len(precondition.Blocks))
	for _, block := range precondition.Blocks {
		covered[block.ID] = struct{}{}
	}
	required, uncovered, rewritten := make(map[string]struct{}), make(map[string]struct{}), make(map[string]struct{})
	if _, err := runBatch(tree, ops, func(current *batchTree, op model.EditOp) error {
		names, removed, rewrites, err := operationPreconditionBlocks(current, op)
		if err != nil {
			return err
		}
		for _, id := range names {
			required[id] = struct{}{}
		}
		if len(removed) > 0 {
			valid, err := current.validated("UncoveredBlocks")
			if err != nil {
				return err
			}
			for _, block := range valid.UncoveredBlocks(removed, covered) {
				uncovered[block] = struct{}{}
			}
		}
		for _, id := range rewrites {
			rewritten[id] = struct{}{}
		}
		return nil
	}, before, blockReadBacks{}); err != nil {
		return nil, err
	}
	if missing := unnamedBlocks(required, covered); len(missing) > 0 {
		return nil, &ErrInvalidPrecondition{Reason: "blocks must include tokens for resolved blocks: " + strings.Join(missing, ", ")}
	}
	unremoved, unrewritten := unnamedBlocks(uncovered, covered), unnamedBlocks(rewritten, covered)
	if len(unremoved) == 0 && len(unrewritten) == 0 {
		return nil, nil
	}
	tokens, err := tree.blockTokens()
	if err != nil {
		return nil, err
	}
	if refused := readBlockTokens(unremoved, tokens.blocks); len(refused) > 0 {
		return nil, &ErrPreconditionFailed{CurrentDocument: before, Mismatches: []model.EditPreconditionMismatch{}, Unguarded: refused}
	}
	return readBlockTokens(unrewritten, tokens.blocks), nil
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
		if typed := rewrittenTypedBlock(tree, at, r, op, byMarker); typed != nil && typed.ID() != "" {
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

func rewrittenTypedBlock(tree *batchTree, at pmdoc.TextblockAt, r pmdoc.Range, op model.EditOp, byMarker bool) *pmdoc.Node {
	if at.Node.Type != "paragraph" || len(at.Ancestors) == 0 || !tree.schema.IsTypedBlock(at.Ancestors[0].Type) {
		return nil
	}
	with, err := readReplacementWith(tree, at, r, op, byMarker)
	if err != nil || !with.blocks {
		return nil
	}
	var rewritten *pmdoc.Node
	for _, ancestor := range at.Ancestors {
		if !tree.schema.IsTypedBlock(ancestor.Type) || !pmdoc.RewritesBlock(with.parsed.Children, ancestor) {
			break
		}
		rewritten = ancestor
	}
	return rewritten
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

func removedBlockError(blockID string, removal batchRemoval) error {
	reason := fmt.Sprintf(`block %q was removed by operation %d with delete {block:%q}`, blockID, removal.operation, removal.parent)
	if removal.cascaded {
		reason = fmt.Sprintf(`block %q was removed by operation %d as a cascade of delete {block:%q}`, blockID, removal.operation, removal.parent)
	}
	return &ErrInvalidOp{Field: "block", Reason: reason + "; remove it from the atomic batch"}
}

type editBatch struct {
	schema     pmdoc.SchemaContext
	tree       *pmdoc.SparseDocument
	beforeTree *pmdoc.SparseDocument
	before     string
	after      string
	unchanged  []int
	operations int
	written    []operationWrite
	sparse     *sparseBatch
	moveBlocks map[string]bool
	backs      blockReadBacks
	write      *liveWrite
}

// batchWrite keeps the stored-byte judgment beside the batch that wrote the bytes.
// The record-only comparison runs while the sparse transaction is open, so a refusal candidate
// can fill its unread blocks before speculation restores the live state. Refusal and logging
// stay after the growth check in applyLiveOperation, preserving the route's error precedence.
type batchWrite struct {
	ops       []model.EditOp
	batch     editBatch
	valid     pmdoc.ValidSparseDocument
	from, now *pmdoc.Layout
	stored    pmdoc.StoredVerdict
	cause     string
	prepared  bool
	// Current callers collect table-deletion checks in prevalidateLiveOperations,
	// so this embedded collector receives none.
	tableAnchorChecks
	dropped    map[string]struct{}
	dropAfter  *pmdoc.SparseDocument
	dropSchema pmdoc.SchemaContext
	by         dropper
	// precondition is the guard the edit was sent with, nil for an unconditional edit, which the
	// trials of a placement refusal are held to as the edit is (qualifyPlacementRetries).
	precondition *model.EditPrecondition
}

func (w *batchWrite) prepareStored(from, now *pmdoc.Layout) error {
	w.from, w.now = from, now
	w.stored, w.cause = now.StoredVerdictFromBlocks(from, w.batch.beforeTree, w.valid.Document())
	w.prepared = true
	if w.cause != "" && w.batch.sparse != nil {
		return w.batch.sparse.fillAll()
	}
	return nil
}

func (w *batchWrite) judgeStored(beforeValid bool, from, now *pmdoc.Layout, previous string, after *pmdoc.SparseDocument, markdown string) ([]pmdoc.StoredMisread, error) {
	var before *pmdoc.SparseDocument
	if beforeValid {
		before = w.batch.beforeTree
	}
	verdict, cause := w.stored, w.cause
	if !w.prepared || !beforeValid || w.from != from || w.now != now {
		verdict, cause = now.StoredVerdictFromBlocks(from, before, after)
	}
	if cause == "" {
		w.now = now.WithAdmittedStoredTaskIDs()
		return verdict.Excused, nil
	}
	if w.batch.sparse != nil {
		if err := w.batch.sparse.fillAll(); err != nil {
			return nil, err
		}
	}
	wholeBefore, err := before.Whole()
	if err != nil {
		return nil, err
	}
	wholeAfter, err := after.Whole()
	if err != nil {
		return nil, err
	}
	done := w.batch.write.wholeRenderAt("RefuseMisreadStored", cause)
	verdict, err = w.batch.schema.RefuseMisreadStoredCounting(wholeBefore, previous, wholeAfter, markdown, w.batch.write.wholeRenders())
	done()
	if err != nil {
		return nil, err
	}
	if verdict.Refusal != nil {
		return nil, w.batch.storedRefusal(w.ops, w.valid, verdict)
	}
	w.now = now.WithWholeStoredTaskIDs(markdown)
	return verdict.Excused, nil
}

// blockIDNamer is how the read-back names a top-level block the batch never read: the id the
// live document carries at that block's own index, read off the element's own attribute and
// never by reading the block. A batch that ran on a tree read whole names none: every block of
// such a tree carries its id.
func (b editBatch) blockIDNamer() blockIDNamer {
	if b.sparse == nil {
		return nil
	}
	return b.sparse.blockIDOfStandIn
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
	valid, err := b.schema.ValidateSparseDocument(b.tree, "EncodeTokenJSON")
	if err != nil {
		return EditOutcome{}, pmdoc.ValidSparseDocument{}, err
	}
	after := b.after
	if after == "" {
		whole, err := valid.Whole()
		if err == nil {
			after, err = validToken(whole)
		}
		if err != nil {
			return EditOutcome{}, pmdoc.ValidSparseDocument{}, err
		}
	}
	return EditOutcome{
		Applied:        applied,
		Changed:        after != b.before,
		Unchanged:      b.unchanged,
		Token:          after,
		AddedAskBlocks: addedAskBlocks(b.schema, b.beforeTree, b.tree),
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

func (b editBatch) readBack(write *liveWrite, written pmdoc.ValidSparseDocument) (string, error) {
	whole, err := written.Whole()
	if err != nil {
		return "", err
	}
	// The render reads the document the batch wrote, so a tree only the renderer refuses is the
	// document's own refusal (ErrDocOutsideSchema), which the route answers 409 DOC_SCHEMA, as
	// every other render of a document names it, and the render is counted on write as every
	// other whole render of a document is.
	write.countWholeRender()
	markdown, offsets, err := documentMarkdownValidWithOffsets(whole)
	if err != nil {
		return "", err
	}
	return b.readBackOf(written, markdown, offsets)
}

// readBackOf is readBack over a rendering of written its caller already holds: the markdown and
// offsets an agent edit's splice wrote (spliceWritten), which are the very bytes and offsets a
// whole render of written writes, so the edit reads its blocks back with no render of its own.
//
// It costs the batch its own blocks and no other: the blocks it wrote are the ones whose node the
// tree before the batch did not hold (wroteDocumentBlock), which no walk of an untouched block's
// body finds; moves and removals are computed over the two trees'
// block id lists, run only where those lists no longer hold the same ids in the same places
// (readBackMatch); and the range of each block it prints is filled by one pass over the
// rendering's offsets, with nothing held for the blocks it does not print.
func (b editBatch) readBackOf(written pmdoc.ValidSparseDocument, markdown string, offsets []pmdoc.BlockOffset) (string, error) {
	match := matchReadBackBlocks(b.beforeTree, written.Document(), b.blockIDNamer(), b.moveBlocks)
	// The blocks the read-back prints the markdown of, by their place in the document, and the
	// ranges those blocks hold in the new markdown.
	var printed []int
	spans := map[string]pmdoc.BlockOffset{}
	for index := range match.count() {
		block, prior, kept, nested := match.at(index)
		if (kept || nested) && !wroteDocumentBlock(prior, block.node) {
			continue
		}
		printed = append(printed, index)
		if _, named := spans[block.id]; !named {
			spans[block.id] = pmdoc.BlockOffset{From: -1}
		}
	}
	fillReadBackSpans(spans, offsets)
	entries := slices.Clone(match.first)
	at, previous := 0, ""
	for index := range match.count() {
		block, _, kept, nested := match.at(index)
		switch {
		case at < len(printed) && printed[at] == index:
			at++
			text := ""
			if span := spans[block.id]; span.From >= 0 {
				text = strings.TrimRight(markdown[span.From:span.To], "\n")
			}
			if strings.TrimSpace(text) != "" {
				entries = append(entries, readBackEntry{text: text})
				break
			}
			if kept || nested {
				entries = append(entries, block.named("emptied"))
				break
			}
			entries = append(entries, block.named("empty"))
		case nested || match.moved[block.id]:
			if previous == "" {
				entries = append(entries, block.named("moved to the start of the document"))
				break
			}
			entries = append(entries, block.named("moved after "+previous))
		}
		entries = append(entries, match.removed[block.id]...)
		entries = append(entries, match.within[block.id]...)
		previous = block.id
	}
	return boundedReadBack(entries), nil
}

// readBackMatch is how a read-back matches the document's own blocks on either side of the batch.
// Where the two trees hold the same block ids in the same places, no block of the document moved
// and none was removed - an insert, a delete and a move each leave that list otherwise - so each
// block is matched with the one standing where it stands, neither id list is built and the rule
// over them does not run. Where they do not, the id and the type of every top-level block on
// either side are read without any block body (documentBlockNodes), then compared through
// goneDocumentBlocks and movedDocumentBlocks.
type readBackMatch struct {
	// inPlace says the two trees hold the same ids in the same places, where the blocks are read
	// off written and before child by child.
	inPlace bool
	written *pmdoc.SparseDocument
	before  *pmdoc.SparseDocument
	// after is the written tree's own blocks and held the node the tree before the batch held
	// under each id, both nil where the ids stand alike.
	after []documentBlock
	held  map[string]*pmdoc.Node
	// moved, first and removed describe the two id lists: which blocks moved, the lines naming
	// the blocks gone from the document's own level that stood before any block the write kept,
	// and those naming the ones behind each kept block (goneDocumentBlocks). All three are empty
	// where the ids stand alike.
	moved   map[string]bool
	first   []readBackEntry
	removed map[string][]readBackEntry
	// nested is the block holding each of the written tree's own blocks that the tree before the
	// batch held below its root rather than among its own (nestedBlockParents), nil where the
	// ids stand alike.
	nested map[string]*pmdoc.Node
	// within is the lines naming each block a move took from one block below the root into
	// another, by the written tree's own block it now stands in (movesBelowTheRoot): such a move
	// leaves the ids of the document's own blocks as they stood.
	within map[string][]readBackEntry
	// name gives a top-level block carrying no id of its own the id the live document holds
	// there, which is a block of a sparse document the edit did not read (blockIDNamer).
	name blockIDNamer
}

// matchReadBackBlocks matches the document's own blocks on either side of the batch
// (readBackMatch). name gives a block of a sparse document the edit did not read the block id the
// live document carries there, so a move is named after the block it stands behind whether or not
// the edit read that block. moveBlocks is every block a move operation of the batch names
// (editBatch.moveBlocks).
func matchReadBackBlocks(before, written *pmdoc.SparseDocument, name blockIDNamer, moveBlocks map[string]bool) readBackMatch {
	within := movesBelowTheRoot(before, written, moveBlocks)
	if blockIDsStandAlike(before, written, name) {
		return readBackMatch{inPlace: true, written: written, before: before, within: within, name: name}
	}
	match := readBackMatch{after: documentBlockNodes(written, name), within: within, name: name}
	was := documentBlockNodes(before, name)
	match.held = make(map[string]*pmdoc.Node, len(was))
	for _, block := range was {
		match.held[block.id] = block.node
	}
	standing := make(map[string]struct{}, len(match.after))
	// A block a move took out of another block onto the document's own level is still the
	// document's: it is named as moved, where a listing of the root's children alone would print
	// it as new. Only the blocks of the written tree's own that the earlier tree's own did not
	// hold are looked up among the earlier tree's nested blocks, which a batch that puts no block
	// there does not read.
	var arrived map[string]struct{}
	for _, block := range match.after {
		standing[block.id] = struct{}{}
		if _, kept := match.held[block.id]; !kept {
			if arrived == nil {
				arrived = map[string]struct{}{}
			}
			arrived[block.id] = struct{}{}
		}
	}
	match.nested = nestedBlockParents(before, arrived)
	match.first, match.removed = goneDocumentBlocks(was, standing, written)
	match.moved = movedDocumentBlocks(was, match.after, moveBlocks)
	return match
}

// count is how many of the document's own blocks the written tree holds.
func (m readBackMatch) count() int {
	if m.inPlace {
		return m.written.Blocks()
	}
	return len(m.after)
}

// at is the index-th of the written tree's own blocks and the node that block is compared with:
// the one the tree before the batch held under its id among its own blocks (kept), or, for a
// block a move took out of another block (nested), the last child carrying its id of the block
// that held it there (lastChildWithID), which is nil where that block holds none. A block the
// edit did not read is no node on either side: a sparse document's trees share it, so no
// operation wrote it.
func (m readBackMatch) at(index int) (block documentBlock, prior *pmdoc.Node, kept, nested bool) {
	if m.inPlace {
		node, _ := m.written.Block(index)
		prior, _ = m.before.Block(index)
		return documentBlock{id: namedBlockID(m.written, index, m.name), node: node}, prior, true, false
	}
	block = m.after[index]
	if prior, kept = m.held[block.id]; kept {
		return block, prior, true, false
	}
	parent, nested := m.nested[block.id]
	if !nested {
		return block, nil, false, false
	}
	return block, lastChildWithID(parent, block.id), false, true
}

// blockIDsStandAlike reports whether before and written, the document on either side of the
// batch, hold the same block ids in the same places: as many children, each carrying an id, and
// those ids in one order. An insert, a delete and a move each leave that list otherwise, so with
// the ids alike no block of the document moved and none was removed.
//
// Two top-level blocks of one tree can carry one id. With the ids alike the two sides are then
// matched where they stand, so each block is read against the block the tree before the batch
// held in its place, rather than against the last holder of the id a map keyed by id would keep:
// a block no operation touched is the very node that tree held there, and the read-back names it
// as untouched rather than printing it because another block shares its id.
func blockIDsStandAlike(before, written *pmdoc.SparseDocument, name blockIDNamer) bool {
	if before == nil || written == nil || before.Blocks() != written.Blocks() {
		return false
	}
	for index := range written.Blocks() {
		id := namedBlockID(written, index, name)
		was := namedBlockID(before, index, name)
		if id == "" || id != was {
			return false
		}
	}
	return true
}

// wroteDocumentBlock reports whether the batch wrote block, one of the written tree's own, which
// the tree before the batch held as prior. An operation copies the path to its change and shares
// every other block, so a block whose node that tree held is one no
// operation touched, and the bodies compared are those of the blocks an operation did touch - for
// the batch that writes a block and puts back what it held, which wrote nothing to read back.
func wroteDocumentBlock(prior, block *pmdoc.Node) bool {
	return prior != block && !block.Equal(prior)
}

// fillReadBackSpans fills the range in the new markdown of each block id named in spans with none
// yet (From below zero): the first offset of the rendering carrying that id, the range a map of
// every offset would answer for it. The read-back names there the blocks it prints alone, so a
// document of ten thousand blocks costs it the ranges of the batch's own. A block the rendering
// records no offset for keeps its range below zero and reads back as a block with nothing in it,
// as it does where such a map answers it the empty range.
func fillReadBackSpans(spans map[string]pmdoc.BlockOffset, offsets []pmdoc.BlockOffset) {
	left := len(spans)
	if left == 0 {
		return
	}
	for _, offset := range offsets {
		if span, named := spans[offset.ID]; !named || span.From >= 0 {
			continue
		}
		spans[offset.ID] = offset
		if left--; left == 0 {
			return
		}
	}
}

// nestedBlockParents is the block holding each block of wanted that tree holds below its own
// blocks, by id.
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

// named is the read-back's line naming the block as one the batch did with what did says: its
// id and its type, which a block the edit did not read has none of to show.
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

// blockIDNamer answers the block id of the top-level block at index of a sparse document that
// carries none of its own, such as one the edit never read (sparseBatch.blockIDOfStandIn). It is
// nil for a tree read whole, where every block carries its own id.
type blockIDNamer func(doc *pmdoc.SparseDocument, index int) string

// namedBlockID is the id the top-level block at index of doc carries, or the one name gives it
// where it carries none.
func namedBlockID(doc *pmdoc.SparseDocument, index int, name blockIDNamer) string {
	if block, read := doc.Block(index); read {
		if id := block.ID(); id != "" {
			return id
		}
	}
	if name == nil {
		return ""
	}
	return name(doc, index)
}

func documentBlockNodes(tree *pmdoc.SparseDocument, name blockIDNamer) []documentBlock {
	if tree == nil {
		return nil
	}
	blocks := make([]documentBlock, 0, tree.Blocks())
	for index := range tree.Blocks() {
		if id := namedBlockID(tree, index, name); id != "" {
			node, _ := tree.Block(index)
			blocks = append(blocks, documentBlock{id: id, node: node})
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
	schema pmdoc.SchemaContext
	doc    *pmdoc.SparseDocument
	valid  pmdoc.ValidSparseDocument
	err    error
	done   bool
	quotes *pmdoc.QuoteFinder
	sparse *sparseBatch
	wrote  map[string]struct{}
	write  *liveWrite
}

func batchTreeForSchema(schema pmdoc.SchemaContext, node *pmdoc.Node) *batchTree {
	return &batchTree{schema: schema, doc: pmdoc.WholeDocument(node)}
}

func (t *batchTree) uploaded(parsed *pmdoc.Node, err error) (*pmdoc.Node, error) {
	return uploadedInput(t.schema, parsed, err)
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
	return &batchTree{schema: t.schema, doc: doc, sparse: t.sparse, wrote: wrote, write: t.write}
}

func sparseBatchTree(sparse *sparseBatch) *batchTree {
	return &batchTree{schema: sparse.schema, doc: sparse.doc, sparse: sparse, write: sparse.write}
}

func (t *batchTree) readBacks() blockReadBacks {
	backs := newBlockReadBacks(t.schema)
	backs.work = t.write.blockWork()
	return backs
}

func (t *batchTree) validated(operation string) (pmdoc.ValidSparseDocument, error) {
	if !t.done {
		t.done = true
		if t.sparse != nil && t.sparse.layout != nil {
			t.valid, t.err = t.sparse.layout.ValidateSparseDocument(t.doc, operation)
		} else {
			t.valid, t.err = t.schema.ValidateSparseDocument(t.doc, operation)
		}
	}
	return t.valid, t.err
}

// wholeValid is the tree validated as a whole document: every block of an agent edit's sparse
// document read first, for a reader that needs the whole of it.
func (t *batchTree) wholeValid(operation string) (pmdoc.ValidDocument, error) {
	if t.sparse != nil {
		if _, err := t.doc.Whole(); err != nil {
			if err := t.sparse.fillAll(); err != nil {
				return pmdoc.ValidDocument{}, err
			}
			t.done, t.valid, t.err = false, pmdoc.ValidSparseDocument{}, nil
		}
	}
	valid, err := t.validated(operation)
	if err != nil {
		return pmdoc.ValidDocument{}, err
	}
	return valid.Whole()
}

func (t *batchTree) finder() (*pmdoc.QuoteFinder, error) {
	if t.quotes == nil {
		valid, err := t.wholeValid("FindQuote")
		if err != nil {
			return nil, err
		}
		t.quotes = valid.EditQuoteFinder()
	}
	return t.quotes, nil
}

// locator finds an operation's targets over the tree: for an agent edit's batch the substituted
// finder over the sparse document, which streams the live document and reads no block, and for
// every other tree the quote finder and heading search over the tree itself.
func (t *batchTree) locator() (editLocator, error) {
	if t.sparse != nil {
		return t.sparse.locator(t.doc), nil
	}
	quotes, err := t.finder()
	if err != nil {
		return nil, err
	}
	valid, err := t.wholeValid("FindHeading")
	if err != nil {
		return nil, err
	}
	return wholeLocator{valid: valid, quotes: quotes}, nil
}

// located reads the blocks r spans into the tree, so the operation that located r finds them
// read. It does nothing for a tree read whole.
func (t *batchTree) located(r pmdoc.Range) error {
	if t.sparse == nil {
		return nil
	}
	return t.sparse.fillRange(t.doc, r)
}

// readWritten reads every block the operation's result marks changed or inserted that the batch
// has not read: a move leaves an untouched block standing where the change reads it as a
// deletion and an insertion, and only a block the edit read can be written back.
func (t *batchTree) readWritten(next *pmdoc.SparseDocument) error {
	if t.sparse == nil {
		return nil
	}
	return t.sparse.fillWritten(next)
}

// needBlock reads the block holding blockID into the tree, by the caller's own holder rule
// (first in document order, or with last the last in pre-order), so the pmdoc call about to name
// that id finds it read. It answers pmdoc.ErrTargetNotFound where no block carries the id, which
// is the refusal that call would give, and nothing for a tree read whole.
func (t *batchTree) needBlock(blockID string, last bool) error {
	if t.sparse == nil {
		return nil
	}
	return t.sparse.fillBlock(t.doc, blockID, last)
}

// sameMoveContent compares a move's reordered blocks without treating an unread
// stand-in as different content. A move preserves the root's attributes and marks.
// Only differing pairs need their content, and the first unequal pair ends the read.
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

// tableIndexOf is the row or column index op names on the block blockID, with that block read
// into the tree first: the table's own index, as tableIndex reads it.
func (t *batchTree) tableIndexOf(blockID, axis string, raw json.RawMessage) (int, error) {
	if err := t.needBlock(blockID, false); err != nil {
		return 0, err
	}
	return tableIndex(t.schema, t.doc, blockID, axis, raw)
}

// blockRange is the range of the block blockID names, with that block read into the tree first.
// It answers the refusal pmdoc.ValidDocument.BlockRange gives for an id no block carries.
func (t *batchTree) blockRange(blockID string) (pmdoc.Range, error) {
	valid, err := t.validated("BlockRange")
	if err != nil {
		return pmdoc.Range{}, err
	}
	if err := t.needBlock(blockID, false); err != nil {
		return pmdoc.Range{}, err
	}
	return valid.BlockRange(blockID)
}

// retypeBlock is pmdoc.RetypeBlock over the tree, with the block blockID names read into it
// first. An agent edit's sparse tree retypes through its validated document, whose layout supplies
// the staged elements of the blocks the edit did not read.
func (t *batchTree) retypeBlock(blockID, blockType string, attributes map[string]any) (*pmdoc.SparseDocument, error) {
	if err := t.needBlock(blockID, false); err != nil {
		return nil, err
	}
	if t.sparse == nil {
		whole, err := t.doc.Whole()
		if err != nil {
			return nil, err
		}
		out, err := t.schema.RetypeBlock(whole, blockID, blockType, attributes)
		return pmdoc.WholeDocument(out), err
	}
	valid, err := t.validated("RetypeBlock")
	if err != nil {
		return nil, err
	}
	return valid.RetypeBlock(blockID, blockType, attributes)
}

// moveBlock is valid.MoveBlock over the tree. Over an agent edit's sparse document a move agrees
// the lists it touched with how they read back from the blocks it touched where the layout
// decides it; where it does not, every block is read and the whole read-back agrees them,
// counted with its cause.
func (t *batchTree) moveBlock(valid pmdoc.ValidSparseDocument, blockID string, target pmdoc.Range, after bool) (*pmdoc.SparseDocument, error) {
	if t.sparse == nil {
		return valid.MoveBlock(blockID, target, after, nil)
	}
	done := t.write.wholeRenderAt("MoveBlock", wholeCauseBlocksUndecided)
	defer done()
	out, err := valid.MoveBlock(blockID, target, after, t.write.wholeRenders())
	if !errors.Is(err, pmdoc.ErrStandIn) {
		return out, err
	}
	if err := t.sparse.fillAll(); err != nil {
		return nil, err
	}
	t.write.countWholeRead("MoveBlock")
	t.done = false
	if valid, err = t.validated("MoveBlock"); err != nil {
		return nil, err
	}
	return valid.MoveBlock(blockID, target, after, t.write.wholeRenders())
}

// empty reports whether the tree is the empty document, reading its only block first where the
// edit has not read it.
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

// wholeNode is the tree with every block of it read: the tree itself where it was read whole,
// and an agent edit's sparse document with the blocks it has not read filled. A refusal's words
// name what the document holds, which no sparse document can answer for a block no operation
// reached, so the refusal paths take the tree from here.
func (t *batchTree) wholeNode() (*pmdoc.Node, error) {
	if t.sparse != nil {
		if err := t.sparse.fillAll(); err != nil {
			return nil, err
		}
	}
	return t.doc.Whole()
}

// blockTokens is the token of each block of the tree carrying an id: the spans of the whole
// document's token where the tree holds every block, and each block's own token over the blocks
// an agent edit read otherwise, which are the blocks a precondition can name.
func (t *batchTree) blockTokens() (treeTokens, error) {
	valid, err := t.validated("EncodeTokenJSON")
	if err != nil {
		return treeTokens{}, err
	}
	var tokens treeTokens
	if whole, err := valid.Whole(); err == nil {
		tokens = documentTokens(whole)
	} else {
		tokens.blocks, tokens.blocksErr = walkedBlockTokens(valid.SchemaContext(), t.doc.WalkRead)
	}
	return tokens, tokens.blocksErr
}

// parseFragment reads an operation's markdown against the elements the current document holds,
// including staged elements in untouched blocks. The sparse layout records those elements, so
// the parser need not read their blocks. Without a layout the whole tree supplies that context.
func (t *batchTree) parseFragment(markdown string, opensDocument bool, parent string, budget *pmdoc.WriteBudget) (*pmdoc.Node, error) {
	if t.sparse != nil && t.sparse.layout != nil {
		return t.sparse.layout.ParseSparseFragment(markdown, opensDocument, parent, budget, t.doc)
	}
	live, err := t.wholeNode()
	if err != nil {
		return nil, err
	}
	if parent != "" {
		return t.schema.ParseFragmentInto(markdown, parent, budget, live)
	}
	return t.schema.ParseFragmentHolding(markdown, opensDocument, budget, live)
}

// repeatedBlockID is the refusal of an operation that would leave one block id on two blocks:
// over a whole tree pmdoc's own walk, and over an agent edit's sparse document the same verdict
// taken with the live document's census for the blocks the batch did not read
// (pmdoc.RepeatedBlockIDSparse). next is the tree the operation left and named what it wrote.
func (t *batchTree) repeatedBlockID(next *pmdoc.SparseDocument, named *pmdoc.Node) error {
	if t.sparse != nil {
		return pmdoc.RepeatedBlockIDSparse(t.doc, next, named, t.sparse.census)
	}
	live, err := t.doc.Whole()
	if err != nil {
		return err
	}
	written, err := next.Whole()
	if err != nil {
		return err
	}
	return pmdoc.RepeatedBlockID(live, written, named)
}

// refuseMisreadWrite is the refusal of a write the document would read back as another document:
// over a whole tree pmdoc's own render and parse of both, and over an agent edit's sparse
// document the layout's per-block read-back of the blocks the operation changed
// (pmdoc.Layout.RefuseMisreadWrite). A batch whose write holds no layout has nothing to take the
// per-block verdict over, so it fills the sparse document and takes the whole verdict.
func (t *batchTree) refuseMisreadWrite(next *pmdoc.SparseDocument) error {
	if t.sparse != nil {
		// The layout describes the document the batch started from, and the runs are the change
		// from that document to this operation's result, so the blocks it reads are the blocks
		// the batch touched. Where they say the write reads back as written, that is the whole
		// check's own nil (pmdoc.Layout.RefuseMisreadWrite).
		runs, _ := t.sparse.runs(next)
		if t.sparse.layout.WriteReadsBackFromBlocks(t.sparse.doc, next, runs) {
			return nil
		}
		// The blocks do not decide it - a change that gives the document another first block, a
		// padding budget they cannot sum, a layout that does not read the change - so the whole
		// check runs, which needs every block of both trees.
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
	after, err := next.Whole()
	if err != nil {
		return err
	}
	return t.schema.RefuseMisreadWriteCounting(before, after, t.write.wholeRenders())
}

// wholeCauseBlocksUndecided marks the whole renders a read-back check makes where the blocks
// cannot decide it: a change that gives the document another first block, a padding budget the
// blocks cannot sum, a layout that does not read the change. The check then reads both whole
// documents (pmdoc.Layout.RefuseMisreadWrite, pmdoc.Layout.AgreeWithReadBack).
const wholeCauseBlocksUndecided = "the blocks do not decide the read-back"

// agreeWithReadBack settles what a block replacement wrote to what its markdown reads back as,
// over the blocks first to last it has already restricted its changes to: for an agent edit's
// batch the layout's per-block answer (pmdoc.Layout.AgreeWithReadBackFromBlocks) with the
// staleSpreads input from the tree immediately before this replacement, and
// the whole read-back where the blocks do not decide it, which reads the blocks the batch has
// not read. A fill that fails leaves the tree as it stands, which is the answer the whole
// read-back gives when it fails.
func (t *batchTree) agreeWithReadBack(before pmdoc.ValidSparseDocument, after *pmdoc.SparseDocument, found matchBlocks, with string) *pmdoc.SparseDocument {
	if t.sparse != nil {
		out, decided := t.sparse.layout.AgreeWithReadBackFromBlocks(before.Document(), after, found.first, found.lastAfter(after.Blocks()), with != "")
		if decided {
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
	return pmdoc.WholeDocument(settleAccepted(wholeBefore, wholeAfter, found, with, t.write.wholeRenders()))
}

func applyBatch(start *batchTree, ops []model.EditOp, validate operationValidator, before string) (editBatch, error) {
	batch, err := runBatch(start, ops, validate, before, start.readBacks())
	if err == nil {
		return batch, nil
	}
	var refusal *ErrInsertDoesNotFit
	if errors.As(err, &refusal) && refusal.operation != nil {
		refusal.tryPlacementRetries(start, ops, *refusal.operation, before)
	}
	return batch, err
}

type placementRetry struct {
	ops   []model.EditOp
	batch editBatch
	valid pmdoc.ValidDocument
}

func (e *ErrInsertDoesNotFit) tryPlacementRetries(start *batchTree, ops []model.EditOp, index int, before string) {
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
		retryStart := &batchTree{schema: start.schema, doc: start.doc}
		retryStart.write = start.write
		batch, err := runBatch(retryStart, retry, nil, before, retryStart.readBacks())
		if err != nil {
			return nil, err
		}
		if batch, err = settleBatchTree(batch); err != nil {
			return nil, err
		}
		whole, err := batch.tree.Whole()
		if err != nil {
			return nil, err
		}
		valid, err := batch.schema.ValidateDocument(whole, "EncodeTokenJSON")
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
	batch.tree = batch.schema.SettleDerived(batch.beforeTree, batch.tree, batch.backs.of)
	if batch.sparse != nil {
		if _, err := pmdoc.EnsureBlockIDsSparse(batch.tree, batch.sparse.census); err != nil {
			return editBatch{}, err
		}
	} else {
		whole, err := batch.tree.Whole()
		if err != nil {
			return editBatch{}, err
		}
		pmdoc.EnsureBlockIDs(whole)
	}
	if err := validateEditedAskBlocks(batch.schema, batch.beforeTree, batch.tree); err != nil {
		return editBatch{}, &ErrInvalidAskBlock{Reason: err}
	}
	return batch, nil
}

func runBatch(start *batchTree, ops []model.EditOp, validate operationValidator, before string, backs blockReadBacks) (editBatch, error) {
	tree := start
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
	if tellOperationsApart && tree.sparse == nil {
		blockText = tree.doc.BlockText()
	}
	for index, op := range ops {
		op = withLineFeeds(op)
		if removal, alreadyRemoved := removed[op.Block]; op.Block != "" && alreadyRemoved {
			return editBatch{}, stampOperation(index, removedBlockError(op.Block, removal))
		}
		if validate != nil {
			if err := validate(tree, op); err != nil {
				return editBatch{}, stampOperation(index, err)
			}
		}
		var deleted deleteTarget
		var next *pmdoc.SparseDocument
		var err error
		if op.Op == "delete" {
			deleted, next, err = deleteOperation(tree, op)
		} else {
			next, err = applyOperation(tree, op, budget, backs)
		}
		if err != nil {
			return editBatch{}, stampOperation(index, err)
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
			// A sparse lookup may have filled an existing block while resolving this
			// operation. Include those newly read ids in the input, or a later delete
			// mistakes the original container for an inserted block and drops its inserts.
			if tree.sparse != nil {
				blockText = tree.doc.BlockText()
			}
			prior := blockText
			written[index].ids, blockText = pmdoc.BlocksGainingText(blockText, next)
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
		if op.Op == "delete" && op.Block != "" {
			for blockID := range deleted.held {
				removed[blockID] = batchRemoval{
					operation: index,
					parent:    op.Block,
					cascaded:  blockID != op.Block,
				}
			}
		}
		if err := tree.readWritten(next); err != nil {
			return editBatch{}, stampOperation(index, err)
		}
		tree = tree.next(next, wrote)
	}
	moveBlocks := map[string]bool{}
	for _, op := range ops {
		if op.Op == "move" && op.Block != "" {
			moveBlocks[op.Block] = true
		}
	}
	return editBatch{
		schema:     start.schema,
		tree:       tree.doc,
		beforeTree: beforeTree,
		before:     before,
		unchanged:  unchanged,
		operations: len(ops),
		written:    written,
		sparse:     start.sparse,
		moveBlocks: moveBlocks,
		backs:      backs,
		write:      start.write,
	}, nil
}

func hasTableAnchorMutation(ops []model.EditOp) bool {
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

type tableAnchorRead struct {
	operation int
	snapshot  tableAnchorSnapshot
	marks     []pmdoc.MarkRef
}

// tableAnchorChecks is the table anchor reads a batch collects as it reaches each table deletion
// (collectTableAnchor), each beside the index of the operation that made it, for the database
// checks that run once speculation restored the document.
type tableAnchorChecks struct {
	tableChecks    []tableAnchorRead
	tableOperation int
}

func (c *tableAnchorChecks) collectTableAnchor(tree *batchTree, op model.EditOp) error {
	operation := c.tableOperation
	c.tableOperation++
	snapshot, marks, table, err := tableAnchorCheck(tree, op)
	if err == nil && table {
		c.tableChecks = append(c.tableChecks, tableAnchorRead{operation: operation, snapshot: snapshot, marks: marks})
	}
	return err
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

func (s *Service) prevalidateOperations(ctx context.Context, artifactID string, tree *pmdoc.Node, ops []model.EditOp, schema pmdoc.SchemaContext) ([]tableAnchorSnapshot, error) {
	start := batchTreeForSchema(schema, tree)
	start.write = joinedLiveWrite(ctx, artifactID)
	return s.prevalidateTableOperations(ctx, artifactID, start, ops, "")
}

// prevalidateTableOperations runs ops in order over start, refusing each table deletion whose
// anchors a live ask or comment still holds, and answers the mark snapshots the write's own
// transaction re-derives before it writes (verifyTableAnchors).
func (s *Service) prevalidateTableOperations(ctx context.Context, artifactID string, start *batchTree, ops []model.EditOp, before string) ([]tableAnchorSnapshot, error) {
	checks := &tableAnchorChecks{}
	_, batchErr := applyBatch(start, ops, checks.collectTableAnchor, before)
	return s.checkTableAnchorReads(ctx, artifactID, checks.tableChecks, batchErr)
}

// checkTableAnchorReads keeps each database refusal before errors from later operations.
// Its callers have let go of the Yjs lock before running it.
func (s *Service) checkTableAnchorReads(ctx context.Context, artifactID string, checks []tableAnchorRead, batchErr error) ([]tableAnchorSnapshot, error) {
	snapshots := make([]tableAnchorSnapshot, 0, len(checks))
	for _, check := range checks {
		snapshot, marks := check.snapshot, check.marks
		if err := s.rejectLiveTableAnchors(ctx, artifactID, snapshot.axis, snapshot.index, marks); err != nil {
			return nil, stampOperation(check.operation, err)
		}
		if err := s.rejectUnindexedTableMarks(ctx, artifactID, snapshot.axis, snapshot.index, marks); err != nil {
			return nil, stampOperation(check.operation, err)
		}
		snapshots = append(snapshots, snapshot)
	}
	return snapshots, batchErr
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
		index, err = tableIndex(tree.schema, tree.doc, op.Block, "row", op.Index)
		if err == nil {
			marks, err = tableRowMarks(tree, op.Block, index)
		}
		axis = "row"
	case "delete_column":
		if op.Block == "" {
			return nil
		}
		index, err = tableIndex(tree.schema, tree.doc, op.Block, "column", op.Index)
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

var tableAnchorRecordsQuery = `
		select anchor->>'mark_id' from asks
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

func verifyTableAnchors(start *batchTree, ops []model.EditOp, snapshots []tableAnchorSnapshot, before string) error {
	index := 0
	_, err := runBatch(start, ops, func(current *batchTree, op model.EditOp) error {
		snapshot, _, table, err := tableAnchorCheck(current, op)
		if err != nil || !table {
			return err
		}
		if index >= len(snapshots) || snapshots[index].signature != snapshot.signature {
			return &ErrInvalidOp{Field: "index", Reason: "table anchors changed during validation; retry"}
		}
		index++
		return nil
	}, before, start.readBacks())
	if err != nil {
		return err
	}
	if index != len(snapshots) {
		return &ErrInvalidOp{Field: "index", Reason: "table anchors changed during validation; retry"}
	}
	return nil
}

var activeTableAnchorsQuery = `
		select 'ask', id::text, anchor->>'mark_id'
		from asks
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
	op.With = pmdoc.LineFeeds(op.With)
	op.Markdown = pmdoc.LineFeeds(op.Markdown)
	op.Attributes = pmdoc.LineFeedAttrs(op.Attributes)
	return op
}

func applyOperation(tree *batchTree, op model.EditOp, budget *pmdoc.WriteBudget, backs blockReadBacks) (*pmdoc.SparseDocument, error) {
	into, inside, err := intoBlock(op)
	if err != nil {
		return nil, err
	}
	switch op.Op {
	case "replace":
		return applyReplace(tree, op, budget, backs)
	case "insert":
		if op.Markdown == "" {
			return nil, invalidOp("markdown")
		}
		if inside {
			return insertInto(tree, op, into, budget, backs)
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
		if out, inserted, err := valid.InsertTableRows(target, op.Markdown, after, budget); err != nil || inserted {
			if err == nil && backs.blocks != nil {
				err = tree.refuseMisreadWrite(out)
			}
			if err != nil {
				return nil, invalidSchemaOp("markdown", err)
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
		if boundary.Holder != nil && tree.schema.IsTypedBlock(boundary.Holder.Type) {
			with, err = tree.uploaded(tree.parseFragment(op.Markdown, false, boundary.Holder.Type, budget))
		} else {
			with, err = tree.uploaded(tree.parseFragment(op.Markdown, opensDocument(tree.doc, at.From), "", budget))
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
		if err := insertDoesNotFit(tree.schema, boundary, with, anchorField(after), anchor); err != nil {
			return nil, err
		}
		return writeInsert(tree, valid, boundary, at, with, backs)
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
				out, err = tree.moveBlock(valid, op.Block, target, after)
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
		return out, refuseOptionMovedOutOfOpenAsk(tree.schema, tree.doc, out, op.Block)
	case "retype":
		if op.Block == "" {
			return nil, invalidOp("block")
		}
		if op.Type == "" {
			return nil, invalidOp("type")
		}
		out, err := tree.retypeBlock(op.Block, op.Type, op.Attributes)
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

func refuseOptionMovedOutOfOpenAsk(schema pmdoc.SchemaContext, before, after *pmdoc.SparseDocument, id string) error {
	ask := openAskHolding(schema, before, id)
	if ask == nil {
		return nil
	}
	askID := ask.ID()
	if owner := optionOwner(schema, after, id); owner != nil && owner.ID() == askID && owner.Type == ask.Type && keepsDirectOptions(ask, owner) {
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

func openAskHolding(schema pmdoc.SchemaContext, tree *pmdoc.SparseDocument, id string) *pmdoc.Node {
	owner := optionOwner(schema, tree, id)
	if owner == nil {
		return nil
	}
	if state, _ := pmdoc.AskOf(owner).State(); state != "" && state != asks.StateOpen {
		return nil
	}
	return owner
}

func optionOwner(schema pmdoc.SchemaContext, tree *pmdoc.SparseDocument, id string) *pmdoc.Node {
	path := pathToBlock(tree, id)
	for at := len(path) - 2; at >= 0; at-- {
		if !schema.TypeWaitsOnPerson(path[at].Type) {
			continue
		}
		if slices.ContainsFunc(path[at+1:], func(node *pmdoc.Node) bool { return node.Type == "bullet_list" }) {
			return path[at]
		}
	}
	return nil
}

// pathToBlock is the nodes from a top-level block of tree down to the block carrying id, the
// first in document order, among the blocks the edit read.
func pathToBlock(tree *pmdoc.SparseDocument, id string) []*pmdoc.Node {
	if id == "" {
		return nil
	}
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
	for index := range tree.Blocks() {
		if block, read := tree.Block(index); read && walk(block) {
			return path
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
	empty, _, err := parseWrittenReplacingSchema(tree.schema, nil, "", nil)
	if err != nil {
		return nil, err
	}
	out, err := valid.Splice(target.text, empty)
	if err != nil {
		return nil, invalidSchemaOp("find", err)
	}
	found, err := matchedBlocks(valid, valid.Document().Blocks(), target.text)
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

func insertInto(tree *batchTree, op model.EditOp, blockID string, budget *pmdoc.WriteBudget, backs blockReadBacks) (*pmdoc.SparseDocument, error) {
	valid, err := tree.validated("InsertInto")
	if err != nil {
		return nil, invalidSchemaOp("markdown", err)
	}
	if err := tree.needBlock(blockID, false); err != nil {
		return nil, blockNotFound(tree, op, "into", blockID, err)
	}
	out, with, err := valid.InsertInto(blockID, func(parent string) (*pmdoc.Node, error) {
		fragment, err := tree.uploaded(tree.parseFragment(op.Markdown, false, parent, budget))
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
	if backs.blocks == nil {
		return out, nil
	}
	if err := tree.refuseMisreadWrite(out); err != nil {
		return nil, invalidSchemaOp("markdown", err)
	}
	return out, nil
}

func anchorField(after bool) string {
	if after {
		return "after"
	}
	return "before"
}

func replacementMarkdown(tree *pmdoc.SparseDocument, read func(live int) error, r pmdoc.Range, find, with string, byMarker bool) (text string, level int, err error) {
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

func tableIndex(schema pmdoc.SchemaContext, tree *pmdoc.SparseDocument, blockID, axis string, raw json.RawMessage) (int, error) {
	supplied := strings.TrimSpace(string(raw))
	if supplied == "" {
		return 0, invalidTableIndex(schema, tree, blockID, axis, "missing", "index is required")
	}
	if supplied == "0" {
		return 0, nil
	}
	if supplied[0] < '1' || supplied[0] > '9' {
		return 0, invalidTableIndex(schema, tree, blockID, axis, supplied, fmt.Sprintf("index %s must be a non-negative integer", supplied))
	}
	for _, character := range supplied[1:] {
		if character < '0' || character > '9' {
			return 0, invalidTableIndex(schema, tree, blockID, axis, supplied, fmt.Sprintf("index %s must be a non-negative integer", supplied))
		}
	}
	index, err := strconv.Atoi(supplied)
	if err != nil {
		return 0, invalidTableIndex(schema, tree, blockID, axis, supplied, fmt.Sprintf("index %s must be a non-negative integer", supplied))
	}
	return index, nil
}

func invalidTableIndex(schema pmdoc.SchemaContext, tree *pmdoc.SparseDocument, blockID, axis, supplied, problem string) error {
	return invalidTableIndexOp(schema.TableIndexErrorFor(tree, blockID, axis, supplied, problem))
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
	with, err := inlineReplacement(tree.schema, read.markdown, edgesOf(at, r), pmdoc.NewWriteBudget())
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
			if cells := tableRowQuoted(tree.schema, node, quote); len(cells) > 0 {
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

func tableRowQuoted(schema pmdoc.SchemaContext, doc *pmdoc.Node, quote string) []string {
	parts := cellQuoteParts(quote)
	if len(parts) < 2 {
		return nil
	}
	shown := make([]string, len(parts))
	for index, part := range parts {
		shown[index] = renderedInlineText(schema, part)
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

func renderedInlineText(schema pmdoc.SchemaContext, markdown string) string {
	nodes, err := schema.ParseInline(markdown, pmdoc.NewWriteBudget())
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
			return pmdoc.Range{}, err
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
	_, unreadable, err := replacementBroke(before.Document(), after, found, backs.read)
	if err != nil || unreadable == nil {
		return err
	}
	return &ErrInvalidOp{Field: "with", Reason: unreadableReason(with, unreadable)}
}

func refuseReshapedReplacement(before pmdoc.ValidSparseDocument, after *pmdoc.SparseDocument, found matchBlocks, with string, backs blockReadBacks) error {
	_, reshaped, err := replacementBroke(before.Document(), after, found, backs.shape)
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
			return fmt.Errorf("%w: the change's block %d was not read", pmdoc.ErrStandIn, index)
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
			return fmt.Errorf("%w: the change's block %d was not read", pmdoc.ErrStandIn, index)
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
	var text strings.Builder
	pos := at.Content.From
	for _, child := range at.Node.Children {
		if pos >= r.To {
			break
		}
		if child.Type != "text" {
			if pos >= r.From {
				text.WriteRune('\uFFFC')
			}
			pos++
			continue
		}
		for _, char := range child.Text {
			if pos >= r.To {
				break
			}
			if pos >= r.From {
				text.WriteRune(char)
			}
			pos += utf16.RuneLen(char)
		}
	}
	return text.String()
}

func applyReplace(tree *batchTree, op model.EditOp, budget *pmdoc.WriteBudget, backs blockReadBacks) (*pmdoc.SparseDocument, error) {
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
			if with, err = tree.uploaded(tree.parseFragment(read.markdown, opensDocument(tree.doc, r.From), "", budget)); err != nil {
				return nil, invalidMarkdownOp("with", err)
			}
		} else if with, err = inlineReplacement(tree.schema, read.markdown, edgesOf(at, r), budget); err != nil {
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
			next, err = valid.SchemaContext().SetHeadingLevel(next, r.From, level)
		}
		if err != nil {
			return nil, err
		}
	}
	if tick != nil {
		if next, err = valid.SchemaContext().SetTaskChecked(next, r.From, *tick); err != nil {
			return nil, err
		}
	}
	found, err := matchedBlocks(valid, valid.Document().Blocks(), r)
	if err != nil {
		return nil, err
	}
	if blocks {
		next = settleBlockReplacement(tree, valid, next, found, at, r, removed, with, op.With)
	}
	if backs.blocks == nil {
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
		return next, nil
	}
	return next, refuseWrittenBlocks(tree, next, with)
}

func markInlineReplacement(tree *batchTree, r pmdoc.Range, with *pmdoc.Node, spelled pmdoc.Spelling) {
	anchors, spans := tree.doc.MarksCovering(r)
	pmdoc.AddMarks(with, anchors)
	pmdoc.AddSpanMarks(with, tree.doc.WithoutWholeLinkWrittenAsItsText(pmdoc.WithoutQuotedMarkup(spans, spelled), r))
}

type replacementWith struct {
	markdown string
	level    int
	tick     *bool
	blocks   bool
	parsed   *pmdoc.Node
}

func readReplacementWith(tree *batchTree, at pmdoc.TextblockAt, r pmdoc.Range, op model.EditOp, byMarker bool) (replacementWith, error) {
	written := withoutDroppedEdgeSpace(op.Find, op.With, at, r)
	var fill func(live int) error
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
	parsed, err := tree.parseFragment(replacement, opensDocument(tree.doc, r.From), "", pmdoc.NewWriteBudget())
	switch {
	case err == nil:
		read.blocks = !pmdoc.EmptyDocument(parsed) && !isInlineDocument(parsed)
		read.parsed = parsed
	case !errors.Is(err, pmdoc.ErrBlockHTML):
		_, refusal := tree.uploaded(parsed, err)
		return replacementWith{}, invalidMarkdownOp("with", refusal)
	}
	return read, nil
}

func inlineReplacement(schema pmdoc.SchemaContext, markdown string, edges textEdges, budget *pmdoc.WriteBudget) (*pmdoc.Node, error) {
	inline, err := schema.ParseInline(markdown, budget)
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
	holder := typedBlockHolder(valid.SchemaContext(), at)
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

func refuseWrittenBlocks(tree *batchTree, next *pmdoc.SparseDocument, fragment *pmdoc.Node) error {
	if err := tree.repeatedBlockID(next, fragment); err != nil {
		return &ErrInvalidOp{Field: "with", Reason: err.Error()}
	}
	return invalidSchemaOp("with", tree.refuseMisreadWrite(next))
}

func settleBlockReplacement(tree *batchTree, valid pmdoc.ValidSparseDocument, next *pmdoc.SparseDocument, found matchBlocks, at pmdoc.TextblockAt, r, removed pmdoc.Range, fragment *pmdoc.Node, with string) *pmdoc.SparseDocument {
	held := at.Node.ID()
	trimSplitEdges(splitHalves(valid.Document(), next, found, at, r), r, removed)
	next = tree.agreeWithReadBack(valid, next, found, with)
	carryReplacedBlockIDs(next, found, held, fragment)
	return next
}

func splitHalves(before, next *pmdoc.SparseDocument, found matchBlocks, at pmdoc.TextblockAt, r pmdoc.Range) []*pmdoc.Node {
	if held := at.Node.ID(); held != "" {
		return changedBlocksCarrying(next, found, held)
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

func changedBlocksCarrying(next *pmdoc.SparseDocument, found matchBlocks, held string) []*pmdoc.Node {
	var halves []*pmdoc.Node
	last := min(found.lastAfter(next.Blocks()), next.Blocks()-1)
	for index := found.first; index <= last; index++ {
		block, read := next.Block(index)
		if !read {
			continue
		}
		pmdoc.Walk(block, func(node *pmdoc.Node) bool {
			if node.ID() == held {
				halves = append(halves, node)
			}
			return true
		})
	}
	return halves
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

func carryReplacedBlockIDs(next *pmdoc.SparseDocument, found matchBlocks, held string, fragment *pmdoc.Node) {
	if held == "" {
		return
	}
	halves := changedBlocksCarrying(next, found, held)
	if len(halves) > 0 {
		for _, half := range halves[1:] {
			mintFreshBlockID(half)
		}
		return
	}
	if len(fragment.Children) == 0 || fragment.Children[0].Type != "paragraph" {
		return
	}
	if written := readBlockWithID(next, fragment.Children[0].ID(), "paragraph"); written != nil {
		written.SetID(held)
	}
}

func mintFreshBlockID(block *pmdoc.Node) {
	block.Attrs.BlockID = pmdoc.Attr[string]{}
	pmdoc.EnsureBlockIDs(block)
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

func typedBlockHolder(schema pmdoc.SchemaContext, at pmdoc.TextblockAt) *pmdoc.Node {
	for _, ancestor := range at.Ancestors {
		if schema.IsTypedBlock(ancestor.Type) {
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

// readBlockWithID is blockWithID over the blocks of tree the edit read, in document order.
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

func inlineAware(schema pmdoc.SchemaContext, markdown string, edges textEdges, opensDocument bool, budget *pmdoc.WriteBudget, live *pmdoc.Node) (*pmdoc.Node, error) {
	parsed, err := schema.ParseFragmentHolding(markdown, opensDocument, budget, live)
	tree, err := uploadedInput(schema, parsed, err)
	if err != nil {
		return nil, err
	}
	if isInlineDocument(tree) {
		continueText(tree.Children[0], markdown, edges)
	}
	return tree, nil
}

func refuseCodeThatReshapesItsBlock(before pmdoc.ValidSparseDocument, after *pmdoc.SparseDocument, found matchBlocks, at pmdoc.TextblockAt, field, with string, backs blockReadBacks) error {
	_, reshaped, err := replacementBroke(before.Document(), after, found, backs.shape)
	if err != nil || reshaped == nil {
		return err
	}
	holder := "block"
	if typed := typedBlockHolder(before.SchemaContext(), at); typed != nil {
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
