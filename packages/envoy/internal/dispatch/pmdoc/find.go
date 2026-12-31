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

type Range struct {
	From int `json:"from"`
	To   int `json:"to"`
}

var ErrTargetNotFound = errors.New("target not found")
var ErrTargetSpansBlocks = errors.New("target spans textblocks")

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

func (e *MarkNotAllowedError) Place() string {
	singular, _ := e.place()
	return singular
}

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

func FindQuote(doc *Node, quote string, occurrence *int, near *int) (Range, error) {
	return NewQuoteFinder(doc).Find(quote, occurrence, near)
}

type QuoteFinder struct {
	doc      *Node
	valid    bool
	prepared bool
	err      error
	text     flattenedText
	textRead bool
	parts    *blockParts
}

func NewQuoteFinder(doc *Node) *QuoteFinder {
	return &QuoteFinder{doc: doc}
}

func (d ValidDocument) QuoteFinder() *QuoteFinder {
	return &QuoteFinder{doc: d.doc, valid: true}
}

// EditQuoteFinder answers a finder for an edit, which changes the text of one textblock: a match that
// spans textblocks counts only where no other match does.
func (d ValidDocument) EditQuoteFinder() *QuoteFinder {
	if d.parts == nil {
		d = d.ForEdits()
	}
	return &QuoteFinder{doc: d.doc, valid: true, parts: d.parts}
}

func (f *QuoteFinder) Find(quote string, occurrence, near *int) (Range, error) {
	r, _, err := f.FindSpelling(quote, occurrence, near)
	return r, err
}

func (f *QuoteFinder) FindSpelling(quote string, occurrence, near *int) (Range, Spelling, error) {
	matches, err := f.matches(quote)
	if err != nil {
		return Range{}, Spelling{}, err
	}
	match, err := f.choose(quote, matches, occurrence, near)
	if err != nil {
		return Range{}, Spelling{}, err
	}
	return match.Range, f.spelling(match), nil
}

func (f *QuoteFinder) OccurrenceOf(quote string, r Range) (occurrence, matches int, found bool) {
	all, err := f.matches(quote)
	if err != nil {
		return 0, 0, false
	}
	return occurrenceIn(all, r)
}

func (f *QuoteFinder) ListItemOccurrenceOf(quote string, r Range) (occurrence, matches int, found bool) {
	item := ParseListItemQuote(quote)
	if item.Text == "" || f.prepare() != nil {
		return 0, 0, false
	}
	return occurrenceIn(f.listItemMatches(item), r)
}

func occurrenceIn(all []quoteMatch, r Range) (occurrence, matches int, found bool) {
	for index, match := range all {
		if match.Range == r {
			return index, len(all), true
		}
	}
	return 0, len(all), false
}

// FindWritten finds quote as the document's text shows it, reading no Markdown in it. Where nothing
// matches, its ErrQuoteNotFound names no nearest block.
func (f *QuoteFinder) FindWritten(quote string, occurrence *int) (Range, error) {
	if err := f.prepare(); err != nil {
		return Range{}, err
	}
	matches := f.cascade(writtenCascade, quote, nil)
	if len(matches) == 0 {
		return Range{}, &ErrQuoteNotFound{}
	}
	match, err := f.choose(quote, matches, occurrence, nil)
	if err != nil {
		return Range{}, err
	}
	return match.Range, nil
}

func (f *QuoteFinder) FindPlain(quote string, occurrence *int) (Range, error) {
	if err := f.prepare(); err != nil {
		return Range{}, err
	}
	match, err := f.choose(quote, f.cascade(quoteCascade[:1], quote, nil), occurrence, nil)
	if err != nil {
		return Range{}, err
	}
	return match.Range, nil
}

// QuotableText returns the text of block as a quote of it reads: a space stands where something else than text parts two runs.
func QuotableText(block *Node) string { return buildFlattenedText(block, false).value }

// FindPlainIn returns the only literal match wholly inside span.
// A match counts only where its first and last characters are the document's own text:
// the space that stands between two separated text runs may lie inside a match, never at its edge.
// It returns false without an error when there is not exactly one match.
func (f *QuoteFinder) FindPlainIn(quote string, span Range) (Range, bool, error) {
	if err := f.prepare(); err != nil {
		return Range{}, false, err
	}
	positions := f.whole().positions
	matches := f.plainMatches(quote, sort.SearchInts(positions, span.From), sort.SearchInts(positions, span.To))
	if len(matches) != 1 {
		return Range{}, false, nil
	}
	return matches[0], true, nil
}

// FindPlainOver returns, in document order, each literal match that is the only one to hold some piece whole.
// The pieces stand in document order. FindPlainIn says what the edges of a match are.
func (f *QuoteFinder) FindPlainOver(quote string, pieces []Range) ([]Range, error) {
	if err := f.prepare(); err != nil {
		return nil, err
	}
	positions, units := f.whole().positions, text.Units16(quote)
	var found []Range
	from, to := 0, 0
	for _, piece := range pieces {
		start := max(sort.SearchInts(positions, piece.To)-units, 0)
		if start >= to {
			found = append(found, f.plainMatches(quote, from, to)...)
			from = start
		}
		to = max(to, min(sort.SearchInts(positions, piece.From)+units, len(positions)))
	}
	found = append(found, f.plainMatches(quote, from, to)...)
	var only []Range
	for _, piece := range pieces {
		at := sort.Search(len(found), func(index int) bool { return found[index].To >= piece.To })
		if at == len(found) || found[at].From > piece.From || (at+1 < len(found) && found[at+1].From <= piece.From) {
			continue
		}
		if len(only) == 0 || only[len(only)-1] != found[at] {
			only = append(only, found[at])
		}
	}
	return only, nil
}

func (f *QuoteFinder) plainMatches(quote string, from, to int) []Range {
	if from >= to {
		return nil
	}
	edges := strings.HasPrefix(quote, " ") || strings.HasSuffix(quote, " ")
	var found []Range
	for _, match := range exactQuoteMatchesIn(f.text, quote, from, to) {
		if !edges || (f.text.ownText(match.textFrom) && f.text.ownText(match.textTo-1)) {
			found = append(found, match.Range)
		}
	}
	return found
}

// FindListItem finds the item that quote selects by its list marker. Where it selects none, its
// ErrQuoteNotFound names no nearest block.
func (f *QuoteFinder) FindListItem(quote string, occurrence *int) (Range, Spelling, error) {
	if err := f.prepare(); err != nil {
		return Range{}, Spelling{}, err
	}
	item := ParseListItemQuote(quote)
	var matches []quoteMatch
	if item.Text != "" {
		matches = f.listItemMatches(item)
	}
	if len(matches) == 0 {
		return Range{}, Spelling{}, &ErrQuoteNotFound{}
	}
	match, err := f.choose(quote, matches, occurrence, nil)
	if err != nil {
		return Range{}, Spelling{}, err
	}
	return match.Range, f.spelling(match), nil
}

func (f *QuoteFinder) choose(quote string, matches []quoteMatch, occurrence, near *int) (quoteMatch, error) {
	doc := f.doc
	if len(matches) == 0 {
		return quoteMatch{}, quoteNotFound(doc, quote)
	}
	if f.parts != nil && !f.parts.inOneTextblock(matches[0].Range) {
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
	var around contexts16
	if f.parts != nil {
		around.value = f.parts.text(textWritten).value
	} else {
		around.value = f.whole().value
	}
	for _, match := range matches {
		candidates = append(candidates, Candidate{
			Range:   match.Range,
			Context: around.between(max(0, match.textFrom-40), match.textTo+40),
		})
	}
	return quoteMatch{}, &ErrTargetAmbiguous{Target: quote, Candidates: candidates}
}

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
		title := quote[len(marker):]
		if strings.TrimSpace(title) == "" {
			return nil, nil
		}
		return f.cascade(quoteCascade[:], title, wholeHeadings), nil
	}
	return f.cascade(quoteCascade[:], quote, nil), nil
}

func (f *QuoteFinder) listItemMatches(item ListItemQuote) []quoteMatch {
	return f.cascade(quoteCascade[:], item.Text, func(doc *Node, _ flattenedText, matches []quoteMatch) []quoteMatch {
		return listItemMatches(doc, matches, item)
	})
}

type matchFilter func(doc *Node, text flattenedText, matches []quoteMatch) []quoteMatch

func (f *QuoteFinder) cascade(readings []quoteReading, quote string, kept matchFilter) []quoteMatch {
	var spans []quoteMatch
	for _, read := range readings {
		step, ok := read(quote)
		if !ok {
			continue
		}
		matches := f.stepMatches(step, kept)
		if len(matches) == 0 {
			continue
		}
		if f.parts == nil {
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

func (f *QuoteFinder) stepMatches(step quoteStep, kept matchFilter) []quoteMatch {
	if f.parts == nil {
		return keptMatches(kept, f.doc, f.whole(), step.match(f.whole()))
	}
	var matches []quoteMatch
	for _, place := range f.parts.places(step.form, step.needle) {
		for _, match := range keptMatches(kept, place.doc, place.text, step.match(place.text)) {
			match.Range = Range{From: match.From + place.start, To: match.To + place.start}
			match.textFrom, match.textTo = match.textFrom+place.units, match.textTo+place.units
			match.place = &place
			matches = append(matches, match)
		}
	}
	return matches
}

func keptMatches(kept matchFilter, doc *Node, text flattenedText, matches []quoteMatch) []quoteMatch {
	if kept == nil || len(matches) == 0 {
		return matches
	}
	return kept(doc, text, matches)
}

func (f *QuoteFinder) spelling(match quoteMatch) Spelling {
	if match.place == nil {
		return f.text.spelling(match)
	}
	spelled := match.place.text.spelling(match)
	for index := range spelled.units {
		spelled.units[index].pos += match.place.start
	}
	return spelled
}

func (f *QuoteFinder) withinTextblocks(matches []quoteMatch) []quoteMatch {
	for index, match := range matches {
		if f.parts.inOneTextblock(match.Range) {
			continue
		}
		inside := slices.Clone(matches[:index])
		for _, rest := range matches[index+1:] {
			if f.parts.inOneTextblock(rest.Range) {
				inside = append(inside, rest)
			}
		}
		return inside
	}
	return matches
}

func (f *QuoteFinder) SpansBlocks(r Range) bool {
	parts := f.parts
	if parts == nil {
		parts = newBlockParts(f.doc.Children, nil)
	}
	return !parts.inOneTextblock(r)
}

func (f *QuoteFinder) prepare() error {
	if f.doc == nil {
		return fmt.Errorf("%w: FindQuote wants a document", ErrSchema)
	}
	if !f.prepared {
		f.prepared = true
		if !f.valid {
			f.err = f.doc.Validate()
		}
	}
	return f.err
}

func (f *QuoteFinder) whole() flattenedText {
	if !f.textRead {
		f.textRead = true
		f.text = buildFlattenedText(f.doc, false)
	}
	return f.text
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

func listItemMatches(doc *Node, candidates []quoteMatch, item ListItemQuote) []quoteMatch {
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
	var matches []quoteMatch
	for _, match := range candidates {
		for _, s := range starts {
			if match.From == s.from && match.To <= s.end {
				matches = append(matches, match)
				break
			}
		}
	}
	return matches
}

func (d ValidDocument) FindHeading(title string, occurrence *int) (Range, error) {
	if d.doc == nil {
		return Range{}, wantsDocument("FindHeading")
	}
	var matches []Candidate
	starts := d.blockStarts()
	for index, child := range d.doc.Children {
		if child.Type == "heading" {
			headingText := TextContent(child)
			if headingText == title {
				matches = append(matches, Candidate{
					Range:   Range{From: starts[index], To: starts[index+1]},
					Context: headingText,
				})
			}
		}
	}
	if len(matches) == 0 {
		return Range{}, headingNotFound(d.doc, title)
	}
	if occurrence != nil {
		if *occurrence < 0 || *occurrence >= len(matches) {
			return Range{}, headingNotFound(d.doc, title)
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
	texts          []Range
	textsDone      bool
	carried        map[inlineMarkup][]uint64
	lacking        map[inlineMarkup]lackingRunes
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

func (t flattenedText) ownText(at int) bool {
	if !t.forms.textsDone {
		t.forms.texts = textRanges(t.forms.doc)
		t.forms.textsDone = true
	}
	pos, texts := t.positions[at], t.forms.texts
	index := sort.Search(len(texts), func(index int) bool { return texts[index].To > pos })
	return index < len(texts) && texts[index].From <= pos
}

func textRanges(doc *Node) []Range {
	var texts []Range
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		if node.Type == "text" && pos < end {
			texts = append(texts, Range{From: pos, To: end})
		}
		return true
	})
	return texts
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
	place    *textPlace
}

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

type quoteReading func(quote string) (step quoteStep, ok bool)

type quoteStep struct {
	form   textForm
	needle string
	match  func(flattenedText) []quoteMatch
}

var (
	quoteCascade   = [...]quoteReading{exactQuote, normalizedQuote, markdownQuote}
	writtenCascade = quoteCascade[:2]
)

func exactQuote(quote string) (quoteStep, bool) {
	return quoteStep{form: textWritten, needle: string([]rune(quote)), match: func(text flattenedText) []quoteMatch {
		return exactQuoteMatches(text, quote)
	}}, quote != ""
}

func normalizedQuote(quote string) (quoteStep, bool) {
	needle, _ := normalizedRanges(quote)
	endsInSpace := unicode.IsSpace(lastRune(quote))
	return quoteStep{form: textNormalized, needle: string(needle), match: func(text flattenedText) []quoteMatch {
		matches := normalizedQuoteMatches(text, needle)
		if endsInSpace {
			return text.throughEndSpace(matches)
		}
		return matches
	}}, len(needle) > 0
}

func markdownQuote(quote string) (quoteStep, bool) {
	rendered, marked := renderedMarkdownQuote(quote)
	if !marked {
		return quoteStep{}, false
	}
	needle, _ := rendered.normalizedForm()
	return quoteStep{form: textNormalized, needle: string(needle), match: func(text flattenedText) []quoteMatch {
		matches := normalizedMarkdownQuoteMatches(text, &rendered)
		if unicode.IsSpace(lastRune(quote)) || unicode.IsSpace(lastRune(rendered.value)) {
			return text.throughEndSpace(matches)
		}
		return matches
	}}, len(needle) > 0
}

func exactQuoteMatches(flat flattenedText, quote string) []quoteMatch {
	return exactQuoteMatchesIn(flat, quote, 0, len(flat.positions))
}

func exactQuoteMatchesIn(flat flattenedText, quote string, from, to int) []quoteMatch {
	needle := text.Encode16(quote)
	var matches []quoteMatch
	for _, offset := range findAllUnits(flat.units16()[from:to], needle) {
		offset += from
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

func normalizedQuoteMatches(text flattenedText, needle []rune) []quoteMatch {
	normalizedText, textSpans := text.normalizedForm()
	if len(needle) == 0 || len(textSpans) == 0 {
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
	return matches
}

func renderedMarkdownQuote(quote string) (flattenedText, bool) {
	parsed, err := parseStampedAt(quote, fromStart, keepLeadingMark, quoteBudget(), MintBlockID)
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

	offsets := findAllRunes(normalizedText, needle)
	if len(offsets) == 0 {
		return nil
	}
	checks := quoteMarkupChecks(text, *quote)
	var matches []quoteMatch
	for _, offset := range offsets {
		if slices.ContainsFunc(checks, func(check markupCheck) bool { return !check.holdsAt(offset) }) {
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

// markupCheck holds one mark of a quote against a text: a bit for each rune of the quote that carries the mark, and one for each
// rune of the text that lacks it. The quote's mark holds at a match if no rune has both. A quote can match a text that repeats
// itself at nearly every rune, so to read each match rune by rune would take the square of the text's length.
type markupCheck struct {
	carried []uint64
	text    lackingRunes
}

// lackingRunes holds the bits of a text's runes that lack a mark, and for each word of them the first word from there on that has a
// bit, with one entry more for the end.
type lackingRunes struct {
	bits []uint64
	next []int
}

func quoteMarkupChecks(text, quote flattenedText) []markupCheck {
	var checks []markupCheck
	for _, mark := range [...]inlineMarkup{inlineMarkupCode, inlineMarkupStrong, inlineMarkupEmphasis, inlineMarkupLink} {
		carried := quote.runesCarrying(mark)
		if slices.ContainsFunc(carried, func(word uint64) bool { return word != 0 }) {
			checks = append(checks, markupCheck{carried: carried, text: text.runesLacking(mark)})
		}
	}
	return checks
}

func (c markupCheck) holdsAt(offset int) bool {
	first, shift := offset/64, offset%64
	for word := c.text.next[first]; word <= first+len(c.carried); word = c.text.next[word+1] {
		countFindWork(1)
		lacking, index := c.text.bits[word], word-first
		if index < len(c.carried) && c.carried[index]&(lacking>>shift) != 0 {
			return false
		}
		if index > 0 && c.carried[index-1]&(lacking<<(64-shift)) != 0 {
			return false
		}
	}
	return true
}

func (t flattenedText) runesCarrying(mark inlineMarkup) []uint64 {
	carried, done := t.forms.carried[mark]
	if !done {
		_, spans := t.normalizedForm()
		carried = runeBits(t.marks, spans, func(markup inlineMarkup) bool { return markup&mark != 0 })
		if t.forms.carried == nil {
			t.forms.carried = map[inlineMarkup][]uint64{}
		}
		t.forms.carried[mark] = carried
	}
	return carried
}

func (t flattenedText) runesLacking(mark inlineMarkup) lackingRunes {
	lacking, done := t.forms.lacking[mark]
	if !done {
		_, spans := t.normalizedForm()
		lacking.bits = runeBits(t.marks, spans, func(markup inlineMarkup) bool { return markup&mark == 0 })
		lacking.next = make([]int, len(lacking.bits)+1)
		lacking.next[len(lacking.bits)] = math.MaxInt
		for word := len(lacking.bits) - 1; word >= 0; word-- {
			lacking.next[word] = lacking.next[word+1]
			if lacking.bits[word] != 0 {
				lacking.next[word] = word
			}
		}
		if t.forms.lacking == nil {
			t.forms.lacking = map[inlineMarkup]lackingRunes{}
		}
		t.forms.lacking[mark] = lacking
	}
	return lacking
}

func runeBits(marks []inlineMarkup, spans []range16, holds func(inlineMarkup) bool) []uint64 {
	bits := make([]uint64, len(spans)/64+1)
	for index, span := range spans {
		if holds(markupInRange(marks, span)) {
			bits[index/64] |= 1 << (index % 64)
		}
	}
	return bits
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

func wholeHeadings(doc *Node, text flattenedText, candidates []quoteMatch) []quoteMatch {
	var headings []Range
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		if node.Type == "heading" {
			headings = append(headings, Range{From: pos + 1, To: end - 1})
		}
		return true
	})
	var matches []quoteMatch
	for _, match := range candidates {
		index := sort.Search(len(headings), func(index int) bool { return headings[index].To > match.From })
		if index < len(headings) && wholeText(text, match, headings[index]) {
			matches = append(matches, match)
		}
	}
	return matches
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
	for _, value := range value {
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

func FindMark(doc *Node, markType, id string) (Range, string, bool) {
	key := MarkRef{Type: markType, ID: id}
	f, ok := FindMarks(doc, []MarkRef{key})[key]
	return f.Range, f.Quote, ok
}

// HoldsUnreadNode reports whether within holds a part of a node that a quote does not show: a picture, a footnote reference or HTML.
func HoldsUnreadNode(doc *Node, within Range) bool {
	held := false
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		held = held || isInlineNodeType(node.Type) && node.Type != "text" && node.Type != "hardbreak" && pos < within.To && within.From < end
		return !held
	})
	return held
}

type MarkFound struct {
	Range Range
	Quote string
	Attrs MarkAttrs
	later []markedBlock
}

type markedBlock struct{ quoted, from, before int }

func (f MarkFound) BlocksContaining(quote string) []MarkFound {
	if len(f.later) == 0 || quote == "" {
		return nil
	}
	blockAt := func(offset int) int {
		return sort.Search(len(f.later), func(index int) bool { return f.later[index].quoted > offset })
	}
	var groups []MarkFound
	ended := -1
	for from := 0; ; {
		at := strings.Index(f.Quote[from:], quote)
		if at < 0 {
			return groups
		}
		first, last := blockAt(from+at), blockAt(from+at+len(quote))
		if last == ended {
			groups = groups[:len(groups)-1]
		}
		ended = last
		groups = append(groups, f.blocks(first, last))
		if first == len(f.later) {
			return groups
		}
		from = f.later[first].quoted
	}
}

func (f MarkFound) BlocksFrom(block Range) (MarkFound, bool) {
	if block.From <= f.Range.From && f.Range.From < block.To {
		return f, true
	}
	first := sort.Search(len(f.later), func(index int) bool { return f.later[index].from >= block.From })
	if first == len(f.later) || f.later[first].from >= block.To {
		return MarkFound{}, false
	}
	return f.blocks(first+1, len(f.later)), true
}

// EachBlock returns the marked text of each block of f.
func (f MarkFound) EachBlock() []MarkFound {
	each := make([]MarkFound, 0, len(f.later)+1)
	for index := range len(f.later) + 1 {
		each = append(each, f.blocks(index, index))
	}
	return each
}

func (f MarkFound) blocks(first, last int) MarkFound {
	group := MarkFound{Range: f.Range, Attrs: f.Attrs}
	from, to := 0, len(f.Quote)
	if first > 0 {
		from, group.Range.From = f.later[first-1].quoted, f.later[first-1].from
	}
	if last < len(f.later) {
		to, group.Range.To = f.later[last].quoted-1, f.later[last].before
	}
	group.Quote = f.Quote[from:to]
	return group
}

func FindMarks(doc *Node, keys []MarkRef) map[MarkRef]MarkFound {
	places := findMarkPlaces(doc, keys, true)
	found := make(map[MarkRef]MarkFound, len(places))
	for key, at := range places {
		found[key] = at[0]
	}
	return found
}

func FindMarkPlaces(doc *Node, keys []MarkRef) map[MarkRef][]MarkFound {
	return findMarkPlaces(doc, keys, false)
}

func findMarkPlaces(doc *Node, keys []MarkRef, firstOnly bool) map[MarkRef][]MarkFound {
	if len(keys) == 0 {
		return nil
	}
	wanted := make(map[MarkRef]*markSearch, len(keys))
	for _, key := range keys {
		if _, ok := wanted[key]; !ok {
			wanted[key] = &markSearch{}
		}
	}
	unfinished := len(wanted)
	var open []*markSearch
	run, block := 0, 0
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		if isTextblock(node.Type) {
			block++
		}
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
			if search.state == markOutside {
				search.state = markOpen
				search.last, search.block = -1, block
				search.found = MarkFound{Range: Range{From: pos, To: pos}, Attrs: mark.Attrs}
				open = append(open, search)
			}
			search.add(node.Text, pos, end, block)
		}
		kept := open[:0]
		for _, search := range open {
			if search.run == run {
				kept = append(kept, search)
				continue
			}
			search.close()
			if firstOnly {
				search.state = markClosed
				unfinished--
			}
		}
		clear(open[len(kept):])
		open = kept
		return unfinished > 0
	})
	for _, search := range open {
		search.close()
	}
	places := make(map[MarkRef][]MarkFound, len(wanted))
	for key, search := range wanted {
		if len(search.places) > 0 {
			places[key] = search.places
		}
	}
	return places
}

type markSearchState uint8

const (
	markOutside markSearchState = iota
	markOpen
	markClosed
)

type markSearch struct {
	state   markSearchState
	places  []MarkFound
	found   MarkFound
	run     int
	block   int
	quote   strings.Builder
	last    int
	pending []int
}

func (s *markSearch) add(text string, pos, end, block int) {
	before := s.found.Range.To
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
	if s.block != block {
		s.block = block
		s.found.later = append(s.found.later, markedBlock{quoted: s.quote.Len() + 1, from: pos, before: before})
	}
	s.write(nulAsReplacement(text), pos, end)
}

func (s *markSearch) write(text string, pos, end int) {
	if s.last >= 0 && pos != s.last {
		s.quote.WriteByte(' ')
	}
	s.quote.WriteString(text)
	s.last = end
}

func (s *markSearch) close() {
	s.state = markOutside
	s.found.Quote = s.quote.String()
	s.places = append(s.places, s.found)
	s.quote = strings.Builder{}
	s.pending = nil
}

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
	By    string
	Split bool
}

func ListMarks(doc *Node) []Marked {
	var marked []Marked
	for _, mark := range markRunsOf(doc).marks {
		marked = append(marked, mark.Marked)
	}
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
		if !MarkAllowedInTextblock(mark.Type, spans[last].textblock) {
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

// MarkAllowedInTextblock says whether a textblock of this type can hold a mark of markType.
func MarkAllowedInTextblock(markType, textblock string) bool {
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

func StripAnchorMarks(node *Node) *Node {
	if node == nil {
		return nil
	}
	return cloneNode(writtenTree(node, false, false))
}

func stripAnchorMarksShared(node *Node) *Node {
	if node == nil {
		return nil
	}
	return writtenTree(node, false, false)
}
