package pmdoc

import "strings"

// A code span's text is written as it is, but for a line ending before a line that one of the
// browser editor's writer's `atBreak` patterns matches. Markdown reads each line ending in a code
// span as a space, so that writer writes such a line ending as a space, and a CRLF as one space
// (mdast-util-to-markdown's inlineCode, as the root patch of mdast-util-to-markdown@2.1.2 has it).
// This writer does the same in the tree asWritten gives (writtenLineBreaks), so both join the same
// line endings of the span, and it reads back in its paragraph and its containers with a space in
// its text at each such line ending.
//
// A line is one that writer joins to the line before when one of the `atBreak` patterns of its
// unsafe list matches it, after any spaces and tabs it opens with: those of
// mdast-util-to-markdown 2.1.2 (lib/unsafe.js), and those of the extensions the editor writes with
// (frontmatter, GFM's table and task list item, and directives). Each line ending is decided from
// the last back, against the text after it as written: so a line is joined though the match of the
// line above it read the line ending between them as the character after its marker (`-`, a line
// feed, `- c`), and a line whose own line ending is written as a space can come to match (`|`, a
// line feed, `| c`).
//
// The span's closing fence counts as text of a later line: where only spaces and tabs stand between
// the last line ending and the end of the text, the line after that line ending holds the fence
// behind them (and behind the padding space, where the text is padded), and the backtick pattern
// matches it. A fence of three backticks or more there would open a fenced code block, which ends
// the paragraph with the span unclosed, so that line ending is written as a space, a CRLF as one
// space, at the top level and in every container alike.
//
// Text holding a blank line - two line endings with only spaces and tabs between - is written as
// it is, as this writer always wrote it, and the browser editor's writer writes it as it did before
// that patch, so the two may write it otherwise.

// codeSpanJoinsALine reports whether value, a code span's text, has a line ending the writer
// writes as a space (codeSpanAsWritten): it holds no blank line, and a line after one of its line
// endings opens with what joinsCodeLine matches, or is its last line and holds only spaces and
// tabs, which the closing fence follows. A line ending written as a space only ever makes more of
// the text after it match (each after-set holding a line ending holds a space too), so a text none
// of whose lines matches as it stands is written as it is.
func codeSpanJoinsALine(value string) bool {
	first := strings.IndexAny(value, "\r\n")
	if first < 0 {
		return false
	}
	padded := inlineCodePadding(value)
	joins := false
	for at := first; at < len(value); at++ {
		if value[at] != '\n' && value[at] != '\r' || value[at] == '\r' && at+1 < len(value) && value[at+1] == '\n' {
			continue
		}
		line := value[at+1:]
		blank := len(line) - len(strings.TrimLeft(line, " \t"))
		if blank < len(line) && (line[blank] == '\n' || line[blank] == '\r') {
			return false
		}
		if !joins {
			joins = joinsCodeLine(line, blank, leadingDigits(line[blank:]), padded)
		}
	}
	return joins
}

// codeSpanAsWritten is value, a code span's text that joins a line (codeSpanJoinsALine), as the
// writer writes it: each line ending, decided from the last back, is a space where the text after
// it as written joins (joinsCodeLine), and a CRLF is one space. written holds that text from its
// end back to start, and blank and digits are the lengths of the spaces and tabs it opens with and
// of the run of digits after them, kept as it grows, so a line ending is decided in constant time.
func codeSpanAsWritten(value string) string {
	padded := inlineCodePadding(value)
	written := make([]byte, len(value))
	start, blank, digits := len(written), 0, 0
	for at := len(value) - 1; at >= 0; at-- {
		char := value[at]
		if (char == '\n' || char == '\r') && joinsCodeLine(written[start:], blank, digits, padded) {
			if char == '\n' && at > 0 && value[at-1] == '\r' {
				at--
			}
			char = ' '
		}
		start--
		written[start] = char
		switch {
		case char == ' ' || char == '\t':
			blank++
		case !isASCIIDigit(char):
			blank, digits = 0, 0
		case blank == 0:
			digits++
		default:
			blank, digits = 0, 1
		}
	}
	return string(written[start:])
}

// joinsCodeLine reports whether line, the text of a code span after one of its line endings to the
// text's end, opens with what one of the browser editor's writer's `atBreak` patterns matches
// (codeSpanJoinsALine), the union of them all:
//
//   - nothing but spaces and tabs, which the span's closing fence follows, a run of backticks;
//   - `#`, `=`, `>`, `[`, `_`, a backtick or `~`;
//   - `*` before a space, tab, line ending or `*`;
//   - `+` before a space, tab or line ending;
//   - `-` before a space, tab, line ending, `-`, `:` or `|`;
//   - `:` before `-` or `:`;
//   - `|` before a tab, space, `:` or `-`;
//   - `<` before `!`, `/`, `?` or an ASCII letter;
//   - digits and `)`;
//   - digits and `.` before a space, tab, line ending or the text's end.
//
// blank is the length of the spaces and tabs line opens with, and digits that of the run of
// digits after them. padded is whether a space is written after the span's text
// (inlineCodePadding), which that writer reads as the character after a marker that ends it.
func joinsCodeLine[T string | []byte](line T, blank, digits int, padded bool) bool {
	at := blank
	if at == len(line) {
		return true
	}
	switch line[at] {
	case '#', '=', '>', '[', '_', '`', '~':
		return true
	case '*':
		return codeMarkerBefore(line, at, " \t\r\n*", padded)
	case '+':
		return codeMarkerBefore(line, at, " \t\r\n", padded)
	case '-':
		return codeMarkerBefore(line, at, " \t\r\n-:|", padded)
	case ':':
		return codeMarkerBefore(line, at, "-:", padded)
	case '|':
		return codeMarkerBefore(line, at, "\t :-", padded)
	case '<':
		return at+1 < len(line) && (line[at+1] == '!' || line[at+1] == '/' || line[at+1] == '?' || isASCIILetter(line[at+1]))
	}
	at += digits
	if digits == 0 || at == len(line) {
		return false
	}
	switch line[at] {
	case ')':
		return true
	case '.':
		return at+1 == len(line) || strings.IndexByte(" \t\r\n", line[at+1]) >= 0
	}
	return false
}

// codeMarkerBefore reports whether the marker at at in line is followed by one of after, or ends
// the text where padded writes a space after it and after holds one.
func codeMarkerBefore[T string | []byte](line T, at int, after string, padded bool) bool {
	if at+1 == len(line) {
		return padded && strings.IndexByte(after, ' ') >= 0
	}
	return strings.IndexByte(after, line[at+1]) >= 0
}

func leadingDigits(text string) int {
	count := 0
	for count < len(text) && isASCIIDigit(text[count]) {
		count++
	}
	return count
}

func isASCIIDigit(char byte) bool { return '0' <= char && char <= '9' }
