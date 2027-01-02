package main

import (
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
)

// shape is how a version changed one typed block or table, in numbers alone: the bytes of the block, of the
// paragraph in it that changed, from the first changed letter to the last, of the changed places, how
// many of those there are, by how much the block grew, whether its number of blocks changed, and
// whether it is a table.
type shape struct {
	block, inner, span, changed, places, grown int
	several, table                             bool
}

func shapesOf(list string) []shape {
	var out []shape
	for _, one := range strings.Split(list, ",") {
		var numbers []int
		for _, part := range strings.Split(one, "/") {
			number, err := strconv.Atoi(part)
			check(err)
			numbers = append(numbers, number)
		}
		out = append(out, shape{numbers[0], numbers[1], numbers[2], numbers[3], numbers[4], numbers[5], numbers[6] == 1, len(numbers) > 7 && numbers[7] == 1})
	}
	return out
}

// stretch is plain and marked words of about the size, in which each mark opens and closes.
func (w *writer) stretch(size int) string {
	if size <= 0 {
		return ""
	}
	var out strings.Builder
	next := w.random.IntN(310)
	for out.Len() < size {
		if out.Len() > 0 {
			out.WriteByte(' ')
		}
		if out.Len() >= next && size-out.Len() > 90 {
			out.WriteString(w.markup())
			next = out.Len() + w.random.IntN(310)
			continue
		}
		out.WriteString(w.word())
	}
	if size < 90 {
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
	if sh.table {
		return w.tableTwin(sh)
	}
	oldBytes, nextBytes := sh.changed-max(sh.grown, 0), sh.changed+min(sh.grown, 0)
	between := 0
	if sh.places > 1 {
		between = max((sh.span-nextBytes)/(sh.places-1)-2, 6)
	}
	lead := w.stretch(max(sh.inner-oldBytes-between*(sh.places-1), 200) / 2)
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
	rest := max(sh.block-sh.inner, 0) / 2
	before, after := w.paragraphs(rest), w.paragraphs(rest)
	block := func(inner string) string {
		all := append(append(append([]string{}, before...), inner), after...)
		return ":::plan_task{#twin}\n" + strings.Join(all, "\n\n") + "\n:::"
	}
	return block(joinedWords(was)), block(joinedWords(is))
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
