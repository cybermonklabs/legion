package pmdoc

import (
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// LiveFinder locates targets without decoding untouched blocks. Use it only while
// the caller's transaction holds the fragment unchanged.
// Misses and ambiguities read the whole document once for their diagnostic context.
type LiveFinder struct {
	fragment *crdt.YXmlFragment
	runs     []BlockRun
	blocks   []*Node
	whole    ValidDocument
	wholeErr error
	finder   *QuoteFinder
	reads    int
}

// NewLiveFinder locates targets in the document held by txn.
func NewLiveFinder(txn *crdt.Transaction, fragment *crdt.YXmlFragment) *LiveFinder {
	return NewSubstitutedFinder(txn, fragment, nil, nil)
}

// NewSubstitutedFinder locates targets after runs substitutes blocks into fragment.
// No runs means that every block is kept. The caller owns blocks and holds txn.
func NewSubstitutedFinder(_ *crdt.Transaction, fragment *crdt.YXmlFragment, runs []BlockRun, blocks []*Node) *LiveFinder {
	return &LiveFinder{fragment: fragment, runs: runs, blocks: blocks}
}

func (f *LiveFinder) walk() *blockWalk {
	return &blockWalk{fragment: f.fragment, runs: f.runs, blocks: f.blocks}
}

// WholeReads reports how many whole reads diagnostics needed, at most one.
func (f *LiveFinder) WholeReads() int { return f.reads }

// BlockIndex locates the first holder of id, or the last in pre-order with last.
func (f *LiveFinder) BlockIndex(id string, last bool) (int, bool, error) {
	if id == "" {
		return 0, false, nil
	}
	found, top, depth, current := -1, 0, 0, 0
	walk := f.walk()
	walk.intoLeaves = true
	walk.enterElement = func(e elementView, _ int) error {
		if depth == 0 {
			current, top = top, top+1
		}
		depth++
		if e.id() == id {
			if found < 0 || last {
				found = current
			}
			if !last {
				walk.stop = true
			}
		}
		return nil
	}
	walk.leaveElement = func(elementView, int, int) error { depth--; return nil }
	walk.closeTextNode = func(int, int) error {
		if depth == 0 {
			top++
		}
		return nil
	}
	if err := walk.run(); err != nil {
		return 0, false, err
	}
	if found < 0 {
		return 0, false, nil
	}
	return found, true, nil
}

// BlockIndexes locates the top-level blocks holding the range's endpoints.
func (f *LiveFinder) BlockIndexes(target Range) (first, last int, err error) {
	first, last = -1, -1
	top := 0
	err = f.topLevel(func(pos, end int) bool {
		if first < 0 && target.From >= pos && target.From <= end {
			first = top
		}
		if last < 0 && target.To >= pos && target.To <= end {
			last = top
		}
		top++
		return first < 0 || last < 0
	})
	if err != nil {
		return 0, 0, err
	}
	if first < 0 || last < 0 {
		return 0, 0, ErrTargetNotFound
	}
	return first, last, nil
}

// BlockBounds appends every top-level node's ProseMirror range to dst.
func (f *LiveFinder) BlockBounds(dst []Range) ([]Range, error) {
	err := f.EachBlockBound(func(_ int, bound Range) bool { dst = append(dst, bound); return true })
	return dst, err
}

// EachBlockBound visits top-level ranges until visit returns false.
func (f *LiveFinder) EachBlockBound(visit func(index int, bound Range) bool) error {
	index := 0
	return f.topLevel(func(pos, end int) bool { more := visit(index, Range{From: pos, To: end}); index++; return more })
}

func (f *LiveFinder) topLevel(visit func(pos, end int) bool) error {
	depth := 0
	walk := f.walk()
	at := func(pos, end int) {
		if depth == 0 && !visit(pos, end) {
			walk.stop = true
		}
	}
	walk.enterElement = func(elementView, int) error { depth++; return nil }
	walk.leaveElement = func(_ elementView, pos, end int) error { depth--; at(pos, end); return nil }
	walk.closeTextNode = func(pos, end int) error { at(pos, end); return nil }
	return walk.run()
}

// Quote locates a general quote, including one that spans textblocks.
func (f *LiveFinder) Quote(quote string, occurrence, near *int) (Range, error) {
	found, pick, err := f.quoteChoice(quote, occurrence, near)
	if err != nil || pick == nil {
		return found, err
	}
	return f.wholeQuote(quote, occurrence, near)
}

// QuoteBare is Quote without nearest-block context on a miss.
func (f *LiveFinder) QuoteBare(quote string, occurrence, near *int) (Range, error) {
	found, pick, err := f.quoteChoice(quote, occurrence, near)
	if err != nil || pick == nil {
		return found, err
	}
	if pick.count == 0 || occurrence != nil && (*occurrence < 0 || *occurrence >= pick.count) {
		return Range{}, &ErrQuoteNotFound{Matches: pick.count}
	}
	return f.wholeQuote(quote, occurrence, near)
}

func (f *LiveFinder) quoteChoice(quote string, occurrence, near *int) (Range, *quotePick, error) {
	pick := &quotePick{occurrence: occurrence, near: near}
	marker := HeadingMarker(quote)
	needle := quote[len(marker):]
	var target quoteTarget = plainTarget{pick: pick}
	if marker != "" {
		target = &headingFilter{pick: pick}
	}
	if marker == "" || strings.TrimSpace(needle) != "" {
		if _, err := f.cascade(needle, pick, target, len(quoteCascade)); err != nil {
			return Range{}, nil, err
		}
	}
	if found, ok := pick.choice(); ok {
		return found, nil, nil
	}
	return Range{}, pick, nil
}

func (f *LiveFinder) wholeQuote(quote string, occurrence, near *int) (Range, error) {
	whole, err := f.wholeDocument()
	if err != nil {
		return Range{}, err
	}
	return whole.QuoteFinder().Find(quote, occurrence, near)
}

// FindWritten matches literal or whitespace-normalized text, preferring one textblock.
func (f *LiveFinder) FindWritten(quote string, occurrence *int) (Range, error) {
	pick := &quotePick{occurrence: occurrence}
	target := &editTarget{pick: pick}
	if _, err := f.cascade(quote, pick, target, len(writtenCascade)); err != nil {
		return Range{}, err
	}
	if found, ok := pick.choice(); ok {
		return found, nil
	}
	if pick.count == 0 {
		if target.hasSpan {
			return target.firstSpan, nil
		}
		return Range{}, &ErrQuoteNotFound{}
	}
	whole, err := f.wholeFinder()
	if err != nil {
		return Range{}, err
	}
	return whole.FindWritten(quote, occurrence)
}

// FindSpelling returns the edit range and the markdown needle that supplied its marks.
// An empty needle means literal text matched. Read the selected textblock and use
// TextblockAt.SpellingOf to recover only that match's source spelling.
func (f *LiveFinder) FindSpelling(quote string, occurrence, near *int) (Range, string, error) {
	pick := &quotePick{occurrence: occurrence, near: near}
	marker := HeadingMarker(quote)
	needle := quote[len(marker):]
	var target quoteTarget
	var edit *editTarget
	if marker != "" {
		target = &headingFilter{pick: pick}
	} else {
		edit = &editTarget{pick: pick}
		target = edit
	}
	level := -1
	if marker == "" || strings.TrimSpace(needle) != "" {
		var err error
		level, err = f.cascade(needle, pick, target, len(quoteCascade))
		if err != nil {
			return Range{}, "", err
		}
	}
	if found, ok := pick.choice(); ok {
		if level != len(writtenCascade) {
			needle = ""
		}
		return found, needle, nil
	}
	if pick.count == 0 && edit != nil && edit.hasSpan {
		return edit.firstSpan, "", nil
	}
	whole, err := f.wholeFinder()
	if err != nil {
		return Range{}, "", err
	}
	found, spelled, err := whole.FindSpelling(quote, occurrence, near)
	if len(spelled.units) == 0 {
		needle = ""
	}
	return found, needle, err
}

// FindListItem matches a list selector and returns its markdown needle, if any.
func (f *LiveFinder) FindListItem(quote string, occurrence *int) (Range, string, error) {
	item := ParseListItemQuote(quote)
	if item.Text != "" {
		pick := &quotePick{occurrence: occurrence}
		level, err := f.cascade(item.Text, pick, &listItemFilter{pick: pick, kind: item.Kind, checked: item.Checked}, len(quoteCascade))
		if err != nil {
			return Range{}, "", err
		}
		if found, ok := pick.choice(); ok {
			needle := ""
			if level == len(writtenCascade) {
				needle = item.Text
			}
			return found, needle, nil
		}
	}
	whole, err := f.wholeFinder()
	if err != nil {
		return Range{}, "", err
	}
	found, spelled, err := whole.FindListItem(quote, occurrence)
	needle := ""
	if len(spelled.units) > 0 {
		needle = item.Text
	}
	return found, needle, err
}

// Heading locates a top-level heading by its complete plain-text title.
func (f *LiveFinder) Heading(title string, occurrence *int) (Range, error) {
	var matches []Candidate
	depth, matching, at, same := 0, false, 0, false
	feedByte := func(value byte) {
		if at >= len(title) || title[at] != value {
			same = false
		}
		at++
	}
	feed := func(value string) {
		for index := range len(value) {
			if value[index] != 0 {
				feedByte(value[index])
				continue
			}
			for inner := range len("\uFFFD") {
				feedByte("\uFFFD"[inner])
			}
		}
	}
	walk := f.walk()
	walk.intoLeaves = true
	walk.enterElement = func(e elementView, _ int) error {
		if depth == 0 && e.name() == "heading" {
			matching, at, same = true, 0, true
		}
		depth++
		if matching && e.name() == "hardbreak" {
			feed("\n")
		}
		return nil
	}
	walk.leaveElement = func(e elementView, pos, end int) error {
		depth--
		if depth == 0 && e.name() == "heading" {
			if matching && same && at == len(title) {
				matches = append(matches, Candidate{Range: Range{From: pos, To: end}, Context: title})
			}
			matching = false
		}
		return nil
	}
	walk.textChunk = func(chunk string) error {
		if matching {
			feed(chunk)
		}
		return nil
	}
	if err := walk.run(); err != nil {
		return Range{}, err
	}
	switch {
	case len(matches) == 0:
	case occurrence != nil:
		if *occurrence >= 0 && *occurrence < len(matches) {
			return matches[*occurrence].Range, nil
		}
	case len(matches) == 1:
		return matches[0].Range, nil
	default:
		return Range{}, &ErrTargetAmbiguous{Target: title, Candidates: matches}
	}
	whole, err := f.wholeDocument()
	if err != nil {
		return Range{}, err
	}
	return whole.FindHeading(title, occurrence)
}

func (f *LiveFinder) wholeDocument() (ValidDocument, error) {
	if f.reads == 0 {
		f.reads++
		f.whole, f.wholeErr = f.readWhole()
	}
	return f.whole, f.wholeErr
}

func (f *LiveFinder) readWhole() (ValidDocument, error) {
	whole, err := ReadUnshared(f.fragment)
	if err != nil || len(f.runs) == 0 {
		return whole, err
	}
	changed, err := substitutedTree(whole.Node(), f.runs, f.blocks)
	if err != nil {
		return ValidDocument{}, err
	}
	return ValidateDocument(changed, "the substituted document")
}

func (f *LiveFinder) wholeFinder() (*QuoteFinder, error) {
	if f.finder == nil {
		valid, err := f.wholeDocument()
		if err != nil {
			return nil, err
		}
		f.finder = valid.EditQuoteFinder()
	}
	return f.finder, nil
}

func (f *LiveFinder) cascade(quote string, pick *quotePick, target quoteTarget, levels int) (int, error) {
	for level := range levels {
		stream := quoteStreamAt(level, quote)
		if stream == nil {
			continue
		}
		if edit, ok := target.(*editTarget); ok {
			edit.beginPass()
		}
		if err := scanQuotes(f.walk(), stream, target); err != nil {
			return -1, err
		}
		if pick.count > 0 {
			return level, nil
		}
	}
	return -1, nil
}

func quoteStreamAt(level int, quote string) quoteStream {
	switch level {
	case 0:
		if stream := newExactStream(quote); stream != nil {
			return stream
		}
	case 1:
		if stream := newNormalizedStream(quote); stream != nil {
			return stream
		}
	case 2:
		if stream := newMarkdownStream(quote); stream != nil {
			return stream
		}
	}
	return nil
}

func scanQuotes(walk *blockWalk, stream quoteStream, target quoteTarget) error {
	hold := endSpaceHold{sink: target.add, on: stream.throughEndSpace()}
	stream.collect(hold.match)
	units, tracksUnits := target.(unitTarget)
	unit, at, lastEnd := 0, 0, -1
	var markup inlineMarkup
	take := func(r rune, pos int, held inlineMarkup, gap bool) {
		width := text.RuneUnits16(r)
		hold.unit(r, pos, width, unit, gap)
		if tracksUnits {
			units.unit(r, pos, unit, width, held)
		}
		stream.take(r, pos, width, unit, held)
		unit += width
	}
	var runes quoteRunes
	emit := func(r rune) {
		if r == 0 {
			r = '\uFFFD'
		}
		take(r, at, markup, false)
		at += text.RuneUnits16(r)
	}
	walk.enterElement = func(e elementView, pos int) error { target.enterElement(e, pos); return nil }
	walk.leaveElement = func(e elementView, pos, end int) error {
		if isTextblock(e.name()) {
			hold.textblockEnd(end - 1)
		}
		target.leaveElement(e, pos, end)
		return nil
	}
	walk.openTextNode = func(pos int, held inlineMarkup) error {
		if lastEnd >= 0 && lastEnd != pos {
			take(' ', lastEnd, 0, true)
		}
		markup, at = held, pos
		return nil
	}
	walk.textChunk = func(chunk string) error {
		runes.write(chunk, emit)
		return nil
	}
	walk.closeTextNode = func(pos, end int) error {
		runes.finish(emit)
		lastEnd = end
		target.closeTextNode(pos, end)
		return nil
	}
	if err := walk.run(); err != nil {
		return err
	}
	hold.release()
	return nil
}

type quoteRunes struct {
	pending [utf8.UTFMax]byte
	count   int
}

func (r *quoteRunes) write(chunk string, emit func(rune)) {
	for r.count > 0 {
		for len(chunk) > 0 && !utf8.FullRune(r.pending[:r.count]) {
			r.pending[r.count] = chunk[0]
			r.count++
			chunk = chunk[1:]
		}
		if !utf8.FullRune(r.pending[:r.count]) {
			return
		}
		char, size := utf8.DecodeRune(r.pending[:r.count])
		emit(char)
		copy(r.pending[:], r.pending[size:r.count])
		r.count -= size
	}
	for len(chunk) > 0 {
		if !utf8.FullRuneInString(chunk) {
			r.count = copy(r.pending[:], chunk)
			return
		}
		char, size := utf8.DecodeRuneInString(chunk)
		emit(char)
		chunk = chunk[size:]
	}
}

func (r *quoteRunes) finish(emit func(rune)) {
	for r.count > 0 {
		char, size := utf8.DecodeRune(r.pending[:r.count])
		emit(char)
		copy(r.pending[:], r.pending[size:r.count])
		r.count -= size
	}
}

type endSpaceHold struct {
	sink       func(quoteMatch)
	on         bool
	held       quoteMatch
	holding    bool
	to, textTo int
}

func (h *endSpaceHold) match(match quoteMatch) {
	if !h.on {
		h.sink(match)
		return
	}
	h.release()
	h.held, h.holding, h.to, h.textTo = match, true, match.To, match.textTo
}

func (h *endSpaceHold) unit(r rune, pos, width, unit int, gap bool) {
	if !h.holding {
		return
	}
	if !gap && pos == h.to && unicode.IsSpace(r) {
		h.to, h.textTo = pos+width, unit+width
		return
	}
	h.release()
}

func (h *endSpaceHold) textblockEnd(contentEnd int) {
	if h.holding && h.to == contentEnd {
		h.held.To, h.held.textTo = h.to, h.textTo
	}
	h.release()
}

func (h *endSpaceHold) release() {
	if h.holding {
		h.holding = false
		h.sink(h.held)
	}
}

type quoteTarget interface {
	enterElement(elementView, int)
	leaveElement(elementView, int, int)
	closeTextNode(int, int)
	add(quoteMatch)
}

type unitTarget interface {
	unit(rune, int, int, int, inlineMarkup)
}

type plainTarget struct{ pick *quotePick }

func (plainTarget) enterElement(elementView, int)      {}
func (plainTarget) leaveElement(elementView, int, int) {}
func (plainTarget) closeTextNode(int, int)             {}
func (t plainTarget) add(match quoteMatch)             { t.pick.add(match) }

type editTarget struct {
	pick              *quotePick
	open, heldText    bool
	current, lastHeld Range
	hadText           bool
	firstSpan         Range
	hasSpan           bool
}

func (t *editTarget) beginPass() {
	t.open, t.heldText, t.hadText = false, false, false
	t.current, t.lastHeld = Range{}, Range{}
}
func (t *editTarget) enterElement(e elementView, pos int) {
	if isTextblock(e.name()) {
		t.open, t.heldText = true, false
		t.current = Range{From: pos + 1}
	}
}
func (t *editTarget) leaveElement(e elementView, _ int, end int) {
	if isTextblock(e.name()) {
		t.current.To = end - 1
		if t.heldText {
			t.lastHeld, t.hadText = t.current, true
		}
		t.open = false
	}
}
func (t *editTarget) closeTextNode(int, int) {
	if t.open {
		t.heldText = true
	}
}
func (t *editTarget) add(match quoteMatch) {
	if t.open && match.From >= t.current.From || t.hadText && match.From >= t.lastHeld.From && match.To <= t.lastHeld.To {
		t.pick.add(match)
	} else if !t.hasSpan {
		t.firstSpan, t.hasSpan = match.Range, true
	}
}

type quotePick struct {
	occurrence, near       *int
	count                  int
	first, chosen, nearest quoteMatch
	hasNearest             bool
}

func (p *quotePick) add(match quoteMatch) {
	if p.count == 0 {
		p.first = match
	}
	if p.occurrence != nil && *p.occurrence == p.count {
		p.chosen = match
	}
	if p.near != nil && (!p.hasNearest || nearerFirst(*p.near)(match, p.nearest) < 0) {
		p.nearest, p.hasNearest = match, true
	}
	p.count++
}
func (p *quotePick) choice() (Range, bool) {
	switch {
	case p.count == 0:
	case p.occurrence != nil:
		if *p.occurrence >= 0 && *p.occurrence < p.count {
			return p.chosen.Range, true
		}
	case p.count == 1:
		return p.first.Range, true
	case p.near != nil:
		return p.nearest.Range, true
	}
	return Range{}, false
}

type headingFilter struct {
	pick                              *quotePick
	open                              bool
	from, firstNonSpace, lastNonSpace int
	pending                           []quoteMatch
}

func (h *headingFilter) enterElement(e elementView, pos int) {
	if e.name() == "heading" {
		h.open, h.from = true, pos+1
		h.firstNonSpace, h.lastNonSpace = -1, -1
		h.pending = h.pending[:0]
	}
}
func (h *headingFilter) closeTextNode(int, int) {}
func (h *headingFilter) unit(r rune, _, unit, width int, _ inlineMarkup) {
	if !h.open || unicode.IsSpace(r) {
		return
	}
	if h.firstNonSpace < 0 {
		h.firstNonSpace = unit
	}
	h.lastNonSpace = unit + width - 1
}
func (h *headingFilter) leaveElement(e elementView, _ int, end int) {
	if e.name() != "heading" {
		return
	}
	for _, match := range h.pending {
		if match.To <= end-1 && (h.firstNonSpace < 0 || match.textFrom <= h.firstNonSpace && h.lastNonSpace < match.textTo) {
			h.pick.add(match)
		}
	}
	h.open, h.pending = false, h.pending[:0]
}
func (h *headingFilter) add(match quoteMatch) {
	if h.open && match.From >= h.from {
		h.pending = append(h.pending, match)
	}
}

type listItemFilter struct {
	pick        *quotePick
	kind        MarkerKind
	checked     *bool
	stack       []listItemFrame
	open        bool
	from, depth int
}
type listItemFrame struct {
	name     string
	children int
	checked  any
}

func (l *listItemFilter) enterElement(e elementView, pos int) {
	if e.name() == "paragraph" && l.names() {
		l.open, l.from, l.depth = true, pos+1, len(l.stack)
	}
	frame := listItemFrame{name: e.name()}
	if frame.name == "list_item" {
		frame.checked, _ = e.attribute("checked")
	}
	l.stack = append(l.stack, frame)
}
func (l *listItemFilter) leaveElement(elementView, int, int) {
	l.stack = l.stack[:len(l.stack)-1]
	if l.open && len(l.stack) == l.depth {
		l.open = false
	}
	l.child()
}
func (l *listItemFilter) closeTextNode(int, int) { l.child() }
func (l *listItemFilter) child() {
	if len(l.stack) > 0 {
		l.stack[len(l.stack)-1].children++
	}
}
func (l *listItemFilter) names() bool {
	if len(l.stack) < 2 {
		return false
	}
	item := l.stack[len(l.stack)-1]
	if item.name != "list_item" || item.children != 0 {
		return false
	}
	kind := MarkerNone
	switch l.stack[len(l.stack)-2].name {
	case "ordered_list":
		kind = MarkerOrdered
	case "bullet_list":
		kind = MarkerBullet
	}
	if kind != l.kind {
		return false
	}
	if l.checked == nil {
		return true
	}
	checked, task := item.checked.(bool)
	return task && checked == *l.checked
}
func (l *listItemFilter) add(match quoteMatch) {
	if l.open && match.From == l.from {
		l.pick.add(match)
	}
}

type quoteStream interface {
	collect(func(quoteMatch))
	take(rune, int, int, int, inlineMarkup)
	throughEndSpace() bool
}

type exactStream struct {
	needle         []uint16
	borders        []int32
	matched, units int
	ring           []int32
	sink           func(quoteMatch)
}

func newExactStream(quote string) *exactStream {
	needle := text.Encode16(quote)
	if len(needle) == 0 {
		return nil
	}
	return &exactStream{needle: needle, borders: kmpBorders(needle), ring: make([]int32, len(needle))}
}
func (e *exactStream) collect(sink func(quoteMatch)) { e.sink = sink }
func (*exactStream) throughEndSpace() bool           { return false }
func (e *exactStream) take(r rune, pos, width, _ int, _ inlineMarkup) {
	if width == 2 {
		first, second := utf16.EncodeRune(r)
		e.unit(uint16(first), pos)
		e.unit(uint16(second), pos+1)
	} else {
		e.unit(uint16(r), pos)
	}
}
func (e *exactStream) unit(value uint16, pos int) {
	for e.matched > 0 && value != e.needle[e.matched] {
		e.matched = int(e.borders[e.matched-1])
	}
	if value == e.needle[e.matched] {
		e.matched++
	}
	e.ring[e.units%len(e.ring)] = int32(pos)
	e.units++
	if e.matched < len(e.needle) {
		return
	}
	start := e.units - len(e.needle)
	e.sink(quoteMatch{Range: Range{From: int(e.ring[start%len(e.ring)]), To: pos + 1}, textFrom: start, textTo: e.units})
	e.matched = int(e.borders[e.matched-1])
}

type normalizedRecord struct {
	posFrom, posEnd, unitFrom, unitTo int32
	markup                            inlineMarkup
}

type normalizedStream struct {
	needle         []rune
	quote          *flattenedText
	throughEnd     bool
	borders        []int32
	matched, chars int
	ring           []normalizedRecord
	sink           func(quoteMatch)
	inSpace        bool
	space          normalizedRecord
	checks         []streamMarkupCheck
}

func newNormalizedStream(quote string) *normalizedStream {
	needle, _ := normalizedRanges(quote)
	return newNormalizedStreamOf(needle, nil, unicode.IsSpace(lastRune(quote)))
}
func newMarkdownStream(quote string) *normalizedStream {
	rendered, marked := renderedMarkdownQuote(quote)
	if !marked {
		return nil
	}
	return markdownStreamOf(&rendered, unicode.IsSpace(lastRune(quote)))
}
func markdownStreamOf(rendered *flattenedText, throughEnd bool) *normalizedStream {
	needle, spans := rendered.normalizedForm()
	if len(needle) == 0 || len(spans) == 0 {
		return nil
	}
	required := make([]inlineMarkup, len(needle))
	for index, span := range spans {
		required[index] = markupInRange(rendered.marks, span)
	}
	stream := newNormalizedStreamOf(needle, required, throughEnd || unicode.IsSpace(lastRune(rendered.value)))
	stream.quote = rendered
	return stream
}
func newNormalizedStreamOf(needle []rune, required []inlineMarkup, throughEnd bool) *normalizedStream {
	if len(needle) == 0 {
		return nil
	}
	n := &normalizedStream{needle: needle, throughEnd: throughEnd, borders: kmpBorders(needle), ring: make([]normalizedRecord, len(needle))}
	for _, mark := range [...]inlineMarkup{inlineMarkupCode, inlineMarkupStrong, inlineMarkupEmphasis, inlineMarkupLink} {
		if !slicesHaveMarkup(required, mark) {
			continue
		}
		check := streamMarkupCheck{mark: mark, head: -1, carried: make([]uint64, (len(needle)+63)/64), words: make([]streamMarkupWord, (len(needle)+63)/64+1)}
		for index, held := range required {
			if held&mark != 0 {
				check.carried[index/64] |= 1 << (index % 64)
			}
		}
		for index := range check.words {
			check.words[index].next, check.words[index].previous = -1, -1
		}
		n.checks = append(n.checks, check)
	}
	return n
}
func slicesHaveMarkup(required []inlineMarkup, mark inlineMarkup) bool {
	for _, held := range required {
		if held&mark != 0 {
			return true
		}
	}
	return false
}
func (n *normalizedStream) throughEndSpace() bool         { return n.throughEnd }
func (n *normalizedStream) collect(sink func(quoteMatch)) { n.sink = sink }
func (n *normalizedStream) take(r rune, pos, width, unit int, markup inlineMarkup) {
	if unicode.IsSpace(r) {
		if !n.inSpace {
			n.inSpace = true
			n.space = normalizedRecord{posFrom: int32(pos), unitFrom: int32(unit)}
		}
		n.space.posEnd, n.space.unitTo = int32(pos+width), int32(unit+width)
		n.space.markup |= markup
		return
	}
	if n.inSpace {
		space := n.space
		n.inSpace, n.space = false, normalizedRecord{}
		if n.chars > 0 {
			n.emit(' ', space)
		}
	}
	n.emit(r, normalizedRecord{posFrom: int32(pos), posEnd: int32(pos + width), unitFrom: int32(unit), unitTo: int32(unit + width), markup: markup})
}
func (n *normalizedStream) emit(r rune, record normalizedRecord) {
	for n.matched > 0 && r != n.needle[n.matched] {
		n.matched = int(n.borders[n.matched-1])
	}
	if r == n.needle[n.matched] {
		n.matched++
	}
	for index := range n.checks {
		check := &n.checks[index]
		if n.chars >= len(n.needle) {
			check.set(n.chars-len(n.needle), false)
		}
		check.set(n.chars, record.markup&check.mark == 0)
	}
	n.ring[n.chars%len(n.ring)] = record
	n.chars++
	if n.matched < len(n.needle) {
		return
	}
	start := n.chars - len(n.needle)
	if n.carries(start) {
		first := n.ring[start%len(n.ring)]
		n.sink(quoteMatch{Range: Range{From: int(first.posFrom), To: int(record.posEnd)}, textFrom: int(first.unitFrom), textTo: int(record.unitTo), quote: n.quote, offset: start})
	}
	n.matched = int(n.borders[n.matched-1])
}
func (n *normalizedStream) carries(start int) bool {
	for index := range n.checks {
		if !n.checks[index].holdsAt(start) {
			return false
		}
	}
	return true
}

type streamMarkupWord struct {
	bits           uint64
	next, previous int
}
type streamMarkupCheck struct {
	mark    inlineMarkup
	carried []uint64
	words   []streamMarkupWord
	head    int
}

func (c *streamMarkupCheck) set(index int, lacking bool) {
	index %= len(c.words) * 64
	at, bit := index/64, uint64(1)<<(index%64)
	word := &c.words[at]
	before := word.bits
	if lacking {
		word.bits |= bit
	} else {
		word.bits &^= bit
	}
	if before == 0 && word.bits != 0 {
		word.next, word.previous = c.head, -1
		if c.head >= 0 {
			c.words[c.head].previous = at
		}
		c.head = at
	} else if before != 0 && word.bits == 0 {
		if word.previous < 0 {
			c.head = word.next
		} else {
			c.words[word.previous].next = word.next
		}
		if word.next >= 0 {
			c.words[word.next].previous = word.previous
		}
		word.next, word.previous = -1, -1
	}
}
func (c *streamMarkupCheck) holdsAt(start int) bool {
	capacity := len(c.words) * 64
	start %= capacity
	for at := c.head; at >= 0; at = c.words[at].next {
		findWork.Add(1)
		relative := at*64 - start
		if relative+64 <= 0 {
			relative += capacity
		}
		var required uint64
		if relative < 0 {
			required = c.carried[0] << -relative
		} else {
			word, shift := relative/64, relative%64
			if word < len(c.carried) {
				required = c.carried[word] >> shift
			}
			if shift != 0 && word+1 < len(c.carried) {
				required |= c.carried[word+1] << (64 - shift)
			}
		}
		if c.words[at].bits&required != 0 {
			return false
		}
	}
	return true
}

func kmpBorders[E comparable](needle []E) []int32 {
	borders := make([]int32, len(needle))
	length := int32(0)
	for index := 1; index < len(needle); index++ {
		for length > 0 && needle[index] != needle[length] {
			length = borders[length-1]
		}
		if needle[index] == needle[length] {
			length++
		}
		borders[index] = length
	}
	return borders
}
