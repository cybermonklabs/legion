package textparts

import (
	"slices"
	"strings"

	dispatchtext "github.com/sjawhar/envoy/internal/dispatch/text"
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
	line := firstLine(trimStart(text))
	marks := strings.NewReplacer(" ", "", "\t", "", "\n", "").Replace(line)
	return len(marks) >= 3 && strings.IndexByte("-*_", marks[0]) >= 0 && strings.Trim(marks, marks[:1]) == ""
}

func (f *finder) linkDefined() bool {
	last := strings.LastIndex(f.stored, "]:")
	for line := 0; line < last; line += len(firstLine(f.stored[line:])) {
		if definesLink(withoutMarkers(f.stored[line:]).text) && !f.inCode(line) {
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
	open      []fence
	fence     fence
	underText bool
	labels    []string
	whole     string
}

func readLines(text string) reading {
	var r reading
	for text != "" && r.whole == "" {
		r.read(text)
		line := firstLine(text)
		r.underText = !blank(line)
		text = text[len(line):]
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
	line := trimEnd(firstLine(rest))
	if line == "" || r.closesTyped(column, line) {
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
	in := withoutMarkers(text)
	if definesLink(in.text) {
		r.whole = wholeLink
		return
	}
	if label, content, ok := definition(in.text); ok {
		r.readFootnote(in, label, content)
		return
	}
	opened, ok := opensFence(in.text)
	opened.column = in.column
	switch {
	case !ok:
	case in.quoted, in.counted && r.underText:
		r.whole = wholeUnsureClosing
	case opened.char == ':':
		r.open = append(r.open, opened)
	default:
		r.fence = opened
	}
}

func (r *reading) readFootnote(in place, label, content string) {
	content = withoutMarkers(content).text
	_, _, defines := definition(content)
	if _, opens := opensFence(content); in.nested || in.column > 3 || defines || opens {
		r.whole = wholeNestedNote
		return
	}
	r.labels = append(r.labels, label)
}

func (r *reading) closesTyped(column int, line string) bool {
	colons := dispatchtext.ClosingColons(line)
	if colons == 0 {
		return false
	}
	for index, typed := range r.open {
		if colons < typed.size {
			continue
		}
		if typed.closes(column) {
			r.open, r.fence = r.open[:index], fence{}
			return true
		}
		if typed.column > 0 {
			r.whole = wholeUnsureClosing
			return true
		}
	}
	return false
}

func (r *reading) readCode(column int, line string) {
	closing := dispatchtext.ClosesFence(line, r.fence.char, r.fence.size)
	switch {
	case closing && r.fence.closes(column):
		r.fence = fence{}
	case closing && r.fence.column > 0, column < r.fence.column:
		r.whole = wholeUnsureClosing
	}
}

func opensFence(text string) (fence, bool) {
	line := trimEnd(firstLine(text))
	if colons := dispatchtext.ColonRun(line); colons >= 3 && colons < len(line) {
		return fence{size: colons, char: ':'}, true
	}
	char, size, ok := dispatchtext.OpensFence(line)
	return fence{size: size, char: char}, ok
}

func definesLink(text string) bool {
	label, content, ok := definition(text)
	if ok && namesFootnote(label) {
		label, _, ok = definition(withoutMarkers(content).text)
	}
	return ok && !namesFootnote(label)
}

func namesFootnote(label string) bool {
	name, marked := strings.CutPrefix(label, "^")
	return marked && !blank(name) && !strings.Contains(name, "\n")
}

func definition(text string) (label, content string, ok bool) {
	if !strings.HasPrefix(text, "[") {
		return "", "", false
	}
	closer := closingBracket(text)
	if closer < 0 || !strings.HasPrefix(text[closer:], "]:") {
		return "", "", false
	}
	return text[1:closer], text[closer+2:], true
}

func closingBracket(text string) int {
	for index := 1; index < len(text); index++ {
		switch text[index] {
		case '\\':
			index++
		case '[':
			return -1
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

type place struct {
	column                  int
	nested, quoted, counted bool
	text                    string
}

func withoutMarkers(text string) place {
	var in place
	in.column, in.text = indentation(text, 0)
	for {
		marker := itemMarker(in.text)
		if strings.HasPrefix(in.text, ">") {
			marker, in.quoted = 1, true
		}
		if marker == 0 {
			return in
		}
		in.nested = true
		in.counted = in.counted || marker > 1 && in.text[:marker-1] != "1"
		in.column, in.text = indentation(in.text[marker:], in.column+marker)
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
	part = trimEnd(part)
	for last := true; part != ""; last = false {
		line := lastLine(part)
		before := strings.TrimSuffix(part[:len(part)-len(line)], "\n")
		if itemMarker(strings.TrimLeft(line, " \t")) > 0 || last && indented(line) {
			return true
		}
		if !blank(line) && !indented(line) && blank(lastLine(before)) {
			return false
		}
		part = before
	}
	return false
}

const space = " \t\n"

func trimStart(text string) string {
	rest := strings.TrimLeft(text, space)
	countRead(len(text) - len(rest))
	return rest
}

func trimEnd(text string) string {
	rest := strings.TrimRight(text, space)
	countRead(len(text) - len(rest))
	return rest
}

func blank(text string) bool {
	return trimStart(text) == ""
}

func firstLine(text string) string {
	if end := strings.IndexByte(text, '\n'); end >= 0 {
		text = text[:end+1]
	}
	countRead(len(text))
	return text
}

func lastLine(text string) string {
	line := text[strings.LastIndexByte(text, '\n')+1:]
	countRead(len(line))
	return line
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
		_, attrs, _ := dispatchtext.ParseDirectiveOpen(strings.TrimSuffix(line, "\n"), nil)
		if id, ok := attrs[dispatchtext.BlockIDAttr].(string); ok && !visit(id) {
			return
		}
	}
}
