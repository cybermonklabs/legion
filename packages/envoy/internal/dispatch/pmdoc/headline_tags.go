package pmdoc

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ts_headline does not write every character of the window it cuts. PostgreSQL's default
// text-search parser (src/backend/tsearch/wparser_def.c, PostgreSQL 18) reads anything shaped like
// an HTML or XML tag as one tag token, and generateHeadline (ts_parse.c) writes each tag token as a
// single space; a tag that hlparsetext leaves out (headlineTagMaxBytes) leaves nothing at all. So
// "zqai <img src=x> kept", searched for zqai, comes back as "zqai   kept" (measured on
// PostgreSQL 18.7 with headlineOptions), which is no substring of its source, and SearchSnippet
// finds such a headline in the source as ts_headline writes it instead (placeTaggedHeadline).
//
// Everything else ts_headline writes as the source has it, but for any other token it leaves out
// (the view, which holds that token, does not hold a headline across one at that place): a URL or
// a hyphenated word is skipped as a whole, but its parts cover the same text.
// Every `<` the parser meets outside a tag starts a tag of its own, since the base state
// (TPS_Base) tries a tag first at a `<`, the blank state (TPS_InSpace) stops at one, and no other
// token reads one; a `<` that opens no tag is blank text, written as it stands. So a scan from the
// left that tries a tag at each `<` and steps past each tag it reads finds the tags the parser
// reads, and nothing else is a tag.
//
// Outside ASCII the parser asks the database's ctype what a character is, and this port reads a
// character as the ctype of Dispatch's own database does. infra/gcp/dispatch_cloud.go declares
// the `dispatch` database with sql.NewDatabase and no charset or collation, and Cloud SQL gives
// such a database character set UTF8 and collation en_US.UTF8 ("Create and manage databases",
// https://cloud.google.com/sql/docs/postgres/create-manage-databases), a glibc locale. Under it a
// non-ASCII character of glibc's alpha class, Unicode's Alphabetic and its digits, continues a
// tag's name, one of glibc's space class (glibcSpace) stands in a tag where whitespace does, and
// any other stands in a tag only inside a quoted value or a comment. The pod's test server's
// ctype is C, which reads every non-ASCII character as a letter and none as a space, and a glibc
// whose Unicode is older than Go's does not know the newest letters (glibc 2.41 reads none of the
// eight letters Unicode 17 added to the BMP, such as U+A7CE, as a letter). Where a server's ctype
// reads a character otherwise, it writes a space the view does not hold or text where the view
// holds a space, so a headline across that place stands nowhere in the view and SearchSnippet
// reads it alone, its fallback for a headline it cannot place: a disagreement only ever costs the
// tags' placement, never puts other text in the snippet.

const headlineTagMaxBytes = 2047

type headlineTag struct {
	start, end, view int
	kept             bool
}

func (tag headlineTag) atBound() bool {
	return tag.end-tag.start == headlineTagMaxBytes
}

func (tag headlineTag) viewEnd() int {
	if tag.kept {
		return tag.view + 1
	}
	return tag.view
}

func placeTaggedHeadline(headline, plain, source string, tags []headlineTag, start, stop string) (placed string, at, end int, ok bool) {
	if plain == "" || len(tags) == 0 {
		return "", 0, 0, false
	}
	found := strings.Index(headlineView(source, tags), plain)
	if found < 0 && slices.ContainsFunc(tags, headlineTag.atBound) {
		tags = viewTags(slices.Clone(tags), headlineTagMaxBytes-1)
		found = strings.Index(headlineView(source, tags), plain)
	}
	if found < 0 {
		return "", 0, 0, false
	}
	at, end = headlineSourceOffset(tags, found, true), headlineSourceOffset(tags, found+len(plain), false)
	var rebuilt strings.Builder
	rebuilt.Grow(end - at + len(headline) - len(plain))
	written, read := at, found
	for index := 0; index < len(headline); {
		sentinel, late := "", false
		switch {
		case start != "" && strings.HasPrefix(headline[index:], start):
			sentinel, late = start, true
		case stop != "" && strings.HasPrefix(headline[index:], stop):
			sentinel = stop
		default:
			read++
			index++
			continue
		}
		offset := min(max(headlineSourceOffset(tags, read, late), written), end)
		rebuilt.WriteString(source[written:offset])
		rebuilt.WriteString(sentinel)
		written = offset
		index += len(sentinel)
	}
	rebuilt.WriteString(source[written:end])
	return rebuilt.String(), at, end, true
}

func headlineTags(source string) []headlineTag {
	var tags []headlineTag
	reader := newHeadlineTagReader(source)
	at := 0
	for {
		next := strings.IndexByte(source[at:], '<')
		if next < 0 {
			return viewTags(tags, headlineTagMaxBytes)
		}
		at += next
		end := reader.tagEnd(at)
		if end < 0 {
			at++
			continue
		}
		tags = append(tags, headlineTag{start: at, end: end})
		at = end
	}
}

func viewTags(tags []headlineTag, keptMax int) []headlineTag {
	taken := 0
	for index := range tags {
		tag := &tags[index]
		tag.kept = tag.end-tag.start <= keptMax
		tag.view = tag.start - taken
		taken = tag.end - tag.viewEnd()
	}
	return tags
}

func headlineView(source string, tags []headlineTag) string {
	var view strings.Builder
	view.Grow(len(source))
	from := 0
	for _, tag := range tags {
		view.WriteString(source[from:tag.start])
		if tag.kept {
			view.WriteByte(' ')
		}
		from = tag.end
	}
	view.WriteString(source[from:])
	return view.String()
}

func headlineSourceOffset(tags []headlineTag, at int, late bool) int {
	taken := 0
	for _, tag := range tags {
		if at < tag.view || at == tag.view && (tag.kept || !late) {
			break
		}
		taken = tag.end - tag.viewEnd()
	}
	return at + taken
}

type headlineTagReader struct {
	source      string
	uncommented int
}

func newHeadlineTagReader(source string) headlineTagReader {
	return headlineTagReader{source: source, uncommented: len(source)}
}

// tagEnd is where the tag the default parser reads at source[at], a `<`, ends: the
// offset past its last byte, or -1 when the parser reads no tag there and the `<` is blank text.
// It is TPS_InTagFirst and the states that state pushes. Each of them pops at the end of the
// text, so a tag the text ends inside is no tag, with one exception: a text that ends right after
// a character a backslash escapes in a quoted value (`<a t="\x`). TPS_InTagBackSleshed merges
// back to TPS_InTagEscapeK or TPS_InTagEscapeKK with its place in their tests kept, so their next
// test starts past their end-of-text test and their default A_NEXT matches at the end of the
// text: TParserGet answers false, and the parser reads no token at all from that `<` on
// (measured: ts_debug('english', E'a b <a t="\\x') reads only `a`, ` `, `b` and ` `). The port
// answers no tag there too, and the snippet does not change for it, since the headline ends
// before that `<`.
func (reader *headlineTagReader) tagEnd(at int) int {
	source := reader.source
	next := at + 1
	if next >= len(source) {
		return -1
	}
	switch char := source[next]; {
	case char == '/':
		// TPS_InTagCloseFirst: a closing tag's name starts with an ASCII letter.
		if next+1 < len(source) && isASCIILetter(source[next+1]) {
			return headlineTagName(source, next+2)
		}
	case char == '!':
		// TPS_InCommentFirst: `<!--` opens a comment and `<!D` or `<!d` a declaration, read as a
		// tag's attributes.
		switch {
		case strings.HasPrefix(source[next+1:], "--"):
			// TPS_InCommentLast, then TPS_InComment, TPS_InCloseCommentFirst and
			// TPS_InCloseCommentLast: the comment ends at TPS_InCommentEnd, the first `-->`
			// past its `<!--`. The dashes of the opener are no part of a closer, so `<!-->` and
			// `<!--->` do not close the comment they open.
			if closer := reader.commentCloser(next + 3); closer >= 0 {
				return closer + len("-->")
			}
		case next+1 < len(source) && (source[next+1] == 'D' || source[next+1] == 'd'):
			return headlineTagBody(source, next+2)
		}
	case char == '?':
		// TPS_InXMLBegin: `<?x` opens a processing instruction, read as a tag's attributes.
		if next+1 < len(source) && source[next+1] == 'x' {
			return headlineTagBody(source, next+2)
		}
	case isASCIILetter(char) || char == ':' || char == '_':
		return headlineTagName(source, next+1)
	}
	return -1
}

func (reader *headlineTagReader) commentCloser(from int) int {
	if from >= reader.uncommented {
		return -1
	}
	closer := indexFrom(reader.source, "-->", from)
	found := -1
	if closer < 0 {
		reader.uncommented = from
	} else {
		found = closer - from
	}
	scanWork.Add(indexWork(len(reader.source)-from, found, len("-->")))
	return closer
}

func headlineTagName(source string, offset int) int {
	for offset < len(source) {
		char := source[offset]
		switch {
		case char == '/':
			if offset+1 < len(source) && source[offset+1] == '>' {
				return offset + 2
			}
			return -1
		case char == '>':
			return offset + 1
		case snippetSpace(char):
			return headlineTagBody(source, offset+1)
		case isASCIIAlphaNumeric(char) || strings.IndexByte(":_.-", char) >= 0:
			offset++
		case char >= utf8.RuneSelf:
			wide, size := utf8.DecodeRuneInString(source[offset:])
			switch {
			case glibcSpace(wide):
				return headlineTagBody(source, offset+size)
			case !unicode.In(wide, unicode.Letter, unicode.Digit, unicode.Other_Alphabetic, unicode.Nl):
				return -1
			}
			offset += size
		default:
			return -1
		}
	}
	return -1
}

func headlineTagBody(source string, offset int) int {
	for offset < len(source) {
		char := source[offset]
		switch {
		case char == '>':
			return offset + 1
		case char == '\'' || char == '"':
			if offset = headlineTagQuoted(source, offset+1, char); offset < 0 {
				return -1
			}
		case isASCIIAlphaNumeric(char) || snippetSpace(char) || strings.IndexByte("=-_#/:.&?%~", char) >= 0:
			offset++
		case char >= utf8.RuneSelf:
			wide, size := utf8.DecodeRuneInString(source[offset:])
			if !glibcSpace(wide) {
				return -1
			}
			offset += size
		default:
			return -1
		}
	}
	return -1
}

func glibcSpace(char rune) bool {
	switch char {
	case '\u1680', '\u2000', '\u2001', '\u2002', '\u2003', '\u2004', '\u2005', '\u2006', '\u2008',
		'\u2009', '\u200a', '\u2028', '\u2029', '\u205f', '\u3000':
		return true
	}
	return false
}

func headlineTagQuoted(source string, offset int, quote byte) int {
	escaped := false
	for offset < len(source) {
		char := source[offset]
		switch {
		case char == '\\' && !escaped:
			_, size := utf8.DecodeRuneInString(source[offset+1:])
			if size == 0 {
				return -1
			}
			offset += 1 + size
			escaped = true
			continue
		case char == quote:
			return offset + 1
		}
		escaped = false
		offset++
	}
	return -1
}
