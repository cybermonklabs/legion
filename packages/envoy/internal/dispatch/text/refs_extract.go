package text

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// referenceEnd is where the first character of body stands that ends a reference, or the length of
// body: whitespace (the Unicode space separators a no-break or ideographic space belongs to as
// well), an angle or square bracket, a quote, a backtick or a pipe. No Dispatch reference holds
// one, so a reference in a code span ends at its closing backtick, one in a table cell at the
// cell's `|` however the cell is padded, and the link a document stores for the autolink
// `<dispatch://CORE-1>`, `[dispatch://CORE-1](dispatch://CORE-1)`, is two references to CORE-1
// rather than one unparseable one. The whitespace is spelled out because `\s` is another set in
// each language: JavaScript's also holds a vertical tab and U+FEFF. The dashboard composer reads
// text by the same rule, and `testdata/dispatch-text-references.json` is the table both are tested
// against.
func referenceEnd(body string) int {
	for at := 0; at < len(body); {
		if body[at] < utf8.RuneSelf {
			switch body[at] {
			case '\t', '\n', '\f', '\r', ' ', '<', '>', '"', '\'', '`', '[', ']', '|':
				return at
			}
			at++
			continue
		}
		next, size := utf8.DecodeRuneInString(body[at:])
		if unicode.Is(unicode.Z, next) {
			return at
		}
		at += size
	}
	return len(body)
}

func bracketedHost(body string) int {
	if !strings.HasPrefix(body, "[") {
		return 0
	}
	address := strings.TrimLeft(body[1:], "0123456789ABCDEFabcdef:.")
	if end := len(body) - len(address); end > 1 && strings.HasPrefix(address, "]") {
		return end + 1
	}
	return 0
}

func referenceLength(body string) int {
	start := 0
	switch {
	case strings.HasPrefix(body, "dispatch://"):
		start = len("dispatch://")
	case strings.HasPrefix(body, "https://"):
		start = len("https://") + bracketedHost(body[len("https://"):])
	case strings.HasPrefix(body, "http://"):
		start = len("http://") + bracketedHost(body[len("http://"):])
	default:
		return 0
	}
	if end := referenceEnd(body[start:]); end > 0 {
		return start + end
	}
	return 0
}

// ReferenceSpans returns the byte spans [start, end) of reference candidates in body, in order. A
// candidate is a scheme, `dispatch://`, `https://` or `http://`, then for the last two a host in
// square brackets where one stands (an IPv6 address), then one character or more up to the first
// that ends a reference (referenceEnd).
func ReferenceSpans(body string) [][]int {
	var spans [][]int
	for from := 0; from < len(body); {
		scheme := strings.Index(body[from:], "://")
		if scheme < 0 {
			break
		}
		scheme += from
		before := body[from:scheme]
		start := scheme
		from = scheme + len("://")
		switch {
		case strings.HasSuffix(before, "dispatch"):
			start -= len("dispatch")
		case strings.HasSuffix(before, "https"):
			start -= len("https")
		case strings.HasSuffix(before, "http"):
			start -= len("http")
		default:
			continue
		}
		if length := referenceLength(body[start:]); length > 0 {
			from = start + length
			spans = append(spans, []int{start, from})
		}
	}
	return spans
}

// Extract parses Dispatch links from body. A dashboard URL of any of origins is the reference its
// page names; links at any other address stay URL references so a post never loses an ordinary
// external link. It reads what text cites, which the graph indexes, so a reference past the bounds
// the index keys (InBound) names nothing there: a `dispatch://` one is dropped, a dashboard page
// whose block is past them names its document (pageInBound), and one whose document or item is past
// them is the URL it is, as one that names no page is.
func Extract(body string, origins Origins) []Ref {
	return Refs(ExtractAt(body, origins))
}

// Refs is the references of located, without their offsets.
func Refs(located []Located) []Ref {
	refs := make([]Ref, len(located))
	for index, item := range located {
		refs[index] = item.Ref
	}
	return refs
}

// Indexed is the references of located an index holds: every one but a reference a code context
// holds that the text writes bare (Located.InCode and not Located.Address), in the order and
// with the offsets the scan gave them. A bare key or a `#id` in a code span, a fenced block or
// an indented block is shown rather than written, so it makes no edge, no backlink and no block
// mention; an address written there is a reference as one written in prose is, since an address
// names its target wherever it stands. Server indexers read their scans through
// refs.Reader.Mentions. The seed scans addresses only, all of which this rule keeps.
// What still reads the whole scan is delivery, which tells a party in code from one in prose by
// the fact itself (api.commentPartiesOf), and the readers of a text that index nothing:
// Extract, ExtractAt and mentions.Mentions answer every reference,
// marked.
//
// It answers located itself where the body writes none it drops, which is the common text, so no
// write copies a scan it keeps whole.
func Indexed(located []Located) []Located {
	kept := 0
	for _, mention := range located {
		if mention.indexed() {
			kept++
		}
	}
	if kept == len(located) {
		return located
	}
	indexed := make([]Located, 0, kept)
	for _, mention := range located {
		if mention.indexed() {
			indexed = append(indexed, mention)
		}
	}
	return indexed
}

// indexed reports whether an index holds the reference: every one the text writes outside code,
// and inside code the ones it writes as an address (Indexed).
func (l Located) indexed() bool {
	return !l.InCode || l.Address
}

// ExtractAt is Extract with each reference's byte offset into body, so a caller can find the
// block a mention sits in. Trailing punctuation the grammar trims never moves the start.
func ExtractAt(body string, origins Origins) []Located {
	return extractAt(body, origins, true)
}

// ExtractAtWithReferenceImages extracts references as ExtractAt does, with the positions of
// drawn reference images supplied by the renderer when a picker link might be in image alt text.
func ExtractAtWithReferenceImages(body string, origins Origins, drawnImages func(string) map[int]struct{}) []Located {
	located, _ := extractSpans(body, origins, ReferenceSpans(body), true, drawnImages)
	return located
}

// extractAt is ExtractAt, holding what each reference names to the bounds the index keys when
// bounded (Extract's reading of text, InBound) and not when not (ParseRef's of a request).
func extractAt(body string, origins Origins, bounded bool) []Located {
	located, _ := ExtractSpans(body, origins, ReferenceSpans(body), bounded)
	return located
}

// ExtractSpans is extractAt over spans, body's reference spans (ReferenceSpans) already found,
// so a reader that walks the gaps between them as well - mentions.Mentions, reading what a text writes
// bare - scans body for them once. It reads body's code contexts once here too (codeRanges),
// marking each reference that sits in one, and hands them back for that same reader to mark what
// it finds in the gaps: no consumer reads them a second time. Every reference it builds is one
// the text writes as an address (Located.Address), a reference span being a
// `dispatch://` address or a URL, which is what keeps an address written in code a reference
// (Indexed).
func ExtractSpans(body string, origins Origins, spans [][]int, bounded bool) ([]Located, []CodeRange) {
	return extractSpans(body, origins, spans, bounded, nil)
}

func extractSpans(body string, origins Origins, spans [][]int, bounded bool, drawnImages func(string) map[int]struct{}) ([]Located, []CodeRange) {
	refs := make([]Located, 0, len(spans))
	firstPicker := -1
	var pickerOnly []int
	for _, span := range spans {
		raw := SpanReference(body, span[0], span[1])
		if raw == "" {
			continue
		}
		start, end := span[0], span[1]
		ref, ok := LocateSpan(raw, origins, bounded)
		if !ok {
			raw = personPickerApostropheAddress(body, start, end)
			if raw == "" {
				continue
			}
			ref, ok = LocateSpan(raw, origins, bounded)
			if !ok {
				continue
			}
			pickerOnly = append(pickerOnly, len(refs))
		}
		if firstPicker < 0 && ref.Kind == "person" && hasPersonPickerTail(body, start, raw) {
			firstPicker = len(refs)
		}
		refs = append(refs, Located{Ref: ref, Offset: start, Address: true})
	}
	var code []CodeRange
	if firstPicker < 0 {
		code = codeRanges(body)
	} else {
		// Ask the code reader for bracket pairs only when there is a candidate. It already
		// handles escaping, paragraph boundaries, code and inline HTML. Do not consume
		// any link tails: this must still return exactly the reference reader's code ranges.
		next, tailStart, tailEnd := firstPicker, 0, 0
		var firstPending [1]int
		pending := firstPending[:0]
		var referenceImages []pickerReferenceImage
		code = CodeRangesBesideLinks(body, func(opener, closer, end int) int {
			// Ignore brackets opened in a destination or title, not an enclosing
			// image label whose opener precedes that tail.
			if opener >= tailStart && opener < tailEnd || closer+1 >= end {
				return closer + 1
			}
			if body[closer+1] != '(' {
				// A label with an inline link needs an explicit reference label; its
				// nested brackets cannot themselves be the reference definition's label.
				if drawnImages != nil && body[closer+1] == '[' && len(pending) > 0 &&
					refs[pending[len(pending)-1]].Offset > opener && personPickerImage(body, opener) {
					referenceImages = append(referenceImages, pickerReferenceImage{opener: opener - 1, closer: closer})
				}
				return closer + 1
			}
			start := closer + 2
			for next < len(refs) && refs[next].Offset < start {
				next++
			}
			if next < len(refs) && refs[next].Offset == start && refs[next].Kind == "person" {
				ref := &refs[next]
				stop := start + len("dispatch://person/") + len(ref.ID)
				if stop < end && body[stop] == ')' && personPickerWords(body, opener, closer) &&
					!personPickerImage(body, opener) {
					ref.PersonMention = true
					pending = append(pending, next)
					tailStart, tailEnd = closer+1, stop+1
					return closer + 1
				}
			}
			if stop := enclosingLinkTail(body[:end], start); stop != 0 {
				tailStart, tailEnd = closer+1, stop
				// A link in an image label is rendered as alt text, not as a link.
				if personPickerImage(body, opener) {
					for len(pending) > 0 && refs[pending[len(pending)-1]].Offset > opener {
						refs[pending[len(pending)-1]].PersonMention = false
						pending = pending[:len(pending)-1]
					}
				}
			}
			return closer + 1
		})
		if len(referenceImages) > 0 && strings.Contains(body, "]:") {
			suppressReferenceImageMentions(refs, referenceImages, drawnImages(body))
		}
	}
	for i := range refs {
		ref := &refs[i]
		ref.InCode = InCode(code, ref.Offset)
		ref.PersonMention = ref.PersonMention && !ref.InCode
	}
	if len(pickerOnly) != 0 {
		kept := refs[:0]
		for i, ref := range refs {
			if len(pickerOnly) != 0 && i == pickerOnly[0] {
				pickerOnly = pickerOnly[1:]
				if !ref.PersonMention {
					continue
				}
			}
			kept = append(kept, ref)
		}
		refs = kept
	}
	return refs, code
}

// hasPersonPickerTail checks the destination exactly as written, before reference trimming can
// turn a malformed destination into a valid citation.
func hasPersonPickerTail(body string, start int, raw string) bool {
	stop := start + len(raw)
	return start >= 2 && body[start-2:start] == "](" && stop < len(body) && body[stop] == ')'
}

// A picker writes its login literally. The general span stops at an apostrophe so that quoted
// prose still ends at the quote. Try the complete destination for picker classification only.
func personPickerApostropheAddress(body string, start, end int) string {
	if end == len(body) || body[end] != '\'' || start < 2 || body[start-2:start] != "](" ||
		!strings.HasPrefix(body[start:end], "dispatch://person/") {
		return ""
	}
	width := strings.IndexAny(body[end:], "():/ \t\r\n\\<>{}[]\"")
	if width < 0 || body[end+width] != ')' {
		return ""
	}
	return body[start : end+width]
}

// personPickerWords accepts the picker's literal @ label, including the backslash escapes that
// partyLink in the web composer writes for Markdown punctuation in a person's name.
func personPickerWords(body string, opener, closer int) bool {
	if opener+1 == closer || body[opener+1] != '@' {
		return false
	}
	for at := opener + 2; at < closer; at++ {
		switch body[at] {
		case '[', ']', '*', '_', '`', '~', '<', '&', '\r', '\n':
			return false
		case '\\':
			at++
			if at == closer || !pickerPunctuation(body[at]) {
				return false
			}
		}
	}
	return true
}

func personPickerImage(body string, opener int) bool {
	if opener == 0 || body[opener-1] != '!' {
		return false
	}
	at := opener - 1
	for at > 0 && body[at-1] == '\\' {
		at--
	}
	return (opener-1-at)%2 == 0
}

// enclosingLinkTail reads the end of a Markdown destination and optional title. The
// code reader still walks them as before; only mention classification ignores them.
func enclosingLinkTail(body string, start int) int {
	at := pickerLinkSpace(body, start)
	if at < len(body) && body[at] == '<' {
		at = pickerDelimitedEnd(body, at+1, '>', '<')
		if at == 0 {
			return 0
		}
	} else {
		depth := 0
		for ; at < len(body); at++ {
			b := body[at]
			if b <= ' ' || b == ')' && depth == 0 {
				break
			}
			if b == '\\' && at+1 < len(body) && pickerPunctuation(body[at+1]) {
				at++
			} else if b == '(' {
				depth++
			} else if b == ')' {
				depth--
			}
		}
		if depth != 0 {
			return 0
		}
	}
	beforeSpace := at
	at = pickerLinkSpace(body, at)
	if at > beforeSpace && at < len(body) {
		switch body[at] {
		case '\'', '"':
			at = pickerDelimitedEnd(body, at+1, body[at], 0)
		case '(':
			at = pickerDelimitedEnd(body, at+1, ')', '(')
		}
		if at == 0 {
			return 0
		}
		at = pickerLinkSpace(body, at)
	}
	if at < len(body) && body[at] == ')' {
		return at + 1
	}
	return 0
}

func pickerLinkSpace(body string, at int) int {
	for at < len(body) && strings.IndexByte(" \t\r\n", body[at]) >= 0 {
		at++
	}
	return at
}

func pickerDelimitedEnd(body string, at int, closing, forbidden byte) int {
	for ; at < len(body); at++ {
		b := body[at]
		switch {
		case b == closing:
			return at + 1
		case b == forbidden || closing == '>' && (b == '\r' || b == '\n'):
			return 0
		case b == '\\' && at+1 < len(body) && pickerPunctuation(body[at+1]):
			at++
		}
	}
	return 0
}

func pickerPunctuation(b byte) bool {
	return '!' <= b && b <= '/' || ':' <= b && b <= '@' || '[' <= b && b <= '`' || '{' <= b && b <= '~'
}

// LocateSpan is what raw, one reference span as SpanReference leaves it, names as Extract reads
// it: a `dispatch://` address that parses, held to the bounds the index keys when bounded
// (InBound), else nothing; a page of the dashboard at one of origins (parseServer), held to the
// bounds when bounded (pageInBound); and any other URL as itself, Kind "url", so a post never
// loses an ordinary link.
func LocateSpan(raw string, origins Origins, bounded bool) (Ref, bool) {
	if rest, dispatch := strings.CutPrefix(raw, "dispatch://"); dispatch {
		ref, ok := parseDispatch(rest)
		return ref, ok && (!bounded || InBound(ref))
	}
	if ref, ok := parseServer(raw, origins); ok {
		if bounded {
			ref, ok = pageInBound(ref)
		}
		if ok {
			return ref, true
		}
	}
	return Ref{Kind: "url", ID: raw}, true
}

// pageInBound is what a dashboard page cites in text: what the page names while it is in bound
// (InBound), else the document or item of a block that is not, while that one's target id fits -
// the page still opens it - else nothing.
func pageInBound(ref Ref) (Ref, bool) {
	if InBound(ref) {
		return ref, true
	}
	if ref.Kind != "block" {
		return Ref{}, false
	}
	ref.Kind, ref.Block = "artifact", ""
	if ref.Item != "" {
		ref.Kind, ref.Item = ref.Item, ""
	}
	return ref, targetFits(ref)
}

// SpanReference is the reference body writes at [start, end), one reference span
// (ReferenceSpans), as text reads it. A span that stands as an inline link's or a picture's
// address - it starts right after the `](` of `[words](` or `![caption](` - ends at the link's
// own `)`, the first in it that no `(` in it opened, as CommonMark reads a link's address
// (linkAddress): a word written straight after the link, `[@Bob](dispatch://agent/abc)hello`,
// is the link's next word to every renderer, never more of its address. What is left of a span
// is trimmed as any span is (trimReference), so `[w](dispatch://CORE-1.)` reads CORE-1 as
// `(see dispatch://CORE-1.)` does. Every reader of a span reads it here: Extract and mentions.Mentions,
// the head cuts (mentions.HeadRefs' cutReferences) and the address spans pmdoc keeps whole (DispatchSpans). Its twin
// is `spanReference` in @legion/contracts' `reference-spans.ts`.
func SpanReference(body string, start, end int) string {
	raw := body[start:end]
	if strings.HasSuffix(body[:start], "](") {
		raw = linkAddress(raw)
	}
	return trimReference(raw)
}

func linkAddress(raw string) string {
	depth := 0
	for at := range len(raw) {
		switch raw[at] {
		case '(':
			depth++
		case ')':
			if depth == 0 {
				return raw[:at]
			}
			depth--
		}
	}
	return raw
}

// trimReference drops what trails a reference in prose: sentence punctuation, the `*`, `_` and `~`
// that close emphasis and strikethrough around it (GFM's autolinks drop the same characters,
// keeping them inside a link), and a closing parenthesis that opens nowhere in the reference. It
// counts the parentheses once and walks back from the end, so a run of closers costs one pass.
// Each byte it reads goes to afterTrimRead where it is read: by each count (countIn), and by
// the walk back, which gives every byte it stepped over once it ends.
func trimReference(raw string) string {
	opened, closed := countIn(raw, "("), countIn(raw, ")")
	end, walked := len(raw), 0
walk:
	for ; end > 0; end-- {
		walked++
		switch raw[end-1] {
		case '.', ',', ';', ':', '!', '?', '*', '_', '~':
		case ')':
			if opened >= closed {
				break walk
			}
			closed--
		default:
			break walk
		}
	}
	afterTrimRead(walked)
	return raw[:end]
}

// countIn is strings.Count(s, substr), giving every byte of s it reads to afterTrimRead, so a trim
// that counted again for each byte it dropped would give the span again each time.
func countIn(s, substr string) int {
	count := strings.Count(s, substr)
	afterTrimRead(len(s))
	return count
}

// ReferenceAt is the reference that starts at offset of body, cut as Extract cuts one: the span of
// the reference grammar there (ReferenceSpans), cut where a link's address ends and less what
// trails it in prose (SpanReference). offset is a Located.Offset of body. Where no reference
// starts at offset, it is empty.
func ReferenceAt(body string, offset int) string {
	length := referenceLength(body[offset:])
	if length == 0 {
		return ""
	}
	return SpanReference(body, offset, offset+length)
}

// DispatchSpans is where each `dispatch://` address stands in value, as text reads one: each
// reference span (ReferenceSpans) that starts with `dispatch://`, from its first byte to the end
// of what SpanReference leaves of it, in order, whether or not the address names anything. It is
// the span pmdoc keeps an address whole over, so no email or URL autolink starts inside it. Its
// twin is `referenceSpans(text, "dispatch://")` in @legion/contracts, the span the browser
// editor's engine keeps whole, read by the same rule.
func DispatchSpans(value string) [][2]int {
	if !strings.Contains(value, "dispatch://") {
		return nil
	}
	var spans [][2]int
	for _, span := range ReferenceSpans(value) {
		if strings.HasPrefix(value[span[0]:span[1]], "dispatch://") {
			spans = append(spans, [2]int{span[0], span[0] + len(SpanReference(value, span[0], span[1]))})
		}
	}
	return spans
}
