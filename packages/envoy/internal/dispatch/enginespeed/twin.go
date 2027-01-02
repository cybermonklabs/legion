package main

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
)

// shape is how a version changed one typed block or table, in numbers alone: the bytes of the block, of the
// paragraph in it that changed, from the first changed letter to the last, of the changed places, how
// many of those there are, by how much the block grew, whether its number of blocks changed, what kind
// of block it is, whether the paragraph holds lone signs, and how many bytes of a typed block's paragraphs
// an upload hands over, with how many signs of Markdown, and how many stretches of a long paragraph, with
// how many stored and new bytes and how many signs in the stored ones.
type shape struct {
	block, inner, span, changed, places, grown int
	several                                    bool
	kind                                       int
	signs                                      bool
	sent, marks                                int
	stretches, stretched, stretchedNew, marked int
}

// The kinds of blocks of a shape.
const (
	typedBlock = iota
	tableBlock
	listBlock
	quoteBlock
	paragraphBlock
)

func shapesOf(list string) []shape {
	var out []shape
	for _, one := range strings.Split(list, ",") {
		var numbers []int
		for _, part := range strings.Split(one, "/") {
			number, err := strconv.Atoi(part)
			check(err)
			numbers = append(numbers, number)
		}
		sh := shape{numbers[0], numbers[1], numbers[2], numbers[3], numbers[4], numbers[5], numbers[6] == 1, 0, false, 0, 0, 0, 0, 0, 0}
		if len(numbers) > 7 {
			sh.kind = numbers[7]
		}
		sh.signs = len(numbers) > 8 && numbers[8] == 1
		if len(numbers) > 10 {
			sh.sent, sh.marks = numbers[9], numbers[10]
		}
		if len(numbers) > 14 {
			sh.stretches, sh.stretched, sh.stretchedNew, sh.marked = numbers[11], numbers[12], numbers[13], numbers[14]
		}
		out = append(out, sh)
	}
	return out
}

// stretch is plain and marked words of about the size, in which each mark opens and closes.
func (w *writer) stretch(size int) string {
	if size <= 0 {
		return ""
	}
	var out strings.Builder
	gap, room := 310, 90
	if w.gap > 0 {
		gap, room = w.gap, 15
	}
	next, marked := w.random.IntN(gap), false
	for out.Len() < size {
		if out.Len() > 0 {
			out.WriteByte(' ')
		}
		if out.Len() >= next && size-out.Len() > room {
			out.WriteString(w.markup())
			next, marked = out.Len()+w.random.IntN(gap), true
			continue
		}
		out.WriteString(w.word())
	}
	if size < 90 && (w.gap == 0 || !marked) {
		return strings.TrimSpace(out.String()[:size])
	}
	return out.String()
}

func (w *writer) paragraphs(size int) []string {
	var out []string
	for length := 0; length < size; {
		next := w.paragraph(min(300+w.random.IntN(6000), size-length))
		out = append(out, next)
		length += len(next) + 2
	}
	return out
}

// tableTwin is a table with long cells before and after a change of the shape, which adds a row if it
// changes one place and the table grew by as much.
func (w *writer) tableTwin(sh shape) (old, next string) {
	row := func(cell string) string { return "| " + w.word() + " | " + w.words(3) + " | " + cell + " |" }
	head := "| " + w.word() + " | " + w.word() + " | " + w.word() + " |\n| --- | --- | --- |"
	added := sh.places == 1 && sh.grown > 0 && sh.grown*10 >= sh.changed*9
	if added {
		lines := []string{head}
		for length := sh.changed; length < sh.block; length += len(lines[len(lines)-1]) + 1 {
			lines = append(lines, row(w.stretch(min(300+w.random.IntN(2700), max(sh.block-length, 100)))))
		}
		old = strings.Join(lines, "\n")
		return old, old + "\n" + row(w.stretch(max(sh.changed-40, 20)))
	}
	gone, come := (sh.changed-max(sh.grown, 0))/sh.places, (sh.changed+min(sh.grown, 0))/sh.places
	first := w.random.IntN(max(sh.block-sh.span, 1))
	place := 0
	was, is := []string{head}, []string{head}
	for length := len(head); length < sh.block || place < sh.places; {
		size := 300 + w.random.IntN(2700)
		before := w.stretch(100)
		cells := [2]string{before, before}
		for ; place < sh.places && length+size > first+place*sh.span/sh.places; place++ {
			kept := w.stretch(100 + w.random.IntN(200))
			cells[0] += " " + strings.TrimSpace(w.stretch(gone)+" "+kept)
			w.ending = "en"
			cells[1] += " " + strings.TrimSpace(w.stretch(come)+" "+kept)
			w.ending = ""
		}
		after := " " + w.stretch(max(size-len(cells[0]), 20))
		line := row("CELL")
		was = append(was, strings.Replace(line, "CELL", cells[0]+after, 1))
		is = append(is, strings.Replace(line, "CELL", cells[1]+after, 1))
		length += len(was[len(was)-1]) + 1
	}
	return strings.Join(was, "\n"), strings.Join(is, "\n")
}

// twin is a typed block before and after a change of the shape.
func (w *writer) twin(sh shape) (old, next string) {
	if sh.kind == tableBlock {
		return w.tableTwin(sh)
	}
	if sh.kind == typedBlock && sh.stretches > 0 {
		return w.stretchedTwin(sh)
	}
	if sh.kind == typedBlock && sh.sent > 0 {
		return w.typedTwin(sh)
	}
	oldBytes, nextBytes := sh.changed-max(sh.grown, 0), sh.changed+min(sh.grown, 0)
	between := 0
	if sh.places > 1 {
		between = max((sh.span-nextBytes)/(sh.places-1)-2, 6)
	}
	lead := w.stretch(max(sh.inner-oldBytes-between*(sh.places-1), 40) / 2)
	was, is := []string{lead}, []string{lead}
	for place := range sh.places {
		gone := w.stretch(oldBytes / sh.places)
		w.ending = "en"
		come := w.stretch(nextBytes / sh.places)
		w.ending = ""
		if sh.several && place == 0 {
			if middle := strings.IndexByte(come, ' '); middle > 0 {
				come = come[:middle] + "\n\n" + come[middle+1:]
			} else {
				come += "\n\n"
			}
		}
		kept := ""
		if place+1 < sh.places {
			kept = w.stretch(between)
		}
		was, is = append(was, gone, kept), append(is, come, kept)
	}
	if sh.signs {
		for at, words := 5, strings.Fields(lead); at < len(words); at += 20 {
			words[at] = signs[w.random.IntN(len(signs))](w)
			was[0] = strings.Join(words, " ")
			is[0] = was[0]
		}
	}
	tail := w.stretch(len(lead)) + "."
	joinedWords := func(parts []string) string {
		var out strings.Builder
		for _, part := range append(parts, tail) {
			if out.Len() > 0 && part != "" && !strings.HasSuffix(out.String(), "\n") {
				out.WriteByte(' ')
			}
			out.WriteString(part)
		}
		return out.String()
	}
	if sh.kind == paragraphBlock {
		return joinedWords(was), joinedWords(is)
	}
	rest := max(sh.block-sh.inner, 0) / 2
	before, after := w.besideInner(sh, rest), w.besideInner(sh, rest)
	block := func(inner string) string {
		all := append(append(append([]string{}, before...), inner), after...)
		switch sh.kind {
		case listBlock:
			return "- " + strings.Join(all, "\n- ")
		case quoteBlock:
			return "> " + strings.ReplaceAll(strings.Join(all, "\n\n"), "\n", "\n> ")
		}
		return ":::plan_task{#twin}\n" + strings.Join(all, "\n\n") + "\n:::"
	}
	return block(joinedWords(was)), block(joinedWords(is))
}

// requestBytes is about how many bytes of a request stand around the text of each part.
const requestBytes = 70

// longestWhole is how long a paragraph of a typed twin gets, which is asked whole.
const longestWhole = 3500

// signsOfMarks are the letters that markup is made of.
const signsOfMarks = "`*_[]()<>~$\\"

func marksIn(text string) int {
	count := 0
	for index := range len(text) {
		if strings.IndexByte(signsOfMarks, text[index]) >= 0 {
			count++
		}
	}
	return count
}

// typedTwin is a typed block whose changed places stand in some of its paragraphs, from the first
// changed letter to the last. The size of those paragraphs, their places and their markup are tried until
// an upload hands over as many bytes as the shape says, within a twenty-fifth, with as many signs, within
// a tenth, and changes as many places.
func (w *writer) typedTwin(sh shape) (old, next string) {
	changed := min(max((sh.sent-sh.grown+(sh.inner+requestBytes)/2)/(sh.inner+requestBytes), 1), sh.places)
	changed = max(changed, (sh.sent+longestWhole-1)/longestWhole)
	places := max(sh.places, changed)
	asked := sh
	asked.places, asked.inner = places, max(min(sh.inner, longestWhole), 60)
	defer func(gap int) { w.gap = gap }(w.gap)
	w.gap = max(4*sh.sent/max(sh.marks, 1), 2)
	most := 1 << 30
	for range 40 {
		was, is, sent, marks := w.changedParagraphs(asked, changed)
		_, _, found := changeSize(was, is)
		off := abs(found-places)*25*sh.sent/places + 25*abs(sent-sh.sent) + 10*abs(marks-sh.marks)*sh.sent/max(sh.marks, 1)
		if off < most {
			old, next, most = was, is, off
		}
		if found == places && abs(sent-sh.sent) <= sh.sent/25 && abs(marks-sh.marks) <= max(sh.marks/10, 4) {
			break
		}
		asked.inner = max(asked.inner+(sh.sent-sent)/changed, 60)
		asked.places = max(asked.places+places-found, changed)
		w.gap = min(max(w.gap*(marks+4)/(sh.marks+4), 2), 4000)
	}
	return old, next
}

// stretchBytes is about how many bytes a request holds for a stretch of one byte, for each further stretch,
// and, in hundredths, for each stored byte of a stretch: its text and its tree.
const (
	firstStretch, nextStretch, perStretched = 571, 125, 235
	smallestRest                            = 600
)

// stretchedTwin is a typed block with a long paragraph that changes in so many stretches, each with
// several places near one another, and with shorter paragraphs beside it that change too, if an upload
// hands over more bytes than the stretches need. An unchanged paragraph parts them, since paragraphs
// that change side by side are read whole.
func (w *writer) stretchedTwin(sh shape) (old, next string) {
	rest := sh.sent - firstStretch - nextStretch*(sh.stretches-1) - sh.stretched*perStretched/100 - sh.stretchedNew
	short := 0
	if rest >= smallestRest {
		short = min(max(rest/1000, 1), max(sh.places-sh.stretches, 1))
	}
	sh.places = max(sh.places, sh.stretches+short)
	asked := sh
	gap := max(4*sh.stretched/max(sh.marked, 1), 2)
	most := 1 << 30
	for range 24 {
		was, is, marked := w.stretchedBlock(asked, rest, short, gap)
		_, _, found := changeSize(was, is)
		if off := 10*abs(found-sh.places) + abs(marked-sh.marked); off < most {
			old, next, most = was, is, off
		}
		if found == sh.places && abs(marked-sh.marked) <= max(sh.marked/10, 4) {
			break
		}
		asked.places = max(asked.places+sh.places-found, sh.stretches+short)
		gap = min(max(gap*(marked+4)/(sh.marked+4), 2), 1<<16)
	}
	return old, next
}

// stretchedBlock gives such a block, and how many signs the stored text of its stretches has.
func (w *writer) stretchedBlock(sh shape, rest, short, gap int) (old, next string, marked int) {
	defer func(gap int) { w.gap = gap }(w.gap)
	inShort := 0
	if short > 0 {
		inShort = min(max(sh.places*rest/(rest+sh.stretched*perStretched/100), short), sh.places-sh.stretches)
	}
	places := sh.places - inShort
	stored, now := max(sh.stretched, places), max(sh.stretchedNew, 2*places)
	kept := 0
	if places > sh.stretches {
		changed := sh.changed * places / sh.places
		kept = min(max(max(stored, now)-changed, 14*(places-sh.stretches)), min(stored, now)*4/5)
	}
	between := max(kept/max(places-sh.stretches, 1)-2, 6)
	apart := max((min(sh.span, sh.inner*3/4)-stored)/sh.stretches, 250)
	lead := w.stretch(max(sh.inner-stored-apart*(sh.stretches-1), 400) / 2)
	was, is := []string{lead}, []string{lead}
	for index := range sh.stretches {
		w.gap = gap
		count := places*(index+1)/sh.stretches - places*index/sh.stretches
		for place := range count {
			gone := w.stretch(max((stored-kept)/places, 1))
			w.ending = "en"
			come := w.stretch(max((now-kept)/places, 2))
			w.ending = ""
			was, is = append(was, gone), append(is, come)
			marked += marksIn(gone)
			if place+1 < count {
				same := w.stretch(between)
				was, is = append(was, same), append(is, same)
				marked += marksIn(same)
			}
		}
		w.gap = 0
		if index+1 < sh.stretches {
			same := w.stretch(apart)
			was, is = append(was, same), append(is, same)
		}
	}
	tail := w.stretch(len(lead)) + "."
	gones, comes := []string{strings.Join(append(was, tail), " ")}, []string{strings.Join(append(is, tail), " ")}
	for index := range short {
		one := shape{kind: paragraphBlock}
		one.places = inShort*(index+1)/short - inShort*index/short
		one.inner = max(rest/short-requestBytes, 80)
		one.block, one.span = one.inner, one.inner*3/4
		one.changed = max(min((sh.changed-stored+kept)/short, one.inner*3/4), one.places)
		w.gap = max(4*rest/max(sh.marks, 1), 2)
		before, after := w.twin(one)
		w.gap = 0
		between := w.paragraph(200)
		gones, comes = append(gones, between, before), append(comes, between, after)
	}
	beside := w.paragraphs(max(sh.block-sh.inner-max(rest, 0)*min(short, 1), 0) / 2)
	after := w.paragraphs(max(sh.block-sh.inner-max(rest, 0)*min(short, 1), 0) / 2)
	block := func(all []string) string {
		return ":::plan_task{#twin}\n" + strings.Join(slices.Concat(beside, all, after), "\n\n") + "\n:::"
	}
	return block(gones), block(comes), marked
}

func abs(number int) int { return max(number, -number) }

// changedParagraphs gives a typed block of which so many paragraphs change, and the bytes of the request
// that hands them over, with its signs of Markdown.
func (w *writer) changedParagraphs(sh shape, changed int) (old, next string, sent, marks int) {
	all := max(sh.span/(sh.inner+2), changed)
	beside := max(sh.block-all*(sh.inner+2), 0) / 2
	was := w.paragraphs(beside)
	is := slices.Clone(was)
	asked := request{Op: "upload"}
	for index, done := 0, 0; index < all; index++ {
		if done == changed || index*(changed-1) < done*(all-1) {
			same := w.paragraph(sh.inner)
			was, is = append(was, same), append(is, same)
			continue
		}
		one := shape{block: sh.inner, inner: sh.inner, span: sh.inner * 3 / 4, kind: paragraphBlock, signs: sh.signs}
		one.places = sh.places*(done+1)/changed - sh.places*done/changed
		one.changed, one.grown = max(sh.changed*one.places/sh.places, 1), sh.grown*one.places/sh.places
		before, after := w.twin(one)
		was, is = append(was, before), append(is, after)
		asked.Parts = append(asked.Parts, part{Markdown: after, Whole: true})
		marks += marksIn(after)
		done++
	}
	after := w.paragraphs(beside)
	block := func(all []string) string {
		return ":::plan_task{#twin}\n" + strings.Join(append(all, after...), "\n\n") + "\n:::"
	}
	return block(was), block(is), len(encodeRequest(asked)), marks
}

// besideInner are the paragraphs around the changed one: about as long as it in a list, and of any
// length in another block.
func (w *writer) besideInner(sh shape, size int) []string {
	if sh.kind != listBlock {
		return w.paragraphs(size)
	}
	var out []string
	for length := 0; length+40 < size; {
		next := w.paragraph(min(max(sh.inner/2+w.random.IntN(sh.inner+1), 40), size-length))
		out = append(out, next)
		length += len(next) + 3
	}
	return out
}

// twinHistory is a generated document of the size whose versions made changes of the shapes.
func twinHistory(doc, size int, shapes []shape) *history {
	w := &writer{random: rand.New(rand.NewPCG(10564, uint64(doc))), plan: true}
	h := &history{doc: doc}
	largest := 0
	for _, sh := range shapes {
		largest = max(largest, sh.block)
	}
	markdown, _ := documentAround("TWIN", max(size-largest, 4000), w)
	for index, sh := range shapes {
		old, next := w.twin(sh)
		h.add(version{Doc: doc, Number: 3 * index, Text: strings.Replace(markdown, "TWIN", next, 1)})
		h.add(version{Doc: doc, Number: 3*index + 1, Text: strings.Replace(markdown, "TWIN", old, 1)})
	}
	if len(h.changes) != len(shapes) || h.unread > 0 {
		fmt.Printf("TWIN of %d shapes only %d changed one block, %d texts are not read\n", len(shapes), len(h.changes), h.unread)
	}
	return h
}
