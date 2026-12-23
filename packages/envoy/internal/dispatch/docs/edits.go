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

// opIndex is the batch position of the operation an error came from. The API renders these
// errors from their own text rather than the wrapped chain, so each carries its own index; an
// error raised outside a batch leaves it nil and reads exactly as it did before.
type opIndex struct{ operation *int }

func (o *opIndex) setOperation(index int) { o.operation = &index }

func (o opIndex) prefix() string {
	if o.operation == nil {
		return ""
	}
	return fmt.Sprintf("operation %d: ", *o.operation)
}

// operationStamped is every error that renders its own operation index, so a new one joins by
// embedding opIndex rather than by being listed here.
type operationStamped interface {
	error
	setOperation(int)
}

// ErrInvalidOp identifies the malformed user-facing operation field. Err is the refusal Reason
// reports where another check made it - a block pointer the write may not hold
// (pmdoc.ErrBlockPointer), the caller's markdown the schema refuses (ErrInvalidMarkdown) - so a
// caller tells that refusal by its kind, as it does where no operation reports it; it is nil where
// the reason is the operation's own.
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
	// Matches is how many places the quote did match, nonzero only when an occurrence was out
	// of range: the quote is right and the occurrence is not.
	Matches int
	// Cells is the text of each table cell a quote written as a row's cells names, one per part,
	// when its pipes are the boundaries between one row's cells rather than text a cell holds
	// (tableRowQuoted), and Field the operation field the quote was written in.
	Cells []string
	Field string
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
		// The marker, and a task box after it, are no text the item holds: they select an item of
		// their kind whose text starts with the rest, so a miss is the rest's, the kind's or the
		// box's, and the rest alone is the quote that matches the text anywhere.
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

// ErrBlockNotFound names a block id an operation wrote that the document does not carry. A block
// id is read from the document rather than written by the caller, and a later version of the
// document can hold the same words under another id, so the refusal names the quote form of the
// field the id was written in, which the document's own words answer, and the id the block whose
// text the operation quotes carries now.
type ErrBlockNotFound struct {
	opIndex
	// Block is the id the operation wrote, Op the operation that wrote it, and Field the
	// operation field it stood in: "after", "before", "into" or "block".
	Block string
	Op    string
	Field string
	// Quote is the text the operation carries that identifies a block - a replace's find, a
	// delete's quote - and Current the id the block holding that text carries now. Both are empty
	// where the operation carries no such text, and where two or more blocks hold it, since
	// neither is the block the caller meant.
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

// quoteForm is the quote form of the field the missing id stood in: an insert's or a move's anchor
// takes the anchored block's own text in place of `block:<id>`, and a delete takes the removed
// block's text in find. The block a move, a retype or a table operation names is addressed by id
// alone, so that refusal names no quote form.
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

// blockNotFound dresses a refusal of blockID, written in field, which the tree does not carry: the
// pmdoc call reports it as a target miss, and the caller reads ErrBlockNotFound's words instead.
// Any other error is the caller's to read as it is.
func blockNotFound(tree *batchTree, op model.EditOp, field, blockID string, err error) error {
	if !errors.Is(err, pmdoc.ErrTargetNotFound) {
		return err
	}
	missing := &ErrBlockNotFound{Block: blockID, Op: op.Op, Field: field}
	// find is the one field of an operation that identifies a block by its text: a replace's
	// find, a delete's quote.
	if current, named := blockHoldingText(tree, op.Find); named {
		missing.Quote, missing.Current = op.Find, current
	}
	return missing
}

// blockHoldingText is the id of the one block whose text quote matches. It names none where the
// quote matches nothing, where it matches in two or more blocks, since neither is the block the
// caller meant, and where the tree cannot be read at all, which the operation itself reports.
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

// ErrAnchorAmbiguous names a quote or a `heading:` anchor that resolved in several places, with
// the candidates the API hands back so the caller can pick one.
type ErrAnchorAmbiguous struct {
	opIndex
	// Kind is the noun the caller wrote: "quote" or "heading anchor".
	Kind       string
	Target     string
	Candidates []pmdoc.Candidate
}

func (e *ErrAnchorAmbiguous) Error() string {
	// A heading anchor matches whole headings, so there is no surrounding text to quote more of.
	advice := "pass a zero-based occurrence to choose one"
	if e.Kind == "quote" {
		advice = "pass a zero-based occurrence, or quote more of the surrounding text"
	}
	return fmt.Sprintf("%s%s %q matches %d places; %s", e.prefix(), e.Kind, e.Target, len(e.Candidates), advice)
}

// ErrQuoteSpansBlocks names a quote that reached across a block boundary. A quote-anchored edit
// stays inside one textblock, so the fix is to quote less, or to address the blocks by id.
type ErrQuoteSpansBlocks struct {
	opIndex
	Quote string
	// Cells is the text of the table cell the quote starts in and the one it ends in, when both
	// are table cells, and Field the operation field the quote was written in.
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

// oneCellAdvice says what to quote in place of a quote that reached across the named cells: an
// insert or move anchor (`after`, `before`) takes one cell's text, and a find takes one cell's
// text in each operation of the batch. The cells are written `"a", "b"`, not with the ` | `
// QuoteBlocks writes between nearest blocks, since a cell's text can hold a pipe.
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

// ErrFindCrossesSpan names a document edit's find, a replace's or a delete's, that crosses a
// marked span - bold, italic, strikethrough, a link, code (pmdoc.TextblockAt.CrossedSpan). A link
// the edit removes whole must be spelled as it is wherever the find spells it, so a find that
// spells such a link with another URL or title crosses it: the edit would remove a link another
// writer may have changed since the find was read, its URL and title with it, with no word of the
// change. That is a find over the link's whole text, and one over part of it whose edit removes
// the rest too: a delete's whose list marker selected the item holding the link, since that
// delete removes the whole item (removedText), and a replace's whose with is blocks, whose write
// drops the whitespace beside the find, where that is all the link holds beyond it
// (blockReplacementRemoves). An edit that removes only part of a link changes only the text its
// find names, and the rest of the link keeps the document's URL and title. A replace's find also
// crosses the edge of every span it covers text inside and text outside of, unless it spells the
// span's own markup over all of the span's text it covers: its with written over both lands
// outside the span, so a link it covered would go with its URL, and a span it cut to end on a
// space would be written with character references. Even then it crosses a bold or italic span's
// edge where the part of the span it leaves would meet, at a space, written text that does not
// join the span, which markdown cannot write the span's delimiters beside
// (pmdoc.LeavesEdgeOnSpace). A replace's find inside a bold or italic span that spells the span's
// markup over all of the text it covers writes its with outside the span too, splitting it, and is
// refused where the part of the span before it or after it would meet, at a space, written text
// that does not join the span (pmdoc.SplitsOnSpace): a with whose text beside that part is written
// under the span's mark, and under the same marks written outside it as the part, joins it, and the
// span stays whole; a with of blocks meets no part, and leaves each where the split it makes ends
// or starts it (pmdoc.TextblockAt.KeptOnSpace). A find, a replace's or a
// delete's, that removes or writes over part of a link written as its own text - a bare URL, an
// autolink, a www link or an email address - crosses it whatever it spells
// (pmdoc.CutsLinkWrittenAsItsText): the rest of the link would keep the address its text no
// longer shows. An insert's or a move's anchor names a place, not text to change, so it crosses no
// span (quoteInOneTextblock).
//
// The refusal names the find that covers the very text the find named and selects as it does,
// so the edit removes what the refused one would have, with the occurrence at which it matches
// that text (findKeepingRange): the text it matched written with each span the document holds
// over it, a link under its own URL and title, after the list marker that selected the find's
// item where one did (Own) - but for a bold or italic span that holds all of that text and whose
// markup the find does not spell over all of its match, which the find named leaves unspelled, so
// text written over it lands inside that span as it would over the refused find, keeping the span
// whole (pmdoc.TextblockAt.FindOver). For a find that cuts a link written as its own text, that is
// the find over the whole of each such link it cuts and the text the find covered beside them,
// each link written as the text it shows, and the refusal is for those links whichever span the
// find crosses first (pmdoc.TextblockAt.CutLinksWrittenAsItsText): a find that cuts any of them is
// refused for it. Where that find, written as the text it covers, would be refused for another
// span it crosses, such as an italic span over the link or a bold span before it, the find named
// spells each span's markup instead. Where the find also spells another link with another URL or
// title, which the edit removes whole, the refusal says that too, and the find named writes that
// link as it is (Another), never as the text alone, which would remove a link the caller took for
// another. Where it names none, it gives the advice of the span that stops every such find
// (Blocked), the span the find crosses or another whose edge the find crosses too: for a struck
// span, whose markup no find spells, to replace the text inside it and the text outside it in two
// operations; for a bold or italic span the find cuts so that a part it leaves would meet the
// written text at a space, to move that space out of the span (Kept); and otherwise that no find
// written from the document's text covers that text, and to read the document again. A replace's
// find that spells a span's markup replaces that markup too, so with decides that formatting: a
// link written as its own text, which a find over all of its text spells, included.
type ErrFindCrossesSpan struct {
	opIndex
	Quote string
	Span  pmdoc.Span
	// Crossing is why the find crosses the span, which the refusal says.
	Crossing pmdoc.Crossing
	// Cut is each link written as its own text that the find cuts, at most the one it starts in
	// and the one it ends in, Span being the first, where Crossing is pmdoc.CutsLinkWrittenAsItsText
	// (pmdoc.TextblockAt.CutLinksWrittenAsItsText).
	Cut []pmdoc.Span
	// Own is the find to send in place of this one: the list marker, and the task box after it,
	// that the find opens with where they selected the item its match opens (resolveEditQuote's
	// byMarker), then the text the find matched with each span the document holds over it written
	// with its markup, the span the find crosses and a link under its own URL and title, but a bold
	// or italic span holding all of that text whose markup the find does not spell
	// (pmdoc.TextblockAt.FindOver). It is zero where no match of it is that text, selected as the
	// find selected it, or it would be refused there itself (findKeepingRange).
	Own NamedFind
	// OwnSpellsMarkup says Own, over the links written as their own text that the find cuts,
	// spells the markup of another span it covers, which the find written as the text it covers
	// would be refused for, or writes Another as it is: a replace's with then replaces that markup
	// too (replacesMarkup).
	OwnSpellsMarkup bool
	// Another is a link the find spells with another URL or title than it has, which the edit
	// removes whole, where Crossing is pmdoc.CutsLinkWrittenAsItsText, and zero otherwise
	// (pmdoc.TextblockAt.AnotherLink): the refusal says so too, and Own writes the link as it is.
	Another pmdoc.Span
	// Blocked is the span that stops every find where Own is zero: the span the find written from
	// the document's text crosses where it matches that text and is refused there, and Span
	// otherwise; Blocking is why that find crosses it.
	Blocked  pmdoc.Span
	Blocking pmdoc.Crossing
	// Kept is each part of Blocked, a bold or italic span, that the find leaves where Own is zero
	// and that part would meet the written text at a space (pmdoc.TextblockAt.KeptOnSpace): the
	// part before the find, the part after it, or both where the find lies inside the span, and
	// nil otherwise.
	Kept []string
	// Writes says the find is a replace's, whose with is written over its match.
	Writes bool
}

// NamedFind is a find a refusal names in place of the refused one: the quote, and the occurrence
// to send it with, nil where it is the quote's only match and the refused find named none.
type NamedFind struct {
	Quote      string
	Occurrence *int
}

// written is the find as a refusal writes it: the quote in parentheses, and the occurrence to send
// it with where it needs one.
func (n NamedFind) written() string {
	if n.Occurrence == nil {
		return fmt.Sprintf(" (%q)", n.Quote)
	}
	return fmt.Sprintf(" (%q) with occurrence %d", n.Quote, *n.Occurrence)
}

// Kind is what the span the find crosses is, as the refusal names it: "link", "bold", "italic",
// "strikethrough" or "code".
func (e *ErrFindCrossesSpan) Kind() string {
	return spanKind(e.Span.Mark.Type)
}

// spanKind is what a span of markType is, as a refusal names it.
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

// spanNoun is a span of markType as a refusal's sentence names it: "link", or its kind's span.
func spanNoun(markType string) string {
	if markType == "link" {
		return "link"
	}
	return spanKind(markType) + " span"
}

// What a replace's with does over a find that spells a span's markup: it replaces that markup too.
// A find over the whole text of a link written as its own text spells that link's markup, its
// text, however the finder read it (pmdoc.WithoutWholeLinkWrittenAsItsText).
const replacesMarkup = ", which then replaces the markup too, so with decides that formatting"

// writesNewAddress is what a replace's with holds over the whole of a link written as its own
// text, whose find a refusal names: the whole new address, which with then links on its own; and
// writesNewAddresses what it holds over two such links, the whole new address of each.
const (
	writesNewAddress   = ", and the whole new address in with"
	writesNewAddresses = ", and the whole new addresses in with"
)

// narrowInsideStrikethrough is the advice where a struck span stops every find over the text a
// find named: no find spells strikethrough's markup, so the text inside the span and the text
// outside it are replaced in two operations.
const narrowInsideStrikethrough = "narrow find to the text inside the strikethrough span, and replace the text outside it in an operation of its own, since a find cannot spell strikethrough's markup"

// leavesOnSpace is why no find keeps the parts, kept, of a bold or italic span (noun) that a find
// cutting or splitting the span leaves where each part would meet the text written over the find
// at a space, and the advice: markdown cannot write the span's delimiters there
// (pmdoc.TextblockAt.KeptOnSpace). A find inside the span may leave a part on each side.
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
	// crossesEdge opens the refusal of a find that covers text inside the span and text outside
	// it, and spellsAnother that of one over the link's whole text and nothing more that spells
	// it as another.
	crossesEdge := fmt.Sprintf("%sfind %q crosses the edge of the %s %q: it covers text inside the %s and text outside it, and ",
		e.prefix(), e.Quote, noun, e.Span.Text, noun)
	spellsAnother := fmt.Sprintf("%sfind %q spells the link %q with another URL or title than the one it has; ", e.prefix(), e.Quote, e.Span.Text)
	switch e.Crossing {
	// A find, a delete's or a replace's, over a whole link it spells with another URL or title.
	case pmdoc.SpellsAnotherLinkAlone:
		return spellsAnother + e.named("write the link as it is in find", replacesMarkup)
	case pmdoc.SpellsAnotherLink:
		return crossesEdge + "it spells the link with another URL or title than the one it has; " +
			e.named("write the whole link as it is in find", replacesMarkup)
	// A find over part of a link whose edit removes the rest of the link too: a delete's whose
	// marker selected the item holding the link, which the delete removes whole, or a replace's
	// whose with is blocks, whose write drops the whitespace beside the find, all the link holds
	// beyond it.
	case pmdoc.RemovesAnotherLink:
		removes := fmt.Sprintf("%sfind %q selects a list item, which the delete removes whole with the link %q", e.prefix(), e.Quote, e.Span.Text)
		if e.Writes {
			removes = fmt.Sprintf("%sfind %q covers part of the link %q, whose rest is whitespace beside find that a with of blocks drops, so the replace removes the link whole", e.prefix(), e.Quote, e.Span.Text)
		}
		return removes + ", and find spells that link with another URL or title than the one it has; " +
			e.named("write the link as it is in find", replacesMarkup)
	// A find, a delete's or a replace's, over part of a link written as its own text, whose rest
	// would keep the address its text no longer shows, or over part of two such links.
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
		// A link the find spells with another URL or title, which the edit removes whole: the find
		// named writes it as it is, so the refusal says why.
		if e.Another.Mark.Type != "" {
			cuts += fmt.Sprintf(", and find spells the link %q with another URL or title than the one it has, which the %s removes whole", e.Another.Text, edit)
			fix += fmt.Sprintf(", and the link %q as it is", e.Another.Text)
		}
		if e.OwnSpellsMarkup {
			writesNew = replacesMarkup + writesNew
		}
		return fmt.Sprintf("%sfind %q covers part of %s; ", e.prefix(), e.Quote, cuts) + e.named(fix, writesNew)
	// pmdoc.LeavesEdgeOnSpace, pmdoc.SplitsOnSpace and pmdoc.CrossesEdge, which CrossedSpan
	// answers only for a find text is written over, a replace's: a delete's find crosses a span
	// only by spelling another link the delete removes whole, or by cutting a link written as its
	// own text, above.
	case pmdoc.LeavesEdgeOnSpace:
		return crossesEdge + leavesOnSpace(noun, e.Kept)
	// A find inside the span that spells its markup, whose with lands outside the span and splits
	// it: it covers no text outside the span, so it crosses no edge of it.
	case pmdoc.SplitsOnSpace:
		return fmt.Sprintf("%sfind %q lies inside the %s %q and spells its markup, so text written over it lands outside the %s, and ",
			e.prefix(), e.Quote, noun, e.Span.Text, noun) + leavesOnSpace(noun, e.Kept)
	}
	return crossesEdge + "text written over both would not keep the " + noun + " whole; " +
		e.named("to keep the text find names, spell the "+noun+"'s markup over the part of it find covers", replacesMarkup)
}

// named is the fix the refusal gives where a find keeps the text the find named: fix, then that
// find, Own, with the occurrence that matches that text where it needs one and what a replace's
// with does over it (ownWrites). Where there is none, it is the advice of the span that stops
// every find (Blocked), naming that span where it is another than the one the refusal names: for
// a struck span, two operations; for a bold or italic span whose part the find leaves would meet
// the written text at a space, to move that space; otherwise that no find written from the
// document's text covers that text, and to read the document again.
func (e *ErrFindCrossesSpan) named(fix, ownWrites string) string {
	if e.Own.Quote != "" {
		named := fix + e.Own.written()
		if e.Writes {
			named += ownWrites
		}
		return named
	}
	noun := spanNoun(e.Blocked.Mark.Type)
	// another names the span that stops every find where it is another than the one the refusal
	// names, which the find crosses too, or lies inside and spells the markup of, which writes the
	// text outside that span too (pmdoc.SplitsOnSpace). Two spans over the same text are two spans:
	// a bold span under a link that covers the same words.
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

// ErrInsertDoesNotFit names an insert whose markdown, or a move whose block, the block it lands in
// cannot hold where the anchor puts it. An insert or a move anchored on a block lands beside that
// block, inside its own parent: the innermost typed block, list item or blockquote holding it
// (pmdoc.ValidDocument.BlockBoundary). That parent's content rule decides what may land there: a
// requirement holds paragraphs alone, an ask no paragraph after its options, a list item no block
// before its text, and a decision nothing after the readings it closes with. The fix is to write
// what the rule holds there, or to anchor the operation where it writes elsewhere: on that parent
// itself, which lands the markdown or the block outside it; for a reading, on the decision or the
// ask holding it, since an anchor on a reading lands among the readings that block closes with;
// and, where it lands after those readings and the rule holds it ahead of them, on the first of
// them (pmdoc.BreakOf). The refusal names such an anchor only where the identical batch sent with
// it is taken as content: the batch's own operations and tree checks pass it (tryPlacementRetries),
// and so do the guard and the store checks of the write it leaves and the writer itself, over a
// private clone of the live document (qualifyPlacementRetries, which says why the anchor reserves
// no room). No anchor outside the parent writes markdown holding a reading, which stands only
// inside a decision or an ask (StandsInside).
type ErrInsertDoesNotFit struct {
	opIndex
	// Op is the operation, "insert" or "move", Field the anchor's field, "after" or "before", and
	// Anchor the anchor it names.
	Op, Field, Anchor string
	// RuleBreak is the block the insert or the move lands in, its content rule, and what breaks
	// that rule there (pmdoc.BreakOf); OuterBlock is the block holding that one, where it admits
	// that block after its own content: the decision or the ask holding a reading (pmdoc.OuterOf).
	pmdoc.RuleBreak
	pmdoc.OuterBlock
	// AheadRefused is why the identical batch with this operation anchored before RuleBreak's
	// reading is refused, and OutsideRefused why it is refused with the anchor outsideAnchor names:
	// its own trial's refusal (tryPlacementRetries); for a trial that passed, the guard's or the
	// store's refusal of what that trial leaves; or, for both, a block id the document does not keep
	// (ErrUnkeptBlockIDs, qualifyPlacementRetries). The refusal names an anchor only where its cause
	// is nil.
	AheadRefused, OutsideRefused error
	// aheadRetry and outsideRetry are the trials that passed the batch's own checks, kept for the
	// guard and the store checks; tried is whether the anchors were tried at all, since a refusal
	// met inside a trial tries none and so names none.
	aheadRetry, outsideRetry *placementRetry
	tried                    bool
	// StandsInside is the type of a block of the markdown that stands only inside the block it
	// lands in, after that block's content (pmdoc.AdmitsAfterContent): a reading of a decision or
	// an ask. The refusal names no anchor outside that block where it is set.
	StandsInside string
}

func (e *ErrInsertDoesNotFit) Error() string {
	holder, outside := pmdoc.BlockNoun(e.HolderType)+" block", "beside it"
	switch e.HolderType {
	case "list_item":
		// A list holds items alone, so an operation anchored on the item's own block lands beside
		// the list holding it.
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

// outsideAnchor is the field and the block id of the anchor that writes the operation outside the
// block it lands in: on the decision or the ask holding that block where it is a reading
// (OuterBlock), and otherwise on that block itself, unless the markdown holds a block that stands
// only inside it (StandsInside). The id is "" where no such anchor exists or its block carries no
// id, which no batch can name.
func (e *ErrInsertDoesNotFit) outsideAnchor() (field, id string) {
	switch {
	case e.ReadingType == "" && e.OuterType != "":
		return e.Field, e.OuterID
	case e.StandsInside == "":
		return e.Field, e.HolderID
	}
	return "", ""
}

// blockAnchor is ` (<field>: "block:<id>")`, the anchor a refusal names on the block carrying id,
// or "" for a block that carries none.
func blockAnchor(field, id string) string {
	if id == "" {
		return ""
	}
	return fmt.Sprintf(" (%s: %q)", field, "block:"+id)
}

// insertDoesNotFit is the refusal of an insert of fragment's blocks at boundary, among the
// children of the block the insert lands in, whose content rule cannot hold them there, and nil
// where pmdoc.IntroducedContentBreak finds nothing the insert breaks: where the rule holds them,
// where the block holds the insert by no rule - a list that list content joins
// (pmdoc.ValidDocument.ListBoundary) - and where the block already broke its rule, an ask a browser
// edit left so, whose ask the batch's ask check weighs (validateEditedAskBlocks). The anchors the
// refusal names are tried by the batch it stops (tryPlacementRetries).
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

// standsInside is the type of the first of fragment's blocks that stands only inside holder, the
// block an insert lands in, after holder's own content (pmdoc.AdmitsAfterContent): a reading of a
// decision or an ask. It is "" where none does, and for the document (holder nil).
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

// landInsert writes with, an insert's blocks, at at, the position of boundary, where they land
// (pmdoc.ValidDocument.BlockBoundary), or over the whole of an empty document. Splice validates
// with as a document of its own, where a block that stands only inside its parent - a decision's
// reading - stands nowhere, so with holding one is written among the children of the block it
// lands in, found by the boundary's place in the tree (pmdoc.ValidDocument.InsertAt).
func landInsert(valid pmdoc.ValidDocument, boundary pmdoc.Boundary, at pmdoc.Range, with *pmdoc.Node) (*pmdoc.Node, error) {
	if standsInside(boundary.Holder, with) == "" {
		return valid.Splice(at, with)
	}
	return valid.InsertAt(boundary, with)
}

// writeInsert is an insert's write of with, its blocks, at at, the position of boundary
// (landInsert), held to every check that write is held to. The edit's write runs it, and so does
// the trial of the anchor a refusal of the edit names (insertDoesNotFit), so that anchor is named
// only where the same edit sent there is taken. tree is the batch tree valid validates, whose
// sparse document, for an agent edit's batch, the checks read the blocks the edit did not read
// through. backs is its run's read-backs (runBatch).
func writeInsert(tree *batchTree, valid pmdoc.ValidDocument, boundary pmdoc.Boundary, at pmdoc.Range, with *pmdoc.Node, backs blockReadBacks) (*pmdoc.Node, error) {
	out, err := landInsert(valid, boundary, at, with)
	if err != nil {
		return nil, invalidSchemaOp("markdown", err)
	}
	// A list item that takes a block beside its text is written with a blank line between the
	// two, which reads back as a spread item in a spread list, so the lists and items of the
	// document-level block the insert landed in take the spread their markdown reads back with
	// (pmdoc.AgreeWithReadBack), as the blocks a block replacement writes do (settleAccepted).
	if boundary.Holder != nil && boundary.Holder.Type == "list_item" {
		index, _, err := valid.BlockIndexes(at)
		if err != nil {
			return nil, err
		}
		found := matchBlocks{first: index, last: index, blocks: len(tree.node.Children)}
		out = tree.agreeWithReadBack(valid, out, found, "")
	}
	if err := tree.repeatedBlockID(out, with); err != nil {
		return nil, &ErrInvalidOp{Field: "markdown", Reason: err.Error()}
	}
	// What is stored is the document's rendering, so an insert that leaves it reading back
	// otherwise than it did would store another document than the one it wrote. A run that
	// judges nothing (nil backs) leaves the read-back to the run that did.
	if backs == nil {
		return out, nil
	}
	if err := tree.refuseMisreadWrite(out); err != nil {
		return nil, invalidSchemaOp("markdown", err)
	}
	return out, nil
}

// stampOperation gives index to an error that renders its own operation, and falls back to
// wrapping everything else with the same prefix.
func stampOperation(index int, err error) error {
	var stamped operationStamped
	if errors.As(err, &stamped) {
		stamped.setOperation(index)
		return err
	}
	return fmt.Errorf("operation %d: %w", index, err)
}

// isEditRefusal reports an error the caller wrote the batch wrong, whose own text is what the
// route serves. Wrapping one in the service's internal prose would bury the operation index and
// the anchor the reader needs. A batch whose markdown, or whose result, is too large to store is
// one: its refusal says what to shorten. So is a check block the batch leaves breaking a rule of
// a check CI proves, which keeps its own code rather than becoming an invalid operation.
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

// ErrInvalidPrecondition identifies a malformed optimistic-concurrency guard.
type ErrInvalidPrecondition struct {
	Reason string
}

func (e *ErrInvalidPrecondition) Error() string {
	return "invalid document edit precondition: " + e.Reason
}

// ErrPreconditionBusy reports that a room's bounded conditional-edit queue is full.
var ErrPreconditionBusy = errors.New("document conditional edit queue is full")

// ErrPreconditionUnavailable reports a whole-document upload repairing a document whose live
// tree is outside the Proof schema and naming a token for the version it replaces. Such a tree
// renders no markdown and has no token at all, so the caller named a token this document has
// never had: the upload is refused rather than taken with its guard dropped, which would tell
// the caller its write was conditional when nothing had checked it. The write read the live tree
// to decide it and left it untouched. Its caller knows the document by name and words the
// refusal for its reader (api's upload).
var ErrPreconditionUnavailable = errors.New("an upload repairing a document outside the Proof schema must name no token, since such a document has none")

// ErrPreconditionFailed reports a stale document or block token, or an edit under a block guard
// that removes a block the guard does not cover, without changing the live tree. CurrentDocument
// is the token the live tree carries now, which is what the write read. How far behind the client
// is, and what it should do next, are the caller's: the write reads no version rows and knows no
// command its reader runs, so the route that answers the client words both (api's
// writeUploadDocumentError).
type ErrPreconditionFailed struct {
	CurrentDocument string
	Mismatches      []model.EditPreconditionMismatch
	// Advice is the way back from a block the document no longer holds, which a whole-document
	// upload mints a fresh id for whenever it changed that block: the quote anchor form, and the
	// id that block carries now where the batch's own text names exactly one
	// (adviseRemovedPreconditionBlock). It is empty for every other mismatch.
	Advice string
	// Unguarded is each block an edit under a block guard removes that the guard does not cover,
	// with the token it carries now (requirePreconditionCoverage). That token is one to compare
	// with the token the caller's own read listed, never one to send, and the refusal says how to
	// answer it (unguardedReason). It is empty for a stale token.
	Unguarded []model.EditBlockPrecondition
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

// unguardedReason is why an edit under a block guard is refused for the blocks it removes that
// the guard does not cover (ErrPreconditionFailed.Unguarded), naming each by its id, and how the
// caller answers it: by comparing the token the refusal gives each, the one it carries now, with
// the token its own read listed, sending the edit again only where they match, and reading the
// document again where they differ or the read listed no token for a block.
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

// adviseRemovedPreconditionBlock adds that way back to a precondition refused for a block the
// document no longer holds. A batch prepared from an earlier listing fails here on exactly the
// blocks another session changed, and the refusal alone leaves the caller with an id that names
// nothing: so it names the quote anchor form, and the id the block carries now where the batch's
// own text identifies one block (blockHoldingText, which names none where two or more hold it).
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

// nodeToken hashes a canonical semantic Proof representation, including inline marks but excluding
// stable block identity and server-owned typed attributes: the SHA-256 of pmdoc.EncodeTokenJSON's
// encoding.
func nodeToken(node *pmdoc.Node) (string, error) {
	encoded, err := node.TokenJSON()
	if err != nil {
		return "", err
	}
	return tokenHash(encoded), nil
}

// validToken is the document token of a tree its holder has already validated, from one encoding
// of it (pmdoc.ValidDocument.TokenJSON): nodeToken for a validated tree.
func validToken(tree pmdoc.ValidDocument) (string, error) {
	encoded, err := tree.TokenJSON(nil)
	if err != nil {
		return "", err
	}
	return tokenHash(encoded), nil
}

// tokenHash is the token of an encoded token representation: "sha256:" and the lowercase hex of
// its SHA-256.
func tokenHash(encoded []byte) string {
	const prefix = "sha256:"
	sum := sha256.Sum256(encoded)
	var buf [len(prefix) + 2*sha256.Size]byte
	copy(buf[:], prefix)
	hex.Encode(buf[len(prefix):], sum[:])
	return string(buf[:])
}

// encodedTokens is tree's document token and the token of each block in it, from one encoding of
// the tree into one buffer this call allocates and drops (spanTokens). It validates tree first
// (pmdoc.EncodeTokenJSON), because its caller, checkEditPrecondition, holds a plain *pmdoc.Node
// rather than a pmdoc.ValidDocument. An error is the tree's, as nodeToken(tree) returns it.
func encodedTokens(tree *pmdoc.Node) (document string, blocks map[string]string, err error) {
	var spans []pmdoc.TokenSpan
	encoded, err := pmdoc.EncodeTokenJSON(tree, &spans)
	if err != nil {
		return "", nil, err
	}
	document, blocks = spanTokens(encoded, spans)
	return document, blocks, nil
}

// spanTokens is the document token and the block tokens of encoded, one encoding of a tree, with
// its block spans (pmdoc.EncodeTokenJSON): the document's is the hash of the whole buffer and each
// block's the hash of its own span. Where several nodes carry one block id, the last of them in
// pre-order holds it, as an edit addressing the id reads.
func spanTokens(encoded []byte, spans []pmdoc.TokenSpan) (document string, blocks map[string]string) {
	blocks = make(map[string]string, len(spans))
	for _, span := range spans {
		blocks[span.ID] = tokenHash(encoded[span.Start:span.End])
	}
	return tokenHash(encoded), blocks
}

// treeTokens is a tree's document token and its block tokens, each beside its own error: a block's
// token refuses only a value inside that block, while the document's refuses one anywhere in the
// tree, so a tree can have every block token and no document token.
type treeTokens struct {
	document    string
	documentErr error
	blocks      map[string]string
	blocksErr   error
}

// documentTokens is tree's tokens from one encoding of the tree, which it does not validate again
// (pmdoc.ValidDocument.TokenJSON, spanTokens); when the whole tree cannot be encoded, the blocks
// are encoded each on its own (nodeToken), in pre-order, and the first that cannot be is blocksErr.
// Only a tree holding an unencodable value pays for that second pass.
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

// ValidateUploadPrecondition holds a whole-document upload's precondition to what an upload can
// mean. The upload replaces the whole document, so only the document token says which text it
// believes it is replacing: a blocks precondition guards part of a tree the upload rewrites
// whole, and a precondition naming nothing guards nothing at all. Each is refused in words
// true of an upload rather than in the doc-edit rule about selecting document or blocks, which
// offers a choice an upload does not have.
func ValidateUploadPrecondition(precondition model.EditPrecondition) error {
	if len(precondition.Blocks) > 0 {
		return &ErrInvalidPrecondition{Reason: "an upload's precondition names the document token and nothing else"}
	}
	if precondition.Document == "" {
		return &ErrInvalidPrecondition{Reason: "an upload's precondition names the token of the version it replaces as document"}
	}
	return nil
}

// checkEditPrecondition refuses an edit whose precondition the document no longer meets, and
// answers the document's own token, which it encodes to check either kind of precondition: the
// caller's batch takes it as the token of the tree it starts from (applyBatch), so a conditional
// edit encodes its tree once rather than once a run.
func checkEditPrecondition(tree *pmdoc.Node, precondition model.EditPrecondition) (string, error) {
	if err := validateEditPrecondition(precondition); err != nil {
		return "", err
	}
	if precondition.Document != "" {
		currentDocument, err := nodeToken(tree)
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

	// A tree with a block that cannot be encoded cannot be encoded whole either, so the document's
	// error covers every refusal of a block's token.
	currentDocument, current, err := encodedTokens(tree)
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
		token, found, err := pmdoc.StreamBlockToken(b.txn, b.fragment, expected.ID)
		if err != nil {
			return "", documentSchemaError(err)
		}
		currentBlockWork().streamedPass("block token")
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

// requirePreconditionCoverage refuses a block guard that leaves out a block the batch requires
// (operationPreconditionBlocks): the block an operation names or whose text it matched, and a
// move's block and its anchor's - what a block guard has always required. A guarded removal is
// refused when it takes a block that neither the guard names nor a named block contains
// (pmdoc.ValidDocument.UncoveredBlocks): it is refused as a stale token is
// (ErrPreconditionFailed.Unguarded), with nothing written, and the refusal names each such block
// with the token it carries now. That token is one to compare with the token the caller's own
// read listed, never one to send, and the refusal says how to answer it (unguardedReason). A
// list, a list item or a quote the removal empties of blocks the guard covers holds nothing of its
// own but its attributes, which no listed token covers, so it is taken. A guard that names a block
// is held to its token as to any other block (checkEditPrecondition). A typed block a replace's
// with rewrites in place under its own id is not refused: the edit answers each such block the
// guard does not name, with the token it carried before the edit rewrote it (unguarded), for the
// caller to compare with the token its own read listed, and naming them in the guard refuses the
// edit when one of them changed. A block the tree the batch starts from does not hold - one an
// earlier insert of the batch wrote - has no token a caller read, so the guard is not refused for
// it and none is answered for it.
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
		// Only a removal is read for coverage, over the validated tree its path was read from.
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
	}, before, nil); err != nil {
		return nil, err
	}
	if missing := unnamedBlocks(required, covered); len(missing) > 0 {
		return nil, &ErrInvalidPrecondition{Reason: "blocks must include tokens for resolved blocks: " + strings.Join(missing, ", ")}
	}
	unremoved, unrewritten := unnamedBlocks(uncovered, covered), unnamedBlocks(rewritten, covered)
	if len(unremoved) == 0 && len(unrewritten) == 0 {
		return nil, nil
	}
	// Only an edit whose guard leaves such a block unnamed encodes the tree again for its tokens.
	valid, err := tree.validated("EncodeTokenJSON")
	if err != nil {
		return nil, err
	}
	tokens := documentTokens(valid)
	if tokens.blocksErr != nil {
		return nil, tokens.blocksErr
	}
	if refused := readBlockTokens(unremoved, tokens.blocks); len(refused) > 0 {
		return nil, &ErrPreconditionFailed{CurrentDocument: before, Mismatches: []model.EditPreconditionMismatch{}, Unguarded: refused}
	}
	return readBlockTokens(unrewritten, tokens.blocks), nil
}

// unnamedBlocks is the ids of blocks that a guard naming covered leaves out, sorted.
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

// readBlockTokens is each of ids with its token among tokens, the tree the batch starts from,
// leaving out a block that tree does not hold: one an earlier insert of the batch wrote.
func readBlockTokens(ids []string, tokens map[string]string) []model.EditBlockPrecondition {
	var read []model.EditBlockPrecondition
	for _, id := range ids {
		if token, found := tokens[id]; found {
			read = append(read, model.EditBlockPrecondition{ID: id, Token: token})
		}
	}
	return read
}

// operationPreconditionBlocks is, for op read over the tree it applies to, the blocks a block
// guard must name (required), the path of what op removes (removed), which the guard must cover
// (pmdoc.ValidDocument.UncoveredBlocks), and the typed block op rewrites in place (rewritten),
// which the edit's answer names where the guard does not (requirePreconditionCoverage). An
// operation must name the block it names or the block holding the text it matched, and a move the
// block it moves and its anchor's block. One that removes a block holding others removes the whole
// of it: a delete what its removal takes (deletePreconditionBlocks), and a move the list or quote
// its block's leaving empties (anchoredPreconditionBlocks). A replace removes no block: it rewrites
// the typed block its with names under that block's own id (rewrittenTypedBlock).
func operationPreconditionBlocks(tree *batchTree, op model.EditOp) (required []string, removed []int, rewritten []string, err error) {
	into, inside, err := intoBlock(op)
	switch {
	case err != nil:
		return nil, nil, nil, err
	case inside:
		// An insert into a block changes that block, whose guard covers what it writes.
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

// removalPreconditionBlocks is what a block guard must cover for a removal that starts at the
// block carrying id and removes held (deleteTarget.held), or for a move taking that block from its
// place (held nil): the path of the outermost node the removal takes
// (pmdoc.ValidDocument.BlockRemoval), which the guard must cover as the listing names its blocks,
// whose tokens cover every block inside it (pmdoc.ValidDocument.UncoveredBlocks). That is the list
// or quote the removal empties, where it empties one, and otherwise the removed block. A list
// item, which a find's marker selects, is no block the listing names, so its delete asks for the
// item's paragraph and the blocks after it - its nested lists, its typed blocks - whose tokens
// cover every block the item holds. The known limit is the item's own attributes, which lie on the
// list_item and in no listed token: a guard on those blocks does not see a task item's checked
// mark another writer set.
func removalPreconditionBlocks(tree *batchTree, id string, held map[string]struct{}) ([]int, error) {
	valid, err := tree.validated("BlockRemoval")
	if err != nil {
		return nil, err
	}
	return valid.BlockRemoval(id, held)
}

// deletePreconditionBlocks is the path of what a block guard must cover for the delete of target
// (resolveDelete): for a block, the whole of what its removal takes (removalPreconditionBlocks),
// which for a list item a find's marker selected is the item with the items nested in it; where a
// find covers a textblock's whole text, the outermost node that removal takes
// (pmdoc.ValidDocument.TextblockRemoval) - the textblock, which is all a list item whose one
// nested list takes its place loses, the list item whose text it is, or the list or quote that
// empties. A find that covers part of a textblock's text removes no block, so its path is nil.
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

// rewrittenTypedBlock is the outermost typed block a replace's with rewrites in place under its
// own id, and nil where it rewrites none. The fit climbs out of each typed block around the
// match's paragraph that the with holds exactly one block of under that block's type and id
// (pmdoc.RewritesBlock, pmdoc's fitReplacement), up to the first that it does not, and writes the
// with where the outermost of them stood. The with is the one the write reads
// (readReplacementWith), in the line feeds applyBatch gives an operation before its guard and its
// write read it (withLineFeeds); one that reading refuses rewrites nothing here, and the write
// refuses it.
// at is the textblock holding the match, as findEditQuote found it.
func rewrittenTypedBlock(tree *batchTree, at pmdoc.TextblockAt, r pmdoc.Range, op model.EditOp, byMarker bool) *pmdoc.Node {
	if at.Node.Type != "paragraph" || len(at.Ancestors) == 0 || !pmdoc.IsTypedBlock(at.Ancestors[0].Type) {
		return nil
	}
	with, err := readReplacementWith(tree, at, r, op, byMarker)
	if err != nil || !with.blocks {
		return nil
	}
	var rewritten *pmdoc.Node
	for _, ancestor := range at.Ancestors {
		if !pmdoc.IsTypedBlock(ancestor.Type) || !pmdoc.RewritesBlock(with.parsed.Children, ancestor) {
			break
		}
		rewritten = ancestor
	}
	return rewritten
}

// anchoredPreconditionBlocks is what a block guard must name for an insert or a move (required):
// the block the anchor resolves to - the one a `block:<id>` anchor names, or the one holding the
// text a quote anchor matched - and, for a move, the block it relocates. taken is, for a move, the
// path of the outermost node that block's leaving takes (removalPreconditionBlocks): the list or
// quote it empties. The document's edges and a `heading:` anchor resolve to no block of their own,
// so an operation naming none is refused and the batch takes the document token instead.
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

// quotePreconditionBlock is the block holding the text quote matched, written in field of an
// insert or a move: its anchor (quoteInOneTextblock).
func quotePreconditionBlock(tree *batchTree, field, quote string, occurrence *int) ([]string, error) {
	range_, _, _, err := quoteInOneTextblock(tree, field, quote, occurrence)
	if err != nil {
		return nil, err
	}
	return rangePreconditionBlock(tree, range_)
}

// rangePreconditionBlock is the lowest block holding all of r that carries an id.
func rangePreconditionBlock(tree *batchTree, r pmdoc.Range) ([]string, error) {
	blockID, err := pmdoc.BlockIDForRange(tree.node, r)
	if err != nil {
		return nil, err
	}
	if blockID == "" {
		return nil, &ErrInvalidPrecondition{Reason: "document token is required for a quote spanning blocks"}
	}
	return []string{blockID}, nil
}

// requireBlock refuses a precondition naming a block the tree does not carry, as
// pmdoc.ValidDocument.BlockRange refuses it, over the batch's one validation of that tree. The
// refusal is the one an operation naming that block gets (blockNotFound): field is the operation
// field the id was written in.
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

// editBatch is what a resolved batch of operations produced: the tree to write, the token of the
// document before the batch, every operation that left the tree as it was, and what each
// operation wrote (see writes).
type editBatch struct {
	tree       *pmdoc.Node
	beforeTree *pmdoc.Node
	before     string
	// after is the token of the document the batch left, streamed from the transaction once its
	// write has landed in it (finishBatch), and "" where the caller streamed none, where the
	// verdict encodes the batch's own tree.
	after     string
	unchanged []int
	// operations is how many operations the batch resolved, which is what tells the one-operation
	// batch - every insertion is that operation's, with nothing to diff - from the rest.
	operations int
	written    []operationWrite
	// sparse is the sparse document the batch ran on, and nil for a batch that ran on a tree
	// read whole: the read-back names an untouched block by the id the live document carries
	// there rather than by reading it (blockIDNamer).
	sparse *sparseBatch
	// moveBlocks is every block a move operation of the batch names, which the read-back names as
	// the block that moved (movedDocumentBlocks).
	moveBlocks map[string]bool
	// backs holds the read-backs the operation checks already made.
	backs blockReadBacks
}

// batchWrite keeps the stored-byte judgment beside the batch that wrote the bytes.
// The record-only comparison runs while the sparse transaction is open, so a refusal candidate
// can fill its unread blocks before speculation restores the live state. Refusal and logging
// stay after the growth check in applyLiveOperation, preserving the route's error precedence.
type batchWrite struct {
	ops       []model.EditOp
	batch     editBatch
	valid     pmdoc.ValidDocument
	from, now *pmdoc.Layout
	stored    pmdoc.StoredVerdict
	cause     string
	prepared  bool
	// Current callers collect table-deletion checks in prevalidateLiveOperations,
	// so this embedded collector receives none.
	tableAnchorChecks
	dropped   map[string]struct{}
	dropAfter *pmdoc.Node
	by        dropper
	// precondition is the guard the edit was sent with, nil for an unconditional edit, which the
	// trials of a placement refusal are held to as the edit is (qualifyPlacementRetries).
	precondition *model.EditPrecondition
}

func (w *batchWrite) prepareStored(from, now *pmdoc.Layout) error {
	w.from, w.now = from, now
	w.stored, w.cause = now.StoredVerdictFromBlocks(from, w.batch.beforeTree, w.valid.Node())
	w.prepared = true
	if w.cause != "" && w.batch.sparse != nil {
		fmt.Printf("ID-STAMP prepareStored cause=%q\n", w.cause)
		return w.batch.sparse.fillAll()
	}
	return nil
}

func (w *batchWrite) judgeStored(beforeValid bool, from, now *pmdoc.Layout, previous string, after *pmdoc.Node, markdown string) ([]pmdoc.StoredMisread, error) {
	var before *pmdoc.Node
	if beforeValid {
		before = w.batch.beforeTree
	}
	verdict, cause := w.stored, w.cause
	if !w.prepared || !beforeValid || w.from != from || w.now != now {
		verdict, cause = now.StoredVerdictFromBlocks(from, before, after)
	}
	if cause == "" {
		return verdict.Excused, nil
	}
	if w.batch.sparse != nil {
		if err := w.batch.sparse.fillAll(); err != nil {
			return nil, err
		}
	}
	done := wholeRenderAt("RefuseMisreadStored", cause)
	verdict, err := pmdoc.RefuseMisreadStored(before, previous, after, markdown)
	done()
	if err != nil {
		return nil, err
	}
	if verdict.Refusal != nil {
		return nil, w.batch.storedRefusal(w.ops, w.valid, verdict)
	}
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

// operationWrite is one operation's W: the blocks whose own inline content it wrote. A block the
// batch created without an id of its own is not one: EnsureBlockIDs stamps the tree before the
// write, so every block the update reaches carries an id, and a block that still has none holds
// no text a caller could address (editBatch.writes attributes it to the batch).
type operationWrite struct {
	ids []string
}

// writes resolves each operation's W: which of the blocks the write actually inserted text into
// (candidates, read from the Yjs update the batch made) each operation wrote. It runs after the
// caller's EnsureBlockIDs, which is where a block an operation created without an id gets one.
//
// A one-operation batch needs no diff at all: every run that operation's own update inserted is
// that operation's, whichever block it landed in. That is the case the uncontended path pays for,
// so the batch does not walk the tree for it (applyBatch).
//
// Every candidate is attributed, including the ones no operation's own text change claims. A
// batch writes one Yjs update, and pmdoc.Update rewrites a block it passes over in place when an
// operation inserts or removes a block above it - that untouched paragraph's text is re-inserted
// under the same block id, and a concurrent deletion can take it exactly as it takes an
// operation's own. Nothing in the batch can say which operation caused a collateral rewrite, and
// the batch is atomic, so each such block belongs to every operation: dropping it instead would
// let the paragraph vanish while the edit answered success, which is the report this whole check
// exists to prevent.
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

// outcome is the batch's verdict, taken once the caller has stamped the block ids the write
// carries, beside the validated tree it took the verdict's token from, which the caller hands to
// pmdoc.UpdateDocument: nothing changes that tree between the two. It compares the document token,
// the same semantic identity the precondition machinery uses:
// canonical markdown renders no anchor mark, so a batch that orphans a human's comment anchor
// while leaving the words alone is a change here. Whether it becomes a version is the caller's:
// with a summary the edit route names one through NamedVersion, which versions unconditionally,
// so such a batch writes a version whose markdown equals the previous one's, which carries an
// approval pinned to that one to it while its blocks are as their rows have them (carryApproval);
// without a summary SnapshotVersion compares renderings and writes nothing. LEGION-260's
// follow-up makes the route version on the rendered markdown and keep this verdict as its report
// to the agent. That same post-batch token is the verdict's Token, the document precondition the
// caller's next edit passes.
func (b editBatch) outcome(applied int) (EditOutcome, pmdoc.ValidDocument, error) {
	valid, err := pmdoc.ValidateDocument(b.tree, "EncodeTokenJSON")
	if err != nil {
		return EditOutcome{}, pmdoc.ValidDocument{}, err
	}
	after := b.after
	if after == "" {
		if after, err = validToken(valid); err != nil {
			return EditOutcome{}, pmdoc.ValidDocument{}, err
		}
	}
	return EditOutcome{
		Applied:        applied,
		Changed:        after != b.before,
		Unchanged:      b.unchanged,
		Token:          after,
		AddedAskBlocks: addedAskBlocks(b.beforeTree, b.tree),
	}, valid, nil
}

// storedRefusal answers the refusal of the text the batch would store (pmdoc.RefuseMisreadStored)
// as an invalid operation, carrying the refusal an upload of that text gets, on the operation whose
// write lies in the block the refusal names: in written, the tree the batch wrote, the first
// operation in batch order whose own text went into that block or a block inside it
// (operationWriting), and a one-operation batch's operation whatever block it names. Where no
// operation's text went there - the refusal names no block, or the operations that reached it
// only took text out or moved it - no operation is named, and the refusal is the batch's, on its
// ops field.
func (b editBatch) storedRefusal(ops []model.EditOp, written pmdoc.ValidDocument, verdict pmdoc.StoredVerdict) error {
	index := b.operationWriting(written, verdict.Block)
	if index < 0 {
		return &ErrInvalidOp{Field: "ops", Reason: verdict.Refusal.Error()}
	}
	return stampOperation(index, &ErrInvalidOp{Field: writtenField(ops[index]), Reason: verdict.Refusal.Error()})
}

// operationWriting is the index of the first operation whose own text went into the block of
// written carrying blockID or into a block inside it, 0 for a one-operation batch, and -1 where no
// operation's did. A batch of more operations knows which blocks each one wrote text into
// (editBatch.written); one operation's are not read, since every write of its batch is its own.
func (b editBatch) operationWriting(written pmdoc.ValidDocument, blockID string) int {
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

// writtenField is the field holding what op writes into the document, which a refusal of the text
// the batch stores names (storedRefusal): a replace's with, an insert's markdown, a retype's type,
// a delete's find or block, and the block every other operation moves or cuts.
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

// editReadBackBound is how many characters an edit's read-back may hold, each Unicode code point
// one whatever its script and however many bytes of UTF-8 it takes: the unit the line closing a
// read-back that reached it counts in (ReadBackCutLine). The bound is the server's, so every
// caller of the edits route reads a bounded field, rather than each command bounding what it
// prints for itself.
const editReadBackBound = 2000

// readBack is what the batch wrote, for the person or agent who reads the edit's answer: the
// markdown of each of the document's own blocks that the written tree holds and the tree before
// the batch did not, or holds with other content or in another place, in document order, and one
// line for each block the batch removed or emptied. A block the written tree still holds at any
// depth is never named removed: one a move took into a typed block, a list item or a quote is named
// as moved into that block, which reads back holding it, since its content changed
// (goneDocumentBlocks), and one a move took out of such a block onto the document's own level is
// named as moved rather than printed as new (INFRA-6228 R3, INFRA-4345 R13). A batch that left the
// document as it was reads back as nothing.
//
// written and markdown are the tree and exact rendering the edit stores.
// The response cuts changed blocks out of that rendering, with no second render.
//
// The blocks are the document's own, its root's children: a change inside a list or a table reads
// back as the list or the table the edit left, which is the markdown a caller would read the
// document for. Every block of both trees carries an id by then - the edit stamps the tree it
// starts from (stampSparseAskBlockIDs) and the caller stamps the tree it wrote (pmdoc.EnsureBlockIDs) -
// so the two sides are matched by id.
func (b editBatch) readBack(written pmdoc.ValidDocument) (string, error) {
	// The render reads the document the batch wrote, so a tree only the renderer refuses is the
	// document's own refusal (ErrDocOutsideSchema), which the route answers 409 DOC_SCHEMA, as
	// every other render of a document names it, and the render is counted as every other whole
	// render of a document is (documentMarkdownValidWithOffsets).
	markdown, offsets, err := documentMarkdownValidWithOffsets(written)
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
func (b editBatch) readBackOf(written pmdoc.ValidDocument, markdown string, offsets []pmdoc.BlockOffset) (string, error) {
	match := matchReadBackBlocks(b.beforeTree, written.Node(), b.blockIDNamer(), b.moveBlocks)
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
			// A block with nothing left in it renders as nothing, so it is named rather than
			// printed: emptied where the document held it before, and empty where the batch
			// wrote it with no content of its own.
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
	written *pmdoc.Node
	before  *pmdoc.Node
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
	// name gives a top-level child carrying no id of its own the id the live document holds
	// there, which is an unfilled stand-in of a sparse document (blockIDNamer).
	name blockIDNamer
}

// matchReadBackBlocks matches the document's own blocks on either side of the batch
// (readBackMatch). name gives an untouched stand-in of a sparse document the block id the live
// document carries there, so a move is named after the block it stands behind whether or not the
// edit read that block. moveBlocks is every block a move operation of the batch names
// (editBatch.moveBlocks).
func matchReadBackBlocks(before, written *pmdoc.Node, name blockIDNamer, moveBlocks map[string]bool) readBackMatch {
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
		return len(m.written.Children)
	}
	return len(m.after)
}

// at is the index-th of the written tree's own blocks and the node that block is compared with:
// the one the tree before the batch held under its id among its own blocks (kept), or, for a
// block a move took out of another block (nested), the last child carrying its id of the block
// that held it there (lastChildWithID), which is nil where that block holds none.
func (m readBackMatch) at(index int) (block documentBlock, prior *pmdoc.Node, kept, nested bool) {
	if m.inPlace {
		child := m.written.Children[index]
		return documentBlock{id: namedBlockID(child, m.name), node: child}, m.before.Children[index], true, false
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
func blockIDsStandAlike(before, written *pmdoc.Node, name blockIDNamer) bool {
	if before == nil || written == nil || len(before.Children) != len(written.Children) {
		return false
	}
	for index, child := range written.Children {
		id := namedBlockID(child, name)
		was := namedBlockID(before.Children[index], name)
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

// nestedBlockParents is the block holding each block of tree that stands below the root, by the
// block's id: the block it is a child of. It records only the ids of wanted, the ones its caller
// looks up, and is nil, reading no tree, where wanted holds none. Where tree carries an id twice,
// the parent of the last block carrying it is the one recorded.
func nestedBlockParents(tree *pmdoc.Node, wanted map[string]struct{}) map[string]*pmdoc.Node {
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
	if tree != nil {
		for _, child := range tree.Children {
			walk(child)
		}
	}
	return parents
}

// lastChildWithID is the last child of parent carrying id, the block nestedBlockParents records
// parent for, or nil where parent holds none.
func lastChildWithID(parent *pmdoc.Node, id string) *pmdoc.Node {
	var found *pmdoc.Node
	for _, child := range parent.Children {
		if child.ID() == id {
			found = child
		}
	}
	return found
}

// movesBelowTheRoot are the lines naming each block a move operation of the batch names
// (moveBlocks) that stands below the root both in before, the tree before the batch, and in
// written, under another block than before: moved into the block now holding it, by the id of the
// written tree's own block it stands in, after which a read-back names it. A listing of the
// document's own blocks shows only the two blocks such a move left and joined (INFRA-4345 R13: a
// move's result line names the block the operation moved). A block whose old and new holders
// carry no id is named by neither.
func movesBelowTheRoot(before, written *pmdoc.Node, moveBlocks map[string]bool) map[string][]readBackEntry {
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
	for _, top := range written.Children {
		walk(top, top)
	}
	return lines
}

// documentBlock is one of a document's own blocks: the node and the id it carries.
type documentBlock struct {
	id   string
	node *pmdoc.Node
}

// named is the one line a read-back gives a block it prints no markdown for: the block, its type
// and what the batch did to it.
func (b documentBlock) named(did string) readBackEntry {
	return readBackEntry{text: b.id + " " + b.node.Type + ": " + did, named: true}
}

// readBackEntry is one entry of a read-back: a block's markdown, which the document holds, or,
// named, the line naming a block the batch removed, left empty or moved, which is no text of it.
type readBackEntry struct {
	text  string
	named bool
}

// blockIDNamer answers the block id of a top-level child that carries none of its own: an
// unfilled stand-in of an agent edit's sparse document, whose block the edit never read
// (sparseBatch.blockIDOfStandIn). It is nil for a tree read whole, where every block carries its
// own id.
type blockIDNamer func(block *pmdoc.Node) string

// namedBlockID is the id child carries, or the one name gives it where it carries none.
func namedBlockID(child *pmdoc.Node, name blockIDNamer) string {
	if id := child.ID(); id != "" {
		return id
	}
	if name == nil {
		return ""
	}
	return name(child)
}

// documentBlockNodes are the document's own blocks, its root's children, in document order. A
// child carrying no id is named by name, the live document's own ids for a sparse document's
// stand-ins, and left out where that names none either: nothing can match it against the other
// tree.
func documentBlockNodes(tree *pmdoc.Node, name blockIDNamer) []documentBlock {
	if tree == nil {
		return nil
	}
	blocks := make([]documentBlock, 0, len(tree.Children))
	for _, child := range tree.Children {
		if id := namedBlockID(child, name); id != "" {
			blocks = append(blocks, documentBlock{id: id, node: child})
		}
	}
	return blocks
}

// goneDocumentBlocks are the lines naming the blocks of before that no longer stand among
// written's own blocks, its root's children, placed where they stood: first is the run that stood
// before any block the write kept as one of the document's own, and after holds, for each such
// block, the run that stood behind it. A read-back names them there, so it reads in document
// order. standing is the block ids of written's own blocks. A block that written holds nowhere is
// named removed. One that written holds below its root, which a move took into a typed block, a
// list item or a quote, is named as moved into the block holding it, never as removed, since the
// document holds it, and is no place to name removed blocks after: the block it landed in reads
// back holding it, since that block's content changed (INFRA-6228 R3, INFRA-4345 R13).
func goneDocumentBlocks(before []documentBlock, standing map[string]struct{}, written *pmdoc.Node) (first []readBackEntry, after map[string][]readBackEntry) {
	after = map[string][]readBackEntry{}
	// nested is the block holding each block of before that stands among written's own no longer
	// and that written holds below its root; where every block of before still stands, written is
	// not read.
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

// movedDocumentBlocks are the blocks of after, the written tree's own, that stand in another
// place than before, the tree before the batch, had them: the ones left over once the longest run
// of them that is still in the document's old order is taken out (longestRunInOrder). Taking that
// run as the blocks that stayed is what makes one block moved past two others one move and not
// two. A block a move operation of the batch names (moveBlocks) is left out of that run, so the
// block the caller moved is the one named, where a run of equal length could have taken it as the
// one that stayed and named its neighbour instead (INFRA-4345 R13); it is moved where the block
// before it is another than before the batch. A block whose id before holds twice stands where
// the last of them does.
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

// longestRunInOrder is which positions of places belong to one longest strictly rising run of it,
// found by patience sorting: tails holds, for each length of run, the position of the smallest
// value ending such a run, and back the position each one follows.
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

// boundedReadBack joins entries, one blank line between them, within editReadBackBound characters:
// it writes them in document order until the bound, cuts the markdown the bound falls in between
// two characters, and ends with the line saying what the read-back leaves unshown
// (ReadBackCutLine). A line naming a block the bound falls in is left out whole, since a part of
// it names no block. The room that closing line needs is taken off the bound first, measured at
// the largest counts it could name, so the whole field holds the bound whatever the counts turn
// out to be.
func boundedReadBack(entries []readBackEntry) string {
	// length counts the characters the whole field would hold, and size its bytes, which the
	// builder is grown to. characters and blocks count the markdown of the blocks and lines the
	// lines naming a block; as entries are kept, each then counts what is left for the closing
	// line to name.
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

// ReadBackCutLine closes a read-back that reached editReadBackBound. It names the read-back and
// never the document: the read-back is only the answer's echo of what the edit wrote, so a line
// saying the edit cut text reads as text the edit lost. characters and blocks count the markdown
// the read-back leaves unshown - the rest of the block the bound falls in and every block after
// it - which the document holds. lines counts the lines naming a block the edit removed, left empty
// or moved that it leaves unshown, which it names apart: the document holds no removed block, and
// an agent told it holds every block left unshown would read its delete as not done. It is exported
// so a caller's test reads the line this package writes rather than a copy of its wording.
func ReadBackCutLine(characters, blocks, lines int) string {
	// A part is left out where it counts nothing, and a count of one takes the singular - its
	// noun, its verb and, for the characters, "it" - which is shorter, so boundedReadBack's room
	// for the line, measured at the most it could name, still holds: each block left unshown
	// leaves at least one of its characters unshown, so the characters reach none only with the
	// blocks, which leaves their part out.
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

// plural is noun for count, with an s for any count but one.
func plural(count int, noun string) string {
	if count == 1 {
		return noun
	}
	return noun + "s"
}

// agree is one for a count of one and other for any other count: a verb or a pronoun agreeing
// with the count of its subject.
func agree(count int, one, other string) string {
	if count == 1 {
		return one
	}
	return other
}

// batchTree is a tree an edit batch works on, beside the one validation it pays for: the first
// step that needs a validated tree validates it, and every later step over that same tree takes
// the held result, its refusal included, so an edit validates each of its trees once rather than
// once a call (pmdoc.ValidDocument). Nothing changes a tree while a batchTree holds it: the
// operations copy, so each operation's output is a new tree and a new batchTree, and the stamp an
// edit makes (stampSparseAskBlockIDs) runs before the batch starts.
//
// It also holds the quote finder over that tree, which flattens the tree's text once for every
// quote the batch resolves against it (pmdoc.QuoteFinder), and, for an agent edit's batch, the
// sparse document that tree is a change of (sparseBatch): there the locators stream the live
// document rather than flattening a tree, and each block an operation names is read as it is
// named.
type batchTree struct {
	node   *pmdoc.Node
	valid  pmdoc.ValidDocument
	err    error
	done   bool
	quotes *pmdoc.QuoteFinder
	// sparse holds the unread stand-ins this batch shares with the live document.
	sparse *sparseBatch
	// wrote is the ids of the blocks the batch's inserts and moves wrote before this tree, nil for
	// none: a delete of a block keeps those inside it where it stood (resolveDelete).
	wrote map[string]struct{}
}

func newBatchTree(node *pmdoc.Node) *batchTree {
	return &batchTree{node: node}
}

// next is the tree one operation left, which keeps this tree's sparse document: the operations
// of one batch share every stand-in they did not touch.
func (t *batchTree) next(node *pmdoc.Node, ids []string) *batchTree {
	wrote := t.wrote
	if len(ids) > 0 {
		wrote = make(map[string]struct{}, len(t.wrote)+len(ids))
		maps.Copy(wrote, t.wrote)
		for _, id := range ids {
			wrote[id] = struct{}{}
		}
	}
	return &batchTree{node: node, sparse: t.sparse, wrote: wrote}
}

// sparseBatchTree is the tree an agent edit's batch starts from: the sparse document itself,
// whose children are the stand-ins every tree of the batch shares.
func sparseBatchTree(sparse *sparseBatch) *batchTree {
	return &batchTree{node: sparse.doc, sparse: sparse}
}

// validated is the tree as a validated document. operation names the step that first needed it,
// which pmdoc.ValidateDocument's refusal of a tree that is no document names; every edit path
// hands this a document read off the live fork, so only a caller that does not refuses.
func (t *batchTree) validated(operation string) (pmdoc.ValidDocument, error) {
	if !t.done {
		t.done = true
		if t.sparse != nil {
			t.valid, t.err = t.sparse.layout.ValidateSparseDocument(t.node, operation)
		} else {
			t.valid, t.err = pmdoc.ValidateDocument(t.node, operation)
		}
	}
	return t.valid, t.err
}

// finder is the quote finder over the tree, made on first use: a batch resolving several quotes
// against one tree flattens its text once. Sparse lookups call this only for the
// whole-finder refusal path; successful streaming lookups retain their sparse tree.
func (t *batchTree) finder() (*pmdoc.QuoteFinder, error) {
	if t.quotes == nil {
		if t.sparse != nil {
			if err := t.sparse.fillAll(); err != nil {
				return nil, err
			}
			t.done, t.valid, t.err = false, pmdoc.ValidDocument{}, nil
		}
		valid, err := t.validated("FindQuote")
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
		return t.sparse.locator(t.node), nil
	}
	quotes, err := t.finder()
	if err != nil {
		return nil, err
	}
	valid, err := t.validated("FindHeading")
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
	return t.sparse.fillRange(t.node, r)
}

// readWritten reads every block the operation's result marks changed or inserted that the batch
// has not read: a move leaves an untouched block standing where the change reads it as a
// deletion and an insertion, and only a block the edit read can be written back.
func (t *batchTree) readWritten(next *pmdoc.Node) error {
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
	return t.sparse.fillBlock(t.node, blockID, last)
}

// sameMoveContent compares a move's reordered blocks without treating an unread
// stand-in as different content. A move preserves the root's attributes and marks.
// Only differing pairs need their content, and the first unequal pair ends the read.
func (t *batchTree) sameMoveContent(next *pmdoc.Node) (bool, error) {
	if len(next.Children) != len(t.node.Children) {
		return false, nil
	}
	for index, after := range next.Children {
		before := t.node.Children[index]
		if before == after {
			continue
		}
		for _, block := range []*pmdoc.Node{before, after} {
			if block.Unfilled() {
				live, _ := block.LiveIndex()
				if err := t.sparse.fill(live); err != nil {
					return false, err
				}
			}
		}
		if !before.Equal(after) {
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
	return tableIndex(t.node, blockID, axis, raw)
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
func (t *batchTree) retypeBlock(blockID, blockType string, attributes map[string]any) (*pmdoc.Node, error) {
	if err := t.needBlock(blockID, false); err != nil {
		return nil, err
	}
	if t.sparse == nil {
		return pmdoc.RetypeBlock(t.node, blockID, blockType, attributes)
	}
	valid, err := t.validated("RetypeBlock")
	if err != nil {
		return nil, err
	}
	return valid.RetypeBlock(blockID, blockType, attributes)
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
	return t.node, nil
}

// parseFragment reads an operation's markdown against the elements the current document holds,
// including staged elements in untouched blocks. The sparse layout records those elements, so
// the parser need not read their blocks. Without a layout the whole tree supplies that context.
func (t *batchTree) parseFragment(markdown string, opensDocument bool, parent string, budget *pmdoc.WriteBudget) (*pmdoc.Node, error) {
	live := t.node
	if t.sparse != nil {
		if t.sparse.layout != nil {
			return t.sparse.layout.ParseSparseFragment(markdown, opensDocument, parent, budget, live)
		}
		var err error
		if live, err = t.wholeNode(); err != nil {
			return nil, err
		}
	}
	if parent != "" {
		return pmdoc.ParseFragmentInto(markdown, parent, budget, live)
	}
	return pmdoc.ParseFragmentHolding(markdown, opensDocument, budget, live)
}

// repeatedBlockID is the refusal of an operation that would leave one block id on two blocks:
// over a whole tree pmdoc's own walk, and over an agent edit's sparse document the same verdict
// taken with the live document's census for the blocks the batch did not read
// (pmdoc.RepeatedBlockIDSparse). next is the tree the operation left and named what it wrote.
func (t *batchTree) repeatedBlockID(next, named *pmdoc.Node) error {
	if t.sparse == nil {
		return pmdoc.RepeatedBlockID(t.node, next, named)
	}
	return pmdoc.RepeatedBlockIDSparse(t.node, next, named, t.sparse.census)
}

// refuseMisreadWrite is the refusal of a write the document would read back as another document:
// over a whole tree pmdoc's own render and parse of both, and over an agent edit's sparse
// document the layout's per-block read-back of the blocks the operation changed
// (pmdoc.Layout.RefuseMisreadWrite). A batch whose write holds no layout has nothing to take the
// per-block verdict over, so it fills the sparse document and takes the whole verdict.
func (t *batchTree) refuseMisreadWrite(next *pmdoc.Node) error {
	if t.sparse == nil {
		return pmdoc.RefuseMisreadWrite(t.node, next)
	}
	// The layout describes the document the batch started from, and the runs are the change
	// from that document to this operation's result, so the blocks it reads are the blocks the
	// batch touched. Where they say the write reads back as written, that is the whole check's
	// own nil (pmdoc.Layout.RefuseMisreadWrite).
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
	done := wholeRenderAt("RefuseMisreadWrite", wholeCauseBlocksUndecided)
	defer done()
	return pmdoc.RefuseMisreadWrite(t.node, next)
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
func (t *batchTree) agreeWithReadBack(before pmdoc.ValidDocument, after *pmdoc.Node, found matchBlocks, with string) *pmdoc.Node {
	if t.sparse == nil {
		return settleAccepted(before, after, found, with)
	}
	out, decided := t.sparse.layout.AgreeWithReadBackFromBlocks(before.Node(), after, found.first, found.lastAfter(after), with != "")
	if decided {
		return out
	}
	if err := t.sparse.fillAll(); err != nil {
		return after
	}
	done := wholeRenderAt("AgreeWithReadBack", wholeCauseBlocksUndecided)
	defer done()
	return settleAccepted(before, after, found, with)
}

// applyBatch applies ops to start's tree, each operation to its predecessor's output, running
// validate before each. before is the token of start's tree when the caller has already encoded
// that tree (checkEditPrecondition) or streamed it from the live document (ApplyOps), and "" when
// it has not, where the batch encodes it itself: the token leaves out block identity, so the
// stamp between the two (stampSparseAskBlockIDs) cannot change it, and a conditional edit encodes its
// tree once for the check and both runs of its batch. An agent edit's batch always takes it,
// since a sparse document holds no block to encode.
//
// The batch is one caller write, so its operations' markdown and table rows spend one table-padding
// budget; each run of a batch - a conditional one runs to check its anchors and preconditions as
// well as to apply - takes its own, so no run charges the batch's padding twice. What the batch
// leaves is weighed against what one upload may hold where it is written (refuseGrowth).
//
// Each operation reads the document as the operations before it left it, and none removes or
// changes a block it does not name: a delete of a block removes all it holds but the blocks an
// earlier insert of the batch wrote into it, which stay where it stood (resolveDelete). An
// operation whose block an earlier `delete {block:…}` removed, that block or one inside it, is
// refused naming that delete (removedBlockError); one whose block, quote or heading is gone
// otherwise is refused as a target the document does not hold.
func applyBatch(start *batchTree, ops []model.EditOp, validate operationValidator, before string) (editBatch, error) {
	batch, err := runBatch(start, ops, validate, before, blockReadBacks{})
	if err == nil {
		return batch, nil
	}
	var refusal *ErrInsertDoesNotFit
	if errors.As(err, &refusal) && refusal.operation != nil {
		refusal.tryPlacementRetries(start, ops, *refusal.operation, before)
	}
	return batch, err
}

// placementRetry is the trial of one anchor a placement refusal names that passed the batch's own
// checks (tryPlacementRetries): the batch with the refused operation anchored there, what that
// batch wrote, and the written tree validated, as the route stores it.
type placementRetry struct {
	ops   []model.EditOp
	batch editBatch
	valid pmdoc.ValidDocument
}

// tryPlacementRetries gives each anchor an independent batch budget and read-backs. The original
// validator may record snapshots or advance an index, so trials leave its state untouched; the
// service repeats the applicable guard checks independently in qualifyPlacementRetries. Calling
// runBatch rather than applyBatch prevents a trial refusal from recursively generating advice.
//
// The service judges and writes each trial's tree whole once the speculation that reads an agent
// edit's blocks has ended (qualifyPlacementRetries), so a sparse batch has every block it did not
// read filled here first, on this refusal's path alone, and its trials run over that whole tree.
// A sparse document whose blocks cannot be read tries no anchor, so its refusal names none.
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
		batch, err := runBatch(newBatchTree(start.node), retry, nil, before, blockReadBacks{})
		if err != nil {
			return nil, err
		}
		if batch, err = settleBatchTree(batch); err != nil {
			return nil, err
		}
		valid, err := pmdoc.ValidateDocument(batch.tree, "EncodeTokenJSON")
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

// settleBatchTree is batch with the tree it wrote as the route stores it, the derived attributes
// of its changed lists and table cells settled from the read-backs its checks made
// (pmdoc.SettleDerived) and its blocks given ids, or the refusal of an ask that tree leaves
// breaking its rules (validateEditedAskBlocks), compared with the tree the batch started from.
// The write of a batch (finishBatch) and the trial of an anchor its refusal names
// (tryPlacementRetries) both settle a batch here.
func settleBatchTree(batch editBatch) (editBatch, error) {
	batch.tree = pmdoc.SettleDerived(batch.beforeTree, batch.tree, batch.backs.of)
	if batch.sparse != nil {
		if _, err := pmdoc.EnsureBlockIDsSparse(batch.tree, batch.sparse.census); err != nil {
			return editBatch{}, err
		}
	} else {
		pmdoc.EnsureBlockIDs(batch.tree)
	}
	if err := validateEditedAskBlocks(batch.beforeTree, batch.tree); err != nil {
		return editBatch{}, &ErrInvalidAskBlock{Reason: err}
	}
	return batch, nil
}

// runBatch is applyBatch with backs, the read-back of each document-level block the run's checks
// have read (blockReadBacks), which every operation of the run shares and the batch keeps
// (editBatch.backs): the block an operation lands in is the very node the operation before it left
// there, so n replaces in one block read it back n+1 times rather than twice each. A nil backs
// runs none of the checks that read what an operation wrote back, for a run over trees a run of the
// same batch has judged already (requirePreconditionCoverage).
func runBatch(start *batchTree, ops []model.EditOp, validate operationValidator, before string, backs blockReadBacks) (editBatch, error) {
	tree := start
	beforeTree := start.node
	budget := pmdoc.NewWriteBudget()
	if before == "" {
		valid, err := tree.validated("EncodeTokenJSON")
		if err != nil {
			return editBatch{}, err
		}
		if before, err = validToken(valid); err != nil {
			return editBatch{}, err
		}
	}
	removed := make(map[string]batchRemoval)
	var unchanged []int
	written := make([]operationWrite, len(ops))
	// Which blocks each operation wrote, told apart only when there is more than one operation to
	// tell apart: blockText is every block's own inline content, carried forward operation by
	// operation so each is compared with the tree its predecessor left rather than with the
	// batch's input. A walk of a thousand-block tree per operation is real work on the
	// uncontended path, and a one-operation batch needs none of it (editBatch.writes).
	tellOperationsApart := len(ops) > 1
	var blockText map[string]string
	if tellOperationsApart && tree.sparse == nil {
		blockText = pmdoc.BlockText(tree.node)
	}
	for index, op := range ops {
		// validate and the write read one operation: the one whose text is in line feeds alone.
		op = withLineFeeds(op)
		if removal, alreadyRemoved := removed[op.Block]; op.Block != "" && alreadyRemoved {
			return editBatch{}, stampOperation(index, removedBlockError(op.Block, removal))
		}
		if validate != nil {
			if err := validate(tree, op); err != nil {
				return editBatch{}, stampOperation(index, err)
			}
		}
		// A delete is resolved once, and both the write and the blocks this batch records as
		// removed are read from that one resolution (deleteOperation).
		var deleted deleteTarget
		var next *pmdoc.Node
		var err error
		if op.Op == "delete" {
			deleted, next, err = deleteOperation(tree, op)
		} else {
			next, err = applyOperation(tree, op, budget, backs)
		}
		if err != nil {
			return editBatch{}, stampOperation(index, err)
		}
		equal := next.Equal(tree.node)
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
				blockText = pmdoc.BlockText(tree.node)
			}
			prior := blockText
			written[index].ids, blockText = pmdoc.BlocksGainingText(blockText, next)
			// The blocks an insert or a move wrote, which a later delete of a block holding them
			// keeps (resolveDelete): an insert's are the ones its output holds and its input did
			// not, read from the two block-text maps this comparison already walks for, and a
			// move's the block it moved and every block inside it. Only a later operation reads
			// them.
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
		// A delete by block records every block it removed, so a later operation naming one is
		// refused naming that delete; the blocks it kept are none of them.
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
		tree:       tree.node,
		beforeTree: beforeTree,
		before:     before,
		unchanged:  unchanged,
		operations: len(ops),
		written:    written,
		sparse:     start.sparse,
		moveBlocks: moveBlocks,
		backs:      backs,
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

// tableRowMarks and tableColumnMarks are the marks a row or column deletion would remove, read
// over the batch's one validation of its tree (batchTree.validated): the pmdoc functions they
// replaced validated that tree for themselves, and refuse a tree that is no document with the
// same words this validation gives it.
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

// prevalidateOperations is prevalidateTableOperations over a tree read whole, used for a cold
// document and by this package's tests (edits_test.go). The batch takes its token from that tree.
func (s *Service) prevalidateOperations(ctx context.Context, artifactID string, tree *pmdoc.Node, ops []model.EditOp) ([]tableAnchorSnapshot, error) {
	return s.prevalidateTableOperations(ctx, artifactID, newBatchTree(tree), ops, "")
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
		index, err = tableIndex(tree.node, op.Block, "row", op.Index)
		if err == nil {
			marks, err = tableRowMarks(tree, op.Block, index)
		}
		axis = "row"
	case "delete_column":
		if op.Block == "" {
			return nil
		}
		index, err = tableIndex(tree.node, op.Block, "column", op.Index)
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

// tableAnchorRecordsQuery lists the mark ids that the asks and comments anchored on the document
// bound to $1 record, among the marks bound to $2. Each arm finds its table's rows through that
// table's anchor index (anchorTarget.anchoredOn), so neither arm scans a table that holds every
// ask or comment of the instance. The text is built once, at start: it carries no value of its
// own, and pgx caches a prepared plan per statement text.
var tableAnchorRecordsQuery = `
		select anchor->>'mark_id' from asks
		where ` + asksAnchorTarget.anchoredOn() + ` and anchor->>'mark_id' = any($2::text[])
		union
		select anchor->>'mark_id' from comments
		where ` + commentsAnchorTarget.anchoredOn() + ` and anchor->>'mark_id' = any($2::text[])
	`

// tableAnchorMarkIDs are the ids of the marks a table anchor can record: an ask's, a comment's
// and a suggestion's. A mark of any other type is recorded on no row, so it is left out and the
// two readers below answer at once when nothing is left.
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

// verifyTableAnchors re-derives each table deletion's marks over start, the document the write's
// own transaction holds, and refuses the batch where they are no longer the marks the
// prevalidation read (prevalidateTableOperations). It makes no placement trials (runBatch, not
// applyBatch): a placement refusal here means the document changed between the two reads, so no
// anchor can be promised under unchanged state.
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
	}, before, blockReadBacks{})
	if err != nil {
		return err
	}
	if index != len(snapshots) {
		return &ErrInvalidOp{Field: "index", Reason: "table anchors changed during validation; retry"}
	}
	return nil
}

// activeTableAnchorsQuery names every open ask and unresolved comment that is anchored on the
// document bound to $1 and records one of the marks bound to $2 - the anchors an edit would
// take with the table row it removes. Each arm finds its table's rows through that table's
// anchor index (anchorTarget.anchoredOn) and holds the row open by that table's own predicate
// (anchorTarget.open), and the text is built once, as tableAnchorRecordsQuery's is.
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

// withLineFeeds is op with every text it writes - a replace's with, an insert's markdown, whether
// it becomes blocks or table rows, and a retype's attributes - in line feeds alone
// (pmdoc.LineFeeds), as it reaches the document. applyBatch gives each operation them before
// anything reads it, so an operation's guard and its write read the same text.
func withLineFeeds(op model.EditOp) model.EditOp {
	op.With = pmdoc.LineFeeds(op.With)
	op.Markdown = pmdoc.LineFeeds(op.Markdown)
	op.Attributes = pmdoc.LineFeedAttrs(op.Attributes)
	return op
}

// applyOperation applies op, its text in line feeds alone (withLineFeeds), to tree, padding the
// tables and table rows it writes on budget, its batch's. A delete is deleteOperation's. Every
// pmdoc call of it that would validate the tree takes the batch's one validation of it instead
// (batchTree). backs is its run's read-backs (runBatch): nil runs none of the checks that read
// what the operation wrote back, which a run of the same batch over the same trees made already.
func applyOperation(tree *batchTree, op model.EditOp, budget *pmdoc.WriteBudget, backs blockReadBacks) (*pmdoc.Node, error) {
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
		// Rows first, judged against the target table's width; the block path below reads the
		// fragment as a document of its own, whose tables are its own. What is stored is the
		// document's rendering, so rows that leave it reading back otherwise than it did are
		// refused, as the block path's markdown is below (INFRA-4345 R20). A run that judges
		// nothing (nil backs), a guard's coverage check (requirePreconditionCoverage), leaves the
		// read-back to the write's own run, which judged the rows already.
		if out, inserted, err := valid.InsertTableRows(target, op.Markdown, after, budget); err != nil || inserted {
			if err == nil && backs != nil {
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
		// An anchor on a block lands the insert beside that block among the children of its own
		// parent - the innermost typed block, list item or blockquote holding it - or of the
		// document where none does (pmdoc.ValidDocument.BlockBoundary), so markdown anchored on a
		// requirement's paragraph is that requirement's, and markdown anchored on a list item's
		// text is that item's.
		var boundary pmdoc.Boundary
		if anchor != "start" && anchor != "end" {
			if boundary, err = valid.BlockBoundary(target, after); err != nil {
				return nil, err
			}
			position = boundary.Position
		}
		// A document with nothing in it holds one empty paragraph, which the insert takes the place
		// of rather than leaving an empty line beside what it writes, so it lands at the start.
		empty := pmdoc.EmptyDocument(tree.node)
		at := pmdoc.Range{From: position, To: position}
		if empty {
			at = pmdoc.Range{From: 0, To: pmdoc.Size(tree.node)}
		}
		// A reading stands nowhere at a document's level, so markdown landing inside a typed block
		// is read as that block's content (pmdoc.ParseFragmentInto): a reading anchored beside a
		// decision's reading is read where it lands. Front matter opens only the document's start,
		// so only markdown read at the document's level reads it.
		var with *pmdoc.Node
		if boundary.Holder != nil && pmdoc.IsTypedBlock(boundary.Holder.Type) {
			with, err = uploadedInput(tree.parseFragment(op.Markdown, false, boundary.Holder.Type, budget))
		} else {
			with, err = uploadedInput(tree.parseFragment(op.Markdown, opensDocument(tree.node, at.From), "", budget))
		}
		if err != nil {
			return nil, invalidMarkdownOp("markdown", err)
		}
		// List content anchored inside a list joins that list instead: beside the item the anchor
		// stands in, or as the first or last item of the list whose own block it is
		// (pmdoc.ValidDocument.ListBoundary), unless a typed block or a quote between the list and
		// the anchor holds it, as it holds a paragraph. A fragment that is list content holds no
		// front matter, so the reading above is the same wherever it lands, and an empty document
		// holds no list for it to join.
		if anchor != "start" && anchor != "end" && pmdoc.ListContent(with) {
			if boundary, err = valid.ListBoundary(target, after); err != nil {
				return nil, err
			}
			if !empty {
				at = pmdoc.Range{From: boundary.Position, To: boundary.Position}
			}
		}
		// An id the markdown names on a block the document already carries is refused wherever the
		// markdown lands, so it is refused before the anchor is weighed, and no refusal of the
		// anchor names one where the same edit is refused for that id. Outside an empty document,
		// whose one paragraph the markdown takes the place of (writeInsert judges that write), the
		// write holds the document's blocks and the markdown's beside them.
		if !empty {
			if err := tree.repeatedBlockID(&pmdoc.Node{Type: "doc", Children: slices.Concat(tree.node.Children, with.Children)}, with); err != nil {
				return nil, &ErrInvalidOp{Field: "markdown", Reason: err.Error()}
			}
		}
		if err := insertDoesNotFit(boundary, with, anchorField(after), anchor); err != nil {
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
		var out *pmdoc.Node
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
		// A move lands where an insert anchored there lands (pmdoc.ValidDocument.MoveBlock): beside
		// the anchor's block, inside that block's own parent - the innermost typed block, list item
		// or blockquote holding it - or among the document's blocks, so a block moved beside a
		// requirement's paragraph is that requirement's. A list item it names joins the innermost
		// list holding the anchor instead. The document edges are empty ranges, and the move lands on
		// the edge they name.
		switch anchor {
		case "start":
			after = false
		case "end":
			after = true
		}
		valid, err := tree.validated("MoveBlock")
		var out *pmdoc.Node
		if err == nil {
			if err = tree.needBlock(op.Block, false); err == nil {
				out, err = valid.MoveBlock(op.Block, target, after)
			}
		}
		err = blockNotFound(tree, op, "block", op.Block, err)
		// A move and an insert share placement refusals, so both receive the batch's operation
		// trials and the service's store qualification.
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

// refuseOptionMovedOutOfOpenAsk refuses a move of the block carrying id out of the options of its
// open owner in before (openAskHolding), naming the owner: the move would take the option from the
// list a person answers from, and the ask record would stop listing it. The move stands where the
// block's owner in after is the same block and keeps every direct option (keepsDirectOptions), so
// a move within the owner's options stands, and a move into another waiting block's options, an
// outer one's included, or under another option is refused. A move of a block whose owner is not
// open, or that has none, stands.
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

// keepsDirectOptions reports whether every direct option of a waiting block in before is still a
// direct option of it in after. The ask record lists only the direct items of the block's option
// list (parseAskBlock), so a move that takes one into a sub-list under another option, or the
// whole option list under one, takes it off the options a person answers from; a move that adds
// one, such as a sub-item's promotion, keeps them all.
func keepsDirectOptions(before, after *pmdoc.Node) bool {
	kept := directOptions(after)
	for _, id := range directOptions(before) {
		if !slices.Contains(kept, id) {
			return false
		}
	}
	return true
}

// directOptions is the ids of the direct items of block's own option lists.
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

// openAskHolding is the owner of the block of tree carrying id (optionOwner) where that owner is
// open, else nil.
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

// optionOwner is the block of tree whose options hold the block carrying id, whatever its state:
// the nearest block above it of a type the installed manifest makes wait on a person
// (pmdoc.TypeWaitsOnPerson) with a bullet list between the two, the block itself counted as the
// list when it is one. A waiting block nested in an option owns its own options, while its
// question is content of the outer block's option: where a waiting block holds the block outside a
// list, the walk goes on up. It is nil where no block carries id or no such block stands above it.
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

// pathToBlock is the nodes of tree from tree down to the block carrying id, both included, or nil
// where no block carries id.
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

// listItemSelected is the id of the list item a find's list marker selected (resolveEditQuote's
// byMarker), whose text r lies in at, the textblock findEditQuote found it in: the marker selects
// an item by its first paragraph (pmdoc.QuoteFinder.FindListItem), so the item is that
// paragraph's parent.
func listItemSelected(at pmdoc.TextblockAt, r pmdoc.Range) (string, error) {
	if len(at.Ancestors) == 0 || at.Ancestors[0].Type != "list_item" || at.Ancestors[0].ID() == "" {
		return "", fmt.Errorf("%w: no list item carrying a block id holds the text a list marker selected at %d", pmdoc.ErrSchema, r.From)
	}
	return at.Ancestors[0].ID(), nil
}

// deleteTarget is what a delete removes, as resolveDelete reads it over the tree the delete
// applies to: a block, with the ids of the blocks that delete takes with it, or a run of text.
type deleteTarget struct {
	// field is the operation field the target was written in, which its refusals name: "block",
	// or "find", whose text or whose list marker selected it.
	field string
	// block is the id of the block the delete removes whole - the block it names, or the list item
	// its find's marker selected - and "" for a delete of text.
	block string
	// held is the ids the delete of block removes: that block's and those of every block inside
	// it but the blocks an earlier insert or move of the batch wrote there, which stay where it
	// stood (pmdoc.ValidDocument.DeleteBlockKeeping).
	held map[string]struct{}
	// text is the range of the text a find matched: the text a delete of text removes, or the
	// text of the item a find's marker selected.
	text pmdoc.Range
}

// deleteOperation writes the delete op over tree, and answers what it removed, the one reading of
// it (resolveDelete) that the batch records (applyBatch). A delete naming into, which is an
// insert's alone (intoBlock), or naming both a block and a find, is refused before either is
// read. A block guard reads such a delete by its block (operationPreconditionBlocks), so a guarded
// one naming a block the document does not carry is refused naming that block.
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

// resolveDelete is what the delete op removes from tree, the one reading of it that the write
// (deleteOperation), the block guard (deletePreconditionBlocks) and the batch's record of removed
// blocks (applyBatch) all take, so none of them can disagree with another on what goes. A find
// whose list marker selected an item removes that item, as the marker selects it: all its text
// and the items nested in it; so a link the find spells is weighed over all of the item's text
// (findEditQuote, removedText). A block removes what it holds but the blocks an earlier insert or
// move of the batch wrote inside it: list content an insert joined to the list it was anchored on,
// a paragraph an insert wrote into a typed block, a block a move put there. A block a replace wrote
// in place of text, or under the id of a typed block it rewrote, is no insert's, and goes with the
// block holding it; so does everything inside a block an insert or a move wrote, which is that
// block's own. A delete naming both a block and a find is read by its block; the write refuses it
// first (deleteOperation).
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

// heldDelete is the delete of the block blockID names, written in field of op, with the ids it
// removes (deleteTarget.held).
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

// applyDelete writes the delete op of target (resolveDelete) over tree.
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

// deleteHeldBlock deletes target's block, and keeps where it stood the blocks inside it the
// delete does not remove (deleteTarget.held).
func deleteHeldBlock(tree *batchTree, op model.EditOp, target deleteTarget) (*pmdoc.Node, error) {
	valid, err := tree.validated("DeleteBlock")
	if err != nil {
		return nil, invalidSchemaOp(target.field, err)
	}
	out, err := valid.DeleteBlockKeeping(target.block, target.held)
	// A kept block that stands only inside the block that held it - a decision's or an ask's
	// reading - stands nowhere outside such a block, so no write puts it there.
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

// anchorOf returns the one anchor beside a block an insert or a move names, after or before. An
// insert that names neither goes into a block, which intoBlock reads, or is refused naming all
// three.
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

// intoBlock is the block an insert's into names and whether the operation names one. into puts
// the insert's markdown inside that block, after its last child, where after and before put it
// beside one, so it takes `block:<id>` alone, and an insert names it alone of the three: into on
// another operation, beside after or before, or naming a quote, a heading or a document edge is
// refused naming into.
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

// insertInto is an insert whose into names the block its markdown closes (pmdoc.InsertInto): the
// markdown is read as content of that block's type, not as a document of its own, so one insert
// into a decision's or an answered ask's block writes a reading of it, which stands nowhere at a
// document's level. The checks every insert gets run on what it leaves: a block id the markdown
// repeats and a document that reads back otherwise here, and a reading in an ask that holds no
// answer on the write path (refuseReadingsWithoutAnswers). backs is its run's read-backs
// (runBatch): nil leaves the read-back to the run of the same batch that made it.
func insertInto(tree *batchTree, op model.EditOp, blockID string, budget *pmdoc.WriteBudget, backs blockReadBacks) (*pmdoc.Node, error) {
	valid, err := tree.validated("InsertInto")
	if err != nil {
		return nil, invalidSchemaOp("markdown", err)
	}
	if err := tree.needBlock(blockID, false); err != nil {
		return nil, blockNotFound(tree, op, "into", blockID, err)
	}
	out, with, err := valid.InsertInto(blockID, func(parent string) (*pmdoc.Node, error) {
		fragment, err := uploadedInput(tree.parseFragment(op.Markdown, false, parent, budget))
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
	// What is stored is the document's rendering, as for every insert, and a run that judges
	// nothing (nil backs) leaves its read-back to the run that did.
	if backs == nil {
		return out, nil
	}
	if err := tree.refuseMisreadWrite(out); err != nil {
		return nil, invalidSchemaOp("markdown", err)
	}
	return out, nil
}

// anchorField names the operation field an anchor came from, for the errors it produces.
func anchorField(after bool) string {
	if after {
		return "after"
	}
	return "before"
}

// replacementMarkdown resolves `with` against the marker the matched block already renders.
// The marked line is the matched block's own first line, so a `with` that opens with the block's
// own marker would write that marker twice (`## ##`, `7. 7\.`, `4. 4\.`, `-    - `). A heading
// rename is one shape that keeps working: `find` carried the marker through the match, so an
// identical one in `with` is the block's, and it is dropped. A list item a `find`'s marker
// selected (byMarker, resolveEditQuote) is the other. Every other repetition is refused, and a
// marker of a different kind stays the literal text it has always been.
func replacementMarkdown(tree *pmdoc.Node, r pmdoc.Range, find, with string, byMarker bool) (text string, level int, err error) {
	own, ok := pmdoc.MarkerAt(tree, r.From)
	if !ok || own.Kind == pmdoc.MarkerNone {
		return with, 0, nil
	}
	written, width := pmdoc.LeadingBlockMarker(with)
	if written.Kind != own.Kind {
		return with, 0, nil
	}
	// A `find` that carried the heading's own marker is renaming that heading, so the marker in
	// `with` is the block's and is dropped. A different level applies only when `find` named the
	// block's actual level: the caller has then shown they know what it is. `# ` is the documented
	// level-blind way to select a heading, so a generic `find` renames the text and keeps the
	// level it selected.
	if own.Kind == pmdoc.MarkerHeading && pmdoc.HeadingMarker(find) != "" {
		selector, _ := pmdoc.LeadingBlockMarker(find)
		if selector.Level == own.Level && written.Level != own.Level {
			return with[width:], written.Level, nil
		}
		return with[width:], 0, nil
	}
	// A list item the `find`'s own marker selected (the find matched no text as written) is
	// renamed as a heading is, so the marker in `with`, of the item's kind as the selection
	// required, is the item's and is dropped. The item keeps its number: a list numbers its items
	// by place. A `find` that matched as text carried its marker as text, and selected nothing.
	if byMarker {
		text := with[width:]
		bare := text
		// A box opening the text is the item's checkbox only on a task item, as the tick below
		// reads it; on a plain item it is text.
		if _, found, boxWidth := pmdoc.LeadingTaskCheckbox(text); found && pmdoc.TaskItemAt(tree, r.From) {
			bare = text[boxWidth:]
		}
		// A with that is the marker alone would empty the item's text with no word of it, which
		// an empty with does on purpose.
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

// escapedMarkerExample is the caller's own text with a backslash before the character that makes
// its opening a marker, which is how prose that merely looks like one (`1999. was a year`) is
// written as text. Everything else, the separator the marker needs included, stays as written: an
// example the caller cannot paste back verbatim teaches the wrong escape.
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

// invalidSchemaOp reports a tree operation that would leave a container outside
// its content rule as an invalid operation on the field that named the target.
func invalidSchemaOp(field string, err error) error {
	if errors.Is(err, pmdoc.ErrSchema) {
		return &ErrInvalidOp{Field: field, Reason: err.Error()}
	}
	return err
}

// invalidBlockPointerOp reports a batch introducing a block pointer to a block of a type its
// attribute does not allow (pmdoc.ErrBlockPointer) as an invalid operation on its attributes, as
// the route's other attribute refusals are.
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

// quoteInOneTextblock resolves quote through the batch's locator (resolveEditQuote), fills the
// selected blocks, and refuses a match that reaches past one textblock (quoteSpansBlocks). spelled
// is the markup the quote spells over its match (pmdoc.Spelling), and byMarker reports that its
// leading list marker selected the item it matched. An insert's or a move's anchor resolves here
// alone: it names a place, not text to change, so it finds its block whatever it spells a link
// with and whatever span's edge it crosses, and the link stays as the document holds it. A find
// resolves here and is then weighed against the spans it crosses (findEditQuote).
func quoteInOneTextblock(tree *batchTree, field, quote string, occurrence *int) (r pmdoc.Range, spelled pmdoc.Spelling, byMarker bool, err error) {
	r, spelled, byMarker, err = resolveEditQuote(tree, field, quote, occurrence)
	if err != nil {
		return pmdoc.Range{}, pmdoc.Spelling{}, false, err
	}
	if err := tree.located(r); err != nil {
		return pmdoc.Range{}, pmdoc.Spelling{}, false, err
	}
	at, contained := pmdoc.ContainingTextblock(tree.node, r.From)
	if !contained || r.To > at.Content.To {
		return pmdoc.Range{}, pmdoc.Spelling{}, false, quoteSpansBlocks(tree, field, quote, r)
	}
	return r, spelled, byMarker, nil
}

// findEditQuote resolves op's find, a replace's or a delete's (quoteInOneTextblock), and refuses
// one that crosses a marked span (pmdoc.TextblockAt.CrossedSpan) over the text op removes there
// (removedText). at is the textblock its match lies in, which a replace writes in and a list
// marker's delete reads its item from; spelled is the markup the find spells over its match, so a
// replace reads its find as markup only where the finder did; and byMarker reports that the
// find's leading list marker selected the item it matched. The write and the block guard each
// resolve a find here, so they read it the same way.
//
// A find names text to change: a link the edit removes whole must be spelled as it is wherever
// the find spells it, since the edit would remove a link another writer may have changed; a find
// that cuts a link written as its own text is refused, since the rest of the link would keep the
// address its text no longer shows; and a replace's find, whose with is written over its match, is
// refused for crossing any span's edge besides. A replace's find is refused before its with is:
// where the find crosses a span, the with is read as the write reads it, for the marks its text
// carries beside a part of a bold or italic span the find leaves on a space (crossedSpan), and a
// with that reading refuses is weighed as text that carries none, so the find's refusal comes
// first. The refusal names the find that covers the text it named, selects as it does and is taken
// there (ErrFindCrossesSpan).
func findEditQuote(tree *batchTree, op model.EditOp) (r pmdoc.Range, at pmdoc.TextblockAt, spelled pmdoc.Spelling, byMarker bool, err error) {
	r, spelled, byMarker, err = quoteInOneTextblock(tree, "find", op.Find, op.Occurrence)
	if err != nil {
		return pmdoc.Range{}, pmdoc.TextblockAt{}, pmdoc.Spelling{}, false, err
	}
	at, _ = pmdoc.ContainingTextblock(tree.node, r.From)
	if err := refuseCrossing(tree, at, op, r, removedText(at, r, op.Op == "replace", byMarker), spelled, byMarker); err != nil {
		return pmdoc.Range{}, pmdoc.TextblockAt{}, pmdoc.Spelling{}, false, err
	}
	return r, at, spelled, byMarker, nil
}

// refuseCrossing is the refusal of op's find where it crosses a marked span over removed, the text
// op removes there (pmdoc.TextblockAt.CrossedSpan), text being written over its match where op is
// a replace, and nil where it crosses none. The find matched r in the textblock at, spelling
// spelled over it, and selected the item r opens where byMarker says its list marker did. The
// refusal names the find to send in its place (findKeepingRange), or else the span that stops
// every find and what of it the find leaves on a space.
func refuseCrossing(tree *batchTree, at pmdoc.TextblockAt, op model.EditOp, r, removed pmdoc.Range, spelled pmdoc.Spelling, byMarker bool) error {
	writes := op.Op == "replace"
	span, crossing, written := crossedSpan(tree, at, op, r, removed, spelled, byMarker)
	if crossing == pmdoc.CrossesNoSpan {
		return nil
	}
	// CrossedSpan answers the first span the find crosses, which may be another than a link
	// written as its own text that the find cuts too: an italic span over the link, a bold span
	// before it. Every find that keeps the text this one named holds each such link whole, or it
	// is refused for that link in turn, so the refusal is for those links and says why the find it
	// names covers more than this one did.
	refusal := &ErrFindCrossesSpan{Quote: op.Find, Writes: writes}
	cut := at.CutLinksWrittenAsItsText(r, removed)
	if len(cut) > 0 {
		// The span CrossedSpan answered, or one past it, may be a link the find spells with
		// another URL or title, which the edit removes whole: the refusal says so as well, and the
		// find it names writes that link as it is.
		if another, found := at.AnotherLink(r, removed, spelled); found {
			refusal.Another = another
		}
		span, crossing = cut[0], pmdoc.CutsLinkWrittenAsItsText
	}
	refusal.Span, refusal.Crossing, refusal.Cut = span, crossing, cut
	// named is the text the find to send names, and kept what its op removes there: the refused
	// find's, and with them the whole of each link written as its own text that the find cuts.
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
		// A link written as its own text has no markup but the text it shows, so the find named
		// writes it as that text, matched as written, though FindOver writes an email address as
		// an explicit link. Where that find would be refused for another span it crosses, the find
		// named spells each span's markup instead. A find that spells no other link would remove
		// Another, which the refused find took for another link, so it is never named alone.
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
	// blockedWritten is the text the replace writes over the find that crosses Blocked.
	var blockedWritten pmdoc.Written
	for index, quote := range quotes {
		// A find whose list marker selected its item is named with that marker, the text after it
		// being what the marker made it match (pmdoc.ParseListItemQuote), so the find named selects
		// that item too and the edit removes what the refused one would have.
		if byMarker && quote != "" {
			quote = strings.TrimSuffix(op.Find, pmdoc.ParseListItemQuote(op.Find).Text) + quote
		}
		if refusal.Own, blocked, blocking, blockedWritten = findKeepingRange(tree, at, op, quote, named, kept, byMarker); refusal.Own.Quote != "" {
			// A second quote is the find spelling each span's markup, the text alone refused;
			// a find that writes Another as it is spells that link's markup.
			refusal.OwnSpellsMarkup = index > 0 || refusal.Another.Mark.Type != ""
			return refusal
		}
	}
	if blocked.Mark.Type == "" {
		blocked, blocking, blockedWritten = span, crossing, written
	}
	refusal.Blocked, refusal.Blocking = blocked, blocking
	// Blocked is a span the find named crosses or splits, so text written over that find lands
	// outside it, and KeptOnSpace weighs what of it that text leaves beside a character that does
	// not join it. A delete writes no text over its find, and crosses only links.
	if writes {
		refusal.Kept = at.KeptOnSpace(blocked.Mark, blocked.Range, named, blockedWritten)
	}
	return refusal
}

// crossedSpan is the first span op's find crosses where it matched r in the textblock at, spelling
// spelled, over removed, the text op removes there, and why (pmdoc.TextblockAt.CrossedSpan); and
// written, the text a replace writes over r as its write gives it (writtenOver), zero for a delete,
// which writes none. byMarker says the find's list marker selected the item r opens.
//
// The with is read only where the find crosses a span. The find is weighed first as written over
// by inline text that carries no mark, which crosses every span any text crosses: the marks written
// text carries can only join to it a part of a bold or italic span that would meet it at a space,
// which keeps that span whole, and blocks, in a textblock that carries a block id, only drop the
// whitespace beside the find, which ends or starts such a part off a space
// (pmdoc.TextblockAt.KeptOnSpace). Where that weigh crosses no span,
// no text crosses one, and where it crosses one for another reason than such a part, the with
// changes nothing; otherwise the find is weighed again under the text the with writes.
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

// writtenOver is the text op, a replace, writes over r, the match its find made in the textblock
// at spelling spelled, as KeptOnSpace weighs it (pmdoc.TextblockAt.WrittenBy): the with read and
// marked as applyReplace writes it on the inline path (readReplacementWith, inlineReplacement,
// markInlineReplacement), so its first and last characters carry the marks the write gives them,
// their own and those of each span they land inside, weighed in the order the renderer writes
// them. byMarker says the find's list marker selected the item r opens. A with of blocks is written
// outside the textblock, which its write splits where it removes r and the whitespace beside r that
// it drops (blockReplacementRemoves): no part of a span meets it, and each part ends or starts
// where that split leaves it (pmdoc.BlocksOver). A with the write refuses writes nothing: it is
// weighed as text that carries no mark, which is refused wherever any text is.
//
// The parse spends a budget of its own, as readReplacementWith's does: the batch's budget is
// charged by the parse whose tree the document keeps, and this one only weighs the find.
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
	with, err := inlineReplacement(read.markdown, edgesOf(at, r), pmdoc.NewWriteBudget())
	if err != nil {
		return pmdoc.Written{}
	}
	markInlineReplacement(tree, r, with, spelled)
	return at.WrittenBy(with.Children[0].Children)
}

// removedText is the text of the textblock at that op removes where its find matched r there, as
// far as the find decides it, writes saying op is a replace and byMarker that the find's list
// marker selected the item at opens. A delete so selected removes that whole item
// (resolveDelete), so all of at's text: the rest of the item's text lies in other blocks, which
// the find spells nothing of. Every other op removes r: a delete of text removes r, and where r
// is all of a textblock's text, the textblock with it, and the list item, list or quote that
// leaves empty (pmdoc.ValidDocument.DeleteTextblock), none of which holds text r does not; and a
// replace writes over r, and where its with is blocks, which it reads after its find, drops the
// whitespace beside r too (blockReplacementRemoves).
func removedText(at pmdoc.TextblockAt, r pmdoc.Range, writes, byMarker bool) pmdoc.Range {
	if byMarker && !writes {
		return at.Content
	}
	return r
}

// blockReplacementRemoves is the text of the textblock at that a replace whose with is blocks
// removes where its find matched r: r, and the whitespace the split leaves beside r, which the
// write drops whether or not the textblock carries an id, since the settlement finds the halves
// of one with none where the splice left them (splitHalves, INFRA-4345 R6). It is the one place
// that decides that whitespace: the find is weighed over this range (refuseCrossing), and the
// write cuts exactly it (settleBlockReplacement).
func blockReplacementRemoves(at pmdoc.TextblockAt, r pmdoc.Range) (pmdoc.Range, error) {
	return at.SpaceBeside(r, markdownSpace)
}

// findKeepingRange is quote as a find to send in place of op's, which matched r in the textblock
// at, where op removes removed: quote, with the occurrence at which it matches r, where it matches
// r there, selects as the refused find did, and is taken there; and zero where none of its matches
// is r or it would be refused. It names the occurrence where op's find named one or quote matches
// more than once: a quote that spells each span the document holds over its match matches only
// where the text holds those spans, so it may count r at another place than the refused find did.
// byMarker says the refused find's list marker selected the item r opens, so quote opens with that
// marker, and its occurrence counts the items it selects (pmdoc.QuoteFinder.FindListItem). blocked
// is the span quote crosses where it matches r and is refused there, blocking why it crosses it,
// and written the text op writes over quote there (crossedSpan), and all three are zero otherwise.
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
	// The find named is resolved as the op resolves its find: it must match r and select a list
	// item exactly where the refused find did, so the op removes the same text, removed, the same
	// item where the delete removes one, and cross no span there under the with op writes over it.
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

// quoteSpansBlocks is the refusal of quote, written in field, whose match r reaches past one
// textblock. When it starts in one table cell and ends in another, it names both cells.
func quoteSpansBlocks(tree *batchTree, field, quote string, r pmdoc.Range) error {
	refusal := &ErrQuoteSpansBlocks{Quote: quote, Field: field}
	first, startsInCell := tableCellAt(tree.node, r.From)
	last, endsInCell := tableCellAt(tree.node, r.To)
	if startsInCell && endsInCell && first != last {
		refusal.Cells = []string{pmdoc.TextContent(first), pmdoc.TextContent(last)}
	}
	return refusal
}

// resolveEditQuote resolves quote as text the document holds, reporting the markup the quote
// spells over its match in spelled. A quote that opens with a list item's marker and matches no
// text as written (pmdoc.QuoteFinder.FindWritten) selects the items of that kind of list whose
// text starts with the rest (pmdoc.QuoteFinder.FindListItem), reporting that in byMarker, before
// it is read as markdown: that reading takes the marker for list syntax and drops it. The selection
// is a document edit's alone: a comment's or an ask's quote is text the document held, so its
// marker is text.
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
		// A selection the occurrence overshoots, or that several items answer, is the quote's
		// answer; a selection of nothing leaves the quote to its reading as markdown.
		if !matchedNothing(selectErr) {
			return pmdoc.Range{}, pmdoc.Spelling{}, false, describeQuoteError(tree, field, quote, selectErr)
		}
	}
	if r, spelled, err = finder.FindSpelling(quote, occurrence, nil); err == nil {
		return r, spelled, false, nil
	}
	return pmdoc.Range{}, pmdoc.Spelling{}, false, describeQuoteError(tree, field, quote, err)
}

// matchedNothing reports whether err is a quote finder's miss of a quote that matches nowhere,
// rather than an occurrence past its matches, an ambiguity, or a tree the finder cannot read.
func matchedNothing(err error) bool {
	var missing *pmdoc.ErrQuoteNotFound
	return errors.As(err, &missing) && missing.Matches == 0
}

// describeQuoteError dresses a quote finder's refusal of quote, written in field, for the caller.
// The words name what the document holds - the nearest blocks, the table row a quote spanning
// cells matched - so an agent edit's batch reads the blocks it has not read before it dresses
// one (batchTree.wholeNode), so the diagnostic sees every candidate block.
func describeQuoteError(tree *batchTree, field, quote string, err error) error {
	node, nodeErr := tree.wholeNode()
	if nodeErr != nil {
		return err
	}
	var missing *pmdoc.ErrQuoteNotFound
	if errors.As(err, &missing) {
		if delimiter, unbalanced := pmdoc.UnbalancedInlineMark(quote); unbalanced {
			// The quote may simply be wrong about the text and merely carry an odd delimiter, so
			// the nearest blocks that would fix an ordinary miss stay in the message.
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

// tableRowQuoted reads a quote that matched nothing as a table row written in markdown
// (cellQuoteParts) and finds, in one walk of the document, the first row in document order holding
// a run of consecutive cells that each hold their part (cellHolds). It answers those cells' texts,
// one per part and in the parts' order. A quote of fewer than two parts runs across no cell
// boundary, and one whose parts no run of one row's cells holds answers none: either miss reads as
// any other.
func tableRowQuoted(doc *pmdoc.Node, quote string) []string {
	parts := cellQuoteParts(quote)
	if len(parts) < 2 {
		return nil
	}
	// Each part as the text its cell would show, its inline markdown (emphasis, links, code)
	// rendered, read once rather than once a cell.
	shown := make([]string, len(parts))
	for index, part := range parts {
		shown[index] = renderedInlineText(part)
	}
	var cells []string
	// Walk stops at the first false, so a row that holds no run returns true and the walk goes on;
	// its cells, visited next, are no rows and are passed over.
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

// cellHolds reports whether a cell's text holds part, a piece of a quote, or shown, the text that
// piece renders as, each compared with every run of whitespace as one space. An empty part, the
// space between two adjacent pipes, is an empty cell and holds only one.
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

// renderedInlineText is the text inline markdown renders as - `*a*` is `a`, `[x](u)` is `x` - or
// the markdown itself when the parser refuses it.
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

// cellQuoteParts is quote split as a markdown table row is split into cells: at every pipe after an
// even run of backslashes (none included), inside code spans and links too, since a row ends a cell
// there (pmdoc's splitAtEvenEscapedPipes). Each part is trimmed and kept as the markdown its cell
// would hold: a pipe after an odd run is the pipe a cell holds, its escape taken off, and every
// other backslash stays for the cell's inline parse. An empty part between two pipes is an empty cell and is kept; the empty text
// before a leading pipe and after a trailing one is no cell and is dropped. A quote with no such
// pipe is no row, and has no parts.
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
		// The row takes only the escape of its own pipe: an odd run's last backslash goes with
		// the pipe it escapes, and every other backslash stays markdown for the cell's inline
		// parse (renderedInlineText) to read, as the table parser leaves it.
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
	// The text before a leading pipe and after a trailing one is no cell.
	if parts[0] == "" {
		parts = parts[1:]
	}
	if len(parts) > 0 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	return parts
}

// tableCellAt is the paragraph of the table cell whose content holds position, and reports false
// when position is in no table cell's paragraph.
func tableCellAt(doc *pmdoc.Node, position int) (*pmdoc.Node, bool) {
	at, ok := pmdoc.ContainingTextblock(doc, position)
	if !ok || len(at.Ancestors) == 0 {
		return nil, false
	}
	if parent := at.Ancestors[0].Type; parent != "table_cell" && parent != "table_header" {
		return nil, false
	}
	return at.Node, true
}

// insertTarget is the range anchor, an insert's or a move's written in field of op, names. A quote
// anchor resolves in one textblock (quoteInOneTextblock) - one reaching across two table cells
// otherwise lies inside the table, and would land the insert or the moved block beside it - and
// finds its block whatever it spells a link with, since it names a place and changes no text.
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

// refuseUnreadableReplacement refuses a replace that makes the document-level block it lands in
// unreadable: one the parser read back before the replace and refuses after it. What markdown
// reads as a block depends on where the text lands, so the rendered block decides it rather than
// the replacement alone: `<div>x</div>` over a whole paragraph, at a list item's start or after a
// hard break opens an HTML block the Proof schema does not carry, while the same HTML inside a
// line, a table cell or a heading is inline HTML and is kept. A block that was already unreadable,
// or another block that is, is no reason to refuse this replace. backs holds the read-back of each
// block it reads, which the replace's other check of the same blocks shares (blockReadBacks).
func refuseUnreadableReplacement(before pmdoc.ValidDocument, after *pmdoc.Node, found matchBlocks, with string, backs blockReadBacks) error {
	_, unreadable, err := replacementBroke(before.Node(), after, found, backs.read)
	if err != nil || unreadable == nil {
		return err
	}
	return &ErrInvalidOp{Field: "with", Reason: unreadableReason(with, unreadable)}
}

// refuseReshapedReplacement refuses a replace whose text the document reads back as blocks of
// another shape where it lands: a heading and a table cell are written on one line, so a line
// break inside a code span or inline HTML there ends the block, as a hard break would
// (hasHardBreak), and the document reads back a heading and a paragraph, or a row as two rows.
func refuseReshapedReplacement(before pmdoc.ValidDocument, after *pmdoc.Node, found matchBlocks, with string, backs blockReadBacks) error {
	_, reshaped, err := replacementBroke(before.Node(), after, found, backs.shape)
	if err != nil || reshaped == nil {
		return err
	}
	return &ErrInvalidOp{Field: "with", Reason: fmt.Sprintf(
		"with %q is text the document reads back as another block where it lands (%v); write it inside a line of text",
		with, reshaped,
	)}
}

// refuseCodePipeInTableCell refuses a write that adds, to the document-level blocks it changed
// (matchedBlocks), code in a table cell whose text holds a `|` after an odd run of backslashes
// (pmdoc.TableCodePipes): no markdown of a cell writes that code, so what the document stored would
// read back otherwise. A replace's `with` is read as a paragraph's text, where `\|` in code is the
// code's text, and a delete can cut code down to it. Such code a browser edit already left in those
// blocks is no reason to refuse the write, so a document holding it still takes writes, the one
// that rewrites that code to hold no such `|` among them; code the write adds beside it is. What
// the blocks held before and hold after are compared by the code's text, counted, since a write can
// move a cell to another row, and the refusal names the first code after that the blocks did not
// hold before. field is the field the refusal names, opening the words it opens with and value
// what the caller sent, which the refusal quotes after them, and advice what the caller can do
// beside what pmdoc's refusal says, or "". An error from pmdoc, a panic (pmdoc.ErrPanic), is
// pmdoc's bug, and is the error.
func refuseCodePipeInTableCell(before pmdoc.ValidDocument, after *pmdoc.Node, found matchBlocks, field, opening, value, advice string) error {
	beforeTree := before.Node()
	first, last, lastAfter := found.first, found.last, found.lastAfter(after)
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

// unreadableReason says why a replace left its block unreadable and what to do instead, by cause.
func unreadableReason(with string, unreadable error) string {
	if errors.Is(unreadable, pmdoc.ErrBlockHTML) {
		return fmt.Sprintf(
			"with %q is HTML that opens a block where it lands, and the Proof schema carries no block HTML; keep the HTML inside a line, where it opens no block",
			with,
		)
	}
	return fmt.Sprintf("with %q leaves markdown the document cannot read back where it lands (%v); write it inside a line of text, or insert the block you mean as its own block", with, unreadable)
}

// withoutDroppedEdgeSpace is the text a replace writes over r, its match in the textblock at: with,
// but without the white space it opens with where find opens with that same white space and the
// matched text does not, and likewise at its end. The normalized and markdown steps of the find
// cascade compare a find without its edge white space (pmdoc's normalizedRanges), so their match
// leaves out the white space the find named, which stays in the text beside the match, and the
// with, which keeps its own beside the text it continues (continueText), was written next to it: a
// find and a with that each opened with one space stored `build.  Today` over `build. Today`. Only
// what is written changes, so a find matches what it matched before. A match that holds the edge
// white space, as the exact step's does, takes the with whole; so does an edge whose white space
// differs between find and with, which names no rule, and a with of white space alone, which would
// leave nothing to write.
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

// matchedText is the text r covers in the textblock at, which holds all of r, as it holds a find's
// match (findEditQuote). An inline node that is no text, a hard break or an image, is written as
// U+FFFC, so one at an edge of the match is no white space there.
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

// applyReplace writes a replace's `with` over the text its `find` matched, on budget, the batch's.
// The `with` goes one of two ways, and the arm stands apart from the operation switch because the
// two ways meet again in the steps that follow the splice: a `with` naming blocks of its own is
// written as blocks over the match (blockReplacement), and one of a single paragraph continues the
// textblock the match sits in (inlineReplacement). Which way it goes is readReplacementWith's,
// whose reading the block guard takes too (rewrittenTypedBlock).
func applyReplace(tree *batchTree, op model.EditOp, budget *pmdoc.WriteBudget, backs blockReadBacks) (*pmdoc.Node, error) {
	if op.Find == "" {
		return nil, invalidOp("find")
	}
	// A replace that names no with, or carries a member replace does not take, is refused by
	// the edit route before the batch reaches here (api.replaceFieldsRefusal), since only the
	// request body says which members a replace named.
	//
	// A find that crosses a marked span's edge is refused here, before its with is written
	// (findEditQuote): the text written over it would land outside the span, so a link it covered
	// would go with its URL, and a span it cut to end on a space beside text that does not join it
	// would be written with character references (`**Sami said&#32;**loud`). A find that spells
	// the span's own markup over all of the span's text it covers, the whole span or the part of it
	// the find covers, replaces that markup instead. A find over part of a link written as its own
	// text is refused too, whatever it spells: the link would keep, over the with or beside it, the
	// address its text no longer shows (`2` over the `1` of `https://a.example/1`). A with of
	// blocks removes the whitespace beside the find too, so the find is weighed again over that
	// text once the with is read.
	r, at, spelled, byMarker, err := findEditQuote(tree, op)
	if err != nil {
		return nil, err
	}
	code := at.Node.Type == "code_block"
	var with *pmdoc.Node
	// blocks says `with` names blocks of its own, which are written over the match by the
	// rules the fit applies (blockReplacement), where one paragraph of text continues the
	// textblock the match sits in (inlineReplacement).
	blocks := false
	level := 0
	var tick *bool
	// removed is the text a with of blocks removes (blockReplacementRemoves): the find is weighed
	// again over it, and the write cuts exactly it (settleBlockReplacement).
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
			// The blocks split the textblock at r, and the write drops the whitespace the split
			// leaves beside r, so a link whose text beyond r is that whitespace alone goes whole:
			// it must be spelled as it is wherever the find spells it.
			if removed, err = blockReplacementRemoves(at, r); err != nil {
				return nil, err
			}
			if err := refuseCrossing(tree, at, op, r, removed, spelled, byMarker); err != nil {
				return nil, err
			}
			// The blocks the document keeps are the second parse's, the one the batch pays for.
			if with, err = uploadedInput(tree.parseFragment(read.markdown, opensDocument(tree.node, r.From), "", budget)); err != nil {
				return nil, invalidMarkdownOp("with", err)
			}
		} else if with, err = inlineReplacement(read.markdown, edgesOf(at, r), budget); err != nil {
			return nil, err
		}
	}
	// A textblock written on one line is a heading or a table cell, and the block path refuses
	// a match in either, so only an inline replacement can carry a break into one.
	if !blocks && hasHardBreak(with) && at.OneLine() {
		return nil, &ErrInvalidOp{Field: "with", Reason: fmt.Sprintf(
			"with %q carries a hard break, which a heading or a table cell cannot hold: it is written on one line, so the break would end the block there; write the text without the break, or insert a new block after this one",
			op.With,
		)}
	}
	// The text written over the match stays inside every ask and comment anchor the match lay
	// wholly inside, so each anchor's quote is still the whole text it covers. The inline path
	// writes one textblock's text and carries the anchors over all of it; the block path writes
	// blocks, and carries them on one block of what it writes (markBlockReplacement).
	//
	// The inline path's text stays inside every bold, italic, struck, link or code span the match
	// lay wholly inside too (pmdoc.MarksCovering), so the span stays whole: `said` replaced in
	// `**Sami said bold**` reads `**Sami answered bold**`, where text without the span's mark split
	// it and the split's edges were written as character references, `**Sami&#32;**&#97;nswered`.
	// Text that writes a mark of the span's type itself keeps its own (pmdoc.AddSpanMarks), and a
	// find that spells a span's markup over the whole match (`**Sami bold**`) leaves that mark to
	// the with (pmdoc.WithoutQuotedMarkup), which keeps it by writing it or drops it by leaving it
	// off; one that spells it over part of the match alone (`a **b** c` over `**a b c**`) keeps
	// the span. Only a find the finder read as markdown spells markup: one it matched as written
	// is text, so `2*3*4` in `*a 2\*3\*4 b*` keeps the italic. A link written as its own text has
	// no markup but that text, so a find over the whole of it leaves the link to the with however
	// the finder read it (pmdoc.WithoutWholeLinkWrittenAsItsText): an address in with is a link of
	// its own, and words are written with no link, never under a link to the old address.
	if blocks {
		anchors, _ := pmdoc.MarksCovering(tree.node, r)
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
		// A heading rename is one paragraph of text, since the block path refuses every match
		// in a heading, so the level is the inline path's alone.
		if err == nil && level != 0 {
			next, err = pmdoc.SetHeadingLevel(next, r.From, level)
		}
		if err != nil {
			return nil, err
		}
	}
	// A task item's box is set on the tree either path wrote: `done\n\n- a` over `- [ ] todo`
	// writes the item's text and a list under it, and the box is the item's own attribute
	// still.
	if tick != nil {
		if next, err = pmdoc.SetTaskChecked(next, r.From, *tick); err != nil {
			return nil, err
		}
	}
	// The document-level blocks the replace changed, found once over the tree it started from
	// and read by the settlement and by every refusal below, each of which found them for
	// itself before.
	found, err := matchedBlocks(valid, r)
	if err != nil {
		return nil, err
	}
	// What the block path wrote is settled and its block ids carried, on the tree the task
	// box was set on: the settlement removes children and moves every position after them,
	// so nothing that reads a position may run after it.
	if blocks {
		next = settleBlockReplacement(tree, valid, next, found, at, r, removed, with, op.With)
	}
	// The checks below judge what the replace wrote, which a run that judges nothing (nil backs)
	// leaves to the run that did. The two read-back checks read the blocks this replace changed,
	// and the block it lands in can hold the whole document's text: each block is rendered and
	// parsed once for the two, and once for the batch, since the block the next operation starts
	// from is the very node this one leaves (blockReadBacks). What the block path wrote is judged
	// after them, over the document as a whole (refuseWrittenBlocks).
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
		return next, nil
	}
	return next, refuseWrittenBlocks(tree, next, with)
}

// markInlineReplacement carries onto with, the text an inline replacement writes over r, the match
// a find made spelling spelled, the marks of the text r held (pmdoc.MarksCovering), as applyReplace
// says: each anchor r lay wholly inside, and each span r lay wholly inside but one whose markup the
// find spells over the whole match, or a link written as its own text that r covers whole, which
// with decides. The write and the weigh of the find (writtenOver) both mark the text here, so the
// weigh reads the marks the write gives it.
func markInlineReplacement(tree *batchTree, r pmdoc.Range, with *pmdoc.Node, spelled pmdoc.Spelling) {
	anchors, spans := pmdoc.MarksCovering(tree.node, r)
	pmdoc.AddMarks(with, anchors)
	pmdoc.AddSpanMarks(with, pmdoc.WithoutWholeLinkWrittenAsItsText(tree.node, pmdoc.WithoutQuotedMarkup(spans, spelled), r))
}

// replacementWith is a replace's `with` as readReplacementWith reads it over the match.
type replacementWith struct {
	// markdown is what the `with` writes: its text, less a marker the matched block renders
	// already (replacementMarkdown) and a checkbox that sets a task item's box (tick).
	markdown string
	// level is the heading level a heading rename sets, 0 for none.
	level int
	// tick is the task item's box the `with` sets, nil for none.
	tick *bool
	// blocks says the `with` names blocks of its own, and parsed is the parse that says so, read
	// as the parse left it rather than copied as an upload (asUploaded). It is nil where that
	// parse read HTML that opens a block, which goes to the inline path.
	blocks bool
	parsed *pmdoc.Node
}

// readReplacementWith reads op's `with` as the replace writes it over r, the match a find made in
// the textblock at, which is no code block's: the write (applyReplace) and the block guard
// (rewrittenTypedBlock) both take this one reading, so the blocks the guard asks for are the ones
// the `with` rewrites. byMarker reports that the find's list marker selected the item it matched.
func readReplacementWith(tree *batchTree, at pmdoc.TextblockAt, r pmdoc.Range, op model.EditOp, byMarker bool) (replacementWith, error) {
	// The text written over the match is the with less the edge white space the find named and
	// the match left beside it (withoutDroppedEdgeSpace); op.With stays as the caller sent it,
	// which the refusals quote.
	written := withoutDroppedEdgeSpace(op.Find, op.With, at, r)
	replacement, level, err := replacementMarkdown(tree.node, r, op.Find, written, byMarker)
	if err != nil {
		return replacementWith{}, err
	}
	read := replacementWith{level: level}
	// A task item's text replaced from its start by one opening with a checkbox is the item
	// being ticked (or unticked): the box is the item's `checked` attribute, not text, and
	// written as text it would read `- [ ] [x] …`. Elsewhere `[x] ` stays the literal text it
	// has always been.
	if r.From == at.Content.From && pmdoc.TaskItemAt(tree.node, r.From) {
		if checked, found, width := pmdoc.LeadingTaskCheckbox(replacement); found {
			if strings.TrimSpace(replacement[width:]) == "" {
				// The checkbox alone would tick the item and empty it, and an empty task item
				// renders as a plain `- ` (pmdoc/render.go), so the next version would lose the
				// task: the empty-text refusal LEGION-280 added to inlineReplacement must see the
				// whole `with`, not the text past the box.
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
	// `with` is read as markdown written into a document, as an insert's markdown is, so front
	// matter opens the document's start alone. A fragment of one paragraph, and the empty one an
	// empty `with` parses to, go to the inline path, which parses the text again: that path
	// carries the refusal of a `with` that renders to no text, the hard breaks, the whitespace at
	// the text's edges and the anchor marks it strips, and reusing this paragraph would change
	// all four. HTML the parser reads as a block goes there too: the Proof schema holds no block
	// of HTML, so that text names no block, and where it lands it is inline text, as it is today
	// (pmdoc's dropHTMLFlowLines), which the read-back refusals judge. Every other refusal of the
	// parse is the caller's to read, as an insert's markdown is: the parse's own refusal says
	// which, since the name uploadedInput gives it does not carry the refusal it wraps.
	//
	// This parse says which of the two ways the `with` goes and nothing else, so it spends a
	// budget of its own: the batch's budget is charged by the parse whose tree the document
	// keeps, the inline path's parse of the same text or the write's second parse. A write's
	// elements are counted across every parse of its markdown (pmdoc's elementCount), so charging
	// this parse as well would halve the `with` one operation may send. The cost is one uncharged
	// parse an operation, bounded by a budget of its own as every other parse is.
	parsed, err := tree.parseFragment(replacement, opensDocument(tree.node, r.From), "", pmdoc.NewWriteBudget())
	switch {
	case err == nil:
		// Which way the `with` goes is its blocks' types and nothing else.
		read.blocks = !pmdoc.EmptyDocument(parsed) && !isInlineDocument(parsed)
		read.parsed = parsed
	case !errors.Is(err, pmdoc.ErrBlockHTML):
		_, refusal := uploadedInput(parsed, err)
		return replacementWith{}, invalidMarkdownOp("with", refusal)
	}
	return read, nil
}

// inlineReplacement parses replace's `with` as one textblock's inline content, which is what a
// `with` of one paragraph writes: it continues the text around the match, so its edge whitespace
// is kept (continueText) and a leading list or heading marker is text, never a new block. A `with`
// that names blocks of its own is written by blockReplacement instead. Its ErrSchema refusal
// names the `with` as HTML that opens a block, which is true of the text it can be given and of
// no other: its caller must reach it only for a `with` the block parser (pmdoc.ParseFragmentHolding)
// refused with pmdoc.ErrBlockHTML, or read as one paragraph or as nothing, which is what
// applyReplace does. Text no such parse has sorted could reach that refusal as a footnote
// definition, a link reference definition or two paragraphs across a blank line, none of them
// HTML. The elements it makes are spent from budget, the batch's.
func inlineReplacement(markdown string, edges textEdges, budget *pmdoc.WriteBudget) (*pmdoc.Node, error) {
	inline, err := pmdoc.ParseInline(markdown, budget)
	if err != nil {
		if errors.Is(err, pmdoc.ErrSchema) {
			return nil, &ErrInvalidOp{Field: "with", Reason: fmt.Sprintf(
				"with %q is HTML that opens a block where it lands, and the Proof schema carries no block HTML, so the with writes one textblock's text, which the text beside the HTML is more than (%v); keep the HTML inside a line, where it opens no block, or insert the blocks you mean as blocks of their own",
				markdown, err,
			)}
		}
		return nil, err
	}
	// An empty `with` deletes the matched span on purpose, and is the only `with` that does:
	// whitespace alone, which the caller wrote and which renders to nothing, would splice nothing
	// over the match and silently delete the text they meant to replace (LEGION-280). A line
	// indented four spaces or a tab is a code block, which blockReplacement writes.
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

// blockReplacement writes the blocks a `with` names over the match, fitted by the rules
// pmdoc.ValidDocument.Splice applies, which are the rules of the editor a person reads the
// document in: blocks that enter a list become its items, and blocks a typed block can hold go
// inside it. Three places hold no block of their own, and a match in one is refused with the
// document unchanged, since the fit would write the blocks where that place stood or outside it.
func blockReplacement(valid pmdoc.ValidDocument, at pmdoc.TextblockAt, r pmdoc.Range, fragment *pmdoc.Node, with string) (*pmdoc.Node, error) {
	written := pmdoc.BlockNames(fragment.Children)
	if at.Node.Type == "heading" {
		return nil, &ErrInvalidOp{Field: "with", Reason: fmt.Sprintf(
			"with %q writes %s, and the match is in a heading, which holds one line of text and no block of its own; write the heading's new text alone, or insert the blocks after the heading",
			with, written,
		)}
	}
	// Where the fit does not refuse a cell itself, it lifts the blocks out of the table and
	// leaves it a cell short or splits it in two, so every cell is refused and not the refusing
	// cells alone.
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
	// A typed block whose content rule cannot hold the blocks keeps its other text and the blocks
	// stand outside it, which is the fit climbing out of that block. A `with` that rewrites the
	// block it lands in under that block's own id is that climb on purpose (pmdoc.RewritesBlock,
	// fitReplacement), and stands.
	holder := typedBlockHolder(at)
	if holder != nil && !pmdoc.RewritesBlock(fragment.Children, holder) && !holdsWrittenBlocks(next, holder, fragment) {
		return nil, &ErrInvalidOp{Field: "with", Reason: fmt.Sprintf(
			"with %q writes %s, and the %s holding the match cannot hold them, so they would stand outside it; write the new text as paragraphs, which the %s holds, or insert the blocks after it",
			with, written, holderName(holder), holderName(holder),
		)}
	}
	return next, nil
}

// markBlockReplacement carries the anchor marks covering the match onto the blocks a `with`
// names, before the fit writes them, as an accepted suggestion marks its replacement before its
// splice (applySuggestion). One block of what is written carries every mark: the first paragraph
// or heading the fragment holds (anchoredBlock). An anchor's mark covers a run of text, so marking
// every block would make one anchor out of a paragraph and the list beside it, and a code block
// holds text an ask's mark cannot cover.
//
// Where the match lies inside an anchor and the fragment holds no paragraph and no heading - a
// rule alone, a table alone - the operation is refused and the document is left as it was: the
// anchor quotes the words being rewritten, and the write would leave it nothing to quote. The
// same `with` where no anchor covers the match writes its rule or its table.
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

// anchoredBlock is the first paragraph or heading of a parsed `with` holding a run of text, in
// document order and at any depth, which for a list is its first item's paragraph. Where the
// fragment holds no such block it is nil.
//
// A block inside a table is passed over: a mark there covers one cell of a row, so the anchor
// would quote that cell's text rather than the words the write puts in the anchor's place. One
// holding no run of text is passed over as well, since the marks go on the runs of text under the
// block (pmdoc.AddMarks) and there are none, so the anchor would be lost without a word.
// Measured on 2026-11-11, a `with` of "#\n\n- a" writes a heading with no text and a list, and
// one of ":::callout{kind=\"note\" title=\"T\"}\n\n:::" a callout holding an empty paragraph.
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

// holdsTextRun reports whether node holds a run of text, which is what a mark covers.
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

// refuseWrittenBlocks runs over what the block path wrote the two guards every other path that
// writes blocks runs (the insert arm, an accepted suggestion). `with` reaches the document through
// the parse an insert's markdown reaches it through, so it can name a typed block's id, and it
// lands blocks beside blocks they are rendered and read back with.
//
// A `with` that rewrites the typed block it lands in under that block's own id names one block of
// the document still, so it passes both, as the fit and the third refusal of blockReplacement
// leave it standing.
func refuseWrittenBlocks(tree *batchTree, next, fragment *pmdoc.Node) error {
	if err := tree.repeatedBlockID(next, fragment); err != nil {
		return &ErrInvalidOp{Field: "with", Reason: err.Error()}
	}
	// What is stored is the document's rendering, so a write that leaves it reading back
	// otherwise would store another document than the one it wrote.
	return invalidSchemaOp("with", tree.refuseMisreadWrite(next))
}

// settleBlockReplacement settles what the block path wrote over the match and carries the block
// ids of the textblock it split, over the tree the splice made.
//
// The settlement is the accepted suggestion's (settleAccepted), with what removed, the text the
// replace removes (blockReplacementRemoves), holds beyond r cut off the inner edge of each half
// first (trimSplitEdges): the whitespace the split left there. Measured on 2026-11-11 over
// `Alpha beta gamma.`, a `with` of "beta\n\n- a\n- b" splices to
// "Alpha&#32;\n\nbeta\n\n- a\n- b\n\n&#32;gamma.\n" and pmdoc.AgreeWithReadBack leaves that
// string exactly as it is: it drops a changed child the renderer does not write that carries no
// block id, copies the spread of lists and items from their read-back, and never changes text.
// The inline path drops that same whitespace for itself (continueText), so this is the block path
// taking the rule it already follows.
//
// The ids follow the settlement, which drops an unwritten half only while that half carries no id
// of its own (carryReplacedBlockIDs). A textblock that carries no id, as a paragraph a browser
// wrote does until its settlement gives it one, has its halves found where the splice left them
// (splitHalves), so its edges are trimmed alike (INFRA-4345 R6).
func settleBlockReplacement(tree *batchTree, valid pmdoc.ValidDocument, next *pmdoc.Node, found matchBlocks, at pmdoc.TextblockAt, r, removed pmdoc.Range, fragment *pmdoc.Node, with string) *pmdoc.Node {
	held := at.Node.ID()
	trimSplitEdges(splitHalves(valid.Node(), next, found, at, r), r, removed)
	next = tree.agreeWithReadBack(valid, next, found, with)
	carryReplacedBlockIDs(next, found, held, fragment)
	return next
}

// splitHalves are the parts of the textblock at, the one the match r lay in, that the write left
// in next, in document order. The splice gives each half that textblock's id - measured on
// 2026-11-11, where `Alpha beta gamma.` split over `beta` left it on the first block and on the
// last - so a textblock carrying an id has its halves found by it (changedBlocksCarrying), and a
// match inside the text leaves two halves and one at an edge of it leaves one.
//
// A textblock that carries no id, as a paragraph a browser wrote does until its settlement gives
// it one, gives its halves none to find them by, so they are found where the splice left them:
// the textblock before the written blocks and the one after them (INFRA-4345 R6). Nothing before
// the match moved, so the part before it starts where the textblock did in before, the tree the
// write started from; nothing after it moved but by what the write added or took away, so the
// part after it ends where the textblock did, moved by that much. Each is taken only where it is
// a textblock of the split one's type that carries no id either, and where a part the match
// leaves is not found there, none is, so no block the write did not split is ever trimmed.
func splitHalves(before, next *pmdoc.Node, found matchBlocks, at pmdoc.TextblockAt, r pmdoc.Range) []*pmdoc.Node {
	if held := at.Node.ID(); held != "" {
		return changedBlocksCarrying(next, found, held)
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

// changedBlocksCarrying are the blocks carrying held among the document-level blocks the write
// changed (matchBlocks), in document order. Only those blocks are read, so a repeat of that id the
// document already carried elsewhere is left alone.
func changedBlocksCarrying(next *pmdoc.Node, found matchBlocks, held string) []*pmdoc.Node {
	var halves []*pmdoc.Node
	last := min(found.lastAfter(next), len(next.Children)-1)
	for index := found.first; index <= last; index++ {
		pmdoc.Walk(next.Children[index], func(node *pmdoc.Node) bool {
			if node.ID() == held {
				halves = append(halves, node)
			}
			return true
		})
	}
	return halves
}

// trimSplitEdges cuts what removed holds beyond r off the inner edge of each half the split left:
// the end of the part before the match, and the start of the part after it. That is the whitespace
// blockReplacementRemoves reads across adjacent text runs before r and after r, which the splice
// wrote as that half's trailing and leading runs. removed reaches past r only where text stands
// beside it, so it reaches before r only where a part before the match is left, which is then the
// first half, and after r only where a part after it is left, the last half.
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

// trimTextEnd cuts units UTF-16 units off the end of a textblock's trailing text runs, dropping
// each run that empties. The runs are the splice's own, written from the text it kept (pmdoc's
// inlineRange), so changing them changes no node of the tree the write started from.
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

// trimTextStart is trimTextEnd at a textblock's start.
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

// carryReplacedBlockIDs gives held, the id of the textblock the match lay in, to the first block
// in document order that still holds that textblock's text: the part before the match where one
// is left, the part after it where the match opened the text, and the block the write wrote first
// where it replaced the whole text and that block is a paragraph. Every other block the write
// left under held takes a fresh id, so no id names two blocks; the blocks the write wrote carry
// the ids their own parse minted. Where no block holds that text any more the textblock is gone,
// and its id with it.
//
// Both halves of a split carry held until this runs, and a paragraph written over a whole
// textblock's text comes with an id of its own: over `Here is the plan.`, a `with` of
// "Here is the plan:\n\n- first\n- second" left a minted id where the document held the
// paragraph's, measured on 2026-11-11.
func carryReplacedBlockIDs(next *pmdoc.Node, found matchBlocks, held string, fragment *pmdoc.Node) {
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
	if written := blockWithID(next, fragment.Children[0].ID(), "paragraph"); written != nil {
		written.SetID(held)
	}
}

// mintFreshBlockID gives block the id pmdoc mints for a block carrying none (EnsureBlockIDs). It
// stamps that block alone, so the rest of the document is left as it is: a repeat the document
// already carried is settlement's to repair, not a write's.
func mintFreshBlockID(block *pmdoc.Node) {
	block.Attrs.BlockID = pmdoc.Attr[string]{}
	pmdoc.EnsureBlockIDs(block)
}

// blockSpliceRefusal words the refusal of a `with` whose blocks the fit cannot write where the
// match sits, as acceptSpliceRefusal words it for an accepted suggestion, on the field the caller
// wrote and with the operation they can send instead.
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

// typedBlockHolder is the nearest typed block around the match, nil where the match is in none.
func typedBlockHolder(at pmdoc.TextblockAt) *pmdoc.Node {
	for _, ancestor := range at.Ancestors {
		if pmdoc.IsTypedBlock(ancestor.Type) {
			return ancestor
		}
	}
	return nil
}

// holdsWrittenBlocks reports whether the block carrying holder's id still holds every block the
// parse made, which is how a fit that wrote them inside the typed block is told from one that
// left them outside it. The parse stamps an id on each block it makes (pmdoc.EnsureBlockIDs) and
// the fit carries those ids through, measured on 2026-11-10 over a list written into a
// `requirement` and into a `callout`, so the blocks are found by id. A holder the fit took away
// holds nothing, which is the same lifting out.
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

// blockWithID is the block of tree of that type carrying id, nil where the tree holds none and
// where id is empty, which no parsed block is (pmdoc.EnsureBlockIDs).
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

// hasHardBreak reports whether a parsed replacement carries a hard break.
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

// inlineAware parses a suggestion's replacement as blocks written into live, the document the
// accept started from (parseFragmentInput), keeping the edge whitespace of a replacement that
// stays inline. opensDocument says whether the replacement lands where the document begins; its
// tables are padded on budget, the accept's.
func inlineAware(markdown string, edges textEdges, opensDocument bool, budget *pmdoc.WriteBudget, live *pmdoc.Node) (*pmdoc.Node, error) {
	tree, err := parseFragmentInput(markdown, opensDocument, budget, live)
	if err != nil {
		return nil, err
	}
	if isInlineDocument(tree) {
		continueText(tree.Children[0], markdown, edges)
	}
	return tree, nil
}

// refuseCodeThatReshapesItsBlock refuses a replacement into a code block that leaves the
// document-level block holding it reading back as blocks of another shape. A code block's text is
// literal, so only the lines around it could read it differently, and the renderer writes a typed
// block's fence longer than any line of colons in its code that the browser editor's parser, or
// this one, could read as that fence (pmdoc's typedFence). Code that only reads back with
// different whitespace keeps its shape and is not refused.
func refuseCodeThatReshapesItsBlock(before pmdoc.ValidDocument, after *pmdoc.Node, found matchBlocks, at pmdoc.TextblockAt, field, with string, backs blockReadBacks) error {
	_, reshaped, err := replacementBroke(before.Node(), after, found, backs.shape)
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

// codeReplacement is what a replacement landing in a code block splices in: a code block's text
// is literal, whitespace, markdown syntax and references alike, so it is the replacement as sent.
func codeReplacement(text string) *pmdoc.Node {
	paragraph := &pmdoc.Node{Type: "paragraph"}
	if text != "" {
		paragraph.Children = []*pmdoc.Node{{Type: "text", Text: text}}
	}
	return &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{paragraph}}
}

// textEdges reports which of a replacement's edges meet the edges of the text it lands in, where
// no text is left to continue and whitespace kept there is stripped on the next read, or, after a
// footnote's marker, opens indented code.
type textEdges struct{ start, end bool }

func edgesOf(at pmdoc.TextblockAt, r pmdoc.Range) textEdges {
	return textEdges{start: r.From == at.Content.From, end: r.To == at.Content.To}
}

// continueText restores the spaces and tabs parsing strips from a replacement's edges, so the
// replacement continues the text around it. They go in unmarked text at the paragraph's own
// edges - ` **x**` is a space and then bold, not a bold ` x`, and ` `c` ` leaves the code span's
// text alone. A line break at an edge is no part of an inline replacement and is not restored,
// and whitespace the parser keeps, such as a no-break space, is in the text already. An edge that
// meets the edge of the text it lands in (textEdges) is left off.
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

// markdownSpace is the whitespace a paragraph's parse strips from its edges.
const markdownSpace = " \t\n"

// edgeSpace is an edge's whitespace without its line feeds.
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
