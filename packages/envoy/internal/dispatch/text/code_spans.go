package text

import (
	"cmp"
	"slices"
	"strings"
)

func appendCodeSpans(spans []CodeRange, html *htmlReader, from, to int, breaks []int, tail LinkTail) []CodeRange {
	index, _ := slices.BinarySearch(breaks, from+1)
	start := from
	for ; index < len(breaks) && breaks[index] < to; index++ {
		spans = appendParagraphSpans(spans, html, start, breaks[index], tail)
		start = breaks[index]
	}
	return appendParagraphSpans(spans, html, start, to, tail)
}

func appendParagraphSpans(spans []CodeRange, html *htmlReader, from, to int, tail LinkTail) []CodeRange {
	body := html.body
	var opens []int
	var runs backtickRuns
	for at := from; at < to; {
		switch body[at] {
		case '\\':
			at += 2
			continue
		case '<':
			if end := html.constructEnd(at, to); end > at {
				at = end
			} else {
				at++
			}
			continue
		case '[':
			if tail != nil {
				opens = append(opens, at)
			}
			at++
			continue
		case ']':
			if tail == nil || len(opens) == 0 {
				at++
				continue
			}
			open := opens[len(opens)-1]
			opens = opens[:len(opens)-1]
			at = max(tail(open, at, to), at+1)
			continue
		case '`':
		default:
			at++
			continue
		}
		opener := BacktickRunEnd(body, at, to)
		width := opener - at
		closer := runs.next(body, opener, to, width)
		if closer < 0 {
			at = opener
			continue
		}
		spans = append(spans, CodeRange{Start: at, End: closer + width})
		at = closer + width
	}
	return spans
}

func BacktickRunEnd(text string, offset, to int) int {
	for offset < to && text[offset] == '`' {
		offset++
	}
	return offset
}

type backtickRuns struct {
	last map[int]int
}

func (r *backtickRuns) next(text string, from, to, width int) int {
	if r.last != nil && r.last[width] < from {
		return -1
	}
	found := nextBacktickRun(text, from, to, width)
	if found < 0 {
		r.last = map[int]int{}
		for at := from; at < to; {
			start := strings.IndexByte(text[at:to], '`')
			if start < 0 {
				break
			}
			end := BacktickRunEnd(text, at+start, to)
			r.last[end-at-start] = at + start
			at = end
		}
	}
	return found
}

func nextBacktickRun(text string, from, to, width int) int {
	for at := from; at < to; {
		found := strings.IndexByte(text[at:to], '`')
		if found < 0 {
			return -1
		}
		start := at + found
		at = BacktickRunEnd(text, start, to)
		if at-start == width {
			return start
		}
	}
	return -1
}

const (
	commentCloser = iota
	instructionCloser
	cdataCloser
	declarationCloser
	closerKinds
)

var htmlClosers = [closerKinds]string{"-->", "?>", "]]>", ">"}

type htmlReader struct {
	body     string
	quoted   []quotedLine
	searches [closerKinds]closerSearch
}

type closerSearch struct {
	from  int
	found int
}

func newHTMLReader(body string, quoted []quotedLine) htmlReader {
	reader := htmlReader{body: body, quoted: quoted}
	for kind := range reader.searches {
		reader.searches[kind].from = -1
	}
	return reader
}

func (r *htmlReader) constructEnd(at, to int) int {
	if end := autolinkEnd(r.body, at, to); end >= 0 {
		return end
	}
	body := r.body
	if at+2 >= to {
		return -1
	}
	switch next := body[at+1]; {
	case IsASCIILetter(next):
		return r.openTagEnd(at+2, to)
	case next == '/':
		if IsASCIILetter(body[at+2]) {
			return r.closingTagEnd(at+3, to)
		}
	case next == '?':
		return r.closerEnd(instructionCloser, at+2, to)
	case next == '!':
		switch rest := body[at+2 : to]; {
		case strings.HasPrefix(rest, "--"):
			return r.closerEnd(commentCloser, at+2, to)
		case strings.HasPrefix(rest, "[CDATA["):
			return r.closerEnd(cdataCloser, at+len("<![CDATA["), to)
		case IsASCIILetter(rest[0]):
			return r.closerEnd(declarationCloser, at+3, to)
		}
	}
	return -1
}

func (r *htmlReader) openTagEnd(at, to int) int {
	body := r.body
	for at < to && (IsASCIIAlphanumeric(body[at]) || body[at] == '-') {
		at++
	}
	for {
		space := r.tagSpaceEnd(at, to)
		if space >= to {
			return -1
		}
		switch char := body[space]; {
		case char == '>':
			return space + 1
		case char == '/':
			if space+1 < to && body[space+1] == '>' {
				return space + 2
			}
			return -1
		case space == at || !IsASCIILetter(char) && char != '_' && char != ':':
			return -1
		}
		at = space + 1
		for at < to && (IsASCIIAlphanumeric(body[at]) || strings.IndexByte("_.:-", body[at]) >= 0) {
			at++
		}
		equals := r.tagSpaceEnd(at, to)
		if equals >= to || body[equals] != '=' {
			continue
		}
		value := r.tagSpaceEnd(equals+1, to)
		if value >= to {
			return -1
		}
		switch quote := body[value]; quote {
		case '"', '\'':
			closing := strings.IndexByte(body[value+1:to], quote)
			if closing < 0 {
				return -1
			}
			at = value + 1 + closing + 1
		default:
			at = value
			for at < to && strings.IndexByte(" \t\n\r\"'=<>`", body[at]) < 0 {
				at++
			}
			if at == value {
				return -1
			}
		}
	}
}

func (r *htmlReader) closingTagEnd(at, to int) int {
	body := r.body
	for at < to && (IsASCIIAlphanumeric(body[at]) || body[at] == '-') {
		at++
	}
	at = r.tagSpaceEnd(at, to)
	if at < to && body[at] == '>' {
		return at + 1
	}
	return -1
}

func (r *htmlReader) tagSpaceEnd(at, to int) int {
	for at < to {
		switch r.body[at] {
		case ' ', '\t', '\r':
			at++
		case '\n':
			at = r.lineText(at + 1)
		default:
			return at
		}
	}
	return at
}

func (r *htmlReader) closerEnd(kind, from, to int) int {
	found := r.closer(kind, from)
	if found < 0 || found+len(htmlClosers[kind]) > to {
		return -1
	}
	return found + len(htmlClosers[kind])
}

func (r *htmlReader) closer(kind, from int) int {
	search := &r.searches[kind]
	if search.from >= 0 && search.from <= from && (search.found < 0 || from <= search.found) {
		return search.found
	}
	found := -1
	for at := from; ; {
		index := strings.Index(r.body[at:], htmlClosers[kind])
		if index < 0 {
			break
		}
		if kind != declarationCloser || !r.isQuoteMarker(at+index) {
			found = at + index
			break
		}
		at += index + 1
	}
	search.from, search.found = from, found
	return found
}

func (r *htmlReader) lineText(start int) int {
	index, found := slices.BinarySearchFunc(r.quoted, start, compareLineStart)
	if found {
		return r.quoted[index].text
	}
	return start
}

func (r *htmlReader) isQuoteMarker(offset int) bool {
	index, found := slices.BinarySearchFunc(r.quoted, offset, compareLineStart)
	if !found {
		index--
	}
	return index >= 0 && offset < r.quoted[index].text
}

func compareLineStart(line quotedLine, offset int) int {
	return cmp.Compare(line.start, offset)
}

func autolinkEnd(body string, at, to int) int {
	end := at + 1
	for end < to && body[end] > ' ' && body[end] != '<' && body[end] != '>' && body[end] != 0x7f {
		end++
	}
	if end >= to || body[end] != '>' {
		return -1
	}
	if address := body[at+1 : end]; isURIAutolink(address) || isEmailAutolink(address) {
		return end + 1
	}
	return -1
}

func isURIAutolink(address string) bool {
	colon := strings.IndexByte(address, ':')
	if colon < 2 || colon > 32 || !IsASCIILetter(address[0]) {
		return false
	}
	for index := 1; index < colon; index++ {
		if char := address[index]; !IsASCIIAlphanumeric(char) && char != '+' && char != '.' && char != '-' {
			return false
		}
	}
	return true
}

func isEmailAutolink(address string) bool {
	at := strings.IndexByte(address, '@')
	if at < 1 {
		return false
	}
	for index := range at {
		if char := address[index]; !IsASCIIAlphanumeric(char) && strings.IndexByte(".!#$%&'*+/=?^_`{|}~-", char) < 0 {
			return false
		}
	}
	for label := at + 1; ; {
		end := label
		for end < len(address) && (IsASCIIAlphanumeric(address[end]) || address[end] == '-') {
			end++
		}
		if end == label || end-label > 63 || address[label] == '-' || address[end-1] == '-' {
			return false
		}
		if end == len(address) {
			return true
		}
		if address[end] != '.' {
			return false
		}
		label = end + 1
	}
}
