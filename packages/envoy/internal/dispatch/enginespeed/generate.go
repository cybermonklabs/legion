package main

import (
	"fmt"
	"math/rand/v2"
	"strings"
)

var vocabulary = strings.Fields(`amber river stones carry quiet lanterns through the early market while a patient gardener
	counts seven copper bells and writes their names beside the gate so that every traveller who arrives after the rain
	can find a dry bench a warm cup and an honest answer about the long road north where orchards lean over low walls
	and children trade paper boats for ripe pears before the evening ferry returns with letters maps and folded sails`)

type writer struct {
	random *rand.Rand
	plan   bool
	marks  int
	ending string
	gap    int
}

func (w *writer) word() string { return vocabulary[w.random.IntN(len(vocabulary))] + w.ending }

func (w *writer) words(count int) string {
	words := make([]string, count)
	for index := range words {
		words[index] = w.word()
	}
	return strings.Join(words, " ")
}

func (w *writer) phrase() string {
	w.marks++
	return fmt.Sprintf("mark%05d %s", w.marks, w.word())
}

func (w *writer) markup() string {
	switch w.random.IntN(23) {
	case 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12:
		return "`" + w.word() + "_" + w.word() + "`"
	case 13, 14:
		return fmt.Sprintf("[%s](dispatch://ITEM-%d/comment/%08x-0000-4000-8000-%012x)", w.words(3), w.random.IntN(9000), w.random.Uint32(), w.random.Uint32())
	case 15, 16:
		return fmt.Sprintf("(dispatch://ITEM-%d/comment/%08x-0000-4000-8000-%012x)", w.random.IntN(9000), w.random.Uint32(), w.random.Uint32())
	default:
		return "**" + w.words(5) + "**"
	}
}

func (w *writer) paragraph(size int) string {
	var out strings.Builder
	out.WriteString("The " + w.phrase())
	next := 1 + w.random.IntN(300)
	for since := 0; out.Len() < size; since++ {
		out.WriteByte(' ')
		switch {
		case since%40 == 39:
			out.WriteString(w.phrase())
		case w.plan && out.Len() >= next:
			out.WriteString(w.markup())
			next = out.Len() + w.random.IntN(310)
		default:
			out.WriteString(w.word())
		}
	}
	return out.String() + "."
}

func documentAround(block string, size int, w *writer) (markdown string, at int) {
	var blocks []string
	length := len(block)
	for length < size-1200 {
		next := w.paragraph(200 + 200*(len(blocks)%5))
		if len(blocks)%8 == 0 {
			next = "## " + w.words(4)
		}
		blocks = append(blocks, next)
		length += len(next) + 2
	}
	at = len(blocks) / 2
	blocks = append(blocks[:at], append([]string{block}, blocks[at:]...)...)
	return strings.Join(blocks, "\n\n") + "\n", at
}
