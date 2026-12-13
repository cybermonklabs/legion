package pmdoc

import (
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

// MaxDocumentElements is how many elements one document's markdown may make, and the markdown one
// caller write sends, weighed as nodeWeight weighs them and as an upload's parse counts them.
// What a byte of markdown makes ranges from nothing to an element per byte, and every element costs
// the server memory in each stage a write runs - goldmark's tree, the Proof tree, the renderer's
// read-back of each run, the read-back of the whole document, the live document - and in every read
// and settlement of the document it stores: a mebibyte of `)_` makes 786,432 of them and held a
// gigabyte (LEGION-481). The heaviest document of each shape measured at this limit holds at most
// about 220 MiB above the server's idle memory to store and settle (spans of `<b>*a*</b>`), and
// 170 MiB to read (cmd/dispatch's memory tests, and the shapes the reviews measured beside them).
// Over this repository's 618 markdown files (MeasureDocument), every one of 4 KiB or more weighs 1.5
// to 379 elements a kibibyte, so prose passes to the 1 MiB cap and the densest, a comparison matrix,
// to about 173 KiB; smaller files run denser, up to 1,421 a kibibyte for a 147-byte test fixture of
// empty list items.
const MaxDocumentElements = 65_536

// ErrTooManyElements is the refusal of markdown that makes more elements than one write may
// (MaxDocumentElements). It is not ErrSchema: the markdown is well formed, and too large to store.
var ErrTooManyElements = errors.New("document too large to store")

type elementCount struct {
	limit, made int
	// nodes is what the engine's parse guard counted while reading the write's markdown, summed
	// over the write's strict reads (mdengine.ReadResult.GuardNodes): every block it opens and line
	// a block reads, every inline node a textblock leaves, every mark a delimiter pair makes, and
	// every table cell. A read stops once the write's count passes twice the limit, so a read late
	// in a write starts from what the reads before it counted.
	nodes int
}

func newElementCount(limit int) elementCount {
	return elementCount{limit: limit}
}

// spend charges the write weight more elements, with reserved more counted against its limit that
// a later charge spends, and reports whether the write is still within that limit. A count with no
// limit, on which a parse counts nothing (countParse), charges nothing and is always within it.
func (c *elementCount) spend(weight, reserved int) bool {
	if c.limit == 0 {
		return true
	}
	c.made += weight
	return c.made+reserved <= c.limit
}

// tooMany is the refusal of a write whose text, what names it (its markdown, an exchange), makes
// more elements than the write may: passing names where it passed the limit, then line.
// advice is any additional guidance for that write.
func (c *elementCount) tooMany(what, passing string, line int, advice string) error {
	return fmt.Errorf("%w: this write's %s makes more than %d elements, %s %d; %s. Shorten the change, or split the document%s",
		ErrTooManyElements, what, c.limit, passing, line, weights, advice)
}

// What elementWeight weighs each node of goldmark's tree, in units of an inline node's: the memory
// the node costs at its worst, measured through the upload route. Every node the Proof tree makes
// other than a text is an element of the live document carrying attributes - a block its id - and
// costs about what two inline nodes do, so the markdown that makes one weighs at least two
// (TestEveryNodeOfTheSchemaWeighsWhatItMakes): each node class weighed below that let the heaviest
// document of it the limit admitted pass the 256 MiB a request may hold.
const (
	inlineWeight = 1
	// autolinkWeight is an autolink: the text and the link mark the Proof tree makes of it, where
	// goldmark keeps no text node.
	autolinkWeight = 2
	// blockWeight is a block other than a table cell: the Proof block and the attributes it
	// carries in the live document.
	blockWeight = 3
	// impliedBlockWeight is a block the Proof tree makes that goldmark's tree has no node for
	// (impliedBlocks): the empty paragraph a list item, a quote, a footnote definition or a typed
	// block holding nothing is read as holding, or a list item opening with another block holds
	// ahead of it, and the empty row of a table with no body row. Weighed as nothing, the heaviest
	// document of empty list items, quotes or footnote definitions the limit admitted held 220 to
	// 236 MiB to store, two elements to every three it weighed, as inline HTML weighed as one did.
	impliedBlockWeight = blockWeight
	// tableCellWeight is a table cell: the cell, the paragraph and the text the Proof tree makes
	// of it.
	tableCellWeight = 4
	// hardbreakWeight is a hard line break, beside the line of text it ends. The Proof tree makes
	// it a node of its own between two texts, and the live document an element splitting its
	// textblock's text in two, so it costs what a block does: weighed as one inline node, the
	// heaviest document of hard breaks the limit admitted held 350 MiB stored, and four cold reads
	// of it at once 1,190 MiB.
	hardbreakWeight = 3
	// rawHTMLWeight is a piece of inline HTML, a tag or a comment: the Proof tree makes it a node
	// of its own carrying the HTML as an attribute, and the live document an element with that
	// attribute, splitting its textblock's text. Weighed as one inline node, the heaviest document
	// of `<b>a</b>` spans the limit admitted held 213 to 261 MiB to store, past the 256 MiB a
	// request may hold.
	rawHTMLWeight = 2
	// imageWeight is an image: the Proof tree makes it a node of its own carrying its source, its
	// alt text and its title as attributes, and the live document an element with all three,
	// splitting its textblock's text, so it costs what a block does. Weighed as one inline node, the
	// heaviest document of `![](u)` the limit admitted held 327 to 383 MiB to store, and four cold
	// reads of it at once up to 1,044 MiB.
	imageWeight = 3
	// footnoteReferenceWeight is a footnote reference: a node of its own carrying its label as an
	// attribute, and an element with it in the live document. Weighed as one inline node, the
	// heaviest document of `[^a]` the limit admitted held 262 to 316 MiB to store.
	footnoteReferenceWeight = 2
	// escapeWeight is a backslash escape or a character reference in a text: goldmark keeps it in
	// its text node, so it makes no node there, but it spells a character - `_`, `~`, `[` - that
	// the Proof tree holds bare and every rendering writes again, and the renderer reads each run
	// back in a spelling that leaves such characters bare (inlineWithEscapes), where they make the
	// delimiters and link openers they would unescaped: a mebibyte of `\~a`, `)\_`, `\)\_` or
	// `\[a` weighed four elements and allocated 330 to 720 MiB to parse and 260 to 620 MiB to
	// render, and the stored `\)\_` held 256 MiB to read cold and 973 MiB for four reads at once.
	escapeWeight = 1
)

// weighed is each weight elementWeight and nodeWeight give, as a refusal names it, in the order it
// names them: the one list of the weights, which every refusal of a write's elements carries
// (weights) and cmd/dispatch's README restates for its readers.
var weighed = []struct {
	what   string
	weight int
}{
	{"a block", blockWeight},
	{"the empty block an empty container is read as holding", impliedBlockWeight},
	{"a table cell", tableCellWeight},
	{"a hard line break", hardbreakWeight},
	{"an image", imageWeight},
	{"a piece of inline HTML", rawHTMLWeight},
	{"an autolink", autolinkWeight},
	{"a footnote reference", footnoteReferenceWeight},
	{"an escape", escapeWeight},
	{"each piece of inline syntax, mark and line of text", inlineWeight},
}

var weights = func() string {
	named := make([]string, len(weighed))
	for index, entry := range weighed {
		switch index {
		case 0:
			named[index] = fmt.Sprintf("%s weighs %d elements", entry.what, entry.weight)
		case len(weighed) - 1:
			named[index] = fmt.Sprintf("and %s %d", entry.what, entry.weight)
		default:
			named[index] = fmt.Sprintf("%s %d", entry.what, entry.weight)
		}
	}
	return strings.Join(named, ", ")
}()

// MaxDocumentBytes is the most bytes of markdown one document may hold: what one upload of a
// markdown document may send, and what a write may grow a stored document's rendering to. It is
// the contract's bound (contracts.MarkdownDocumentMaxBytes), which `dispatch artifact` holds
// inline text to before it sends.
const MaxDocumentBytes = contracts.MarkdownDocumentMaxBytes

type DocumentSize struct {
	Bytes int
	// Elements is the markdown's weight when Counted. Goldmark stops building the tree once it has
	// made nodeGuard times the limit, and then the markdown is not Counted: it makes more elements
	// than the limit, by how many is unknown, and Elements is zero.
	Elements int
	Counted  bool
}

func (s DocumentSize) TooLong() bool { return s.Bytes > MaxDocumentBytes }

func (s DocumentSize) TooHeavy() bool { return !s.Counted || s.Elements > MaxDocumentElements }

// MeasureDocument is the DocumentSize of markdown, a whole document. Its elements are weighed as
// an upload's parse weighs them, by the engine's count on the syntax tree plus the cells short
// table rows are padded with, front matter weighing nothing, so markdown MeasureDocument finds
// within both limits is what one upload may send, as far as its size goes. Markdown an upload's
// parse refuses for its shape - nested past the parse's bounds, or tables whose short rows would
// take more padding cells than one write may add - measures as markdown past the element limit.
// Markdown the strict reader refuses for its schema is weighed as the browser draws it
// (drawnRead), as a document stored before the rule that refuses it. A byte order mark the
// markdown starts with is dropped before the front matter and the blocks are read, as the
// upload's parse drops it, so the elements are those of the markdown without it; Bytes counts the
// markdown as given, the mark included.
func MeasureDocument(markdown string) DocumentSize {
	size := DocumentSize{Bytes: len(markdown)}
	budget := &WriteBudget{limit: maxTablePaddingCells, scope: "this write"}
	options := readOptions{frontmatter: true, budget: budget, at: fromStart, measure: true}
	reading, err := readMarkdown(markdown, options)
	var nesting nestingError
	switch {
	case errors.Is(err, ErrTablePadding), errors.As(err, &nesting):
		return size
	case errors.Is(err, ErrSchema):
		options.policy, options.budget = drawnRead, nil
		reading, err = readMarkdown(markdown, options)
	}
	if err != nil {
		return size
	}
	size.Elements = reading.elements
	size.Counted = true
	return size
}

// plainTextSyntax is the characters of plain text that its markdown writes escaped, or bare as the
// inline syntax they open: a delimiter, a link's bracket, a code span, raw HTML. Each weighs at
// least an element in the rendering, an escape or the node it makes.
const plainTextSyntax = "\\*_~`[]<"

// lineFeedWeight is the least a line feed in plain text weighs in its rendering: it is written as a
// hard break, beside the text after it, or, two at once, as a paragraph and its text.
const lineFeedWeight = (blockWeight + inlineWeight) / 2

// PlainTextLineFeedWeight returns the minimum element weight charged for a line feed in plain text.
func PlainTextLineFeedWeight() int { return lineFeedWeight }

// PlainTextEscapeWeight returns the minimum element weight of a syntax character in plain text.
func PlainTextEscapeWeight() int { return escapeWeight }

// RefusePlainText is the refusal of texts, which a caller writes into a document as plain text -
// an ask's question and its options - when their rendering's minimum weight would take the write
// past its element limit: an element for each syntax character (plainTextSyntax) or lone carriage
// return written as a reference, and lineFeedWeight for each line feed. Plain text is made into
// nodes, rendered escaped and read back run by run (inlineWithEscapes) before any parse counts what it
// makes: a 920 KB option description of `)_` held 417 MiB to render, and one of 330,000 lines
// did not finish its write in twenty minutes. Nothing is charged here; the parse of the rendering
// charges the write what it makes.
func (b *WriteBudget) RefusePlainText(texts ...string) error {
	weight := 0
	for _, text := range texts {
		for index := range len(text) {
			switch {
			case text[index] == '\n':
				weight += lineFeedWeight
			case loneCRAt(text, index) || strings.IndexByte(plainTextSyntax, text[index]) >= 0:
				weight += escapeWeight
			}
		}
	}
	if b.elements.made+weight <= b.elements.limit {
		return nil
	}
	return fmt.Errorf("%w: this write's text weighs at least %d elements as markdown - its line feeds and the characters its markdown writes escaped or reads as syntax (%s) - past the %d one write may make (%s); shorten it, or split the document",
		ErrTooManyElements, weight, plainTextSyntax, b.elements.limit, weights)
}
