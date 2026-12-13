package itemblocks

import (
	"fmt"
	"strings"
	"unicode/utf16"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text/plain"
)

// CapExceeded is one block of a body over contracts.DispatchBlockUnits. Field is the field the
// body arrived in, Position the block's place in the body counted from 1, Type the block's Proof
// node type, Units its length in UTF-16 code units and Limit the bound it passed. The refusal's
// wording lives in Error() and nowhere else; a caller adds only the HTTP status and the code.
type CapExceeded struct {
	Field    string
	Position int
	Type     string
	Units    int
	Limit    int
}

func (e *CapExceeded) Error() string {
	return fmt.Sprintf("%s block %d (%s) is %d characters over the %d-character block limit (%d/%d)",
		e.Field, e.Position, e.Type, e.Units-e.Limit, e.Limit, e.Units, e.Limit)
}

// CountExceeded is a body holding more blocks than contracts.DispatchItemBlocks. Field is the
// field the body arrived in, Blocks how many blocks it holds and Limit the bound it passed. The
// refusal's wording lives in Error() and nowhere else, as CapExceeded's does.
type CountExceeded struct {
	Field  string
	Blocks int
	Limit  int
}

func (e *CountExceeded) Error() string {
	return fmt.Sprintf("%s is %d blocks over the %d-block limit (%d/%d)",
		e.Field, e.Blocks-e.Limit, e.Limit, e.Blocks, e.Limit)
}

// DecisionBlock is a body holding an ask block: an `ask` node, which the reader draws a
// decision card for and which nobody can answer where it stands, since only a document's own
// ask block and an ask carry an answer. Field is the field the body arrived in, Position the
// place, counted from 1, of the top-level block holding the ask block, and Type that block's
// type, which is the ask block's own type only where it stands at the top: the Proof node
// type of the block the parser read, or, in a body the parser refused, what the reader's own block
// of that kind is called (pmdoc.FindDecisionCard). The refusal's wording lives in Error() and
// nowhere else, as CapExceeded's does. Since decisions became nodes, a `decision` block is an
// agent's decision, so the wording says ask block for an `ask` one.
type DecisionBlock struct {
	Field    string
	Position int
	Type     string
}

func (e *DecisionBlock) Error() string {
	return fmt.Sprintf("%s block %d (%s) holds an ask block, which nobody can answer where it stands: "+
		"ask the question in the issue's own document, as an ask block there, or open an ask with "+
		"`dispatch ask`; to show an ask block as an example, put it in a fenced code block",
		e.Field, e.Position, e.Type)
}

// Check answers the first rule body breaks, or nil when it breaks none: a *CountExceeded when the
// body holds more than contracts.DispatchItemBlocks blocks, else a *CapExceeded naming the first
// block over contracts.DispatchBlockUnits, else a *DecisionBlock naming the first top-level block
// that holds an ask block. The count is checked first, so a body built to break the indexer is
// refused for how many blocks it holds rather than for one long block, and both bounds are checked
// before the ask block, so a body that also breaks a bound keeps the bound's refusal, its
// wording and its code.
//
// The blocks are Split's, the body as its author wrote it, never the canonical rendering: a table
// the renderer pads and a list it escapes are measured as written, which is what is stored.
//
// The ask block is read from the reader's tree, not from the blocks and not from the parser's
// verdict: what nobody can answer is the card the browser reader draws, and it draws one for each
// `ask` its own parser makes, at any depth and whether or not the server's parse went on to refuse
// the body for something else it holds. So a body the parser read is answered from its tree, where
// the parser opens a typed directive inside a quote, a list item and a callout, and a body the
// parser refused is answered from the tree that refusal left behind (pmdoc.FindDecisionCard),
// which is the one the reader reads. Where the parser read the body but its block starts could not
// be placed, the blocks are the syntax tree's (bySyntax) while the tree is the parser's, so the
// position named here is the tree's own top-level index, which the blocks' count can differ from.
// An error of the Markdown engine, which read no syntax of the body, is answered as it came.
//
// A body the browser's own reader reads differently from this parser is read for an ask block
// a second time, as that reader reads it: one leading byte-order mark dropped and every lone
// carriage return read as a line ending. That reader drops one U+FEFF before it reads a line,
// where split's parse reads the mark as the first character of a paragraph (Split). Both end a
// line at a lone carriage return, but the parse keeps its legacy reading of those returns as text
// where the line-feed reading refuses the body, and that accepted tree can hold no ask where the
// reader draws one; so a body written either way can reach the parse here as text holding no
// block while the reader reads the ask block standing in it and draws its card. The second
// reading is pmdoc.Parse's, which drops one leading mark as that reader does, of the body with
// every mark it was written with and its line endings written as line feeds (readerCopy): a copy
// that dropped the mark itself would have the parse drop a second one, and a body behind two
// marks, which the reader reads as a paragraph, would be refused. The copy is this rule's own
// reading and reaches nothing else: the bounds above are measured on the body as written, Split's
// blocks are the body as written, and the body a caller goes on to store is the one it passed in,
// byte for byte. The position named from that reading is the reader's own top-level index, which
// is the one the card stands at.
func Check(field, body string) error {
	blocks, doc, err := split(body)
	if err != nil {
		return err
	}
	if len(blocks) > contracts.DispatchItemBlocks {
		return &CountExceeded{Field: field, Blocks: len(blocks), Limit: contracts.DispatchItemBlocks}
	}
	for index, block := range blocks {
		if units := Units16(block.Text); units > contracts.DispatchBlockUnits {
			return &CapExceeded{
				Field:    field,
				Position: index + 1,
				Type:     block.Type,
				Units:    units,
				Limit:    contracts.DispatchBlockUnits,
			}
		}
	}
	if doc == nil && len(blocks) == 0 {
		return nil
	}
	if card, holds := decisionCard(body, doc); holds {
		return &DecisionBlock{Field: field, Position: card.Position, Type: card.Type}
	}
	asTheReaderReadsIt, readDifferently := readerCopy(body)
	if !readDifferently {
		return nil
	}
	reread, err := pmdoc.Parse(asTheReaderReadsIt)
	if err != nil {
		reread = nil
	}
	if card, holds := decisionCard(asTheReaderReadsIt, reread); holds {
		return &DecisionBlock{Field: field, Position: card.Position, Type: card.Type}
	}
	return nil
}

func decisionCard(body string, doc *pmdoc.Node) (pmdoc.DecisionCard, bool) {
	if doc == nil {
		// The parse refused the body, which says nothing about the card: the browser reader draws
		// one for the `ask` its parser reads whether or not the server could store what stands
		// beside it, so a refused body is read for that card rather than taken as holding none.
		return pmdoc.FindDecisionCard(body)
	}
	for index, child := range doc.Children {
		if pmdoc.HoldsAskBlock(child) {
			return pmdoc.DecisionCard{Position: index + 1, Type: child.Type}, true
		}
	}
	return pmdoc.DecisionCard{}, false
}

// readerCopy is the body pmdoc.Parse reads as the browser's own reader reads it, and whether that
// reading can differ from split's parse at all: every line ending written as a line feed
// (pmdoc.LineFeeds) where the body holds a lone carriage return, since that reader ends a line at
// every one and the parse can keep its legacy reading of them as text where the line-feed reading
// refuses the body, so a body whose carriage returns all stand in CR LF pairs keeps them; and
// every byte-order mark kept, since pmdoc.Parse drops one U+FEFF the body starts with, as that
// reader does, and reads a second as text. A body that starts with the mark differs, since split's
// parse reads the mark as text (Split). A body that starts with no mark and holds no lone carriage
// return is read alike by both, and is answered as it came, unread and uncopied, so an ordinary
// body pays one scan for its carriage returns and nothing more.
func readerCopy(body string) (string, bool) {
	marked := strings.HasPrefix(body, plain.ByteOrderMark)
	// pmdoc.LineFeeds writes a CR LF pair as one line feed, as both parsers end one line there,
	// so a body whose every carriage return is half of a pair is left uncopied, and is parsed a
	// second time only for the mark it may start with.
	if firstLoneCarriageReturn(body) < 0 {
		return body, marked
	}
	return pmdoc.LineFeeds(body), true
}

func firstLoneCarriageReturn(body string) int {
	for from := 0; from < len(body); {
		index := strings.IndexByte(body[from:], '\r')
		if index < 0 {
			return -1
		}
		at := from + index
		if at+1 == len(body) || body[at+1] != '\n' {
			return at
		}
		from = at + 2
	}
	return -1
}

// Units16 is text's length in UTF-16 code units, how the server counts a text: a rune outside the
// Basic Multilingual Plane counts as the two units its surrogate pair takes. A byte that is not
// valid UTF-8 reads as U+FFFD, one unit, as the JSON encoder writes it.
func Units16(text string) int {
	units := 0
	for _, r := range text {
		units += utf16.RuneLen(r)
	}
	return units
}
