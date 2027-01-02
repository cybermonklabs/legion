package textparts

import (
	"html"
	"slices"
	"strings"
)

func (f *finder) reachingPast(holes []hole) string {
	if holes[0].from == 0 && holes[0].to == len(f.blocks) && (len(f.blocks) != 1 || blank(f.text)) {
		return wholeChanged
	}
	if f.linkDefined() {
		return wholeLink
	}
	for _, h := range holes {
		if h.from > 0 {
			if reason := readLines(f.piece(h.from - 1)).reason(); reason != "" {
				return reason
			}
		}
		read := readLines(f.text[h.start:h.end])
		if reason := read.reason(); reason != "" {
			return reason
		}
		var labels []string
		if old := f.stored[f.start(h.from):f.start(h.to)]; strings.Contains(old, "]:") {
			before := readLines(old)
			if before.whole != "" {
				return before.whole
			}
			labels = before.labels
		}
		if !slices.Equal(labels, read.labels) {
			return wholeFootnote
		}
	}
	if f.repeatsID(holes) {
		return wholeRepeatedID
	}
	return ""
}

func opensWithRule(text string) bool {
	text = strings.TrimLeft(text, " \t\n")
	marks := strings.NewReplacer(" ", "", "\t", "", "\n", "").Replace(firstLine(text))
	return len(marks) >= 3 && run(marks) == len(marks) && strings.IndexByte("-*_", marks[0]) >= 0
}

func (f *finder) linkDefined() bool {
	last := strings.LastIndex(f.stored, "]:")
	for line := 0; line < last; line += len(firstLine(f.stored[line:])) {
		if _, _, rest := withoutMarkers(f.stored[line:]); definesLink(rest) && !f.inCode(line) {
			return true
		}
	}
	return false
}

func (f *finder) inCode(at int) bool {
	index, _ := slices.BinarySearchFunc(f.blocks, at, func(block Block, at int) int { return block.End - at })
	return index < len(f.blocks) && f.blocks[index].Kind == "code_block" && f.blocks[index].Start <= at
}

type fence struct {
	column, size int
	char         byte
}

func (f fence) closes(column int) bool {
	return column == f.column || f.column == 0 && column < 4
}

const deepestOpen = 1000

type reading struct {
	open   []fence
	fence  fence
	labels []string
	whole  string
}

func readLines(text string) reading {
	var r reading
	for text != "" && r.whole == "" {
		r.read(text)
		text = text[len(firstLine(text)):]
	}
	return r
}

func (r reading) reason() string {
	if r.whole == "" && (len(r.open) > 0 || r.fence.size > 0) {
		return wholeOpen
	}
	return r.whole
}

func (r *reading) read(text string) {
	column, rest := indentation(text, 0)
	line := strings.TrimRight(firstLine(rest), " \t\n")
	if line == "" {
		return
	}
	if r.closesTyped(column, line) {
		return
	}
	if last := len(r.open) - 1; last >= 0 && column < r.open[last].column || last >= deepestOpen {
		r.whole = wholeUnsureClosing
		return
	}
	if r.fence.size > 0 {
		r.readCode(column, line)
		return
	}
	column, nested, rest := withoutMarkers(text)
	line = strings.TrimRight(firstLine(rest), " \t\n")
	if label, content, ok := footnoteDefinition(line); ok {
		if nested || column > 3 || opensFence(content) {
			r.whole = wholeNestedNote
			return
		}
		r.labels = append(r.labels, label)
		return
	}
	switch {
	case definesLink(rest):
		r.whole = wholeLink
	case opensFence(line) && line[0] == ':':
		r.open = append(r.open, fence{column: column, size: run(line), char: ':'})
	case opensFence(line):
		r.fence = fence{column: column, size: run(line), char: line[0]}
	}
}

func (r *reading) closesTyped(column int, line string) bool {
	if line[0] != ':' || run(line) != len(line) {
		return false
	}
	for index, typed := range r.open {
		if len(line) >= typed.size && typed.closes(column) {
			r.open, r.fence = r.open[:index], fence{}
			return true
		}
	}
	return false
}

func (r *reading) readCode(column int, line string) {
	closing := line[0] == r.fence.char && run(line) == len(line) && len(line) >= r.fence.size
	switch {
	case closing && r.fence.closes(column):
		r.fence = fence{}
	case closing && r.fence.column > 0, column < r.fence.column:
		r.whole = wholeUnsureClosing
	}
}

func opensFence(line string) bool {
	if line == "" || run(line) < 3 {
		return false
	}
	rest := line[run(line):]
	switch line[0] {
	case '`':
		return strings.IndexByte(rest, '`') < 0
	case '~':
		return true
	}
	return line[0] == ':' && rest != ""
}

func run(line string) int {
	size := 1
	for size < len(line) && line[size] == line[0] {
		size++
	}
	return size
}

func footnoteDefinition(line string) (label, content string, ok bool) {
	if !strings.HasPrefix(line, "[^") {
		return "", "", false
	}
	closer := closingBracket(line[1:], false)
	if closer < 0 || !strings.HasPrefix(line[1+closer:], "]:") {
		return "", "", false
	}
	return line[2 : 1+closer], strings.TrimLeft(line[closer+3:], " \t"), true
}

func definesLink(text string) bool {
	if !strings.HasPrefix(text, "[") || strings.HasPrefix(text, "[^") {
		return false
	}
	closer := closingBracket(text[1:], true)
	return closer >= 0 && strings.HasPrefix(text[1+closer:], "]:")
}

func closingBracket(text string, link bool) int {
	for index := 0; index < len(text); index++ {
		switch text[index] {
		case '\\':
			index++
		case '[':
			if link {
				return -1
			}
		case '\n':
			if blank(firstLine(text[index+1:])) {
				return -1
			}
		case ']':
			return index
		}
	}
	return -1
}

func withoutMarkers(text string) (column int, nested bool, rest string) {
	column, rest = indentation(text, 0)
	for {
		marker := itemMarker(rest)
		if strings.HasPrefix(rest, ">") {
			marker = 1
		}
		if marker == 0 {
			return column, nested, rest
		}
		nested = true
		column, rest = indentation(rest[marker:], column+marker)
	}
}

func indentation(text string, column int) (int, string) {
	for index := range len(text) {
		switch text[index] {
		case ' ':
			column++
		case '\t':
			column += 4 - column%4
		default:
			return column, text[index:]
		}
	}
	return column, ""
}

func indented(text string) bool {
	return text != "" && (text[0] == ' ' || text[0] == '\t')
}

func itemMarker(text string) int {
	digits := 0
	for digits < len(text) && digits < 9 && text[digits] >= '0' && text[digits] <= '9' {
		digits++
	}
	rest := text[digits:]
	if rest == "" || digits == 0 && strings.IndexByte("-+*", rest[0]) < 0 || digits > 0 && rest[0] != '.' && rest[0] != ')' {
		return 0
	}
	if len(rest) > 1 && rest[1] != ' ' && rest[1] != '\t' && rest[1] != '\n' {
		return 0
	}
	return digits + 1
}

func endsInList(part string) bool {
	part = strings.TrimRight(part, " \t\n")
	for last := true; part != ""; last = false {
		start := strings.LastIndexByte(part, '\n') + 1
		line, before := part[start:], part[:start]
		if itemMarker(strings.TrimLeft(line, " \t")) > 0 || last && indented(line) {
			return true
		}
		if !blank(line) && !indented(line) && (before == "" || blank(before[strings.LastIndexByte(before[:start-1], '\n')+1:])) {
			return false
		}
		part = strings.TrimSuffix(before, "\n")
	}
	return false
}

func firstLine(text string) string {
	if end := strings.IndexByte(text, '\n'); end >= 0 {
		return text[:end+1]
	}
	return text
}

func lastLine(text string) string {
	text = strings.TrimRight(text, " \t\n")
	return text[strings.LastIndexByte(text, '\n')+1:]
}

func blank(text string) bool {
	return strings.Trim(text, " \t\n") == ""
}

func untilEmptyLine(text string) string {
	end := 0
	for end < len(text) {
		line := firstLine(text[end:])
		if blank(line) {
			break
		}
		end += len(line)
	}
	return text[:end]
}

func (f *finder) repeatsID(holes []hole) bool {
	was, is := map[string]bool{}, map[string]bool{}
	repeated := false
	add := func(ids map[string]bool) func(id string) bool {
		return func(id string) bool {
			repeated = repeated || ids[id]
			ids[id] = true
			return !repeated
		}
	}
	for _, h := range holes {
		blockIDs(f.stored[f.start(h.from):f.start(h.to)], add(was))
		blockIDs(f.text[h.start:h.end], add(is))
	}
	kept := func(from, to int) {
		if !repeated && len(was)+len(is) > 0 {
			blockIDs(f.stored[from:to], func(id string) bool {
				repeated = was[id] || is[id]
				return !repeated
			})
		}
	}
	at := 0
	for _, h := range holes {
		kept(at, f.start(h.from))
		at = f.start(h.to)
	}
	kept(at, len(f.stored))
	return repeated
}

func blockIDs(text string, visit func(id string) bool) {
	for {
		found := strings.Index(text, ":::")
		if found < 0 {
			return
		}
		line := firstLine(text[found:])
		text = text[found+len(line):]
		line = strings.TrimRight(line[run(line):], " \t\n")
		opener := strings.IndexByte(line, '{')
		if opener < 1 || strings.ContainsAny(line[:opener], " \t|") || line[len(line)-1] != '}' {
			continue
		}
		for index := opener + 1; index < len(line); index++ {
			if index > opener+1 && line[index-1] != ' ' && line[index-1] != '\t' {
				continue
			}
			id := ""
			if rest, ok := strings.CutPrefix(line[index:], "#"); ok {
				id = rest[:strings.IndexAny(rest, "\t\r \"#&'.<=>`}")]
			} else if rest, ok := strings.CutPrefix(line[index:], `id="`); ok {
				id, _, _ = strings.Cut(rest, `"`)
				id = html.UnescapeString(id)
			}
			if id != "" && !visit(id) {
				return
			}
		}
	}
}
