package pmdoc

import (
	"bytes"
	"unicode/utf8"

	"github.com/yuin/goldmark/util"
)

// codeLineReach is the length past which a held continuation becomes a bounded stand-in. Reading
// each joined continuation whole would read a run of joined lines again at each line ending.
// Tests raise it to compare the stand-ins with whole-line probes.
var codeLineReach = 256

// codeLineStandIn appends a line whose block readings are the same after any prefix. keep bytes
// of container prefix stay verbatim. The content keeps a short opening and summaries of the
// whole-line syntax, significant middle characters and ending. A NUL, refused in documents,
// stands for units copies of -|; it is expanded only in a probe, never in written markdown.
//
// As a table header, the line holds a cell before its first pipe unless it opens with one, and a
// cell after each pipe no odd run of backslashes escapes but for a pipe that ends it
// (headerCells). The stand-in keeps the opening, the count of such pipes and whether one ends the
// line: a cell follows every placeholder unless the line ends with a pipe right after it, and a
// pipe ending the line keeps its escape, which decides it once joinOnward runs the line on.
func codeLineStandIn(dst, line []byte, keep, units int) ([]byte, int) {
	if len(line) <= keep+codeLineReach {
		return append(dst, line...), units
	}
	dst = append(dst, line[:keep]...)
	content := line[keep:]
	indent := 0
	for indent < len(content) && (content[indent] == ' ' || content[indent] == '\t') {
		indent++
	}
	dst = append(dst, content[:min(indent, 4)]...)
	content = content[indent:]
	// The two directive readings trim different whitespace. Keep the first non-ASCII-space
	// rune and any JavaScript line terminator that prevents a typed opening from matching.
	spaceEnd, first, separator := 0, rune(0), false
	for spaceEnd < len(content) {
		char, width := utf8.DecodeRune(content[spaceEnd:])
		// A final CR stays the line's last byte (changes reads a CRLF both ways).
		if char == '\r' || !jsWhitespace(char) {
			break
		}
		if first == 0 {
			first = char
		}
		separator = separator || char == '\u2028' || char == '\u2029'
		spaceEnd += width
	}
	if first != 0 {
		dst = utf8.AppendRune(dst, first)
		if separator && first != '\u2028' && first != '\u2029' {
			dst = utf8.AppendRune(dst, '\u2028')
		}
		content = content[spaceEnd:]
	}
	syntax := true
	for _, char := range content {
		switch char {
		case ' ', '\t', '\r', '-', '=', '*', '_', ':', '|', 0:
		default:
			syntax = false
		}
		if !syntax {
			break
		}
	}
	if syntax {
		window := codeLineWindow(content)
		dst = append(dst, content[:window]...)
		return codeLineSyntaxTail(dst, content[window:], units)
	}

	// Canonicalize openings whose deciding character can be arbitrarily far from the start.
	// Facts consumed here also belong to the middle summary when this line becomes a header.
	var consumed []byte
	switch {
	case len(content) >= 3 && (content[0] == '`' || content[0] == '~'):
		run := 1
		for run < len(content) && content[run] == content[0] {
			run++
		}
		if run >= 3 {
			dst = append(dst, content[:3]...)
			content = content[run:]
		}
	case content[0] == '#':
		run := 1
		for run < len(content) && content[run] == '#' {
			run++
		}
		dst = append(dst, content[:min(run, 7)]...)
		content = content[run:]
	case bytes.HasPrefix(content, []byte("[^")):
		closure := util.FindClosure(content[2:], '[', ']', false, false) //nolint:staticcheck
		if closure >= 0 {
			label := content[2 : 2+closure]
			dst = append(dst, '[', '^')
			if util.IsBlank(label) {
				dst = append(dst, ' ')
			} else {
				dst = append(dst, 'a')
			}
			dst = append(dst, ']')
			consumed = label
			content = content[3+closure:]
		} else {
			dst = append(dst, '[', '^', '(')
			content = content[2:]
		}
	case bytes.HasPrefix(content, []byte(":::")):
		run := 3
		for run < len(content) && directiveNameByte(content[run]) {
			run++
		}
		if run > 3 {
			dst = append(dst, ":::x"...)
			content = content[run:]
		}
	}
	end := len(content)
	cr := end > 0 && content[end-1] == '\r'
	if cr {
		end--
	}
	suffix := byte(0)
	trimmed := bytes.TrimRight(content[:end], " \t\r")
	if len(trimmed) > 0 && trimmed[len(trimmed)-1] == '|' {
		suffix = '|'
		end = len(trimmed) - 1
	} else if end > 0 && content[end-1] == '}' {
		suffix = '}'
		end--
	}
	window := codeLineWindow(content[:end])
	dst = append(dst, content[:window]...)
	middle := content[window:end]
	dst = append(dst, 'x')
	// An earlier fragment can supply [^, making this middle part of its label. FindClosure
	// stops at the first unescaped bracket; a closing bracket opens a definition only with
	// a colon immediately after it. Keep that decision even when it falls past the window.
	for at := 0; at < len(middle); at++ {
		char := middle[at]
		if char == '\\' && at+1 < len(middle) && util.IsPunct(middle[at+1]) {
			at++
			continue
		}
		if char == '[' || char == ']' {
			dst = append(dst, char)
			if char == ']' && at+1 < len(middle) && middle[at+1] == ':' {
				dst = append(dst, ':')
			}
			break
		}
	}
	for _, char := range []byte{'`', '{'} {
		if bytes.IndexByte(consumed, char) >= 0 || bytes.IndexByte(middle, char) >= 0 {
			dst = append(dst, char)
		}
	}
	if bytes.ContainsAny(consumed, "\u2028\u2029") || bytes.ContainsAny(middle, "\u2028\u2029") {
		dst = utf8.AppendRune(dst, '\u2028')
	}
	units += codeLinePipes(consumed) + codeLinePipes(middle)
	if units > 0 {
		dst = append(dst, 0)
		// A held stand-in's placeholder ends this line where nothing but spaces follows it, and
		// its last pipe ends the line, as the line's own does.
		if len(trimmed) == 0 || trimmed[len(trimmed)-1] != 0 {
			dst = append(dst, '-')
		}
	}
	if suffix == '|' && escapedByBackslashes(trimmed, len(trimmed)-1) {
		dst = append(dst, '\\')
	}
	if suffix != 0 {
		dst = append(dst, suffix)
	}
	if cr {
		dst = append(dst, '\r')
	}
	return dst, units
}

// codeLineWindow keeps at most 64 bytes, ending at a rune boundary and before any placeholder.
func codeLineWindow(line []byte) int {
	end := min(len(line), 64)
	if at := bytes.IndexByte(line[:end], 0); at >= 0 {
		end = at
	}
	for end > 0 && end < len(line) && !utf8.RuneStart(line[end]) {
		end--
	}
	// Keep an escape with its punctuation, and a footnote's closing bracket with its colon.
	if end > 0 && end < len(line) && (line[end-1] == '\\' || line[end-1] == ']' && line[end] == ':') {
		end--
		for end > 0 && line[end-1] == '\\' {
			end--
		}
	}
	return end
}

// codeLineTokens compresses runs while retaining their order and the first three marks of
// each. More than five runs cannot be a table column's optional space, colon, dash, colon, space.
func codeLineTokens(line []byte) (out [15]byte, size, tokens int, only byte) {
	for at := 0; at < len(line); {
		char := line[at]
		space := char == ' ' || char == '\t'
		end := at + 1
		for end < len(line) && (line[end] == char || space && (line[end] == ' ' || line[end] == '\t')) {
			end++
		}
		tokens++
		count := min(end-at, 3)
		if space {
			char, count = ' ', 1
		} else if only == 0 {
			only = char
		} else if only != char {
			only = 255
		}
		if tokens <= 5 {
			for range count {
				out[size] = char
				size++
			}
		}
		at = end
	}
	return
}

// codeLineSyntaxTail retains thematic/setext endings and table-column validity after any
// prefix. Invalid delimiter rows still retain their pipe count for use as a later header.
func codeLineSyntaxTail(dst, tail []byte, units int) ([]byte, int) {
	cr := len(tail) > 0 && tail[len(tail)-1] == '\r'
	if cr {
		tail = tail[:len(tail)-1]
	}
	first, last := -1, -1
	pipes := 0
	invalid := false
	for at, char := range tail {
		switch char {
		case '|', 0:
			if first < 0 {
				first = at
			}
			last = at
			if char == '|' {
				pipes++
			} else {
				pipes += units
			}
		case '=', '*', '_':
			invalid = true
		}
	}
	if first < 0 {
		compressed, size, tokens, only := codeLineTokens(tail)
		switch {
		case tokens <= 5:
			dst = append(dst, compressed[:size]...)
		case only != 255 && only != 0:
			dst = append(dst, only, ' ', only, ' ', only)
		default:
			dst = append(dst, '=', '-')
		}
		units = 0
	} else {
		// A placeholder expands to -|, so its first dash belongs to the first piece.
		left := tail[:first]
		leftTokens, leftSize, leftRuns, _ := codeLineTokens(left)
		if tail[first] == 0 && leftRuns <= 5 {
			var firstPiece [16]byte
			copy(firstPiece[:], leftTokens[:leftSize])
			firstPiece[leftSize] = '-'
			leftTokens, leftSize, leftRuns, _ = codeLineTokens(firstPiece[:leftSize+1])
		}
		rightTokens, rightSize, rightRuns, _ := codeLineTokens(tail[last+1:])
		invalid = invalid || leftRuns > 5 || rightRuns > 5
		for start := first + 1; start <= last; {
			end := start
			for end < last && tail[end] != '|' && tail[end] != 0 {
				end++
			}
			// A placeholder starts with a dash and ends with a pipe. Its additional
			// units are valid middle columns without any scan or materialization.
			var column [16]byte
			compressed, size, runs, _ := codeLineTokens(tail[start:end])
			copy(column[:], compressed[:size])
			if tail[end] == 0 {
				column[size] = '-'
				size++
			}
			col := bytes.Trim(column[:size], " \t\r")
			col = bytes.TrimPrefix(col, []byte{':'})
			col = bytes.TrimSuffix(col, []byte{':'})
			if runs > 5 || len(col) == 0 || bytes.Count(col, []byte{'-'}) != len(col) {
				invalid = true
			}
			start = end + 1
		}
		if invalid {
			// `=` makes the line no delimiter row. As a header it keeps its pipes, and a cell after
			// the last of them where the line has one.
			dst = append(dst, '=', '|')
			units = pipes - 1
			if units > 0 {
				dst = append(dst, 0)
			}
			if !util.IsBlank(tail[last+1:]) {
				dst = append(dst, '=')
			}
		} else {
			dst = append(dst, leftTokens[:leftSize]...)
			dst = append(dst, '|')
			units = pipes - 1
			if units > 0 {
				dst = append(dst, 0)
			}
			dst = append(dst, rightTokens[:rightSize]...)
		}
	}
	if cr {
		dst = append(dst, '\r')
	}
	return dst, units
}

// codeLinePipes counts the pipes outside a placeholder that a table header ends a cell at: each
// `|` that no odd run of backslashes escapes (headerCells).
func codeLinePipes(line []byte) int {
	count := 0
	for at, char := range line {
		if char == '|' && !escapedByBackslashes(line, at) {
			count++
		}
	}
	return count
}

// materialize replaces counted placeholders for one probe. Removing equal counts from both
// sides, then capping a surplus at three, preserves equal and unequal table widths without
// expanding a joined continuation's accumulated columns at every line ending.
func (p *codeLineProbe) materialize(above []byte, aboveUnits int, line []byte, lineUnits int) ([]byte, []byte) {
	if aboveUnits == 0 && lineUnits == 0 {
		return above, line
	}
	aboveAt, lineAt := bytes.IndexByte(above, 0), bytes.IndexByte(line, 0)
	common := max(0, min(aboveUnits, lineUnits)-2)
	aboveUnits -= common
	lineUnits -= common
	abovePipes, linePipes := codeLinePipes(above)+aboveUnits, codeLinePipes(line)+lineUnits
	if abovePipes > linePipes+3 {
		aboveUnits -= min(aboveUnits, abovePipes-linePipes-3)
	} else if linePipes > abovePipes+3 {
		lineUnits -= min(lineUnits, linePipes-abovePipes-3)
	}
	if aboveAt >= 0 {
		p.probeAbove = codeLineMaterialized(p.probeAbove[:0], above, aboveAt, aboveUnits)
		above = p.probeAbove
	}
	if lineAt >= 0 {
		p.probeLine = codeLineMaterialized(p.probeLine[:0], line, lineAt, lineUnits)
		line = p.probeLine
	}
	return above, line
}

// materializeUnder is line, which holds units copies of -| at its placeholder, expanded for a
// probe that reads it under header, a line as written, which holds none: as materialize expands
// it under the line above it, its surplus of pipes over header's capped at three. It writes into a
// buffer of its own, so the lines materialize gave a caller stay as they are.
func (p *codeLineProbe) materializeUnder(header, line []byte, units int) []byte {
	at := bytes.IndexByte(line, 0)
	if units == 0 || at < 0 {
		return line
	}
	if pipes, most := codeLinePipes(line)+units, codeLinePipes(header)+3; pipes > most {
		units -= min(units, pipes-most)
	}
	p.probeUnder = codeLineMaterialized(p.probeUnder[:0], line, at, units)
	return p.probeUnder
}

func codeLineMaterialized(dst, line []byte, at, units int) []byte {
	dst = append(dst, line[:at]...)
	for range units {
		dst = append(dst, '-', '|')
	}
	return append(dst, line[at+1:]...)
}
