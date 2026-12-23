package pmdoc

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Range is a half-open ProseMirror position range.
type Range struct {
	From int `json:"from"`
	To   int `json:"to"`
}

// ErrTargetNotFound is the text an agent reads when a quote, heading or block anchor does not
// resolve, so it names no internal package.
var ErrTargetNotFound = errors.New("target not found")
var ErrTargetSpansBlocks = errors.New("target spans textblocks")

// ErrMarkNotAllowed is the refusal of a mark on text that stands where the schema allows no mark of
// its type: an ask's in a code block, or any anchor's in front matter. The refusal is a
// *MarkNotAllowedError, which is ErrSchema too, so a caller that only knows ErrSchema still sees
// it, and one that wrote the text itself can tell it apart from a fault of the document or the
// server.
var ErrMarkNotAllowed = errors.New("mark not allowed on this text")

type MarkNotAllowedError struct {
	Mark      string
	Textblock string
	At        int
}

func (e *MarkNotAllowedError) Error() string {
	return fmt.Sprintf("%s: mark %q is not allowed in %s", ErrSchema, e.Mark, e.Place())
}

func (e *MarkNotAllowedError) Is(target error) bool {
	return target == ErrMarkNotAllowed || target == ErrSchema
}

// Place names, for a person, where the refused text stands: "a code block", or "the front matter"
// for text no textblock holds, since in a document inside the schema only front matter holds text
// outside a paragraph, heading or code block.
func (e *MarkNotAllowedError) Place() string {
	singular, _ := e.place()
	return singular
}

// PlacePlural names several places of the kind the refused text stands in, for a count to stand
// before: "code blocks". It is empty where a document inside the schema holds one place of the
// kind at most - the front matter - so a caller counting the places a quote landed in names that
// one as Place names it however often the quote landed there.
func (e *MarkNotAllowedError) PlacePlural() string {
	_, plural := e.place()
	return plural
}

func (e *MarkNotAllowedError) place() (singular, plural string) {
	switch e.Textblock {
	case "":
		return "the front matter", ""
	case "code_block":
		return "a code block", "code blocks"
	}
	return e.Textblock, e.Textblock + "s"
}

// ErrQuoteNotFound reports a quote miss with up to three closest rendered textblocks, in
// document order among equals, and how many places the quote did match — nonzero only when an
// occurrence was out of range. It unwraps ErrTargetNotFound so callers can preserve their
// existing miss handling.
type ErrQuoteNotFound struct {
	Nearest []string
	Matches int
}

func (e *ErrQuoteNotFound) Error() string {
	return fmt.Sprintf("%s; nearest blocks: %s", ErrTargetNotFound, QuoteBlocks(e.Nearest))
}

func (e *ErrQuoteNotFound) Unwrap() error { return ErrTargetNotFound }

func QuoteBlocks(blocks []string) string {
	quoted := make([]string, len(blocks))
	for index, block := range blocks {
		quoted[index] = fmt.Sprintf("%q", block)
	}
	return strings.Join(quoted, " | ")
}

// ErrHeadingNotFound reports a `heading:` anchor miss with the anchor text and the document's
// closest headings. Heading anchors match the whole heading text exactly: a prefix of a longer
// heading is a miss, because prefix matching would make every anchor ambiguous.
type ErrHeadingNotFound struct {
	Title   string
	Nearest []string
}

func (e *ErrHeadingNotFound) Error() string {
	if len(e.Nearest) == 0 {
		return fmt.Sprintf("heading anchor %q not found; the document has no headings", e.Title)
	}
	return fmt.Sprintf(
		"heading anchor %q not found; a heading anchor matches the whole heading text exactly; nearest headings: %s",
		e.Title, QuoteBlocks(e.Nearest),
	)
}

func (e *ErrHeadingNotFound) Unwrap() error { return ErrTargetNotFound }

const nearestBlockCount = 3

var atxHeadingMarker = regexp.MustCompile(`^#{1,6} +`)

type Candidate struct {
	Range
	Context string `json:"context"`
}

// ErrTargetAmbiguous reports a quote that needs an occurrence or position hint. Target is the
// text that matched in several places, so the reader knows which of its quotes to narrow.
type ErrTargetAmbiguous struct {
	Target     string
	Candidates []Candidate
}

func (e *ErrTargetAmbiguous) Error() string {
	return fmt.Sprintf(
		"%q matches %d places; pass a zero-based occurrence, or quote more of the surrounding text",
		e.Target, len(e.Candidates),
	)
}

// FindQuote finds quote in the document text and returns its ProseMirror
// range. occurrence is zero-based. When several exact matches exist, near
// chooses the range whose start is nearest the ProseMirror position hint.
func FindQuote(doc *Node, quote string, occurrence *int, near *int) (Range, error) {
	return NewQuoteFinder(doc).Find(quote, occurrence, near)
}

// QuoteFinder answers FindQuote for many quotes over one document. It flattens the document's
// text once, at its first match (Find or NearestFirst), and every later match reuses that text and
// the forms derived from it, so a write that resolves many quotes against one tree walks it once
// rather than once a quote. A finder from NewQuoteFinder validates the document there too, at that
// first match; one from ValidDocument.QuoteFinder holds a tree validated already and never
// validates it again. The document must not change while the finder is in use.
type QuoteFinder struct {
	doc            *Node
	valid          bool
	prepared       bool
	err            error
	text           flattenedText
	inOneTextblock bool
	textblocks     []Range
	textblocksDone bool
}

// NewQuoteFinder returns a finder over doc. It reads nothing of doc until its first Find.
func NewQuoteFinder(doc *Node) *QuoteFinder {
	return &QuoteFinder{doc: doc}
}

// QuoteFinder is a finder over d's tree whose first match does not validate it again; every answer
// is NewQuoteFinder's for the same tree. The zero ValidDocument holds no tree, so its finder
// answers FindQuote's error for a nil document.
func (d ValidDocument) QuoteFinder() *QuoteFinder {
	return &QuoteFinder{doc: d.doc, valid: true}
}

// EditQuoteFinder is QuoteFinder for a document edit's quotes - a replace's or a delete's find,
// an insert's or a move's anchor - which no edit can take across two textblocks: a match that
// spans two or more counts toward neither the quote's matches nor its ambiguity (cascade), so a
// quote with one match inside one textblock resolves to it whatever spans it also has, and one
// with two or more there is ErrTargetAmbiguous naming those alone. A quote whose only matches span
// textblocks resolves to the first of them, which the edit refuses as spanning blocks. A comment's
// or an ask's anchor keeps QuoteFinder's count, spans included.
func (d ValidDocument) EditQuoteFinder() *QuoteFinder {
	return &QuoteFinder{doc: d.doc, valid: true, inOneTextblock: true}
}

// Find is FindQuote(doc, quote, occurrence, near): the same range or the same error.
func (f *QuoteFinder) Find(quote string, occurrence, near *int) (Range, error) {
	r, _, err := f.FindSpelling(quote, occurrence, near)
	return r, err
}

// FindSpelling is Find, and the inline markup the quote spells over the range it matched
// (Spelling): a document edit reads its find as markup only where the finder did.
func (f *QuoteFinder) FindSpelling(quote string, occurrence, near *int) (Range, Spelling, error) {
	matches, err := f.matches(quote)
	if err != nil {
		return Range{}, Spelling{}, err
	}
	match, err := f.choose(quote, matches, occurrence, near)
	if err != nil {
		return Range{}, Spelling{}, err
	}
	return match.Range, f.text.spelling(match), nil
}

// OccurrenceOf is the occurrence that resolves quote to r as FindSpelling resolves it, the index
// of r among the quote's matches, and how many matches the quote has; found is false where none
// of them is r. An edit's finder counts only matches inside one textblock (cascade), as
// FindSpelling does.
func (f *QuoteFinder) OccurrenceOf(quote string, r Range) (occurrence, matches int, found bool) {
	all, err := f.matches(quote)
	if err != nil {
		return 0, 0, false
	}
	return occurrenceIn(all, r)
}

// ListItemOccurrenceOf is OccurrenceOf for a quote that opens with a list item's marker, read as
// the items it selects (FindListItem): the occurrence that resolves quote to r as FindListItem
// resolves it, the index of r among the items' matches, and how many it has; found is false where
// none of them is r, or quote selects no item.
func (f *QuoteFinder) ListItemOccurrenceOf(quote string, r Range) (occurrence, matches int, found bool) {
	item := ParseListItemQuote(quote)
	if item.Text == "" || f.prepare() != nil {
		return 0, 0, false
	}
	return occurrenceIn(listItemQuoteMatches(f.doc, f.text, item), r)
}

func occurrenceIn(all []quoteMatch, r Range) (occurrence, matches int, found bool) {
	for index, match := range all {
		if match.Range == r {
			return index, len(all), true
		}
	}
	return 0, len(all), false
}

// FindWritten is Find over the matchers that read a quote as written - exactly, then with its
// whitespace normalized (writtenCascade) - and not as markdown: a quote that opens with a list
// item's marker selects an item where it matches no text as written (FindListItem), and the
// markdown reading, which takes the marker for list syntax and drops it, comes after that
// selection. Only a document edit asks it; the range is Find's for a quote either matcher holds.
func (f *QuoteFinder) FindWritten(quote string, occurrence *int) (Range, error) {
	if err := f.prepare(); err != nil {
		return Range{}, err
	}
	matches := f.cascade(writtenCascade, quote)
	match, err := f.choose(quote, matches, occurrence, nil)
	if err != nil {
		return Range{}, err
	}
	return match.Range, nil
}

// FindPlain finds quote in the document's plain text exactly, as a reply's quote of a block names
// it: the characters of the text runs joined, so markdown in the quote, a leading `#` and a run of
// white space the text does not hold are the characters they are, and never Find's markdown,
// heading or normalized match. Matches overlap (findAll), and occurrence counts them from 0 as
// Find's does; a miss or an occurrence past the last match is *ErrQuoteNotFound, and several
// matches with no occurrence *ErrTargetAmbiguous.
func (f *QuoteFinder) FindPlain(quote string, occurrence *int) (Range, error) {
	if err := f.prepare(); err != nil {
		return Range{}, err
	}
	match, err := f.choose(quote, exactQuoteMatches(f.text, quote), occurrence, nil)
	if err != nil {
		return Range{}, err
	}
	return match.Range, nil
}

// FindListItem answers a quote that opens with a list item's marker (ParseListItemQuote) by the
// items it selects (listItemQuoteMatches), choosing among them as Find chooses among a quote's
// matches, and the markup the item's text spells over the range it matched, as FindSpelling
// reports it; a quote that selects no item is Find's miss. Only a document edit asks it, after
// FindWritten matched nothing: a quote a comment or an ask anchors is text the document held, whose
// marker is text, so no anchor is ever read as a selector.
func (f *QuoteFinder) FindListItem(quote string, occurrence *int) (Range, Spelling, error) {
	if err := f.prepare(); err != nil {
		return Range{}, Spelling{}, err
	}
	item := ParseListItemQuote(quote)
	if item.Text == "" {
		return Range{}, Spelling{}, quoteNotFound(f.doc, quote)
	}
	match, err := f.choose(quote, listItemQuoteMatches(f.doc, f.text, item), occurrence, nil)
	if err != nil {
		return Range{}, Spelling{}, err
	}
	return match.Range, f.text.spelling(match), nil
}

func (f *QuoteFinder) choose(quote string, matches []quoteMatch, occurrence, near *int) (quoteMatch, error) {
	doc := f.doc
	if len(matches) == 0 {
		return quoteMatch{}, quoteNotFound(doc, quote)
	}
	if f.inOneTextblock && !f.insideOneTextblock(matches[0].Range) {
		return matches[0], nil
	}
	if occurrence != nil {
		if *occurrence < 0 || *occurrence >= len(matches) {
			miss := quoteNotFound(doc, quote)
			var missing *ErrQuoteNotFound
			if errors.As(miss, &missing) {
				missing.Matches = len(matches)
			}
			return quoteMatch{}, miss
		}
		return matches[*occurrence], nil
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if near != nil {
		return slices.MinFunc(matches, nearerFirst(*near)), nil
	}

	candidates := make([]Candidate, 0, len(matches))
	for _, match := range matches {
		candidates = append(candidates, Candidate{
			Range:   match.Range,
			Context: context16(f.text.value, max(0, match.textFrom-40), min(text.Units16(f.text.value), match.textTo+40)),
		})
	}
	return quoteMatch{}, &ErrTargetAmbiguous{Target: quote, Candidates: candidates}
}

// NearestFirst is every range quote matches, as Find matches it, ordered as Find with near chooses
// among them: the nearest to near first, and of two as near, the earlier. Find with near returns
// its first. A quote that matches nothing is ErrTargetNotFound itself, without ranking the
// document's blocks for the nearest ones the way Find's miss does, which costs another walk of the
// document: a caller that drops the miss pays nothing to describe it. A caller whose first choice
// cannot carry what it writes there takes the next.
func (f *QuoteFinder) NearestFirst(quote string, near int) ([]Range, error) {
	matches, err := f.matches(quote)
	if err != nil {
		return nil, err
	}
	if len(matches) == 0 {
		return nil, ErrTargetNotFound
	}
	slices.SortFunc(matches, nearerFirst(near))
	ranges := make([]Range, len(matches))
	for index, match := range matches {
		ranges[index] = match.Range
	}
	return ranges, nil
}

func nearerFirst(near int) func(left, right quoteMatch) int {
	return func(left, right quoteMatch) int {
		if byDistance := distance(left.From, near) - distance(right.From, near); byDistance != 0 {
			return byDistance
		}
		return left.From - right.From
	}
}

func (f *QuoteFinder) matches(quote string) ([]quoteMatch, error) {
	if err := f.prepare(); err != nil {
		return nil, err
	}
	if marker := atxHeadingMarker.FindString(quote); marker != "" && marker != quote {
		return headingQuoteMatches(f.doc, f.text, quote[len(marker):]), nil
	}
	return f.cascade(quoteCascade[:], quote), nil
}

func (f *QuoteFinder) cascade(matchers []func(flattenedText, string) []quoteMatch, quote string) []quoteMatch {
	var spans []quoteMatch
	for _, matcher := range matchers {
		matches := matcher(f.text, quote)
		if len(matches) == 0 {
			continue
		}
		if !f.inOneTextblock {
			return matches
		}
		if inside := f.withinTextblocks(matches); len(inside) > 0 {
			return inside
		}
		if spans == nil {
			spans = matches
		}
	}
	return spans
}

func (f *QuoteFinder) withinTextblocks(matches []quoteMatch) []quoteMatch {
	for index, match := range matches {
		if f.insideOneTextblock(match.Range) {
			continue
		}
		inside := slices.Clone(matches[:index])
		for _, rest := range matches[index+1:] {
			if f.insideOneTextblock(rest.Range) {
				inside = append(inside, rest)
			}
		}
		return inside
	}
	return matches
}

func (f *QuoteFinder) insideOneTextblock(r Range) bool {
	if !f.textblocksDone {
		f.textblocksDone = true
		walk(f.doc, func(node *Node, _ []int, pos, end int) bool {
			if isTextblock(node.Type) {
				f.textblocks = append(f.textblocks, Range{From: pos + 1, To: end - 1})
			}
			return true
		})
	}
	at := sort.Search(len(f.textblocks), func(index int) bool { return f.textblocks[index].From > r.From }) - 1
	return at >= 0 && r.To <= f.textblocks[at].To
}

// SpansBlocks reports whether r is not wholly contained by one textblock of the finder's document.
// Inline code and links remain inside their containing textblock. It is read off the finder's
// textblock ranges (insideOneTextblock), so no question after the first walks the document.
func (f *QuoteFinder) SpansBlocks(r Range) bool { return !f.insideOneTextblock(r) }

func (f *QuoteFinder) prepare() error {
	if f.doc == nil {
		return fmt.Errorf("%w: FindQuote wants a document", ErrSchema)
	}
	if !f.prepared {
		f.prepared = true
		if !f.valid {
			f.err = f.doc.Validate()
		}
		if f.err == nil {
			f.text = buildFlattenedText(f.doc, false)
		}
	}
	return f.err
}

var listItemTaskBox = regexp.MustCompile(`^\[([ xX])\][ \t]+`)

type ListItemQuote struct {
	Kind    MarkerKind
	Checked *bool
	Text    string
}

func ParseListItemQuote(quote string) ListItemQuote {
	marker, width := LeadingBlockMarker(quote)
	if marker.Kind != MarkerOrdered && marker.Kind != MarkerBullet {
		return ListItemQuote{}
	}
	item := ListItemQuote{Kind: marker.Kind, Text: quote[width:]}
	if box := listItemTaskBox.FindStringSubmatch(item.Text); box != nil {
		checked := box[1] != " "
		item.Checked = &checked
		item.Text = item.Text[len(box[0]):]
	}
	return item
}

func listItemQuoteMatches(doc *Node, text flattenedText, item ListItemQuote) []quoteMatch {
	type start struct{ from, end int }
	var starts []start
	walk(doc, func(node *Node, path []int, pos, end int) bool {
		if node.Type != "paragraph" || textblockMarker(doc, node, path).Kind != item.Kind {
			return true
		}
		if item.Checked != nil {
			checked, task := attrsOf[ListItemAttrs](nodeAtPath(doc, path[:len(path)-1]).Attrs.Core).Checked.Get()
			if !task || checked != *item.Checked {
				return true
			}
		}
		starts = append(starts, start{from: pos + 1, end: end - 1})
		return true
	})
	if len(starts) == 0 {
		return nil
	}
	for _, matcher := range quoteCascade {
		var matches []quoteMatch
		for _, match := range matcher(text, item.Text) {
			for _, s := range starts {
				if match.From == s.from && match.To <= s.end {
					matches = append(matches, match)
					break
				}
			}
		}
		if len(matches) > 0 {
			return matches
		}
	}
	return nil
}

// FindHeading finds the heading whose text, as a read serves it (TextContent), equals title
// exactly. occurrence is zero-based; without it, repeated titles return ErrTargetAmbiguous.
// It validates doc first: a nil tree wants a document, and one Validate refuses is Validate's
// error. It validates the tree rather than the document (ValidateDocument), so a tree that is no
// document is searched for its headings as it always was, and finds none.
func FindHeading(doc *Node, title string, occurrence *int) (Range, error) {
	if doc == nil {
		return Range{}, wantsDocument("FindHeading")
	}
	if err := doc.Validate(); err != nil {
		return Range{}, err
	}
	return findHeading(doc, title, occurrence)
}

func (d ValidDocument) FindHeading(title string, occurrence *int) (Range, error) {
	if d.doc == nil {
		return Range{}, wantsDocument("FindHeading")
	}
	return findHeading(d.doc, title, occurrence)
}

func findHeading(doc *Node, title string, occurrence *int) (Range, error) {
	var matches []Candidate
	pos := 0
	for _, child := range doc.Children {
		end := pos + nodeSize(child)
		if child.Type == "heading" {
			headingText := TextContent(child)
			if headingText == title {
				matches = append(matches, Candidate{
					Range:   Range{From: pos, To: end},
					Context: headingText,
				})
			}
		}
		pos = end
	}
	if len(matches) == 0 {
		return Range{}, headingNotFound(doc, title)
	}
	if occurrence != nil {
		if *occurrence < 0 || *occurrence >= len(matches) {
			return Range{}, headingNotFound(doc, title)
		}
		return matches[*occurrence].Range, nil
	}
	if len(matches) == 1 {
		return matches[0].Range, nil
	}
	return Range{}, &ErrTargetAmbiguous{Target: title, Candidates: matches}
}

func headingNotFound(doc *Node, title string) error {
	type ranked struct {
		text   string
		prefix int
	}
	var candidates []ranked
	for _, child := range doc.Children {
		if child.Type != "heading" {
			continue
		}
		heading := TextContent(child)
		candidates = append(candidates, ranked{text: heading, prefix: commonPrefixLength(title, heading)})
	}
	sort.SliceStable(candidates, func(left, right int) bool {
		return candidates[left].prefix > candidates[right].prefix
	})
	nearest := make([]string, 0, nearestBlockCount)
	for _, candidate := range candidates[:min(nearestBlockCount, len(candidates))] {
		nearest = append(nearest, firstRunes(candidate.text, 120))
	}
	return &ErrHeadingNotFound{Title: title, Nearest: nearest}
}

func Size(doc *Node) int {
	return nodeSize(doc)
}

type inlineMarkup uint8

const (
	inlineMarkupCode inlineMarkup = 1 << iota
	inlineMarkupStrong
	inlineMarkupEmphasis
	inlineMarkupLink
)

type flattenedText struct {
	value     string
	positions []int
	marks     []inlineMarkup
	links     []linkedUnits
	forms     *textForms
}

type linkedUnits struct {
	from, to int
	link     linkTarget
}

type linkTarget struct {
	href, title string
}

func markLinkTarget(mark Mark) linkTarget {
	attrs, _ := mark.Attrs.Core.(LinkAttrs)
	return linkTarget{href: attrs.Href.Value(), title: attrs.Title.Value()}
}

func (t flattenedText) linkIn(span range16) linkTarget {
	index := sort.Search(len(t.links), func(index int) bool { return t.links[index].to > span.from })
	if index < len(t.links) && t.links[index].from < span.to {
		return t.links[index].link
	}
	return linkTarget{}
}

type textForms struct {
	units          []uint16
	unitsDone      bool
	normalized     []rune
	spans          []range16
	normalizedDone bool
	doc            *Node
	endSpaces      []Range
	endSpacesDone  bool
}

func (t flattenedText) units16() []uint16 {
	if !t.forms.unitsDone {
		t.forms.units = text.Encode16(t.value)
		t.forms.unitsDone = true
	}
	return t.forms.units
}

func (t flattenedText) normalizedForm() ([]rune, []range16) {
	if !t.forms.normalizedDone {
		t.forms.normalized, t.forms.spans = normalizedRanges(t.value)
		t.forms.normalizedDone = true
	}
	return t.forms.normalized, t.forms.spans
}

func (t flattenedText) endSpaces() []Range {
	if !t.forms.endSpacesDone {
		t.forms.endSpaces = textblockEndSpaces(t.forms.doc)
		t.forms.endSpacesDone = true
	}
	return t.forms.endSpaces
}

func textblockEndSpaces(doc *Node) []Range {
	var spaces []Range
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		if !isTextblock(node.Type) {
			return true
		}
		from := end - 1
		for index := len(node.Children) - 1; index >= 0 && node.Children[index].Type == "text"; index-- {
			value := node.Children[index].Text
			kept := strings.TrimRightFunc(value, unicode.IsSpace)
			from -= text.Units16(value[len(kept):])
			if kept != "" {
				break
			}
		}
		if from < end-1 {
			spaces = append(spaces, Range{From: from, To: end - 1})
		}
		return true
	})
	return spaces
}

func (t flattenedText) throughEndSpace(matches []quoteMatch) []quoteMatch {
	if len(matches) == 0 {
		return matches
	}
	spaces := t.endSpaces()
	for index, match := range matches {
		at := sort.Search(len(spaces), func(index int) bool { return spaces[index].From > match.To }) - 1
		if at < 0 || match.To >= spaces[at].To {
			continue
		}
		matches[index].textTo += spaces[at].To - match.To
		matches[index].To = spaces[at].To
	}
	return matches
}

func flattenedTextSize(doc *Node) (units, bytes int) {
	texts := 0
	Walk(doc, func(node *Node) bool {
		if node.Type != "text" {
			return true
		}
		texts++
		units += text.Units16(node.Text)
		bytes += len(node.Text) + 2*strings.Count(node.Text, "\x00")
		return true
	})
	if texts > 0 {
		units += texts - 1
		bytes += texts - 1
	}
	return units, bytes
}

func buildFlattenedText(doc *Node, links bool) flattenedText {
	units, bytes := flattenedTextSize(doc)
	var out strings.Builder
	out.Grow(bytes)
	positions := make([]int, 0, units)
	marks := make([]inlineMarkup, 0, units)
	var linked []linkedUnits
	lastEnd := -1
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		if node.Type != "text" {
			return true
		}
		if lastEnd >= 0 && lastEnd != pos {
			out.WriteByte(' ')
			positions = append(positions, lastEnd)
			marks = append(marks, 0)
		}
		markup := nodeInlineMarkup(node)
		from := len(positions)
		for _, char := range nulAsReplacement(node.Text) {
			out.WriteRune(char)
			width := text.RuneUnits16(char)
			for offset := range width {
				positions = append(positions, pos+offset)
				marks = append(marks, markup)
			}
			pos += width
		}
		if links && markup&inlineMarkupLink != 0 {
			linked = append(linked, linkedUnits{from: from, to: len(positions), link: linkOf(node.Marks)})
		}
		lastEnd = end
		return true
	})
	return flattenedText{value: out.String(), positions: positions, marks: marks, links: linked, forms: &textForms{doc: doc}}
}

func linkOf(marks []Mark) linkTarget {
	for _, mark := range marks {
		if mark.Type == "link" {
			return markLinkTarget(mark)
		}
	}
	return linkTarget{}
}

func nodeInlineMarkup(node *Node) inlineMarkup {
	var markup inlineMarkup
	for _, mark := range node.Marks {
		markup |= markTypeMarkup(mark.Type)
	}
	return markup
}

func markTypeMarkup(markType string) inlineMarkup {
	switch markType {
	case "inlineCode":
		return inlineMarkupCode
	case "strong":
		return inlineMarkupStrong
	case "emphasis":
		return inlineMarkupEmphasis
	case "link":
		return inlineMarkupLink
	}
	return 0
}

type quoteMatch struct {
	Range
	textFrom int
	textTo   int
	quote    *flattenedText
	offset   int
}

// Spelling is the inline markup a quote spells over the range it matched, as the finder read it:
// for a quote matched as markdown (markdownQuoteMatches), the markup the quote writes over each
// UTF-16 unit of the match's text, as the matcher paired the quote's text with the document's,
// and the URL and title of the link it writes there. A quote matched as written, exactly or with
// its whitespace normalized, spells none: a `*`, `_` or backtick in it is text the document holds,
// not markup. The zero Spelling spells nothing.
type Spelling struct {
	units []spelledUnit
}

type spelledUnit struct {
	pos    int
	markup inlineMarkup
	link   linkTarget
}

func (t flattenedText) spelling(match quoteMatch) Spelling {
	if match.quote == nil {
		return Spelling{}
	}
	_, textSpans := t.normalizedForm()
	_, quoteSpans := match.quote.normalizedForm()
	units := make([]spelledUnit, 0, match.textTo-match.textFrom)
	for index, quoteSpan := range quoteSpans {
		markup := markupInRange(match.quote.marks, quoteSpan)
		var link linkTarget
		if markup&inlineMarkupLink != 0 {
			link = match.quote.linkIn(quoteSpan)
		}
		textSpan := textSpans[match.offset+index]
		for unit := textSpan.from; unit < textSpan.to; unit++ {
			units = append(units, spelledUnit{pos: t.positions[unit], markup: markup, link: link})
		}
	}
	return Spelling{units: units}
}

func (s Spelling) writes(mark Mark, from, to int) (markup, own bool) {
	kind := markTypeMarkup(mark.Type)
	if kind == 0 {
		return false, true
	}
	link := kind == inlineMarkupLink
	var target linkTarget
	if link {
		target = markLinkTarget(mark)
	}
	own = true
	written, bare := false, false
	for _, unit := range s.units {
		if unit.pos < from || unit.pos >= to {
			continue
		}
		if unit.markup&kind == 0 {
			bare = true
			continue
		}
		if link && unit.link != target {
			own = false
		}
		written = true
	}
	return written && !bare, own
}

var (
	quoteCascade   = [...]func(flattenedText, string) []quoteMatch{exactQuoteMatches, normalizedQuoteMatches, markdownQuoteMatches}
	writtenCascade = quoteCascade[:2]
)

func exactQuoteMatches(flat flattenedText, quote string) []quoteMatch {
	needle := text.Encode16(quote)
	var matches []quoteMatch
	for _, offset := range findAllUnits(flat.units16(), needle) {
		matches = append(matches, quoteMatch{
			Range: Range{
				From: flat.positions[offset],
				To:   flat.positions[offset+len(needle)-1] + 1,
			},
			textFrom: offset,
			textTo:   offset + len(needle),
		})
	}
	return matches
}

type range16 struct {
	from int
	to   int
}

func normalizedQuoteMatches(text flattenedText, quote string) []quoteMatch {
	normalizedText, textSpans := text.normalizedForm()
	needle, quoteSpans := normalizedRanges(quote)
	if len(needle) == 0 || len(textSpans) == 0 || len(quoteSpans) == 0 {
		return nil
	}

	var matches []quoteMatch
	for _, offset := range findAllRunes(normalizedText, needle) {
		from := textSpans[offset].from
		to := textSpans[offset+len(needle)-1].to
		matches = append(matches, quoteMatch{
			Range: Range{
				From: text.positions[from],
				To:   text.positions[to-1] + 1,
			},
			textFrom: from,
			textTo:   to,
		})
	}
	if unicode.IsSpace(lastRune(quote)) {
		return text.throughEndSpace(matches)
	}
	return matches
}

func markdownQuoteMatches(text flattenedText, quote string) []quoteMatch {
	rendered, marked := renderedMarkdownQuote(quote)
	if !marked {
		return nil
	}
	matches := normalizedMarkdownQuoteMatches(text, &rendered)
	if unicode.IsSpace(lastRune(quote)) || unicode.IsSpace(lastRune(rendered.value)) {
		return text.throughEndSpace(matches)
	}
	return matches
}

func renderedMarkdownQuote(quote string) (flattenedText, bool) {
	parsed, err := parseStamped(quote, keepLeadingMark, quoteBudget())
	if err != nil {
		return flattenedText{}, false
	}
	rendered := buildFlattenedText(parsed, true)
	if rendered.value == quote || !hasInlineMarkup(rendered.marks) && !holdsCharacterReference(quote) {
		return flattenedText{}, false
	}
	return rendered, true
}

func holdsCharacterReference(value string) bool {
	for offset := 0; ; {
		at := strings.IndexByte(value[offset:], '&')
		if at < 0 {
			return false
		}
		if _, _, ok := characterReferenceAt(value, offset+at); ok {
			return true
		}
		offset += at + 1
	}
}

func hasInlineMarkup(marks []inlineMarkup) bool {
	for _, markup := range marks {
		if markup != 0 {
			return true
		}
	}
	return false
}

func normalizedMarkdownQuoteMatches(text flattenedText, quote *flattenedText) []quoteMatch {
	normalizedText, textSpans := text.normalizedForm()
	needle, quoteSpans := quote.normalizedForm()
	if len(needle) == 0 || len(textSpans) == 0 || len(quoteSpans) == 0 {
		return nil
	}

	var matches []quoteMatch
	for _, offset := range findAllRunes(normalizedText, needle) {
		if !matchingInlineMarkup(text, *quote, textSpans[offset:offset+len(needle)], quoteSpans) {
			continue
		}
		from := textSpans[offset].from
		to := textSpans[offset+len(needle)-1].to
		matches = append(matches, quoteMatch{
			Range: Range{
				From: text.positions[from],
				To:   text.positions[to-1] + 1,
			},
			textFrom: from,
			textTo:   to,
			quote:    quote,
			offset:   offset,
		})
	}
	return matches
}

func matchingInlineMarkup(text, quote flattenedText, textSpans, quoteSpans []range16) bool {
	for index, quoteSpan := range quoteSpans {
		required := markupInRange(quote.marks, quoteSpan)
		if required == 0 {
			continue
		}
		if markupInRange(text.marks, textSpans[index])&required != required {
			return false
		}
	}
	return true
}

func markupInRange(marks []inlineMarkup, span range16) inlineMarkup {
	var markup inlineMarkup
	for index := span.from; index < span.to; index++ {
		markup |= marks[index]
	}
	return markup
}

func quoteNotFound(doc *Node, quote string) error {
	if marker := atxHeadingMarker.FindString(quote); marker != "" {
		quote = quote[len(marker):]
	} else if item := ParseListItemQuote(quote); item.Text != "" {
		quote = item.Text
	} else if rendered, marked := renderedMarkdownQuote(quote); marked {
		quote = rendered.value
	}
	return &ErrQuoteNotFound{Nearest: nearestBlocks(doc, quote, nearestBlockCount)}
}

func nearestBlocks(doc *Node, quote string, limit int) []string {
	type ranked struct {
		text   string
		prefix int
	}
	var candidates []ranked
	walk(doc, func(node *Node, _ []int, _, _ int) bool {
		if isTextblock(node.Type) {
			candidate := TextContent(node)
			candidates = append(candidates, ranked{text: candidate, prefix: commonPrefixLength(quote, candidate)})
		}
		return true
	})
	sort.SliceStable(candidates, func(left, right int) bool {
		return candidates[left].prefix > candidates[right].prefix
	})
	nearest := make([]string, 0, limit)
	for _, candidate := range candidates[:min(limit, len(candidates))] {
		nearest = append(nearest, firstRunes(candidate.text, 80))
	}
	return nearest
}

func headingQuoteMatches(doc *Node, text flattenedText, title string) []quoteMatch {
	if strings.TrimSpace(title) == "" {
		return nil
	}
	var headings []Range
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		if node.Type == "heading" {
			headings = append(headings, Range{From: pos + 1, To: end - 1})
		}
		return true
	})
	if len(headings) == 0 {
		return nil
	}
	wholeHeadings := func(candidates []quoteMatch) []quoteMatch {
		var matches []quoteMatch
		for _, match := range candidates {
			index := sort.Search(len(headings), func(index int) bool { return headings[index].To > match.From })
			if index < len(headings) && wholeText(text, match, headings[index]) {
				matches = append(matches, match)
			}
		}
		return matches
	}
	for _, step := range quoteCascade {
		if matches := wholeHeadings(step(text, title)); len(matches) > 0 {
			return matches
		}
	}
	return nil
}

func wholeText(text flattenedText, match quoteMatch, block Range) bool {
	if match.From < block.From || match.To > block.To {
		return false
	}
	units := text.units16()
	for index := match.textFrom - 1; index >= 0 && text.positions[index] >= block.From; index-- {
		if !unicode.IsSpace(rune(units[index])) {
			return false
		}
	}
	for index := match.textTo; index < len(units) && text.positions[index] < block.To; index++ {
		if !unicode.IsSpace(rune(units[index])) {
			return false
		}
	}
	return true
}

// TextContent is node's text, hard breaks as line feeds, as a read serves it: each U+0000 a browser
// edit left as U+FFFD (nulAsReplacement). An ask row's question and options, a heading anchor and
// a miss's nearest blocks and headings are read through it.
func TextContent(node *Node) string {
	if node.Type == "text" {
		return nulAsReplacement(node.Text)
	}
	if node.Type == "hardbreak" {
		return "\n"
	}
	var out strings.Builder
	for _, child := range node.Children {
		out.WriteString(TextContent(child))
	}
	return out.String()
}

func commonPrefixLength(left, right string) int {
	prefix := 0
	rightOffset := 0
	for _, leftRune := range left {
		if rightOffset == len(right) {
			return prefix
		}
		rightRune, width := utf8.DecodeRuneInString(right[rightOffset:])
		if leftRune != rightRune {
			return prefix
		}
		rightOffset += width
		prefix++
	}
	return prefix
}

func firstRunes(value string, count int) string {
	for index := range value {
		if count == 0 {
			return value[:index]
		}
		count--
	}
	return value
}

func findAllUnits(haystack, needle []uint16) []int {
	return findAll(haystack, needle)
}

func findAllRunes(haystack, needle []rune) []int {
	return findAll(haystack, needle)
}

func findAll[E comparable](haystack, needle []E) []int {
	if len(needle) == 0 || len(needle) > len(haystack) {
		return nil
	}
	borders := make([]int, len(needle))
	for index, length := 1, 0; index < len(needle); index++ {
		for length > 0 && needle[index] != needle[length] {
			length = borders[length-1]
		}
		if needle[index] == needle[length] {
			length++
		}
		borders[index] = length
	}
	var matches []int
	matched := 0
	for index, element := range haystack {
		for matched > 0 && element != needle[matched] {
			matched = borders[matched-1]
		}
		if element == needle[matched] {
			matched++
		}
		if matched == len(needle) {
			matches = append(matches, index-len(needle)+1)
			matched = borders[matched-1]
		}
	}
	return matches
}

func normalizedRanges(value string) ([]rune, []range16) {
	out := make([]rune, 0, len(value))
	spans := make([]range16, 0, len(value))
	unitOffset := 0
	inWhitespace := false
	whitespace := range16{}
	for _, value := range []rune(value) {
		width := text.RuneUnits16(value)
		if unicode.IsSpace(value) {
			if !inWhitespace {
				whitespace = range16{from: unitOffset, to: unitOffset + width}
				inWhitespace = true
			} else {
				whitespace.to = unitOffset + width
			}
			unitOffset += width
			continue
		}
		if inWhitespace && len(out) > 0 {
			out = append(out, ' ')
			spans = append(spans, whitespace)
		}
		inWhitespace = false
		out = append(out, value)
		spans = append(spans, range16{from: unitOffset, to: unitOffset + width})
		unitOffset += width
	}
	return out, spans
}

func distance(left, right int) int {
	if left < right {
		return right - left
	}
	return left - right
}

// MarkSpans is the text a mark identity covers as ranges, in document order: its text runs, each
// joined to the next when no text without the mark lies between them, so a run at a textblock's
// end and one at the next textblock's start are one span across the boundary between them, as the
// browser editor takes them, while text without the mark ends a span.
func MarkSpans(doc *Node, markType, id string) []Range {
	var spans []Range
	between := false
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		if node.Type != "text" {
			return true
		}
		if !nodeHasMarkID(node, markType, id) {
			between = true
			return true
		}
		if last := len(spans) - 1; last >= 0 && !between {
			spans[last].To = end
		} else {
			spans = append(spans, Range{From: pos, To: end})
		}
		between = false
		return true
	})
	return spans
}

// FindMark finds the first document-contiguous range covered by a mark identity, the first of
// its MarkSpans, and its text, the runs joined with a space where a block boundary lies between,
// each U+0000 written as U+FFFD (nulAsReplacement): the text is what an anchor row stores as its
// quote. It is FindMarks asked for the one identity, so one walk holds the rule for both.
func FindMark(doc *Node, markType, id string) (Range, string, bool) {
	key := MarkRef{Type: markType, ID: id}
	f, ok := FindMarks(doc, []MarkRef{key})[key]
	return f.Range, f.Quote, ok
}

// MarkFound is the first mark's attributes together with its range and quote.
type MarkFound struct {
	Range Range
	Quote string
	Attrs MarkAttrs
}

// FindMarks is FindMark and FindMarkAttrs for many mark identities in one walk: each key it finds maps
// to the range and quote FindMark returns and the attributes FindMarkAttrs reads, uncopied, and a key it
// does not find is absent. A write refreshes every open anchor's range and quote, and a walk per
// anchor would make that refresh quadratic in a document carrying many of them; here a run costs
// only its own marks and the identities open at it.
func FindMarks(doc *Node, keys []MarkRef) map[MarkRef]MarkFound {
	if len(keys) == 0 {
		return map[MarkRef]MarkFound{}
	}
	wanted := make(map[MarkRef]*markSearch, len(keys))
	for _, key := range keys {
		if _, ok := wanted[key]; !ok {
			wanted[key] = &markSearch{last: -1}
		}
	}
	unfinished := len(wanted)
	var open []*markSearch
	run := 0
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		if node.Type != "text" {
			return true
		}
		run++
		for _, mark := range node.Marks {
			id, ok := mark.Attrs.ID().Get()
			if !ok {
				continue
			}
			search := wanted[MarkRef{Type: mark.Type, ID: id}]
			if search == nil || search.run == run || search.state == markClosed {
				continue
			}
			search.run = run
			if search.state == markUnseen {
				search.state = markOpen
				search.found = MarkFound{Range: Range{From: pos, To: pos}, Attrs: mark.Attrs}
				open = append(open, search)
			}
			search.add(node.Text, pos, end)
		}
		kept := open[:0]
		for _, search := range open {
			if search.run == run {
				kept = append(kept, search)
				continue
			}
			search.close()
			unfinished--
		}
		clear(open[len(kept):])
		open = kept
		return unfinished > 0
	})
	for _, search := range open {
		search.close()
	}
	found := make(map[MarkRef]MarkFound, len(wanted))
	for key, search := range wanted {
		if search.state != markUnseen {
			found[key] = search.found
		}
	}
	return found
}

type markSearchState uint8

const (
	markUnseen markSearchState = iota
	markOpen
	markClosed
)

type markSearch struct {
	state   markSearchState
	found   MarkFound
	run     int
	quote   strings.Builder
	last    int
	pending []int
}

func (s *markSearch) add(text string, pos, end int) {
	s.found.Range.To = end
	flushed := 0
	for flushed < len(s.pending) && s.pending[flushed] < end {
		s.write("", s.pending[flushed], s.pending[flushed])
		flushed++
	}
	s.pending = slices.Delete(s.pending, 0, flushed)
	if pos == end {
		s.pending = append(s.pending, pos)
		return
	}
	s.write(text, pos, end)
}

func (s *markSearch) write(text string, pos, end int) {
	if s.last >= 0 && pos != s.last {
		s.quote.WriteByte(' ')
	}
	s.quote.WriteString(text)
	s.last = end
}

func (s *markSearch) close() {
	s.state = markClosed
	s.found.Quote = nulAsReplacement(s.quote.String())
	s.quote = strings.Builder{}
	s.pending = nil
}

// WithoutQuotedMarkup is marks, each a span covering the whole of a match (MarksCovering), less
// each mark whose markup spelled, the quote's spelling of that match (QuoteFinder.FindSpelling),
// writes over the whole of it. A quote that spells a span's markup over the text it covers
// (`**Sami bold**`) leaves that mark to the text written over the match, which keeps it by writing
// it too or drops it by leaving it off; one that spells it over part of that text alone (`a **b**
// c` over `**a b c**`) spells that part's markup, not the span's, so the span keeps it. A quote
// matched as written spells nothing: its `*`, `_` or backtick is text the document holds (`2*3*4`
// in `*a 2\*3\*4 b*`). A quote inside a link that writes the link's markup with another URL or
// title leaves it as one with the link's own does: the text written over it lands outside the
// link, and the rest of the link keeps the document's URL and title (`that[ one](…)`); a quote
// over the whole link spelled so would remove the link, and is refused before it writes
// (TextblockAt.CrossedSpan). Strikethrough is never markup the finder reads, so it is never taken
// off. A link written as its own text that the match covers whole is taken off by the range alone,
// whatever the quote spells (WithoutWholeLinkWrittenAsItsText).
func WithoutQuotedMarkup(marks []Mark, spelled Spelling) []Mark {
	if len(spelled.units) == 0 {
		return marks
	}
	return slices.DeleteFunc(marks, func(mark Mark) bool {
		markup, _ := spelled.writes(mark, math.MinInt, math.MaxInt)
		return markup
	})
}

type MarkRef struct {
	Type string
	ID   string
}

type Marked struct {
	MarkRef
	By string
}

// ListMarks returns each distinct Proof or Dispatch mark identity in document
// order, with the author its first run names. doc must be a tree Validate accepts: the walk
// descends into every node's children and computes no positions.
func ListMarks(doc *Node) []Marked {
	seen := make(map[MarkRef]struct{})
	var marked []Marked
	Walk(doc, func(node *Node) bool {
		if node.Type != "text" {
			return true
		}
		for _, mark := range node.Marks {
			if !strings.HasPrefix(mark.Type, "proof") && mark.Type != "dispatchAsk" {
				continue
			}
			id, ok := mark.Attrs.ID().Get()
			if !ok {
				continue
			}
			ref := MarkRef{Type: mark.Type, ID: id}
			if _, ok := seen[ref]; ok {
				continue
			}
			seen[ref] = struct{}{}
			by := mark.Attrs.By().Value()
			marked = append(marked, Marked{MarkRef: ref, By: by})
		}
		return true
	})
	return marked
}

func FindMarkAttrs(doc *Node, markType, id string) (MarkAttrs, bool) {
	key := MarkRef{Type: markType, ID: id}
	f, ok := FindMarks(doc, []MarkRef{key})[key]
	return cloneMarkAttrs(f.Attrs), ok
}

func nodeHasMarkID(node *Node, markType, id string) bool {
	for _, mark := range node.Marks {
		if markHasID(mark, markType, id) {
			return true
		}
	}
	return false
}

func markHasID(mark Mark, markType, id string) bool {
	if mark.Type != markType {
		return false
	}
	markID, ok := mark.Attrs.ID().Get()
	return ok && markID == id
}

func MarkRange(txn *crdt.Transaction, frag *crdt.YXmlFragment, r Range, mark Mark) error {
	return NewMarkWriter(frag).Mark(txn, r, mark)
}

// MarkWriter is MarkRange for many marks written to one fragment. It reads the fragment's text
// ranges once, at the first mark it writes, and reuses them for every later one: writing a mark
// formats Yjs texts, which changes neither a text's length nor the elements holding it, so the
// ranges stay those of the fragment. Nothing but its own marks may change the fragment while the
// writer is in use.
type MarkWriter struct {
	frag     *crdt.YXmlFragment
	prepared bool
	spans    []yTextRange
	err      error
}

func NewMarkWriter(frag *crdt.YXmlFragment) *MarkWriter {
	return &MarkWriter{frag: frag}
}

func (w *MarkWriter) Mark(txn *crdt.Transaction, r Range, mark Mark) error {
	if txn == nil || w.frag == nil || r.From >= r.To {
		return fmt.Errorf("%w: invalid mark range", ErrSchema)
	}
	if !active.Load().marks[mark.Type] {
		return fmt.Errorf("%w: mark %q", ErrSchema, mark.Type)
	}
	if err := attrNestingError("mark", mark.Type, maxMarkAttrNesting, nil, mark.Attrs.carried); err != nil {
		return err
	}

	if !w.prepared {
		w.prepared = true
		w.spans, w.err = yTextRanges(w.frag)
	}
	if w.err != nil {
		return w.err
	}
	spans := w.spans
	first := sort.Search(len(spans), func(index int) bool { return spans[index].To > r.From })
	last := first
	for ; last < len(spans) && spans[last].From < r.To; last++ {
		if !markAllowedInTextblock(mark.Type, spans[last].textblock) {
			return &MarkNotAllowedError{Mark: mark.Type, Textblock: spans[last].textblock, At: spans[last].From}
		}
	}
	if first == last {
		return ErrTargetNotFound
	}

	attributes := crdt.Attributes{markAttributeKey(mark): markAttributeValue(mark)}
	for _, span := range spans[first:last] {
		from := max(r.From, span.From) - span.From
		to := min(r.To, span.To) - span.From
		span.text.Format(txn, from, to-from, attributes)
	}
	return nil
}

func markAllowedInTextblock(markType, textblock string) bool {
	if textblock != "code_block" {
		return textblock == "paragraph" || textblock == "heading"
	}
	switch markType {
	case "proofAuthored", "proofSuggestion", "proofComment", "proofFlagged", "proofApproved":
		return true
	default:
		return false
	}
}

func markAttributeValue(mark Mark) crdt.Attributes {
	value := mark.Attrs.asMap(mark.Type, false)
	if value == nil {
		return make(crdt.Attributes)
	}
	return value
}

type yTextRange struct {
	text      *crdt.YXmlText
	textblock string
	Range
}

type yTextNode struct {
	text      *crdt.YXmlText
	textblock string
}

type textLocation struct {
	pos int
	end int
}

func yTextRanges(frag *crdt.YXmlFragment) ([]yTextRange, error) {
	var texts []yTextNode
	var locations []textLocation
	if _, err := yFragmentLocations(frag, "", 1, 0, &texts, &locations); err != nil {
		return nil, err
	}

	ranges := make([]yTextRange, 0, len(texts))
	location := 0
	for _, current := range texts {
		length := current.text.Len()
		if length == 0 {
			continue
		}
		if location == len(locations) {
			return nil, fmt.Errorf("%w: Yjs text has no ProseMirror text node", ErrSchema)
		}
		from := locations[location].pos
		to := from
		for remaining := length; remaining > 0; location++ {
			if location == len(locations) || locations[location].pos != to {
				return nil, fmt.Errorf("%w: Yjs text does not align with ProseMirror text runs", ErrSchema)
			}
			width := locations[location].end - locations[location].pos
			if width > remaining {
				return nil, fmt.Errorf("%w: Yjs text splits a ProseMirror text run", ErrSchema)
			}
			to = locations[location].end
			remaining -= width
		}
		ranges = append(ranges, yTextRange{
			text:      current.text,
			textblock: current.textblock,
			Range:     Range{From: from, To: to},
		})
	}
	if location != len(locations) {
		return nil, fmt.Errorf("%w: ProseMirror text has no Yjs text", ErrSchema)
	}
	return ranges, nil
}

func yFragmentLocations(frag *crdt.YXmlFragment, textblock string, depth, pos int, texts *[]yTextNode, locations *[]textLocation) (int, error) {
	start := pos
	for _, child := range frag.Children() {
		switch current := child.(type) {
		case *crdt.YXmlText:
			if current.Len() > 0 {
				if err := treeDepthError(depth); err != nil {
					return 0, err
				}
			}
			*texts = append(*texts, yTextNode{text: current, textblock: textblock})
			delta, err := yTextDeltaInTransaction(current)
			if err != nil {
				return 0, err
			}
			for _, operation := range delta {
				value, ok := operation.Insert.(string)
				if !ok {
					return 0, fmt.Errorf("%w: unsupported Yjs text embed %T", ErrSchema, operation.Insert)
				}
				if locations != nil {
					width := text.Units16(value)
					*locations = append(*locations, textLocation{pos: pos, end: pos + width})
					pos += width
				}
			}
		case *crdt.YXmlElement:
			if err := treeDepthError(depth); err != nil {
				return 0, err
			}
			name := current.NodeName
			innerBlock := textblock
			switch name {
			case "paragraph", "heading", "code_block":
				innerBlock = name
			}
			opaque := isOpaqueNodeType(name)
			if name == "text" && locations != nil {
				*locations = append(*locations, textLocation{pos: pos, end: pos})
			}
			innerLocations := locations
			if opaque {
				innerLocations = nil
			}
			size, err := yFragmentLocations(&current.YXmlFragment, innerBlock, depth+1, pos+boundaryTokens(name)/2, texts, innerLocations)
			if err != nil {
				return 0, err
			}
			if opaque {
				pos += opaqueNodeSize(name, "")
			} else {
				pos += size + boundaryTokens(name)
			}
		default:
			return 0, fmt.Errorf("%w: unexpected Yjs child %T", ErrSchema, child)
		}
	}
	return pos - start, nil
}

func Unmark(txn *crdt.Transaction, frag *crdt.YXmlFragment, markType, id string) error {
	if txn == nil || frag == nil {
		return fmt.Errorf("%w: Unmark requires transaction and fragment", ErrSchema)
	}
	if !active.Load().marks[markType] {
		return fmt.Errorf("%w: mark %q", ErrSchema, markType)
	}

	spans, err := yTextRanges(frag)
	if err != nil {
		return err
	}
	found := false
	for _, span := range spans {
		operations, err := yTextDeltaInTransaction(span.text)
		if err != nil {
			return err
		}
		offset := 0
		for _, operation := range operations {
			value, ok := operation.Insert.(string)
			if !ok {
				return fmt.Errorf("%w: unsupported Yjs text embed %T", ErrSchema, operation.Insert)
			}
			for attributeName, attributeValue := range operation.Attributes {
				if yattrToMarkName(attributeName) == markType && markAttributeID(markType, attributeValue) == id {
					span.text.Format(txn, offset, text.Units16(value), crdt.Attributes{attributeName: nil})
					found = true
				}
			}
			offset += text.Units16(value)
		}
	}
	if !found {
		return ErrTargetNotFound
	}
	return nil
}

func markAttributeID(typ string, value any) string {
	attrs, err := attrsFromY(typ, value, false)
	if err != nil {
		return ""
	}
	return attrs.ID().Value()
}

// StripAnchorMarks is a copy of node without the marks the rendering does not write
// (renderedMarkTypes) - Proof and Dispatch anchors - and with adjacent text runs under equal
// written marks merged into one that keeps the first run's attributes and children. That is what
// the rendering reads (writtenTree), with lineBreaks false, so no line break is rewritten, and
// before characters are rewritten (charactersWrittenTree): the text and the attributes are node's own
// bytes. The copy is the caller's, which cloneNode gives whether or not the rendering writes
// anything otherwise, since callers own and change what they get (docs.asUploaded, the paragraph
// a docs edit builds, spreadDifferences).
func StripAnchorMarks(node *Node) *Node {
	if node == nil {
		return nil
	}
	return cloneNode(writtenTree(node, false, false))
}
