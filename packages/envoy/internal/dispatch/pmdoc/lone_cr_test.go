package pmdoc

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// A lone carriage return, one no line feed follows, ends a line in CommonMark, in the browser
// editor and in the server's display read, and stored text can still hold one. The tests here hold
// every reader of stored text in this package (loneCRReaders) to reading such a text as it reads
// the same text with each lone CR written as a line feed, except where that line-feed reading is
// one the reader refuses: such a text reads as it did before, its lone CRs text, so that no stored
// text a reader takes is refused once lone CRs end lines. A CR LF reads as it always has.
//
// They mint block ids from a counter restarted for each read (SetBlockIDGenerator), so two readings
// of one tree carry the same ids; the generator is the whole process's, so these tests do not run
// in parallel.

// loneCRAsLineFeed is text with each lone CR written as a line feed and each CR LF kept. A lone CR
// and a line feed are one byte each, so every offset into text is the same offset into the result.
func loneCRAsLineFeed(text string) string {
	if !holdsLoneCR(text) {
		return text
	}
	out := []byte(text)
	for index := range out {
		if out[index] == '\r' && (index+1 == len(out) || out[index+1] != '\n') {
			out[index] = '\n'
		}
	}
	return string(out)
}

// withoutLoneCRs is text with each lone CR taken out and each CR LF kept, so it holds no lone CR.
func withoutLoneCRs(text string) string {
	var out strings.Builder
	for index := range len(text) {
		if text[index] == '\r' && (index+1 == len(text) || text[index+1] != '\n') {
			continue
		}
		out.WriteByte(text[index])
	}
	return out.String()
}

func holdsLoneCR(text string) bool {
	for index := range len(text) {
		if text[index] == '\r' && (index+1 == len(text) || text[index+1] != '\n') {
			return true
		}
	}
	return false
}

// loneCRReading is what one reader answers for one text: its refusal, its tree, and the offsets
// it gives into the text, each where the reader gives it.
type loneCRReading struct {
	err     error
	tree    *Node
	starts  []int
	outline *Outline
	card    DecisionCard
	isCard  bool
	found   bool
}

func (r loneCRReading) refused() bool { return r.err != nil }

// same reports whether r and other are one reading: the same refusal, the same tree with the same
// block ids, and the same offsets.
func (r loneCRReading) same(other loneCRReading) bool {
	if (r.err == nil) != (other.err == nil) || r.err != nil && r.err.Error() != other.err.Error() {
		return false
	}
	if (r.tree == nil) != (other.tree == nil) || r.tree != nil && !r.tree.EqualWithBlockIDs(other.tree) {
		return false
	}
	if !slices.Equal(r.starts, other.starts) || (r.outline == nil) != (other.outline == nil) {
		return false
	}
	if r.outline != nil && (!slices.Equal(r.outline.Headings, other.outline.Headings) ||
		!slices.Equal(r.outline.TypedBlocks, other.outline.TypedBlocks)) {
		return false
	}
	return r.isCard == other.isCard && r.found == other.found && r.card == other.card
}

// String is the reading written out whole: a refusal by the errors it is and its text, a tree as
// its JSON with its block ids, and each offset.
func (r loneCRReading) String() string {
	if r.err != nil {
		return fmt.Sprintf("refused %s: %v", loneCRErrorKinds(r.err), r.err)
	}
	var out strings.Builder
	if r.tree != nil {
		if data, err := r.tree.JSON(); err != nil {
			fmt.Fprintf(&out, "a tree that does not encode: %v", err)
		} else {
			out.WriteString("tree ")
			out.Write(data)
		}
	}
	if r.starts != nil {
		fmt.Fprintf(&out, " starts %v", r.starts)
	}
	if r.outline != nil {
		fmt.Fprintf(&out, "outline %+v", *r.outline)
	}
	if r.isCard {
		fmt.Fprintf(&out, "decision card %+v found=%t", r.card, r.found)
	}
	return out.String()
}

// loneCRErrorKinds names each of this package's errors err is, so that two refusals compare by
// what they are as well as by their text.
func loneCRErrorKinds(err error) string {
	var names []string
	for _, kind := range []struct {
		name string
		err  error
	}{
		{"ErrSchema", ErrSchema},
		{"ErrBlockHTML", ErrBlockHTML},
		{"ErrTablePadding", ErrTablePadding},
		{"ErrTooManyElements", ErrTooManyElements},
		{"ErrUnknownElement", ErrUnknownElement},
		{"ErrPanic", ErrPanic},
	} {
		if errors.Is(err, kind.err) {
			names = append(names, kind.name)
		}
	}
	return "[" + strings.Join(names, " ") + "]"
}

// loneCRReader is one reader of stored text, by name.
type loneCRReader struct {
	name string
	read func(markdown string) loneCRReading
}

// of is the reader's reading of markdown, a panic it lets out recorded as an ErrPanic refusal.
func (reader loneCRReader) of(markdown string) (reading loneCRReading) {
	defer func() {
		if recovered := recover(); recovered != nil {
			reading = loneCRReading{err: fmt.Errorf("%w: %v", ErrPanic, recovered)}
		}
	}()
	return reader.read(markdown)
}

// loneCRReaders is every reader of stored text that reads it as it stands: the document parse, the
// read-back of a rendering with the package's ids and with the caller's, the parse that places
// each top-level block, the outline of a rendering, and the first decision card a body draws.
func loneCRReaders() []loneCRReader {
	return []loneCRReader{
		{name: "Parse", read: func(markdown string) loneCRReading {
			SetBlockIDGenerator(counterBlockIDs())
			tree, err := Parse(markdown)
			return loneCRReading{tree: tree, err: err}
		}},
		{name: "ParseRendering", read: func(markdown string) loneCRReading {
			SetBlockIDGenerator(counterBlockIDs())
			tree, err := ParseRendering(markdown)
			return loneCRReading{tree: tree, err: err}
		}},
		{name: "ParseRenderingWithBlockIDs", read: func(markdown string) loneCRReading {
			tree, err := ParseRenderingWithBlockIDs(markdown, counterBlockIDs())
			return loneCRReading{tree: tree, err: err}
		}},
		{name: "ParseWithSourceStarts", read: func(markdown string) loneCRReading {
			SetBlockIDGenerator(counterBlockIDs())
			tree, starts, err := ParseWithSourceStarts(markdown)
			return loneCRReading{tree: tree, starts: starts, err: err}
		}},
		{name: "RenderingOutline", read: func(markdown string) loneCRReading {
			outline, err := RenderingOutline(markdown)
			if err != nil {
				return loneCRReading{err: err}
			}
			return loneCRReading{outline: &outline}
		}},
		{name: "FindDecisionCard", read: func(markdown string) loneCRReading {
			card, found := FindDecisionCard(markdown)
			return loneCRReading{card: card, isCard: true, found: found}
		}},
	}
}

func loneCRReaderNamed(t *testing.T, name string) loneCRReader {
	t.Helper()
	for _, reader := range loneCRReaders() {
		if reader.name == name {
			return reader
		}
	}
	t.Fatalf("no reader is named %s", name)
	return loneCRReader{}
}

// loneCRContainer is where a construct's lines stand: before is the markdown ahead of the
// container, first opens its first line, rest each later line, and blank stands for a blank line
// inside it.
type loneCRContainer struct {
	name                       string
	before, first, rest, blank string
}

var loneCRContainers = []loneCRContainer{
	{name: "the top level"},
	{name: "a list item", first: "- ", rest: "  "},
	{name: "an ordered list item", first: "1. ", rest: "   "},
	{name: "a quote", first: "> ", rest: "> ", blank: ">"},
	{name: "a footnote", before: "See [^1].\n\n", first: "[^1]: ", rest: "    "},
	{name: "a list item in a quote", first: "> - ", rest: ">   ", blank: ">"},
}

// loneCRRequiredContainers are the containers each construct is read in by every reader.
var loneCRRequiredContainers = []string{"the top level", "a list item", "a quote", "a footnote"}

// loneCRConstructs are the blocks a lone CR is written in, each by its lines; a construct written
// two ways is read in every container either way.
var loneCRConstructs = []struct {
	name, shape string
	lines       []string
}{
	{"a paragraph", "of two lines", []string{"a", "b"}},
	{"a heading", "opening the block", []string{"# h", "b"}},
	{"a heading", "after a paragraph's line", []string{"a", "# h", "b"}},
	{"a code span", "opening the block", []string{"`a", "b`"}},
	{"a code span", "inside a paragraph", []string{"a `b", "c` d"}},
	{"a fenced code block", "opening the block", []string{"```", "x", "y", "```"}},
	{"a fenced code block", "after a paragraph", []string{"a", "", "```", "x", "y", "```"}},
	{"an indented code block", "opening the block", []string{"    x", "    y"}},
	{"an indented code block", "after a paragraph", []string{"a", "", "    x", "    y"}},
	{"a table row", "opening the block", []string{"| a | b |", "| --- | --- |", "| 1 | 2 |", "| 3 | 4 |"}},
	{"a table row", "after a paragraph", []string{"a", "", "| a | b |", "| --- | --- |", "| 1 | 2 |"}},
	{"a directive's content", "opening the block", []string{":::callout{#c1 kind=\"note\" title=\"T\"}", "a", "b", ":::"}},
	{"a directive's content", "after a paragraph", []string{"a", "", ":::callout{#c1 kind=\"note\" title=\"T\"}", "a", "b", ":::"}},
}

// loneCREndings are how a construct's lines end: at is the line ending of line, of lines.
var loneCREndings = []struct {
	name string
	at   func(line, lines int) string
}{
	{"every line ending in a lone CR", func(int, int) string { return "\r" }},
	{"the first line ending in a lone CR", func(line, _ int) string {
		if line == 0 {
			return "\r"
		}
		return "\n"
	}},
	{"the line before the last ending in a lone CR", func(line, lines int) string {
		if line == lines-2 {
			return "\r"
		}
		return "\n"
	}},
	{"lone CRs among CR LFs", func(line, _ int) string {
		if line%2 == 0 {
			return "\r"
		}
		return "\r\n"
	}},
	{"lone CRs among line feeds", func(line, _ int) string {
		if line%2 == 0 {
			return "\n"
		}
		return "\r"
	}},
}

// loneCRLead is text of a U+0000 and characters of several bytes, which a construct is read after
// too, so that every offset past it counts the caller's bytes.
const loneCRLead = "\x00é日\x00"

// loneCRPlaceText is construct's lines in container, each ended as ending says, and a heading after
// a blank line, so that a block stands past the construct.
func loneCRPlaceText(container loneCRContainer, lines []string, ending func(line, lines int) string) string {
	var out strings.Builder
	out.WriteString(container.before)
	for index, line := range lines {
		prefix := container.rest
		switch {
		case line == "":
			prefix = container.blank
		case index == 0:
			prefix = container.first
		}
		out.WriteString(prefix + line + ending(index, len(lines)))
	}
	out.WriteString(ending(len(lines)-1, len(lines)) + "# after\n")
	return out.String()
}

// The lines, the prefixes and the line endings generatedLoneCRTexts writes texts of: text, each
// block's opening and the lines inside one, markers a lone CR can end a line before, a U+0000,
// text of several bytes to a character, and a lone CR's own reference.
var (
	loneCRPieces = []string{
		"a", "b c", "é日本\x00x", "# h", "## h", "- i", "* i", "1. i", "> q", ">", "    code", "```", "~~~",
		"`s", "s`", "| x | y |", "| --- | --- |", "|-|", ":::callout{#c1 kind=\"note\" title=\"T\"}", ":::",
		"[^1]: d", "See [^1].", "***", "---", "===", "", "  ", "*e", "e*", "[l](u)", "<b>", "</b>", "::x",
		"\\", "a  ", "&#13;", "x\x00y",
	}
	loneCRPrefixes = []string{"", "", "", "", "- ", "  ", "    ", "> ", ">   ", "1. ", "[^1]: ", "\t"}
	loneCRLineEnds = []string{"\r", "\r", "\r", "\n", "\n", "\r\n", "\r\r", "\n\n", "\r\n\r"}
)

// generatedLoneCRTexts is count texts of two to eight lines, each holding a lone CR, from a seeded
// generator, so every run reads the same texts.
func generatedLoneCRTexts(count int) []string {
	random := rand.New(rand.NewPCG(13, 10))
	texts := make([]string, 0, count)
	for len(texts) < count {
		var text strings.Builder
		for range 2 + random.IntN(7) {
			text.WriteString(loneCRPrefixes[random.IntN(len(loneCRPrefixes))])
			text.WriteString(loneCRPieces[random.IntN(len(loneCRPieces))])
			text.WriteString(loneCRLineEnds[random.IntN(len(loneCRLineEnds))])
		}
		if holdsLoneCR(text.String()) {
			texts = append(texts, text.String())
		}
	}
	return texts
}

// loneCRCase is one text holding a lone CR: place is the construct and container it stands in,
// empty for a text written some other way, and generated marks a text written by rule.
type loneCRCase struct {
	name, place, markdown string
	generated             bool
}

// loneCRCases is every text the lone-CR tests read: each construct in each container with each
// line ending, alone and after loneCRLead, the generated texts, and the texts written out here.
func loneCRCases() []loneCRCase {
	var cases []loneCRCase
	for _, construct := range loneCRConstructs {
		for _, container := range loneCRContainers {
			for _, ending := range loneCREndings {
				text := loneCRPlaceText(container, construct.lines, ending.at)
				lead := loneCRLead + ending.at(0, len(construct.lines)) + ending.at(0, len(construct.lines))
				for _, variant := range []struct{ name, markdown string }{
					{"", text},
					{", after U+0000 and multibyte text", lead + text},
				} {
					if !holdsLoneCR(variant.markdown) {
						continue
					}
					cases = append(cases, loneCRCase{
						name:      fmt.Sprintf("%s %s in %s, %s%s", construct.name, construct.shape, container.name, ending.name, variant.name),
						place:     construct.name + " in " + container.name,
						markdown:  variant.markdown,
						generated: true,
					})
				}
			}
		}
	}
	for index, text := range generatedLoneCRTexts(1200) {
		cases = append(cases, loneCRCase{name: fmt.Sprintf("generated text %04d", index), markdown: text, generated: true})
	}
	cases = append(cases,
		loneCRCase{name: "a list item whose second line follows a lone CR", markdown: "- a\r  b\n"},
		loneCRCase{name: "a list item and a quote, each with a lone CR in its paragraph", markdown: loneCRListAndQuote},
		loneCRCase{name: "a lone CR inside a table cell", markdown: "| a | b |\n| --- | --- |\n| 1\r2 | 3 |\n"},
		loneCRCase{name: "a footnote's indented line after a lone CR", markdown: "See [^1].\n\n[^1]: a\r    b\n"},
		loneCRCase{name: "a quote marker after a lone CR", markdown: "> a\r> b\n"},
		loneCRCase{name: "a lone CR before a CR LF", markdown: "a\r\r\nb\r\n"},
		loneCRCase{name: "blocks lone CRs open after U+0000 and multibyte text", markdown: "\x00é日\r\r# h\r- i\r  j\r\r> q\r"},
		loneCRCase{name: "a decision card", markdown: ":::ask\rShip it?\r:::\r"},
		loneCRCase{name: "a decision card with braces", markdown: ":::ask{}\rShip it?\r:::\r"},
		loneCRCase{name: "a decision card with options", markdown: ":::ask{#b1}\rWhich one?\r\r- A: first\r- B: second\r:::\r"},
		loneCRCase{name: "a decision card in a quote", markdown: "Lead text.\r\r> :::ask\r> Ship it?\r> :::\r"},
		loneCRCase{name: "a decision card in a list", markdown: "Lead text.\r\r- Context\r\r  :::ask\r  Ship it?\r  :::\r"},
		loneCRCase{name: "a decision card with mixed line endings", markdown: ":::ask\r\nShip it?\r:::\r\n"},
	)
	for _, row := range loneCRFallbackRows() {
		if row.spends == "" {
			cases = append(cases, loneCRCase{name: "the fallback row " + row.name, markdown: row.markdown})
		}
	}
	return cases
}

// loneCRListAndQuote is a list item and a quote, each holding a paragraph a lone CR breaks.
const loneCRListAndQuote = "- a\rb\n\n> c\rd\n"

const loneCRExamples = 5

func loneCRClip(text string) string {
	const most = 600
	if len(text) <= most {
		return text
	}
	return text[:most] + fmt.Sprintf("… (%d bytes)", len(text))
}

// Every reader of stored text reads a text holding a lone CR as it reads the same text with each
// lone CR written as a line feed: the same tree with the same block ids, the same block starts, the
// same outline and the same block kinds. A lone CR is one byte, as a line feed is, so no offset
// moves. The texts are a paragraph, a heading, a code span, a fenced and an indented code block, a
// table row and a typed block's content, each at the top level and in a list item, a quote and a
// footnote definition, with lone CRs alone and among CR LFs and line feeds, after a U+0000 and
// multibyte text and not, and texts generated from the lines blocks open on. A text whose
// line-feed reading a reader refuses is not compared here: such a text reads as it did with its
// lone CRs read as text (TestLoneCRFallbackKeepsAcceptedTexts, TestLoneCRCompatibility).
func TestLoneCRReadersMatchLineFeeds(t *testing.T) {
	t.Cleanup(func() { SetBlockIDGenerator(nil) })
	cases := loneCRCases()
	generated := 0
	for _, c := range cases {
		if c.generated {
			generated++
		}
	}
	if generated < 1000 {
		t.Fatalf("%d generated texts hold a lone CR, want at least 1,000", generated)
	}
	type readerTally struct {
		compared, lineFeedsRefused, readOtherwise int
		examples                                  []string
	}
	readers := loneCRReaders()
	tallies := make([]readerTally, len(readers))
	covered := map[string]bool{}
	for _, c := range cases {
		lineFeeds := loneCRAsLineFeed(c.markdown)
		for index, reader := range readers {
			tally := &tallies[index]
			want := reader.of(lineFeeds)
			if want.refused() {
				tally.lineFeedsRefused++
				continue
			}
			tally.compared++
			covered[c.place+" / "+reader.name] = true
			got := reader.of(c.markdown)
			if got.same(want) {
				continue
			}
			tally.readOtherwise++
			if len(tally.examples) < loneCRExamples {
				tally.examples = append(tally.examples, fmt.Sprintf("%s: %q\n    with its lone CRs: %s\n    with line feeds:   %s",
					c.name, loneCRClip(c.markdown), loneCRClip(got.String()), loneCRClip(want.String())))
			}
		}
	}
	for index, reader := range readers {
		tally := tallies[index]
		t.Logf("%s: %d of %d texts compared (%d generated), %d whose line-feed reading it refuses left out, %d read otherwise than with line feeds",
			reader.name, tally.compared, len(cases), generated, tally.lineFeedsRefused, tally.readOtherwise)
		if tally.readOtherwise > 0 {
			t.Errorf("%s reads %d of %d texts holding a lone CR otherwise than with each lone CR written as a line feed; the first %d:\n%s",
				reader.name, tally.readOtherwise, tally.compared, len(tally.examples), strings.Join(tally.examples, "\n"))
		}
	}
	for _, construct := range loneCRConstructs {
		for _, container := range loneCRRequiredContainers {
			place := construct.name + " in " + container
			for _, reader := range readers {
				if !covered[place+" / "+reader.name] {
					t.Errorf("no text with a lone CR in %s has a line-feed reading %s takes, so none is compared there: a gap in this test's texts, not a reading", place, reader.name)
				}
			}
		}
	}

	// A list item and a quote, each holding a lone CR in its paragraph, are one block each, at the
	// starts the same text with line feeds has.
	SetBlockIDGenerator(counterBlockIDs())
	doc, starts, err := ParseWithSourceStarts(loneCRListAndQuote)
	if err != nil {
		t.Fatalf("ParseWithSourceStarts(%q): %v", loneCRListAndQuote, err)
	}
	types := make([]string, len(doc.Children))
	for index, child := range doc.Children {
		types[index] = child.Type
	}
	t.Logf("ParseWithSourceStarts(%q): blocks %v at %v", loneCRListAndQuote, types, starts)
	if !slices.Equal(types, []string{"bullet_list", "blockquote"}) || !slices.Equal(starts, []int{0, 7}) {
		t.Errorf("ParseWithSourceStarts(%q) reads blocks %v at %v, want a bullet_list at 0 and a blockquote at 7", loneCRListAndQuote, types, starts)
	}
}

// loneCRFallbackRow is a text whose lone CR, read as a line ending, makes a line the readers refuse,
// such as a leaf directive's: each reader the row names takes the text as it did with its lone CRs
// read as text. readers names them, nil for the tree and outline readers: FindDecisionCard
// refuses nothing. blocks is how many top-level
// blocks the tree holds, last the last of them by type with each text it holds (loneCRTreeText),
// the lone CRs in that text, and lastFrom the text that block starts at. spends names the budget a
// row spends most of, so that a reading of the line-feed text that spends the budget the fallback
// then reads on is refused; "" for a row that spends little.
type loneCRFallbackRow struct {
	name, markdown string
	readers        []string
	blocks         int
	last, lastFrom string
	spends         string
}

func (row loneCRFallbackRow) reads(reader string) bool {
	if row.readers == nil {
		return reader != "FindDecisionCard"
	}
	return slices.Contains(row.readers, reader)
}

func loneCRFallbackRows() []loneCRFallbackRow {
	return []loneCRFallbackRow{
		{name: "a leaf directive after a lone CR", markdown: "a\r::x", blocks: 1, last: `paragraph("a\r::x")`, lastFrom: "a"},
		{name: "a malformed directive after a lone CR", markdown: "a\r:::x", blocks: 1, last: `paragraph("a\r:::x")`, lastFrom: "a"},
		{name: "a text directive after a lone CR", markdown: "a\r:t{b}", blocks: 1, last: `paragraph("a\r:t{b}")`, lastFrom: "a"},
		{
			name: "a typed block's opening line after a lone CR", markdown: "a\r:::callout{#c1 kind=\"note\" title=\"T\"}",
			blocks: 1, last: `paragraph("a\r:::callout{#c1 kind=\"note\" title=\"T\"}")`, lastFrom: "a",
		},
		{name: "a link reference definition after two lone CRs", markdown: "x\r\r[a]: u", blocks: 1, last: `paragraph("x\r\r[a]: u")`, lastFrom: "x"},
		{name: "a leaf directive after a lone CR in a list item", markdown: "- x\r::y\n", blocks: 1, last: `bullet_list(list_item(paragraph("x\r::y")))`, lastFrom: "- x"},
		{name: "a leaf directive after a lone CR in a quote", markdown: "> x\r::y\n", blocks: 1, last: `blockquote(paragraph("x\r::y"))`, lastFrom: "> x"},
		{
			name:     "a leaf directive after a lone CR, past tables whose padding spends most of a write's budget",
			markdown: tablePaddingBomb(70) + "\n" + tablePaddingBomb(70) + "\nx\r::y\n",
			readers:  []string{"Parse", "ParseWithSourceStarts"},
			blocks:   3, last: `paragraph("x\r::y")`, lastFrom: "x\r::y",
			spends: "a write's table padding",
		},
		{
			name:     "a leaf directive after a lone CR, past a table whose padding spends most of a read-back's budget",
			markdown: tablePaddingBomb(250) + "\nx\r::y\n",
			readers:  []string{"ParseRendering", "ParseRenderingWithBlockIDs", "RenderingOutline"},
			blocks:   2, last: `paragraph("x\r::y")`, lastFrom: "x\r::y",
			spends: "a read-back's table padding",
		},
	}
}

// loneCRTreeText is node by its type, with each text it holds quoted and its children after it.
func loneCRTreeText(node *Node) string {
	if node.Type == "text" {
		return strconv.Quote(node.Text)
	}
	if len(node.Children) == 0 {
		return node.Type
	}
	children := make([]string, len(node.Children))
	for index, child := range node.Children {
		children[index] = loneCRTreeText(child)
	}
	return node.Type + "(" + strings.Join(children, ", ") + ")"
}

// A text that holds a lone CR, whose line-feed reading makes a line a reader refuses - a leaf, text
// or malformed directive, a typed block's opening line continuing a paragraph, a link reference
// definition - is taken by that reader, read as it was before lone CRs ended lines: its lone CRs
// are text. Two rows spend most of a budget, a write's and a read-back's table padding, so a
// fallback that reads on with what the line-feed reading spent is refused where it must take
// the text.
func TestLoneCRFallbackKeepsAcceptedTexts(t *testing.T) {
	t.Cleanup(func() { SetBlockIDGenerator(nil) })
	for _, row := range loneCRFallbackRows() {
		t.Run(row.name, func(t *testing.T) {
			lineFeeds := loneCRAsLineFeed(row.markdown)
			for _, reader := range loneCRReaders() {
				if !row.reads(reader.name) {
					continue
				}
				if reading := reader.of(lineFeeds); !reading.refused() {
					t.Fatalf("%s takes %.80q, the line-feed reading, so the row reads no fallback: %s", reader.name, lineFeeds, loneCRClip(reading.String()))
				}
				reading := reader.of(row.markdown)
				if reading.refused() {
					t.Errorf("%s refuses %.80q, which it takes with its lone CRs read as text: %s", reader.name, row.markdown, loneCRClip(reading.String()))
					continue
				}
				if reading.tree != nil {
					children := reading.tree.Children
					if len(children) != row.blocks || loneCRTreeText(children[len(children)-1]) != row.last {
						last := ""
						if len(children) > 0 {
							last = loneCRTreeText(children[len(children)-1])
						}
						t.Errorf("%s reads %.80q as %d blocks, the last %s, want %d, the last %s", reader.name, row.markdown, len(children), loneCRClip(last), row.blocks, row.last)
					}
				}
				if reading.starts != nil {
					if want := strings.Index(row.markdown, row.lastFrom); reading.starts[len(reading.starts)-1] != want {
						t.Errorf("%s places the blocks of %.80q at %v, want the last at %d", reader.name, row.markdown, reading.starts, want)
					}
				}
				if reading.outline != nil && (len(reading.outline.Headings) > 0 || len(reading.outline.TypedBlocks) > 0) {
					t.Errorf("%s outlines %.80q as %+v, want no heading and no typed block", reader.name, row.markdown, *reading.outline)
				}
			}
		})
	}
}

// crlfHeading is a heading of an outline as a CR LF text holds it: the markdown from its line's
// start to its `#`, and its line from its `#` to its CR LF.
type crlfHeading struct{ prefix, line string }

// crlfRows are texts whose lines end in CR LF alone, each with the top-level blocks every reader
// reads, where ParseWithSourceStarts places them in the stored bytes and what the text holds from
// each, and the headings RenderingOutline places.
var crlfRows = []struct {
	name, markdown string
	types          []string
	starts         []int
	opens          []string
	headings       []crlfHeading
}{
	{
		name: "a paragraph and a heading", markdown: "a\r\n\r\n# h\r\n",
		types: []string{"paragraph", "heading"}, starts: []int{0, 5}, opens: []string{"a\r\n", "# h\r\n"},
		headings: []crlfHeading{{"", "# h"}},
	},
	{
		name: "a list between paragraphs", markdown: "First.\r\n\r\n- a\r\n- b\r\n\r\nLast.",
		types: []string{"paragraph", "bullet_list", "paragraph"}, starts: []int{0, 10, 22}, opens: []string{"First.", "- a\r\n- b", "Last."},
	},
	{
		name: "a heading in a list item after U+0000 and multibyte text", markdown: "\x00é\r\n\r\n- # h\r\n\r\n## é日\r\n",
		types: []string{"paragraph", "bullet_list", "heading"}, starts: []int{0, 7, 16}, opens: []string{"\x00é\r\n", "- # h", "## é日"},
		headings: []crlfHeading{{"- ", "# h"}, {"", "## é日"}},
	},
}

// A CR LF ends a line as it always has, and every offset a reader gives counts the stored bytes, a
// CR LF as the two it is: a reader that wrote each CR LF as a line feed before it read would place
// every block after the first CR LF a byte early for each one before it.
func TestCRLFOffsetsCountTheStoredBytes(t *testing.T) {
	t.Cleanup(func() { SetBlockIDGenerator(nil) })
	for _, row := range crlfRows {
		t.Run(row.name, func(t *testing.T) {
			for _, reader := range loneCRReaders() {
				if reading := reader.of(row.markdown); reading.refused() {
					t.Errorf("%s refuses %q: %s", reader.name, row.markdown, reading)
				}
			}
			SetBlockIDGenerator(counterBlockIDs())
			doc, starts, err := ParseWithSourceStarts(row.markdown)
			if err != nil {
				t.Fatalf("ParseWithSourceStarts(%q): %v", row.markdown, err)
			}
			types := make([]string, len(doc.Children))
			for index, child := range doc.Children {
				types[index] = child.Type
			}
			if !slices.Equal(types, row.types) || !slices.Equal(starts, row.starts) {
				t.Fatalf("ParseWithSourceStarts(%q) reads blocks %v at %v, want %v at %v", row.markdown, types, starts, row.types, row.starts)
			}
			for index, start := range starts {
				if !strings.HasPrefix(row.markdown[start:], row.opens[index]) {
					t.Errorf("%q from block %d's start %d is %q, want it to open with %q", row.markdown, index, start, row.markdown[start:], row.opens[index])
				}
			}
			outline, err := RenderingOutline(row.markdown)
			if err != nil {
				t.Fatalf("RenderingOutline(%q): %v", row.markdown, err)
			}
			headings := []crlfHeading{}
			for _, at := range outline.Headings {
				if at.LineStart < 0 || at.LineStart > at.Start || at.Start > len(row.markdown) {
					t.Fatalf("RenderingOutline(%q) places a heading's line at %d and its `#` at %d, outside the text", row.markdown, at.LineStart, at.Start)
				}
				line, _, _ := strings.Cut(row.markdown[at.Start:], "\r\n")
				headings = append(headings, crlfHeading{row.markdown[at.LineStart:at.Start], line})
			}
			if !slices.Equal(headings, row.headings) {
				t.Errorf("RenderingOutline(%q) places headings %+v, want %+v", row.markdown, headings, row.headings)
			}
		})
	}
}

// paragraphLineEndingRows are texts a CR LF or a lone CR breaks inside a paragraph: a paragraph
// whose code span and link the line ending parts, which reads with one space between them, and a
// code span the line ending breaks, which keeps it as the line feed its line-feed form holds. Each
// row names the runs its paragraph reads as, in the document and in the syntax tree, and the
// syntax child placed at the bytes placed holds in the stored text, with the words it holds.
var paragraphLineEndingRows = []struct {
	name, markdown string
	runs, syntax   []string
	placedAt       int
	placed         string
	placedWords    []string
}{
	{
		name: "a paragraph a CR LF breaks", markdown: "ses_`evil`\r\n[a link](https://evil.example/x)",
		runs:     []string{`text "ses_"`, `text "evil" inlineCode`, `text " "`, `text "a link" link https://evil.example/x`},
		syntax:   []string{`text "ses_"`, `inlineCode "evil"`, `text " "`, `link "https://evil.example/x"`},
		placedAt: 3, placed: "[a link](https://evil.example/x)", placedWords: []string{`text "a link"`},
	},
	{
		name: "a paragraph a lone CR breaks", markdown: "ses_`evil`\r[a link](https://evil.example/x)",
		runs:     []string{`text "ses_"`, `text "evil" inlineCode`, `text " "`, `text "a link" link https://evil.example/x`},
		syntax:   []string{`text "ses_"`, `inlineCode "evil"`, `text " "`, `link "https://evil.example/x"`},
		placedAt: 3, placed: "[a link](https://evil.example/x)", placedWords: []string{`text "a link"`},
	},
	{
		name: "a code span a CR LF breaks", markdown: "ses `ev\r\nil` x",
		runs:     []string{`text "ses "`, `text "ev\nil" inlineCode`, `text " x"`},
		syntax:   []string{`text "ses "`, `inlineCode "ev\nil"`, `text " x"`},
		placedAt: 1, placed: "`ev\r\nil`",
	},
	{
		name: "a code span a lone CR breaks", markdown: "ses `ev\ril` x",
		runs:     []string{`text "ses "`, `text "ev\nil" inlineCode`, `text " x"`},
		syntax:   []string{`text "ses "`, `inlineCode "ev\nil"`, `text " x"`},
		placedAt: 1, placed: "`ev\ril`",
	},
}

// A CR LF or a lone CR inside a paragraph is a line ending, as a line feed is, and every reader of
// stored text through the engine reads the text as it reads the text's line-feed form: the
// paragraph's runs (paragraphLineEndingRows), with no carriage return in any text, a soft break
// read as one space and a code span's line ending kept as a line feed. A reader that places a node
// places it at its bytes in the stored text, the CR LF's two bytes counted. The browser's readings
// of the same texts are packages/proof-editor/tests/line-ending-in-a-paragraph.test.ts.
func TestACRLFOrALoneCRInsideAParagraphReadsAsALineFeedDoes(t *testing.T) {
	t.Parallel()
	lineFeeds := strings.NewReplacer("\r\n", "\n", "\r", "\n")
	for _, row := range paragraphLineEndingRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, markdown := range []string{row.markdown, lineFeeds.Replace(row.markdown)} {
				type treeReading struct {
					reader string
					tree   *Node
					err    error
				}
				var trees []treeReading
				for _, reader := range storedTreeReaders {
					tree, err := reader.read(markdown)
					trees = append(trees, treeReading{reader.name, tree, err})
				}
				for _, mode := range []struct {
					name string
					mode DisplayMode
				}{{"DisplayLatest", DisplayLatest}, {"DisplayVersion", DisplayVersion}, {"DisplayBody", DisplayBody}} {
					trees = append(trees, treeReading{"ReadForDisplay " + mode.name, ReadForDisplay(markdown, mode.mode), nil})
				}
				withSyntax, renderedSyntax, renderedErr := ParseRenderingWithSyntax(markdown)
				trees = append(trees, treeReading{"ParseRenderingWithSyntax", withSyntax, renderedErr})
				for _, reading := range trees {
					if reading.err != nil {
						t.Errorf("%s(%q): %v", reading.reader, markdown, reading.err)
						continue
					}
					if runs := paragraphRuns(reading.tree); !slices.Equal(runs, row.runs) {
						t.Errorf("%s(%q) reads %q, want one paragraph of %q", reading.reader, markdown, runs, row.runs)
					}
					Walk(reading.tree, func(node *Node) bool {
						if strings.Contains(node.Text, "\r") {
							t.Errorf("%s(%q) keeps a carriage return in the text %q", reading.reader, markdown, node.Text)
						}
						return true
					})
				}

				readSyntax, err := ReadSyntax(markdown)
				for _, reading := range []struct {
					reader string
					root   *SyntaxNode
					err    error
				}{{"ReadSyntax", readSyntax, err}, {"ParseRenderingWithSyntax", renderedSyntax, renderedErr}} {
					if reading.err != nil {
						t.Errorf("%s(%q): %v", reading.reader, markdown, reading.err)
						continue
					}
					if len(reading.root.Children) != 1 || reading.root.Children[0].Type != "paragraph" {
						t.Errorf("%s(%q) reads %d blocks, want one paragraph", reading.reader, markdown, len(reading.root.Children))
						continue
					}
					paragraph := reading.root.Children[0]
					if syntax := syntaxRuns(paragraph.Children); !slices.Equal(syntax, row.syntax) {
						t.Errorf("%s(%q) reads the paragraph as %q, want %q", reading.reader, markdown, syntax, row.syntax)
						continue
					}
					placed := paragraph.Children[row.placedAt]
					if words := syntaxRuns(placed.Children); row.placedWords != nil && !slices.Equal(words, row.placedWords) {
						t.Errorf("%s(%q) reads the %s's words as %q, want %q", reading.reader, markdown, placed.Type, words, row.placedWords)
					}
					if markdown == row.markdown && (placed.From < 0 || placed.To > len(markdown) || placed.From > placed.To || markdown[placed.From:placed.To] != row.placed) {
						t.Errorf("%s(%q) places the %s at [%d, %d), want the bytes that hold %q", reading.reader, markdown, placed.Type, placed.From, placed.To, row.placed)
					}
					WalkSyntax(reading.root, func(node *SyntaxNode) bool {
						if node.Value != nil && strings.Contains(*node.Value, "\r") {
							t.Errorf("%s(%q) keeps a carriage return in the %s %q", reading.reader, markdown, node.Type, *node.Value)
						}
						return true
					})
				}
			}
		})
	}
}

// lineEndingPositions are the places a line ending can stand in, each written with {E} where it
// stands, which TestEveryPositionReadsACRLFOrALoneCRAsItsLineFeedForm reads with each ending.
var lineEndingPositions = []struct{ name, form string }{
	{"a paragraph", "ses_`evil`{E}[a link](https://evil.example/x)"},
	{"a heading", "a{E}b{E}==="},
	{"a mark", "*a{E}b*"},
	{"a link's words", "see [a{E}link](https://evil.example/x)"},
	{"a code span", "ses `ev{E}il` x"},
	{"a fenced code block", "```{E}a{E}b{E}```{E}"},
	{"an indented code block", "    a{E}    b{E}"},
	{"inline raw HTML", "a <b{E}c>d</b> e"},
	{"a picture's words", "![a{E}b](u)"},
	{"a link's title", `[a](u "t{E}u")`},
	{"a picture's title", `![a](u "t{E}u")`},
}

// syntaxWithoutPlaces is node as JSON without its places (From, To and the facts in Data), which
// count the text as given, so two spellings of one text read alike compare equal.
func syntaxWithoutPlaces(t *testing.T, node *SyntaxNode) string {
	t.Helper()
	var strip func(node SyntaxNode) SyntaxNode
	strip = func(node SyntaxNode) SyntaxNode {
		node.From, node.To, node.Data = 0, 0, nil
		children := make([]SyntaxNode, len(node.Children))
		for index, child := range node.Children {
			children[index] = strip(child)
		}
		node.Children = children
		return node
	}
	data, err := json.Marshal(strip(*node))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// A CR LF or a lone CR is a line ending, as a line feed is, wherever it stands
// (lineEndingPositions): every reader of stored text through the engine reads a text holding one
// as it reads the text's line-feed form, with no carriage return anywhere in the tree, and the
// tree writes the bytes the line-feed form's tree writes and reads back as itself. A block of raw
// HTML, which the document refuses, is refused with the words it is refused with in its line-feed
// form.
func TestEveryPositionReadsACRLFOrALoneCRAsItsLineFeedForm(t *testing.T) {
	t.Parallel()
	type treeReader struct {
		name string
		read func(markdown string) (*Node, error)
	}
	var readers []treeReader
	for _, reader := range storedTreeReaders {
		readers = append(readers, reader)
	}
	for _, mode := range []struct {
		name string
		mode DisplayMode
	}{{"DisplayLatest", DisplayLatest}, {"DisplayVersion", DisplayVersion}, {"DisplayBody", DisplayBody}} {
		readers = append(readers, treeReader{"ReadForDisplay " + mode.name, func(markdown string) (*Node, error) {
			return ReadForDisplay(markdown, mode.mode), nil
		}})
	}
	readers = append(readers, treeReader{"ParseRenderingWithSyntax", func(markdown string) (*Node, error) {
		tree, _, err := ParseRenderingWithSyntax(markdown)
		return tree, err
	}})
	syntaxReaders := []struct {
		name string
		read func(markdown string) (*SyntaxNode, error)
	}{
		{"ReadSyntax", ReadSyntax},
		{"ParseRenderingWithSyntax", func(markdown string) (*SyntaxNode, error) {
			_, syntax, err := ParseRenderingWithSyntax(markdown)
			return syntax, err
		}},
	}
	endings := []struct{ name, ending string }{{"a CR LF", "\r\n"}, {"a lone CR", "\r"}}
	for _, position := range lineEndingPositions {
		lineFeedForm := strings.ReplaceAll(position.form, "{E}", "\n")
		for _, ending := range endings {
			markdown := strings.ReplaceAll(position.form, "{E}", ending.ending)
			t.Run(ending.name+" in "+position.name, func(t *testing.T) {
				t.Parallel()
				for _, reader := range readers {
					tree, err := reader.read(markdown)
					lineFeedTree, lineFeedErr := reader.read(lineFeedForm)
					if err != nil || lineFeedErr != nil {
						t.Errorf("%s(%q): %v; of its line-feed form: %v", reader.name, markdown, err, lineFeedErr)
						continue
					}
					data, err := tree.JSON()
					if err != nil {
						t.Fatal(err)
					}
					if !tree.Equal(lineFeedTree) || strings.Contains(string(data), `\r`) {
						lineFeedData, _ := lineFeedTree.JSON()
						t.Errorf("%s(%q) reads %s, want its line-feed form's reading %s", reader.name, markdown, data, lineFeedData)
					}
				}
				for _, reader := range syntaxReaders {
					syntax, err := reader.read(markdown)
					lineFeedSyntax, lineFeedErr := reader.read(lineFeedForm)
					if err != nil || lineFeedErr != nil {
						t.Errorf("%s(%q): %v; of its line-feed form: %v", reader.name, markdown, err, lineFeedErr)
						continue
					}
					got, want := syntaxWithoutPlaces(t, syntax), syntaxWithoutPlaces(t, lineFeedSyntax)
					if got != want || strings.Contains(got, `\r`) {
						t.Errorf("%s(%q) reads %s, want its line-feed form's reading %s", reader.name, markdown, got, want)
					}
				}
				tree, err := Parse(markdown)
				if err != nil {
					t.Fatalf("Parse(%q): %v", markdown, err)
				}
				lineFeedTree, err := Parse(lineFeedForm)
				if err != nil {
					t.Fatalf("Parse(%q): %v", lineFeedForm, err)
				}
				written, lineFeedWritten := mustRender(t, tree), mustRender(t, lineFeedTree)
				if written != lineFeedWritten {
					t.Errorf("Render(Parse(%q)) = %q, want the line-feed form's %q", markdown, written, lineFeedWritten)
				}
				back, err := ParseRendering(written)
				if err != nil {
					t.Fatalf("ParseRendering(%q): %v", written, err)
				}
				if !back.Equal(tree) {
					backData, _ := back.JSON()
					treeData, _ := tree.JSON()
					t.Errorf("ParseRendering(%q) reads %s, want the tree written, %s", written, backData, treeData)
				}
			})
		}
	}

	const blockHTML = "<div>{E}a{E}</div>{E}"
	_, lineFeedRefusal := Parse(strings.ReplaceAll(blockHTML, "{E}", "\n"))
	if lineFeedRefusal == nil {
		t.Fatal("Parse takes a block of raw HTML, which the document refuses")
	}
	t.Logf("a block of raw HTML with line feeds is refused: %v", lineFeedRefusal)
	for _, ending := range endings {
		markdown := strings.ReplaceAll(blockHTML, "{E}", ending.ending)
		_, refusal := Parse(markdown)
		t.Logf("with %s: %v", ending.name, refusal)
		if refusal == nil || refusal.Error() != lineFeedRefusal.Error() {
			t.Errorf("Parse(%q) answers %v, want its line-feed form's refusal %q", markdown, refusal, lineFeedRefusal)
		}
	}
}

// paragraphRuns is each child of doc's one block, which must be a paragraph, by its type, its text
// and its marks, a link's with its address; nil where doc holds anything else.
func paragraphRuns(doc *Node) []string {
	if doc == nil || len(doc.Children) != 1 || doc.Children[0].Type != "paragraph" {
		return nil
	}
	runs := make([]string, 0, len(doc.Children[0].Children))
	for _, child := range doc.Children[0].Children {
		run := fmt.Sprintf("%s %q", child.Type, child.Text)
		for _, mark := range child.Marks {
			run += " " + mark.Type
			if mark.Type == "link" {
				run += " " + attrsOf[LinkAttrs](mark.Attrs.Core).Href.Value()
			}
		}
		runs = append(runs, run)
	}
	return runs
}

// syntaxRuns is each of nodes by its type and its value, a link's address standing for its value.
func syntaxRuns(nodes []SyntaxNode) []string {
	runs := make([]string, 0, len(nodes))
	for _, node := range nodes {
		value := node.Value
		if node.URL != nil {
			value = node.URL
		}
		if value == nil {
			runs = append(runs, node.Type)
			continue
		}
		runs = append(runs, fmt.Sprintf("%s %q", node.Type, *value))
	}
	return runs
}

// The upload's list and quote keep the ranges of the stored character references, not the
// shorter ranges their decoded CR characters would occupy. The writer spells the reference
// `&#xD;` and the bullet `*`, each as long as the stored spelling, so the block API cuts the same
// ranges of the bytes the writer stores.
func TestStoredCarriageReturnEntitiesKeepBlockRanges(t *testing.T) {
	t.Cleanup(func() { SetBlockIDGenerator(nil) })
	const stored = "- a&#13;b\n\n> c&#13;d\n"
	const written = "- a&#xD;b\n\n> c&#xD;d\n"
	SetBlockIDGenerator(counterBlockIDs())
	tree, starts, err := ParseWithSourceStarts(stored)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(starts, []int{0, 11}) {
		t.Fatalf("stored source starts = %v, want [0 11]", starts)
	}
	rendered, blocks, err := RenderWithBlockOffsets(tree)
	if err != nil {
		t.Fatal(err)
	}
	type blockRange struct {
		kind     string
		from, to int
	}
	ranges := make([]blockRange, len(blocks))
	for index, block := range blocks {
		ranges[index] = blockRange{block.Type, block.From, block.To}
	}
	want := []blockRange{
		{"bullet_list", 0, 9}, {"paragraph", 2, 9},
		{"blockquote", 11, 20}, {"paragraph", 13, 20},
	}
	t.Logf("stored %q: top-level starts %v, rendered block ranges %+v", stored, starts, ranges)
	if rendered != written || !slices.Equal(ranges, want) {
		t.Errorf("rendered %q at %+v, want the writer's bytes %q at %+v", rendered, ranges, written, want)
	}
}
