package text

import (
	"slices"
	"strings"
)

type blockTrace struct {
	drop    func(info, body string) bool
	lines   []tracedLine
	opened  []openedContainer
	parents []int
	loose   map[int]int
	cuts    []indentCut
	fenceAt int
	info    string
	body    strings.Builder
	dropped bool
}

type tracedLine struct {
	start, next  int
	marks        int
	words, width int
	opened       int
	inner        int
	interrupts   bool
	first        bool
	prose        bool
	blank        bool
	indented     bool
	opensFence   bool
	dropped      bool
}

type openedContainer struct {
	id, list     int
	end, content int
	offset       int
	slack        int
	indents      bool
}

type indentCut struct {
	line, id, at, columns int
}

func (t *blockTrace) add(line tracedLine) {
	line.opened = len(t.opened)
	t.lines = append(t.lines, line)
}

func (t *blockTrace) begin(line tracedLine) {
	if t != nil {
		t.add(line)
	}
}

func (t *blockTrace) open(reader *blockReader, end, content, slack int) {
	if t == nil {
		return
	}
	depth := len(reader.stack) - 1
	opened, parent := reader.stack[depth], 0
	if depth > 0 {
		parent = reader.stack[depth-1].id
	}
	t.parents = append(t.parents, parent)
	t.opened = append(t.opened, openedContainer{
		id: opened.id, list: opened.list, end: end, content: content, offset: opened.offset, slack: slack,
		indents: !opened.quote && opened.colons == 0,
	})
}

func (t *blockTrace) finish(prose bool, reader *blockReader, leaf leafKind) {
	if t == nil {
		return
	}
	line := &t.lines[len(t.lines)-1]
	line.prose, line.blank = prose && line.opened == len(t.opened), reader.row != textRow
	line.inner, line.indented = reader.innermost(), leaf == indentedLeaf
}

func (t *blockTrace) keep(start, marks, next int, reader *blockReader, leaf leafKind) {
	if t != nil {
		t.add(tracedLine{
			start: start, marks: marks, next: next,
			blank: reader.row != textRow, inner: reader.innermost(), indented: leaf == indentedLeaf,
		})
	}
}

func (t *blockTrace) fence(info string) {
	if t == nil {
		return
	}
	t.fenceAt, t.info = len(t.lines)-1, info
	t.lines[t.fenceAt].opensFence = true
	t.body.Reset()
}

func (t *blockTrace) fenced(start, marks, next int, content string, closes bool) {
	if t == nil {
		return
	}
	t.add(tracedLine{start: start, marks: marks, next: next, inner: t.lines[t.fenceAt].inner})
	if closes {
		t.endFence()
		return
	}
	t.body.WriteString(content)
}

func (t *blockTrace) endFence() {
	if t == nil || !t.drop(t.info, t.body.String()) {
		return
	}
	t.dropped = true
	for index := t.fenceAt; index < len(t.lines); index++ {
		t.lines[index].dropped = true
	}
	for _, container := range t.openedOn(t.fenceAt) {
		if container.slack > 0 {
			if t.loose == nil {
				t.loose = make(map[int]int, 1)
			}
			t.loose[container.id] = container.slack
		}
	}
}

func (t *blockTrace) indented(id, at int) {
	if t == nil {
		return
	}
	if columns := t.loose[id]; columns > 0 {
		t.cuts = append(t.cuts, indentCut{line: len(t.lines), id: id, at: at, columns: columns})
	}
}

func (t *blockTrace) openedOn(line int) []openedContainer {
	end := len(t.opened)
	if line+1 < len(t.lines) {
		end = t.lines[line+1].opened
	}
	return t.opened[t.lines[line].opened:end]
}

func (t *blockTrace) remaining() []bool {
	remains := make([]bool, len(t.parents))
	for _, line := range t.lines {
		if !line.dropped && !line.blank {
			remains[line.inner] = true
		}
	}
	for id := len(remains) - 1; id > 0; id-- {
		if remains[id] {
			remains[t.parents[id]] = true
		}
	}
	return remains
}

// DropFences takes out of markdown each fenced code block that drop says to, given what its opening line says and its lines without
// the markers of the containers that hold it. What is left keeps its place: a list item or a quote that held nothing else goes with
// the block, and one that opens with the block and goes on keeps its marker, with what it holds next beside it, or on the line below
// where it would read otherwise beside it. All of it is decided by one reading of markdown as it came, since a line can stand under
// other markers once the lines around it are gone. Where only the lines taken out ended a list item that the next line is indented
// into, an empty comment ends it. A text that opens with `---` has no front matter here, as an answer has none.
func DropFences(markdown string, drop func(info, body string) bool) string {
	unmarked, mark := WithoutLeadingMark(markdown)
	trace := blockTrace{drop: drop, parents: []int{0}}
	readBlocks(unmarked, 0, false, &trace)
	if !trace.dropped {
		return markdown
	}
	return markdown[:mark] + trace.rest(unmarked)
}

type fenceRest struct {
	*blockTrace
	text                    string
	out                     strings.Builder
	remains, listed, shifts []bool
	cut, last               int
	follows, apart, parted  bool
	gap, afterIndented      bool
	separator               string
	head, gone              int
	headed                  openedContainer
	emptyItem               bool
}

func (t *blockTrace) rest(text string) string {
	rest := fenceRest{
		blockTrace: t, text: text, head: -1, gone: -1,
		remains: t.remaining(), listed: make([]bool, len(t.parents)), shifts: make([]bool, len(t.parents)),
	}
	rest.out.Grow(len(text))
	for index, line := range t.lines {
		atHead := rest.head >= 0 || rest.emptyItem
		switch {
		case line.dropped:
			rest.gap = true
			if line.opensFence && (!atHead || rest.keepsOne(index)) {
				rest.leaveOut(index)
			}
		case !line.blank:
			rest.write(index)
		case !atHead:
			rest.out.WriteString(text[line.start:line.next])
			rest.apart = true
			if opened := rest.goneOpened(); len(opened) > 0 && !opened[0].indents {
				rest.gone = -1
			}
		}
	}
	return rest.out.String()
}

func (r *fenceRest) keepsOne(index int) bool {
	return slices.ContainsFunc(r.openedOn(index), func(container openedContainer) bool { return r.remains[container.id] })
}

func (r *fenceRest) leaveOut(index int) {
	line := r.lines[index]
	if r.head >= 0 {
		r.writeHead(nil)
		r.head = -1
	}
	for _, container := range r.openedOn(index) {
		if r.remains[container.id] {
			r.head, r.headed = index, container
		}
	}
	switch {
	case r.head == index:
	case line.first:
		r.emptyItem = true
	default:
		if marks := r.marksOf(line); !r.parted || len(marks) < len(r.separator) {
			r.separator = marks
		}
		r.parted, r.gone = true, index
	}
}

func (r *fenceRest) marksOf(line tracedLine) string {
	return strings.TrimRight(r.text[line.start:line.marks], " \t")
}

func (r *fenceRest) write(index int) {
	line := r.lines[index]
	joined := false
	if r.head >= 0 {
		joined = r.writeHead(&line)
	}
	marks := r.shiftedMarks(index)
	if r.head < 0 {
		r.separate(index, marks)
		if !r.follows && strings.TrimSpace(r.text[line.start:line.next]) == "---" {
			r.out.WriteByte('\n')
		}
	}
	if !joined {
		r.out.WriteString(marks)
		r.out.WriteString(r.text[line.marks:line.next])
	}
	r.list(r.openedOn(index))
	r.last, r.afterIndented = line.inner, line.indented
	r.follows, r.apart, r.parted, r.gap, r.head, r.gone, r.emptyItem = true, false, false, false, -1, -1, false
}

func (r *fenceRest) separate(index int, marks string) {
	opened := r.openedOn(index)
	goesOn := len(opened) > 0 && r.listed[opened[0].list]
	marker := r.goneMarker(index)
	switch {
	case marker != "":
		if r.follows && r.fallsIn(r.gone) {
			r.out.WriteString(marks)
			r.out.WriteString("<!-- -->\n")
		}
		r.out.WriteString(marker)
		r.out.WriteByte('\n')
	case !r.follows:
	case r.gap && r.fallsIn(index):
		r.out.WriteString(marks)
		r.out.WriteString("<!-- -->\n")
	case r.parted && !r.apart && !goesOn:
		r.out.WriteString(r.separator)
		r.out.WriteByte('\n')
	}
}

func (r *fenceRest) holderOf(index int) int {
	if opened := r.openedOn(index); len(opened) > 0 {
		return r.parents[opened[0].id]
	}
	return r.lines[index].inner
}

func (c openedContainer) takes(width int, shifted bool) bool {
	offset := c.offset
	if shifted {
		offset -= c.slack
	}
	return c.indents && width >= offset
}

func (r *fenceRest) goneOpened() []openedContainer {
	if r.gone < 0 {
		return nil
	}
	return r.openedOn(r.gone)
}

func (r *fenceRest) goneMarker(index int) string {
	opened := r.goneOpened()
	if len(opened) == 0 || r.lines[index].width < 4 || r.parents[opened[0].id] != r.holderOf(index) || opened[0].takes(r.lines[index].width, true) {
		return ""
	}
	return r.text[r.lines[r.gone].start:opened[0].end]
}

func (r *fenceRest) fallsIn(index int) bool {
	holder := r.holderOf(index)
	if opened := r.openedOn(index); r.afterIndented && r.last == holder && (r.lines[index].indented || len(opened) > 0 && opened[0].indents) {
		return true
	}
	for id := r.last; id > 0; id = r.parents[id] {
		if r.parents[id] == holder {
			return r.opened[id-1].takes(r.lines[index].width, r.shifts[id])
		}
	}
	return false
}

func (r *fenceRest) list(opened []openedContainer) {
	for _, container := range opened {
		r.listed[container.list] = true
	}
}

func (r *fenceRest) writeHead(line *tracedLine) (joined bool) {
	head, opened := r.lines[r.head], r.openedOn(r.head)
	for opened[len(opened)-1].id != r.headed.id {
		opened = opened[:len(opened)-1]
	}
	marks := r.shiftedMarks(r.head)
	beside := ""
	if line != nil && (line.prose || line.width == 0) {
		beside = r.text[head.marks:r.headed.content] + r.text[line.words:line.next]
		joined = !breaksThere(beside)
	}
	if head.interrupts && !joined && !r.parted {
		r.parted, r.separator = true, r.marksOf(head)
	}
	r.separate(r.head, marks)
	r.list(opened)
	r.out.WriteString(marks)
	if joined {
		r.out.WriteString(beside)
		return true
	}
	marker := r.text[head.marks:r.headed.end]
	if breaksThere(marker) {
		marker = marker[:len(marker)-1] + "+"
	}
	r.out.WriteString(marker)
	r.out.WriteByte('\n')
	r.shifts[r.headed.id] = true
	r.last, r.follows, r.afterIndented, r.apart, r.parted = r.headed.id, true, false, false, false
	return false
}

func breaksThere(line string) bool {
	line = strings.TrimLeft(strings.TrimRight(line, "\r\n"), " \t")
	return line != "" && isThematicBreak(line, 0, len(line))
}

func (r *fenceRest) shiftedMarks(index int) string {
	line := r.lines[index]
	at, marks := line.start, ""
	for ; r.cut < len(r.cuts) && r.cuts[r.cut].line <= index; r.cut++ {
		cut := r.cuts[r.cut]
		from := cut.at - cut.columns
		if cut.line == index && r.shifts[cut.id] && from >= at && strings.Trim(r.text[from:cut.at], " ") == "" {
			marks += r.text[at:from]
			at = cut.at
		}
	}
	return marks + r.text[at:line.marks]
}
