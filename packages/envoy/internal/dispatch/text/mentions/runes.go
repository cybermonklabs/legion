package mentions

import (
	"slices"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/plain"
)

// longestWholeReferenceRunes is the longest reference HeadRefs keeps whole, in runes: the text it
// reads past the cut. A reference, or a link around one, that runs further than this past the cut
// is cut by runes, as text.HeadRunes cuts it. It is far longer than any reference a person writes - an
// address to a block is a few hundred characters, a mention's link a few dozen - and short enough
// that a cut reads the same few kilobytes whatever the length of the text it cuts.
const longestWholeReferenceRunes = 1024

// HeadRefs is value cut to at most limit runes, ellipsis included, at a place no reference
// crosses: the cut of a text a reader is shown with its references drawn (an Inbox subject, a
// candidate's first line, an excerpt), where text.HeadRunes would leave half of one - `CORE-12` of
// `CORE-1234`, a working link to another issue, or `[@Planner](dispatch://agent/` drawn raw. A
// value at or under the limit is returned unchanged. One over it is cut to its first limit runes
// less the ellipsis's and the ellipsis is appended: `…` for a line, as contracts.OneLineSummary
// marks its cut, and "" for an excerpt, which marks none.
//
// It reads value's first limit and longestWholeReferenceRunes runes, no more, so a cut costs the
// same on a text of any length - which every read of the replies, the backlinks and the id
// prefixes pays for each row it cuts. The references in them are the ones Dispatch holds
// (cutReferences): a `dispatch://` address and a dashboard URL of one of origins as
// text.Extract reads them, a bare issue key and a `#id` as Mentions reads its candidates, each taken
// with the inline link around it whole, as the editor's parser reads links (text.ReadSyntax). A URL
// of anywhere else names nothing Dispatch holds, so it is cut as text is. What a cut reads is
// counted (headWork).
//
// Where a reference starts before the cut and ends after it, the cut moves back to its start - the
// link's `[` where a link wraps it. A code span the cut opens and does not close counts as
// crossing it too, and the cut moves back to before its opening backticks (windowSpans): the head
// would hold those backticks with no closing run, which reads them as text and what the span
// held - an address in it included - as prose with live references. It moves back the same way
// where the head, with the ellipsis after it, does not read the references of the text it holds
// as the text does: a reference it reads that the text does not write (`CORE-12` of `CORE-12x4`),
// or one the text writes whole that the ellipsis joins (`dispatch://agent/s1` and `…` read as the
// session `s1…`). A cut that moved drops the whitespace before it, line breaks included, save
// where the head then ends after a reference: there it keeps the first whitespace character the
// text has after that reference, so the ellipsis joins nothing and the walk stops - a line of
// short addresses separated by spaces is cut after its last whole address and a space, not back
// past every one of them. A cut never empties the head: where moving back would leave nothing
// before the ellipsis - a text that opens with a reference, a link or a code span longer than the
// bound - the cut by length stands, since a head of nothing tells a reader less than half a
// reference does, and it closes what it leaves open (closeCut). Inside an inline link or picture
// around a reference, the head is the editor's writer's writing of that link's parsed tree, its
// words (a picture's caption) shortened until it fits the bound, its address and title kept
// (closeLink). Inside a code span, the head is the span's opening run of backticks, the longest
// start of its content that fits the bound and a closing run as wide as the opening one, read back
// as that one span, so what the span holds reads as code; where no character of the content fits,
// the head is the span's opening backticks alone (closeSpan). Where no word of a link fits the
// bound, the closed link would not read as that link, or its written words are not the start of
// the words the text writes - a cut the writer escapes, such as one leaving a bracket open - the
// cut by length stands as it is. A bare reference has nothing to close, so the cut by length can
// leave half of one: an excerpt's head of an address whose slug runs past the bound names an
// artifact of a shorter slug. A cut that moves nothing is text.HeadRunes' own.
//
// A reference or a link that runs to the window's edge, where the window stops short of value,
// may run further, so it is none the cut keeps whole and is cut by length. A code span that runs
// to that edge, or that the window opens and does not close in the paragraph it ends in, may close
// past it, so it counts as crossing the cut (windowSpans).
//
// value is read from the start of the text it opens: a byte order mark it starts with is dropped
// before its links, its code and its bare candidates are read (text.ReadSyntax, text.CodeRanges,
// mentionStart), as the browser's reader drops it, so the cut keeps whole what that reader draws.
// The head is still a cut of value, the mark's bytes included, and a head of the mark alone is a
// head of nothing, which the cut by length stands in for as it does at the start of a text without
// the mark. A piece of a text read alone, whose leading U+FEFF is text, is cut by HeadRefsOfPiece.
//
// The dashboard's headRefs (`packages/dispatch/web/src/features/refs/head-refs.ts`) cuts the
// same way, and text's `testdata/head-refs.json` is the table both copies are held to. It answers
// the engine's error where the engine reads no syntax or writes no head.
func HeadRefs(value string, limit int, ellipsis string, origins text.Origins) (string, error) {
	keep := max(limit-utf8.RuneCountInString(ellipsis), 0)
	cut, window, count, walked := 0, len(value), 0, 0
	over := false
	for index := range value {
		walked = index
		if count == keep {
			cut = index
		}
		if count == limit {
			over = true
		}
		if count == limit+longestWholeReferenceRunes {
			window = index
			break
		}
		count++
	}
	headBytes.Add(uint64(walked))
	if !over {
		return value, nil
	}
	_, mark := plain.WithoutLeadingMark(value)
	head, err := headOf(value[:window], window < len(value), cut, mark, ellipsis, origins)
	if err != nil {
		return "", err
	}
	return head + ellipsis, nil
}

// HeadRefsOfPiece is HeadRefs of piece, a text cut from inside another and read alone - a block's
// text - which reads a U+FEFF the piece starts with as its first character rather than as a byte
// order mark: the head counts it, holds it, and keeps whole the references the piece holds read
// with it there, as it does every other character. HeadRefs reads value as a whole text, dropping
// one mark it starts with before its readers (text.ReadSyntax, text.CodeRanges, mentionStart) read
// the rest.
//
// A piece that does not start with the mark is read alike by both, and is HeadRefs' own cut. One
// that does is cut as HeadRefs cuts it behind one more mark, which HeadRefs drops in place of the
// piece's own, with limit one rune more for that mark, which is then taken off the head. Each
// reader under HeadRefs reads a value behind one mark as the value itself, each offset three bytes
// on; the walk counts the mark as one rune ahead of the piece's, so the cut, the window and
// whether the piece runs past limit are the piece's, three bytes on; and no head ends before the
// mark (headOf's floor), where the walk back over the piece alone stops at its start. So each cut
// HeadRefs moves and each head it keeps is the piece's, three bytes on, behind the mark taken off.
// That holds wherever limit is no less than the ellipsis's runes. Below that HeadRefs keeps no
// rune of any text, and answers the piece where it fits and the ellipsis alone where it does not,
// whatever the piece starts with, so the cut is HeadRefs' own there too.
func HeadRefsOfPiece(piece string, limit int, ellipsis string, origins text.Origins) (string, error) {
	if !strings.HasPrefix(piece, plain.ByteOrderMark) || limit < utf8.RuneCountInString(ellipsis) {
		return HeadRefs(piece, limit, ellipsis, origins)
	}
	head, err := HeadRefs(plain.ByteOrderMark+piece, limit+1, ellipsis, origins)
	if err != nil {
		return "", err
	}
	return head[len(plain.ByteOrderMark):], nil
}

// headBytes counts what headWork answers.
var headBytes atomic.Uint64

// headWork is how many bytes HeadRefs has read, in all, since the process started: every byte its
// walk over a value steps over to the last rune it reads, and each window a head is read from,
// once for each head (headOf). It is what holds a cut to the window it reads
// (TestHeadRefsCostsTheSameOnABodyOfAnyLength), where a cut that read the whole of a line of 1 MiB
// took seconds.
func headWork() uint64 { return headBytes.Load() }

// headOf is the head of window, value's first runes, cut at cut (HeadRefs), without its ellipsis:
// window up to where the walk back ends (headEnd), or, where that leaves nothing past floor, the
// cut by length with what it leaves open closed (closeCut). floor is where a whole head's text
// starts, past the byte order mark value may start with (plain.WithoutLeadingMark): a head of the
// mark alone is a head of nothing.
func headOf(window string, truncated bool, cut, floor int, ellipsis string, origins text.Origins) (string, error) {
	headBytes.Add(uint64(len(window)))
	written, err := cutReferences(window, origins)
	if err != nil {
		return "", err
	}
	if truncated {
		written = slices.DeleteFunc(written, func(reference cutReference) bool {
			return reference.end >= len(window)
		})
	}
	spans, read, err := windowSpans(window, truncated)
	if err != nil {
		return "", err
	}
	end, err := headEnd(window, written, spans, cut, ellipsis, origins)
	if err != nil {
		return "", err
	}
	if end > floor {
		return window[:end], nil
	}
	return closeCut(window, read, written, spans, cut)
}

// headEnd is where the head of window cut at cut ends (HeadRefs): cut moved back past every
// reference written and every code span in spans that crosses it, and past every reference the
// head with the ellipsis after it reads otherwise than the text does, less the whitespace before
// it but the one a reference ends at. Each move is back, so it ends; at 0 it leaves nothing.
func headEnd(window string, written []cutReference, spans []text.CodeRange, cut int, ellipsis string, origins text.Origins) (int, error) {
	head := cut
	for head > 0 {
		back := head
		for _, reference := range written {
			if reference.start < head && head < reference.end {
				back = min(back, reference.start)
			}
		}
		for _, span := range spans {
			if span.Start < head && head < span.End {
				back = min(back, span.Start)
			}
		}
		read, err := cutReferences(window[:head]+ellipsis, origins)
		if err != nil {
			return 0, err
		}
		for _, reference := range read {
			if reference.start < head && !slices.Contains(written, reference) {
				back = min(back, reference.start)
			}
		}
		for _, reference := range written {
			if reference.end <= head && !slices.Contains(read, reference) {
				back = min(back, reference.start)
			}
		}
		if back == head {
			break
		}
		head = len(strings.TrimRight(window[:back], " \t\r\n"))
		// A head that now ends after a reference the text follows with whitespace keeps the
		// first of it, so the ellipsis after the head joins nothing: without it the ellipsis would
		// join that reference and the walk step back past it, and on a line of short addresses
		// back past every one of them.
		if head < back && slices.ContainsFunc(written, func(reference cutReference) bool {
			return reference.end == head
		}) {
			head++
		}
	}
	return head, nil
}

// closeCut is the cut by length of window at cut, which a head falls back to where moving the cut
// back leaves nothing (HeadRefs), with what it leaves open closed so the head reads what it holds
// as the text does: the inline link or picture around a reference the cut is in (closeLink), or
// else the code span it is in (closeSpan). Where it is in neither, or in a link it cannot close
// and in no span, it is window[:cut]. read is window as windowSpans read it, whose spans may run
// past window's end.
func closeCut(window, read string, written []cutReference, spans []text.CodeRange, cut int) (string, error) {
	head, closed, err := closeLink(window, written, cut)
	if err != nil || closed {
		return head, err
	}
	for _, span := range spans {
		if span.Start < cut && cut < span.End {
			return closeSpan(window, read, span, cut)
		}
	}
	return window[:cut], nil
}

// closeLink is the head of window cut at cut inside the inline link or picture around a reference
// written there, closed: window up to the link, then the link the editor's writer writes for the
// longest start of its parsed words (a picture's: of its caption) that fits within the runes of
// window[:cut], its address and title kept (writtenHead). It closes nothing where no such link
// holds the cut, where no word of it fits, or where the head would not read as that link.
func closeLink(window string, written []cutReference, cut int) (string, bool, error) {
	if !strings.Contains(window, "[") {
		return "", false, nil
	}
	syntax, err := text.ReadSyntax(window)
	if err != nil {
		return "", false, err
	}
	index := slices.IndexFunc(syntax.Links, func(link text.LinkRange) bool {
		return link.Open < cut && cut < link.Close
	})
	if index < 0 {
		return "", false, nil
	}
	link := syntax.Links[index]
	if !slices.ContainsFunc(written, func(reference cutReference) bool {
		return reference.start == link.Open && reference.end == link.Close
	}) {
		return "", false, nil
	}
	closed, fits, err := writtenHead(window[link.Open:link.Close], utf8.RuneCountInString(window[link.Open:cut]))
	if err != nil || !fits {
		return "", false, err
	}
	head := window[:link.Open] + closed
	again, err := text.ReadSyntax(head)
	if err != nil {
		return "", false, err
	}
	index = slices.IndexFunc(again.Links, func(read text.LinkRange) bool {
		return read.Open == link.Open && read.Close == len(head)
	})
	if index < 0 {
		return "", false, nil
	}
	// The words written must be the start of the words the text writes: a cut the writer writes
	// otherwise - a bracket it leaves open, written escaped - is no start of that link's words.
	if !strings.HasPrefix(window[linkWordsStart(window, link):link.Words], head[linkWordsStart(head, again.Links[index]):again.Links[index].Words]) {
		return "", false, nil
	}
	return head, true, nil
}

// linkWordsStart is the offset in source of the first byte of link's words: past its `[`, and a
// picture's `![`.
func linkWordsStart(source string, link text.LinkRange) int {
	if source[link.Open] == '!' {
		return link.Open + 2
	}
	return link.Open + 1
}

// closeSpan is the head of window cut at cut inside span, closed: window up to the end of the
// span's opening run of backticks (span.Opener), the longest start of the span's content that fits
// within the runes of window from the span's start to cut beside a closing run as wide as the
// opening one, and that closing run, where the parser reads the result as one code span. The span
// keeps its own fence, which its content may need. A start that ends in whitespace or a backtick is
// not tried. The span's source is read's, which may run past window where windowSpans closed it
// there. Where no character of the content fits, the head is window up to the end of the opening
// run, so what the span holds reads nowhere: cut by length, even a `#q` of `#q12` would read as a
// live reference.
func closeSpan(window, read string, span text.CodeRange, cut int) (string, error) {
	fence := read[span.Start:span.Opener]
	if span.End-len(fence) <= span.Opener {
		return window[:min(cut, span.Opener)], nil
	}
	content := []rune(read[span.Opener : span.End-len(fence)])
	room := utf8.RuneCountInString(window[span.Start:cut]) - 2*utf8.RuneCountInString(fence)
	for size := min(len(content)-1, room); size > 0; size-- {
		start := string(content[:size])
		if last, _ := utf8.DecodeLastRuneInString(start); last == '`' || isWhitespace(last) {
			continue
		}
		closed := fence + start + fence
		code, err := text.CodeRanges(closed)
		if err != nil {
			return "", err
		}
		if len(code) == 1 && !code[0].Block && code[0].Start == 0 && code[0].End == len(closed) {
			return window[:span.Start] + closed, nil
		}
	}
	return window[:min(cut, span.Opener)], nil
}

// windowSpans is every code span window writes, its blocks left out, as the editor's parser
// reads it (text.CodeRanges), and the text it read them from: a cut inside a span the head does
// not close leaves its opening backticks as text, and what the span held - an address in it
// included - read as prose, where a cut inside a fenced block leaves the rest of the head in the
// block as the text has it. A window with no backtick holds no code span, and is not parsed for
// one.
//
// A window that stops short of the text (truncated) is read with a line after it that closes a
// span of any width it could open (closingLine): the first span the window leaves open in the
// paragraph it ends in may close past the window, so the line closes it and it runs past the
// window's end, as a span whose closing run ends at that end does, whose run the text may carry on.
// Either crosses every cut after its start. A span the window opens in an earlier paragraph is
// closed by none, and one the window opens after such a span is inside it, so the line closes
// neither.
func windowSpans(window string, truncated bool) ([]text.CodeRange, string, error) {
	if !strings.Contains(window, "`") {
		return nil, window, nil
	}
	read := window
	if truncated {
		read += closingLine(window)
	}
	code, err := text.CodeRanges(read)
	if err != nil {
		return nil, "", err
	}
	return slices.DeleteFunc(code, func(code text.CodeRange) bool {
		return code.Block || code.Start >= len(window)
	}), read, nil
}

// closingLine is a line to read after window that continues the paragraph window ends in, if one
// is open there, and closes the first span it leaves open: an `x`, so the line opens no block of
// its own and reads as that paragraph's text, then a run of each width a run of backticks in
// window has, and that width less one, widest last and each after a space, so no two join. The
// parser decides which run, if any, opens a span the line then closes; the line only offers it a
// closing run of every width one could open with.
func closingLine(window string) string {
	var widths []int
	for at := strings.IndexByte(window, '`'); at >= 0; {
		end := at
		for end < len(window) && window[end] == '`' {
			end++
		}
		widths = append(widths, end-at, end-at-1)
		next := strings.IndexByte(window[end:], '`')
		if next < 0 {
			break
		}
		at = end + next
	}
	slices.Sort(widths)
	var line strings.Builder
	if !strings.HasSuffix(window, "\n") {
		line.WriteByte('\n')
	}
	line.WriteByte('x')
	for _, width := range slices.Compact(widths) {
		if width > 0 {
			line.WriteByte(' ')
			line.WriteString(strings.Repeat("`", width))
		}
	}
	return line.String()
}

type cutReference struct {
	start, end int
	ref        text.Ref
}

// cutReferences is every reference body writes that Dispatch holds, in the reader's own terms:
// each reference span text.Extract reads as a `dispatch://` address or a page of the dashboard at one of
// origins (text.SpanReference, text.LocateSpan), a URL of anywhere else left out, and each bare key and
// `#id` Mentions would ask about (bareCandidates), whether or not it names anything, since a cut
// that splits one changes what the text says. Each is widened over the inline link or picture
// that holds it, as the parser reads body (text.ReadSyntax). A span that is a link's address is
// read as text.Extract reads it too, not as the link's own address as written: text.SpanReference
// ends it where the parser ends the address and drops the punctuation a sentence leaves on it, so
// `[w](dispatch://CORE-1.)` names CORE-1 and a cut in it moves back to the link's `[`, where the
// address `dispatch://CORE-1.` would name nothing. A body that writes no reference, or no `[` that
// could open a link around one, is not parsed.
func cutReferences(body string, origins text.Origins) ([]cutReference, error) {
	spans := text.ReferenceSpans(body)
	candidates, _, _ := bareCandidates(body, spans)
	if len(spans) == 0 && len(candidates) == 0 {
		return nil, nil
	}
	var syntax text.Syntax
	if strings.Contains(body, "[") {
		var err error
		if syntax, err = text.ReadSyntax(body); err != nil {
			return nil, err
		}
	}
	var found []cutReference
	add := func(start, end int, ref text.Ref) {
		for _, link := range syntax.Links {
			if link.Open <= start && start < link.Close {
				start, end = link.Open, link.Close
				break
			}
		}
		found = append(found, cutReference{start: start, end: end, ref: ref})
	}
	for _, span := range spans {
		start, raw := span[0], text.SpanReference(body, span[0], span[1], syntax)
		if raw == "" {
			continue
		}
		if ref, ok := text.LocateSpan(raw, origins, true); ok && ref.Kind != "url" {
			add(start, start+len(raw), ref)
		}
	}
	for _, candidate := range candidates {
		if candidate.key != "" {
			add(candidate.offset, candidate.offset+len(candidate.key),
				text.Ref{Kind: "issue", IssueKey: candidate.key, ID: candidate.key})
			continue
		}
		add(candidate.offset, candidate.offset+1+len(candidate.id), text.Ref{Kind: "ask", ID: candidate.id})
	}
	return found, nil
}
