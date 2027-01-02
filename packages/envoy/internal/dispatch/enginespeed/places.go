package main

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// unlike stands for a paragraph of which the place is asked. No generated text has its letters.
const unlike = "QQQQQQQQ"

// placeReads puts other words into a place of the text and reads it. It says whether that changes the
// paragraph with this number alone, and as a whole, and whether the words stand in that paragraph at all.
func placeReads(engine *mdengine.Engine, block *pmdoc.Node, number int, text string, at span, notes []string) (right, inside bool) {
	got, err := ask(engine, request{Op: "upload", Parts: []part{{Markdown: text[:at.from] + unlike + text[at.to:], Footnotes: notes}}})
	if err != nil || len(got.Parts[0].Content) != 1 {
		return false, false
	}
	read := blocksOf(got.Parts[0].Content)[0]
	all := paragraphsIn(read, -1)
	if number >= len(all) || !strings.Contains(all[number].flat, unlike) {
		return false, false
	}
	all[number].node.Children = []*pmdoc.Node{{Type: "text", Text: unlike}}
	same := block.Clone()
	paragraphsIn(same, -1)[number].node.Children = []*pmdoc.Node{{Type: "text", Text: unlike}}
	return all[number].flat == unlike, read.Equal(same)
}

// placeTally counts what the search finds for the paragraphs of one kind of block.
type placeTally struct {
	paragraphs, found, twins, border, wrong int
	// changes, pieces, differ and trees are of the paragraphs whose place has another border. trees
	// counts the answers whose block differs, whatever their text.
	changes, pieces, differ, trees int
}

// comparePlaces puts other words into the place that the search finds for each paragraph of generated
// blocks. They must replace that paragraph alone. A place may leave out the first words of a paragraph
// if they hold no letter. Then the engine must refuse it or still give what the whole block gives.
func comparePlaces(engine *mdengine.Engine, count int, seed uint64, show int, only string) {
	holdersFrom, seatsFrom, seatsShare = 1, 1, 0
	moveBorders, moveSeat = nil, nil
	type source struct {
		name   string
		make   func(w *writer) string
		asMade bool
	}
	all := []source{{"a block of any kind", (*writer).richBlock, false}}
	for _, one := range kinds {
		all = append(all, source{one.name, one.make, one.asMade})
	}
	notes := []string{"note"}
	for index, one := range all {
		if !strings.Contains(one.name, only) {
			continue
		}
		w := &writer{random: rand.New(rand.NewPCG(seed+uint64(index), 12))}
		t := placeTally{}
		for range count {
			text := one.make(w)
			got, err := ask(engine, request{Op: "upload", Parts: []part{{Markdown: text, Footnotes: notes}}})
			if err != nil {
				continue
			}
			made, err := placed(got.Parts[0])
			if err != nil {
				continue
			}
			if one.asMade {
				made.text = strings.TrimRight(text, "\n")
			}
			s := seatsOf(made.block, made.text)
			for number, p := range s.each {
				t.paragraphs++
				place, ok := s.place(number)
				if !ok {
					continue
				}
				t.found++
				if strings.Count(made.text, made.text[place.from:place.to]) > 1 {
					t.twins++
				}
				right, inside := placeReads(engine, made.block, number, made.text, place, notes)
				switch {
				case right && inside:
				case inside:
					t.border++
					w.changeAt(engine, &t, made, p, place, one.asMade, notes, show)
				default:
					if t.wrong++; t.wrong <= show {
						fmt.Printf("DIFFERS the place of paragraph %d: %q\n--- stored\n%s\n", number, made.text[place.from:place.to], made.text)
					}
				}
			}
		}
		fmt.Printf("PLACES %s: paragraphs %d, found %d, whose words stand elsewhere too %d, of another paragraph %d, with another border %d: changes there %d, from pieces %d, differ %d, in the block %d\n", one.name, t.paragraphs, t.found, t.twins, t.wrong, t.border, t.changes, t.pieces, t.differ, t.trees)
	}
}

// changeAt makes edits and uploads in one paragraph, and holds those from pieces against the whole block.
func (w *writer) changeAt(engine *mdengine.Engine, t *placeTally, made writtenBlock, p *paragraphAt, place span, typed bool, notes []string, show int) {
	for _, op := range []string{"edit blocks", "upload blocks"} {
		for range 3 {
			within := span{p.start, p.start + sizeOf(p.node) - 2}
			if op == "upload blocks" {
				within = place
				for within.from > 0 && !utf8.RuneStart(made.text[within.from]) {
					within.from--
				}
			}
			change := changedBlock{Changes: w.changesIn(within)[:1], Footnotes: notes}
			one := &change.Changes[0]
			if op == "edit blocks" {
				atCharacters(made.block, change.Changes)
			} else {
				for one.From < len(made.text) && !utf8.RuneStart(made.text[one.From]) {
					one.From++
				}
				for one.To < len(made.text) && (one.To < one.From || !utf8.RuneStart(made.text[one.To])) {
					one.To++
				}
				one.From, one.To = toUnits(made.text, one.From), toUnits(made.text, one.To)
			}
			t.changes++
			cut, err := changeBlock(engine, op, made.block, made.text, change, newClock())
			if err != nil || !cut.cut {
				continue
			}
			t.pieces++
			change.uncut = true
			whole, err := changeBlock(engine, op, made.block, made.text, change, newClock())
			if err == nil {
				texts, blocks := sameChange(engine, cut, whole, typed, notes)
				if !blocks {
					t.trees++
				}
				if texts && blocks {
					continue
				}
			}
			if t.differ++; t.differ <= show {
				fmt.Printf("DIFFERS %s at a place with another border\n--- stored\n%s\n--- changed %v\n--- cut\n%s\n--- whole (%v)\n%s\n", op, made.text, change.Changes, cut.text, err, whole.text)
			}
		}
	}
}
