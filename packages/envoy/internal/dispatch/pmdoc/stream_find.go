package pmdoc

import (
	"strings"
	"unicode"
	"unicode/utf16"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// LiveFinder locates an edit's targets in a live document, inside the transaction that holds it,
// by streaming passes that read no block and allocate nothing in proportion to the document: it
// answers what QuoteFinder, FindHeading and a block-id walk answer over the whole tree, range,
// position and error alike.
//
// With a change (NewSubstitutedFinder) it answers over the document that change makes of the live
// one, which is what a later operation of one edit locates its targets over: it streams the blocks
// the change kept from the live document and reads the blocks the change brought from their nodes,
// so it still holds no block of its own.
//
// Where an answer needs the whole tree - a quote that matches nothing, whose miss names the
// nearest blocks; an occurrence out of range; an ambiguity, whose candidates carry the text around
// each match; and a list item's selector no streamed pass matched - the finder reads the document
// whole, once, and answers from that read. WholeReads says whether it did, which a write counts.
//
// The passes validate nothing: a caller holding a document a read would refuse gets that refusal
// only from an answer that reads the whole tree. An edit's document is one its room read and
// rendered.
type LiveFinder struct {
	fragment *crdt.YXmlFragment
	schema   SchemaContext
	// runs and blocks are the change the finder answers over the document with, as
	// NewSubstitutedFinder takes it, and none where the finder answers over the live document as
	// it stands.
	runs   []BlockRun
	blocks []*Node

	// whole is the document read whole, read at the first answer that needs it, and wholeErr the
	// refusal that read gave; reads counts that read, so a finder that has read it has reads
	// above 0.
	whole    ValidDocument
	wholeErr error
	finder   *QuoteFinder
	reads    int
}

// NewLiveFinder is a finder over the document fragment holds, read inside txn. The document must
// not change while the finder is in use, which is what the transaction holding it gives. It is
// NewSubstitutedFinder of a change that keeps every block.
func NewLiveFinder(txn *crdt.Transaction, fragment *crdt.YXmlFragment) *LiveFinder {
	return CurrentSchemaContext().NewSubstitutedFinder(txn, fragment, nil, nil)
}

// NewSubstitutedFinder is a finder over the document fragment holds with the change runs and
// blocks describe applied, which is what an operation of an agent edit locates its targets over:
// the blocks the operations before it touched as they left them, every other block streamed from
// the live document.
//
// runs covers the live document's top-level blocks in order (BlockRun): a BlockKept run streams
// its blocks from the live document, as NewLiveFinder does; a BlockChanged and a BlockInserted run
// take their new blocks, in order, from blocks, of which there are as many as those runs cover;
// and a BlockDeleted run's old blocks are absent. No run at all is the change that keeps every
// block, which is the live document as it stands and what NewLiveFinder takes; a change whose runs
// cover some of the document and not the rest is refused by every answer that walks it. Every
// method answers what a finder over the document the change makes answers, position, index,
// occurrence and refusal alike, and reads no block of the live document the change kept.
//
// txn is the transaction holding the document: every read the finder makes takes no lock, which
// is what a caller inside one needs (liveWalk), and the finder keeps none of it. The blocks are
// the caller's, read while the finder is in use, and the document must not change meanwhile, as
// NewLiveFinder's must not.
func NewSubstitutedFinder(txn *crdt.Transaction, fragment *crdt.YXmlFragment, runs []BlockRun, blocks []*Node) *LiveFinder {
	return CurrentSchemaContext().NewSubstitutedFinder(txn, fragment, runs, blocks)
}

func (c SchemaContext) NewSubstitutedFinder(_ *crdt.Transaction, fragment *crdt.YXmlFragment, runs []BlockRun, blocks []*Node) *LiveFinder {
	return &LiveFinder{schema: c, fragment: fragment, runs: runs, blocks: blocks}
}

// walk is one pass over the document the finder answers over.
func (f *LiveFinder) walk() *blockWalk {
	return &blockWalk{fragment: f.fragment, runs: f.runs, blocks: f.blocks}
}

// WholeReads is how many times the finder has read the whole document: at most one, which a write
// counts as whole work.
func (f *LiveFinder) WholeReads() int {
	return f.reads
}

// BlockIndex is the top-level index of the block holding a node whose block id is id, nested nodes
// included: the first holder in document order, which an operation takes, or with last the last
// holder in pre-order, which a precondition takes (two blocks can carry one id until the write's
// stamp repairs it). It answers false where no node carries the id, and for the empty id, which
// no node carries: a node with no block id holds none, as StreamBlockToken answers it. It answers
// the walk's refusal where the walk cannot read the document, such as ErrStandIn for a change that
// brings a block no edit read, rather than answering that no node carries the id.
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
		held := e.id()
		if held != id {
			return nil
		}
		if found < 0 || last {
			found = current
		}
		if !last {
			walk.stop = true
		}
		return nil
	}
	walk.leaveElement = func(elementView, int, int) error {
		depth--
		return nil
	}
	walk.closeTextNode = func(int, int) error {
		// A text's runs are top-level nodes of their own; they carry no attributes, so they hold
		// no block id.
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

// BlockIndexes is ValidDocument.BlockIndexes over the document the finder answers over: the
// blocks holding target.From and target.To, each the first top-level node whose range holds the
// position, found in one pass of positions that reads no block. It answers ErrTargetNotFound where
// an endpoint lies in no top-level node, as BlockIndexes does.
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

// BlockBounds appends to dst the ProseMirror range of each top-level node of the document, in
// document order, as the position walk counts them, and answers dst. It reads no block: what it
// allocates is dst's growth alone, which a caller that passes a dst of the right capacity avoids.
func (f *LiveFinder) BlockBounds(dst []Range) ([]Range, error) {
	err := f.EachBlockBound(func(_ int, bound Range) bool {
		dst = append(dst, bound)
		return true
	})
	return dst, err
}

// EachBlockBound visits the same ranges BlockBounds appends, in document order, without
// collecting them. Returning false stops the pass.
func (f *LiveFinder) EachBlockBound(visit func(index int, bound Range) bool) error {
	index := 0
	return f.topLevel(func(pos, end int) bool {
		more := visit(index, Range{From: pos, To: end})
		index++
		return more
	})
}

// topLevel walks the document's top-level nodes in order, calling visit with each one's
// ProseMirror range until visit answers false: a text's runs are top-level nodes of their own, as
// BlockIndex counts them. It reads no block and allocates nothing per node.
func (f *LiveFinder) topLevel(visit func(pos, end int) bool) error {
	depth := 0
	walk := f.walk()
	at := func(pos, end int) {
		if depth == 0 && !visit(pos, end) {
			walk.stop = true
		}
	}
	walk.enterElement = func(elementView, int) error {
		depth++
		return nil
	}
	walk.leaveElement = func(_ elementView, pos, end int) error {
		depth--
		at(pos, end)
		return nil
	}
	walk.closeTextNode = func(pos, end int) error {
		at(pos, end)
		return nil
	}
	return walk.run()
}

// Quote is the general quote finder's answer, including matches that span textblocks.
func (f *LiveFinder) Quote(quote string, occurrence, near *int) (Range, error) {
	found, pick, err := f.quoteChoice(quote, occurrence, near)
	if err != nil || pick == nil {
		return found, err
	}
	return f.wholeQuote(quote, occurrence, near)
}

// QuoteBare preserves Quote's matches but omits the nearest blocks from a miss.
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
	headings := marker != ""
	needle := quote[len(marker):]
	var target quoteTarget = plainTarget{pick: pick}
	if headings {
		target = &headingFilter{pick: pick}
	}
	if !headings || strings.TrimSpace(needle) != "" {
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
	return NewQuoteFinder(whole.Node()).Find(quote, occurrence, near)
}

// FindWritten locates the quote as written, without interpreting inline markdown.
// Matches inside one textblock take precedence over spans, as an edit's whole finder does.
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

// FindSpelling returns the edit finder's range and the markdown needle that matched.
// An empty needle means the quote matched as written and spells no inline markup.
// The caller can read the selected block alone and ask TextblockAt.SpellingOf for its spelling.
func (f *LiveFinder) FindSpelling(quote string, occurrence, near *int) (Range, string, error) {
	pick := &quotePick{occurrence: occurrence, near: near}
	marker := HeadingMarker(quote)
	headings := marker != ""
	needle := quote[len(marker):]
	var target quoteTarget
	var edit *editTarget
	if headings {
		target = &headingFilter{pick: pick}
	} else {
		edit = &editTarget{pick: pick}
		target = edit
	}
	level := -1
	if !headings || strings.TrimSpace(needle) != "" {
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

// FindListItem locates the item selected by a list marker, with its matched markdown needle.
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

// Heading is FindHeading of title: the range of the top-level heading whose text is title exactly,
// the one the occurrence names, or the ambiguity repeated titles give. A title no heading holds is
// the miss FindHeading gives, which ranks the document's headings.
func (f *LiveFinder) Heading(title string, occurrence *int) (Range, error) {
	matches, err := f.headingMatches(title)
	if err != nil {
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

// headingMatches is every top-level heading whose text, as a read serves it (TextContent), is
// title, with the heading's whole range and the text itself, as findHeading collects them. It
// compares the text as the walk emits it, so it holds no heading's text.
func (f *LiveFinder) headingMatches(title string) ([]Candidate, error) {
	var matches []Candidate
	depth, matching, at, same := 0, false, 0, false
	const replacement = "\uFFFD"
	feedByte := func(b byte) {
		if !same {
			return
		}
		if at >= len(title) || title[at] != b {
			same = false
			return
		}
		at++
	}
	feed := func(text string) {
		for index := range len(text) {
			if b := text[index]; b != 0 {
				feedByte(b)
				continue
			}
			// A read serves each U+0000 as U+FFFD (nulAsReplacement).
			for inner := range len(replacement) {
				feedByte(replacement[inner])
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
			// TextContent reads a hard break as a line feed.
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
		return nil, err
	}
	return matches, nil
}

// wholeDocument is the document read whole, read once for every answer that needs it: the live
// document with the finder's change applied to its blocks, which is the document the finder
// answers over.
func (f *LiveFinder) wholeDocument() (ValidDocument, error) {
	if f.reads == 0 {
		f.reads++
		f.whole, f.wholeErr = f.readWhole()
	}
	return f.whole, f.wholeErr
}

// readWhole reads the document whole: the live document as it stands where the finder holds no
// change, and otherwise that read with the change applied to its top-level blocks, validated as a
// read of a document is.
func (f *LiveFinder) readWhole() (ValidDocument, error) {
	children, err := f.schema.manifest.readChildren(f.fragment, readUnsharedText, 1, true)
	var whole ValidDocument
	if err == nil {
		whole, err = f.schema.ValidateReadDocument(&Node{Type: "doc", Children: children})
	}
	if err != nil || len(f.runs) == 0 {
		return whole, err
	}
	changed, err := substitutedTree(whole.Node(), f.runs, f.blocks)
	if err != nil {
		return ValidDocument{}, err
	}
	return f.schema.ValidateDocument(changed, "the substituted document")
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

// cascade streams each matcher until one has matches its target keeps.
// Written lookups stop before the markdown level. An edit target keeps the first
// spanning match separately, so an inside match at a later level takes precedence.
func (f *LiveFinder) cascade(quote string, pick *quotePick, target quoteTarget, levels int) (int, error) {
	for level := range levels {
		var matcher quoteStream
		switch level {
		case 0:
			exact := newExactStream(quote)
			if exact == nil {
				continue
			}
			matcher = exact
		case 1:
			normalized := newNormalizedStream(quote)
			if normalized == nil {
				continue
			}
			matcher = normalized
		case 2:
			markdown := f.schema.manifest.newMarkdownStream(quote)
			if markdown == nil {
				continue
			}
			matcher = markdown
		}
		if edit, ok := target.(*editTarget); ok {
			edit.beginPass()
		}
		if err := scanQuotes(f.walk(), matcher, target); err != nil {
			return -1, err
		}
		if pick.count > 0 {
			return level, nil
		}
	}
	return -1, nil
}

// scanQuotes is the one quote matcher both finders run, and the one reader of the text they match
// in: it feeds walk's flattened text to one level's matcher, unit by unit - with a space between
// two text nodes whose ranges do not touch and U+FFFD for each U+0000, holding none of it - and
// extends each match of a level whose quote ends in white space through the white space that
// follows it to its textblock's end (endSpaceHold). target takes the matches the level completes
// and narrows them where the finder narrows them, to a heading's whole text or to a list item's
// own; a target that reads the units as well (unitTarget) is handed each of them, which is how a
// finder holds the text its matches index (documentText).
func scanQuotes(walk *blockWalk, stream quoteStream, target quoteTarget) error {
	hold := endSpaceHold{sink: target.add, on: stream.throughEndSpace()}
	stream.collect(hold.match)
	units, tracksUnits := target.(unitTarget)
	unit, at, lastEnd := 0, 0, -1
	var markup inlineMarkup
	take := func(r rune, pos int, held inlineMarkup, gap bool) {
		width := 1
		if r > 0xFFFF {
			width = 2
		}
		hold.unit(r, pos, width, unit, gap)
		if tracksUnits {
			units.unit(r, pos, unit, width, held)
		}
		stream.take(r, pos, width, unit, held)
		unit += width
	}
	walk.enterElement = func(e elementView, pos int) error {
		target.enterElement(e, pos)
		return nil
	}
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
		for _, r := range chunk {
			if r == 0 {
				// A quote is matched against the text every read serves, so a browser's U+0000
				// is U+FFFD here too; both are one UTF-16 unit, so no position moves.
				r = '\uFFFD'
			}
			take(r, at, markup, false)
			if r > 0xFFFF {
				at += 2
			} else {
				at++
			}
		}
		return nil
	}
	walk.closeTextNode = func(pos, end int) error {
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

// endSpaceHold holds back a match of a level whose quote ends in white space until the walk knows
// what follows it: a match whose only followers to its textblock's content end are white space
// characters of the block's own texts is extended through them, which is the textblock's end
// space, and any other match is handed on as it is. A normalized needle never ends in white space,
// so a match is held only until the next character of the text, and one at a time.
type endSpaceHold struct {
	sink func(quoteMatch)
	on   bool
	// held is the match held back, and to and textTo the position and unit where the white space
	// after it ends so far.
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

// unit reads the next character of the text: a white space character of a text that continues
// where the held match's white space ends extends that space, and anything else - another
// character, or the space standing for an inline leaf between two texts (gap) - ends it before
// the textblock does, so the match is handed on as it is.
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

// textblockEnd closes the textblock whose content ends at contentEnd: a held match whose white
// space reaches it is extended through that space.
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

// quoteTarget takes the matches one level of the cascade completes, in document order, and keeps
// those the finder keeps. The walk brackets each element around them, which a target that reads a
// match's place needs.
type quoteTarget interface {
	enterElement(e elementView, pos int)
	leaveElement(e elementView, pos, end int)
	closeTextNode(pos, end int)
	add(match quoteMatch)
}

// unitTarget is a target that reads each unit of the flattened text as well, with the position and
// the inline markup it stands at, which the scan hands it only where it implements this.
type unitTarget interface {
	unit(r rune, pos, unit, width int, markup inlineMarkup)
}

type plainTarget struct {
	pick *quotePick
}

func (plainTarget) enterElement(elementView, int)      {}
func (plainTarget) leaveElement(elementView, int, int) {}
func (plainTarget) closeTextNode(int, int)             {}
func (t plainTarget) add(match quoteMatch)             { t.pick.add(match) }

// editTarget counts only matches contained by one textblock and remembers the first span.
// The previous textblock's closed range remains available while a gap unit is emitted before
// the next text run: an inline leaf after the previous run can keep that gap inside its block.
type editTarget struct {
	pick      *quotePick
	open      bool
	heldText  bool
	current   Range
	lastHeld  Range
	hadText   bool
	firstSpan Range
	hasSpan   bool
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

func (t *editTarget) leaveElement(e elementView, _, end int) {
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
	if t.open && match.From >= t.current.From ||
		t.hadText && match.From >= t.lastHeld.From && match.To <= t.lastHeld.To {
		t.pick.add(match)
	} else if !t.hasSpan {
		t.firstSpan, t.hasSpan = match.Range, true
	}
}

// quotePick keeps, of one level's matches, what the finder's choice reads: how many there were,
// the first, the one the occurrence names and the one nearest near. It keeps nothing for any other
// match, so a quote matching in a thousand places costs no more than one matching twice.
type quotePick struct {
	occurrence *int
	near       *int
	count      int
	first      quoteMatch
	chosen     quoteMatch
	nearest    quoteMatch
	hasNearest bool
}

func (p *quotePick) add(match quoteMatch) {
	if p.count == 0 {
		p.first = match
	}
	if p.occurrence != nil && *p.occurrence == p.count {
		p.chosen = match
	}
	if p.near != nil {
		// The first least match is the one Find with near takes (slices.MinFunc), so an equal
		// match later never replaces it.
		if !p.hasNearest || nearerFirst(*p.near)(match, p.nearest) < 0 {
			p.nearest, p.hasNearest = match, true
		}
	}
	p.count++
}

// choice is the range the finder's choice takes of what was kept, and false where the answer is
// the miss, the occurrence out of range or the ambiguity the whole tree names (choose).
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

// headingFilter keeps, of a heading quote's matches, those that are a heading's whole text: the
// match lies inside the heading and every character of the heading outside it is white space, as
// wholeText reads it. A heading's matches are judged when it closes, since the text after a match
// decides it.
type headingFilter struct {
	pick *quotePick
	open bool
	// from is the open heading's content start.
	from int
	// firstNonSpace and lastNonSpace are the unit indexes of the first and last unit of the
	// heading that is not white space, or -1 where it holds none.
	firstNonSpace int
	lastNonSpace  int
	pending       []quoteMatch
}

func (h *headingFilter) enterElement(e elementView, pos int) {
	if e.name() != "heading" {
		return
	}
	h.open, h.from = true, pos+1
	h.firstNonSpace, h.lastNonSpace = -1, -1
	h.pending = h.pending[:0]
}

func (h *headingFilter) closeTextNode(int, int) {}

func (h *headingFilter) unit(r rune, _, unit, width int, _ inlineMarkup) {
	if !h.open || unicode.IsSpace(r) {
		return
	}
	// A character above U+FFFF is two units, neither of them white space.
	if h.firstNonSpace < 0 {
		h.firstNonSpace = unit
	}
	h.lastNonSpace = unit + width - 1
}

func (h *headingFilter) leaveElement(e elementView, _, end int) {
	if e.name() != "heading" {
		return
	}
	to := end - 1
	for _, match := range h.pending {
		if match.To > to {
			continue
		}
		if h.firstNonSpace >= 0 && (match.textFrom > h.firstNonSpace || h.lastNonSpace >= match.textTo) {
			continue
		}
		h.pick.add(match)
	}
	h.open, h.pending = false, h.pending[:0]
}

func (h *headingFilter) add(match quoteMatch) {
	if !h.open || match.From < h.from {
		return
	}
	h.pending = append(h.pending, match)
}

// listItemFilter keeps, of a list-item selector's matches, those that begin where an item the
// selector names begins its own text, as listItemQuoteMatches keeps them: the first paragraph of
// a list item of the marker's kind, and of its checked state where the selector carries a task
// box. Only the marker's kind is matched, not its number.
//
// It reads each item's place from the elements the walk is inside, which is what textblockMarker
// reads of a textblock's path: the paragraph is its item's first child, the item's list gives the
// kind and the item its checked state. A match lies inside the paragraph it begins, so a match
// beginning at the open paragraph's text start is therefore a list-item match.
type listItemFilter struct {
	pick    *quotePick
	kind    MarkerKind
	checked *bool
	// stack holds the elements the walk is inside, outermost first.
	stack []listItemFrame
	// open says the walk is inside a paragraph the selector names, which began at from and stands
	// at depth in the stack.
	open  bool
	from  int
	depth int
}

// listItemFrame is one open element: its name, how many children of it the walk has left, and,
// for a list item, the checked attribute it carries.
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

func (l *listItemFilter) closeTextNode(int, int) {
	// A text's runs are children of the element holding them, which moves the child index of
	// every block after them.
	l.child()
}

func (l *listItemFilter) child() {
	if len(l.stack) > 0 {
		l.stack[len(l.stack)-1].children++
	}
}

// names reports whether a paragraph beginning here is the first paragraph of a list item the
// selector names.
func (l *listItemFilter) names() bool {
	if len(l.stack) < 2 {
		return false
	}
	item := l.stack[len(l.stack)-1]
	// A list item renders its marker before its first child only; every later child of the same
	// item is indented under it.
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

// quoteStream is one level of the matcher cascade as a stream: it takes the flattened text's
// characters in order, each with the ProseMirror position of its first UTF-16 unit, how many units
// it takes, the index of its first unit and its inline markup, and hands each match it completes
// to the function collect was given. throughEndSpace says its matches reach through the white
// space that ends their textblock (endSpaceHold), which a level whose quote ends in white space
// asks.
type quoteStream interface {
	collect(sink func(quoteMatch))
	take(r rune, pos, width, unit int, markup inlineMarkup)
	throughEndSpace() bool
}

// exactStream matches a quote's UTF-16 units against the text's: Knuth-Morris-Pratt over the
// units, with the positions of the last needle's worth of them so a match that completes names
// where it began.
type exactStream struct {
	needle  []uint16
	borders []int32
	matched int
	units   int
	// ring holds the position of each of the last len(needle) units, by unit index.
	ring []int32
	sink func(quoteMatch)
}

// newExactStream is the exact level's matcher, or nil where the quote has no units to match.
func newExactStream(quote string) *exactStream {
	needle := text.Encode16(quote)
	if len(needle) == 0 {
		return nil
	}
	return &exactStream{needle: needle, borders: kmpBorders(needle), ring: make([]int32, len(needle))}
}

func (e *exactStream) collect(sink func(quoteMatch)) { e.sink = sink }

func (e *exactStream) throughEndSpace() bool { return false }

func (e *exactStream) take(r rune, pos, width, _ int, _ inlineMarkup) {
	if width == 2 {
		first, second := utf16.EncodeRune(r)
		e.unit(uint16(first), pos)
		e.unit(uint16(second), pos+1)
		return
	}
	e.unit(uint16(r), pos)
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
	e.sink(quoteMatch{
		Range:    Range{From: int(e.ring[start%len(e.ring)]), To: pos + 1},
		textFrom: start,
		textTo:   e.units,
	})
	e.matched = int(e.borders[e.matched-1])
}

// normalizedRecord is one character of the normalized text: the ProseMirror positions its source
// units span, the unit indexes they span and the markup they carry, which is what a match reads of
// the characters it covers.
type normalizedRecord struct {
	posFrom  int32
	posEnd   int32
	unitFrom int32
	unitTo   int32
	markup   inlineMarkup
}

// normalizedStream matches the quote's whitespace-normalized characters against the text's,
// normalizing the text as the walk emits it: a run of white space of any length collapses to one
// character whose source range is the whole run, so the stream holds a window of the quote's
// length and nothing of the text's.
//
// With required set it is the markdown level: a match counts only where the text carries, under
// each of the quote's characters, the inline markup that character was written with, and each
// match names quote, the quote read as markdown, and its first normalized character, which is
// what its spelling reads (flattenedText.spelling).
type normalizedStream struct {
	needle     []rune
	required   []inlineMarkup
	quote      *flattenedText
	throughEnd bool
	borders    []int32
	matched    int
	chars      int
	ring       []normalizedRecord
	sink       func(quoteMatch)
	// inSpace says a run of white space is open, and space holds what it has covered.
	inSpace bool
	space   normalizedRecord
}

// newNormalizedStream is the normalized level's matcher, or nil where the quote normalizes to
// nothing, which matches nowhere.
func newNormalizedStream(quote string) *normalizedStream {
	needle, _ := normalizedRanges(quote)
	return newNormalizedStreamOf(needle, nil, unicode.IsSpace(lastRune(quote)))
}

// newMarkdownStream is the markdown level's matcher: the quote read as markdown, matched by its
// normalized characters and the markup they carry, or nil where the quote reads as no markdown of
// its own, which the level matches nowhere.
func (m *compiledManifest) newMarkdownStream(quote string) *normalizedStream {
	rendered, marked := m.renderedMarkdownQuote(quote)
	if !marked {
		return nil
	}
	return markdownStreamOf(&rendered, unicode.IsSpace(lastRune(quote)))
}

// markdownStreamOf is the markdown level's matcher of rendered, a quote read as markdown, or nil
// where it normalizes to nothing. Its matches reach through their textblock's end space where
// throughEnd says the quote as written ends in white space, or where its reading does.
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
	return &normalizedStream{
		needle:     needle,
		required:   required,
		throughEnd: throughEnd,
		borders:    kmpBorders(needle),
		ring:       make([]normalizedRecord, len(needle)),
	}
}

func (n *normalizedStream) throughEndSpace() bool { return n.throughEnd }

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
			// A run of white space between two characters is one space; one before the first
			// character of the text is dropped, as normalizedRanges drops it.
			n.emit(' ', space)
		}
	}
	n.emit(r, normalizedRecord{
		posFrom:  int32(pos),
		posEnd:   int32(pos + width),
		unitFrom: int32(unit),
		unitTo:   int32(unit + width),
		markup:   markup,
	})
}

func (n *normalizedStream) emit(r rune, record normalizedRecord) {
	for n.matched > 0 && r != n.needle[n.matched] {
		n.matched = int(n.borders[n.matched-1])
	}
	if r == n.needle[n.matched] {
		n.matched++
	}
	n.ring[n.chars%len(n.ring)] = record
	n.chars++
	if n.matched < len(n.needle) {
		return
	}
	start := n.chars - len(n.needle)
	if n.carries(start) {
		first := n.ring[start%len(n.ring)]
		n.sink(quoteMatch{
			Range:    Range{From: int(first.posFrom), To: int(record.posEnd)},
			textFrom: int(first.unitFrom),
			textTo:   int(record.unitTo),
			quote:    n.quote,
			offset:   start,
		})
	}
	n.matched = int(n.borders[n.matched-1])
}

// carries reports whether the match beginning at the normalized character start carries the markup
// the quote's characters were written with, which the markdown level alone asks.
func (n *normalizedStream) carries(start int) bool {
	if n.required == nil {
		return true
	}
	for index, required := range n.required {
		if required == 0 {
			continue
		}
		if n.ring[(start+index)%len(n.ring)].markup&required != required {
			return false
		}
	}
	return true
}
