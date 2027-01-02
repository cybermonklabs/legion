package main

import (
	"fmt"
	"math/rand/v2"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// unlike stands for a paragraph of which the place is asked. No generated text has its letters.
const unlike = "QQQQQQQQ"

// placeWritten is where the engine writes the paragraph: it writes the block again with other words in that
// paragraph alone, and what stands before and after them is the same in the stored text.
func placeWritten(engine *mdengine.Engine, block, paragraph *pmdoc.Node, text string) (span, bool) {
	kept := paragraph.Children
	paragraph.Children = []*pmdoc.Node{{Type: "text", Text: unlike}}
	defer func() { paragraph.Children = kept }()
	got, err := ask(engine, request{Op: "write", Doc: blockJSON(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{block}})})
	if err != nil {
		return span{}, false
	}
	before, after, ok := strings.Cut(got.Markdown, unlike)
	if !ok || len(before)+len(after) > len(text) || !strings.HasPrefix(text, before) || !strings.HasSuffix(text, after) {
		return span{}, false
	}
	return span{len(before), len(text) - len(after)}, true
}

// comparePlaces holds the place that the search finds for each paragraph of generated blocks, by its letters
// alone, against the place where the engine writes it.
func comparePlaces(engine *mdengine.Engine, count int, seed uint64, show int, only string) {
	type source struct {
		name string
		make func(w *writer) string
	}
	all := []source{{"a block of any kind", (*writer).richBlock}}
	for _, one := range kinds {
		if !one.asMade {
			all = append(all, source{one.name, one.make})
		}
	}
	for index, one := range all {
		if !strings.Contains(one.name, only) {
			continue
		}
		w := &writer{random: rand.New(rand.NewPCG(seed+uint64(index), 12))}
		paragraphs, found, unknown, twins, border, wrong := 0, 0, 0, 0, 0, 0
		for range count {
			got, err := ask(engine, request{Op: "upload", Parts: []part{{Markdown: one.make(w), Footnotes: []string{"note"}}}})
			if err != nil {
				continue
			}
			made, err := placed(got.Parts[0])
			if err != nil {
				continue
			}
			s := seatsOf(made.block, made.text)
			for number, p := range s.each {
				paragraphs++
				place, ok := s.place(number)
				if !ok {
					continue
				}
				found++
				right, ok := placeWritten(engine, made.block, p.node, made.text)
				if !ok {
					unknown++
					continue
				}
				words := made.text[right.from:right.to]
				if strings.Count(made.text, words) > 1 {
					twins++
				}
				switch {
				case place == right:
				case place.from < right.to && right.from < place.to:
					border++
				default:
					wrong++
					if wrong <= show {
						fmt.Printf("DIFFERS the place of a paragraph: %v against %v\n--- stored\n%s\n", place, right, made.text)
					}
				}
			}
		}
		fmt.Printf("PLACES %s: paragraphs %d, found %d, whose words stand elsewhere too %d, with no place to hold it against %d, with another border %d, of another paragraph %d\n", one.name, paragraphs, found, twins, unknown, border, wrong)
	}
}
