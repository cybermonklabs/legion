package pmdoc

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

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

func (reader *headlineTagReader) tagEnd(at int) int {
	source := reader.source
	next := at + 1
	if next >= len(source) {
		return -1
	}
	switch char := source[next]; {
	case char == '/':
		if next+1 < len(source) && isASCIILetter(source[next+1]) {
			return headlineTagName(source, next+2)
		}
	case char == '!':
		switch {
		case strings.HasPrefix(source[next+1:], "--"):
			if closer := reader.commentCloser(next + 3); closer >= 0 {
				return closer + len("-->")
			}
		case next+1 < len(source) && (source[next+1] == 'D' || source[next+1] == 'd'):
			return headlineTagBody(source, next+2)
		}
	case char == '?':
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
