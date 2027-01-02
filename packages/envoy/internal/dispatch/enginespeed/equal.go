package main

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var (
	commented = pmdoc.Mark{Type: "proofComment", Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some("c1"), By: pmdoc.Some("human:x")}}}
	suggested = pmdoc.Mark{Type: "proofSuggestion", Attrs: pmdoc.MarkAttrs{Core: pmdoc.SuggestionMarkAttrs{ID: pmdoc.Some("s1"), Kind: pmdoc.Some("replace"), By: pmdoc.Some("human:x")}}}
)

// markWritten is what the engine writes around the words of a comment or a suggestion, which the Go copy
// leaves out. The caller must take the marks off before it hands a block over.
var markWritten = regexp.MustCompile(`<span data-proof="[^>]*>|</span>`)

// equalShapes are blocks in which most cells, items or paragraphs hold one of few texts.
var equalShapes = []struct {
	name string
	make func(one func() string) string
}{
	{"table", func(one func() string) string {
		rows := []string{"| " + one() + " | " + one() + " |", "| --- | --- |"}
		for range 4 {
			rows = append(rows, "| "+one()+" | "+one()+" |")
		}
		return strings.Join(rows, "\n")
	}},
	{"list", func(one func() string) string {
		return "- " + one() + "\n- " + one() + "\n  - " + one() + "\n  - " + one() + "\n- " + one() + "\n- " + one()
	}},
	{"quotation", func(one func() string) string {
		return "> " + one() + "\n>\n> " + one() + "\n>\n> " + one() + "\n>\n> " + one()
	}},
	{"typed block", func(one func() string) string {
		return ":::callout{#c7 kind=\"note\" title=\"t\"}\n" + one() + "\n\n" + one() + "\n\n- " + one() + "\n- " + one() + "\n\n" + one() + "\n:::"
	}},
}

// wordsChanged is another text with the same words but for a few, and the change that makes it, between
// bytes of the text. It changes no word before the first one that may change.
func (w *writer) wordsChanged(text string, first int) (from, to int, with, next string) {
	starts := []int{0}
	for at := range len(text) {
		if text[at] == ' ' {
			starts = append(starts, at+1)
		}
	}
	at := first + w.random.IntN(len(starts)-first)
	from, to = starts[at], len(text)
	if at+1 < len(starts) {
		to = starts[at+1] - 1
	}
	switch with = w.words(1 + w.random.IntN(2)); w.random.IntN(3) {
	case 0:
		to, with = from, with+" "
	case 1:
		from, with = to, " "+with
	}
	return from, to, with, text[:from] + with + text[to:]
}

// marked puts a mark over the first word of a paragraph with one text.
func marked(paragraph *pmdoc.Node, mark pmdoc.Mark) {
	text := paragraph.Children[0].Text
	first, _, _ := strings.Cut(text, " ")
	paragraph.Children = []*pmdoc.Node{{Type: "text", Text: first, Marks: []pmdoc.Mark{mark}}}
	if first != text {
		paragraph.Children = append(paragraph.Children, &pmdoc.Node{Type: "text", Text: text[len(first):]})
	}
}

// compareEqual changes one of several equal cells, items or paragraphs. An edit must change that one alone in
// the stored tree, with the ids of all blocks and with the comments and suggestions on the others. An upload
// must give what the whole text gives.
func compareEqual(engine *mdengine.Engine, count int, seed uint64, show int) {
	holdersFrom, seatsFrom, seatsShare = 1, 1, 0
	w := &writer{random: rand.New(rand.NewPCG(seed, 13))}
	type tally struct{ changes, pieces, equal, differ, refused, written int }
	tallies := map[string]*tally{}
	tallyOf := func(name string) *tally {
		if tallies[name] == nil {
			tallies[name] = &tally{}
		}
		return tallies[name]
	}
	for range count {
		for _, shape := range equalShapes {
			few := []string{w.words(1 + w.random.IntN(2)), w.words(2 + w.random.IntN(3))}
			one := func() string { return few[w.random.IntN(len(few))] }
			got, err := ask(engine, request{Op: "upload", Parts: []part{{Markdown: shape.make(one)}}})
			check(err)
			stored, err := placed(got.Parts[0])
			check(err)
			number := 0
			pmdoc.EnsureBlockIDsWith(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{stored.block}}, func() string { number++; return fmt.Sprintf("b%d", number) })
			for _, marks := range []string{"no comments", "comments on equal ones", "a comment on the changed one"} {
				own := marks == "a comment on the changed one"
				block := stored.block.Clone()
				all := paragraphsIn(block, -1)
				target := all[w.random.IntN(len(all))]
				words := target.node.Children[0].Text
				var others []*pmdoc.Node
				for _, p := range all {
					if p != target && p.node.Children[0].Text == words {
						others = append(others, p.node)
					}
				}
				first := 0
				if own && !strings.Contains(words, " ") {
					continue
				}
				if own {
					marked(target.node, commented)
					first = 1
				} else if marks != "no comments" {
					w.random.Shuffle(len(others), func(a, b int) { others[a], others[b] = others[b], others[a] })
					for index, mark := range []pmdoc.Mark{commented, suggested} {
						if index < len(others) {
							marked(others[index], mark)
						}
					}
				}
				from, to, with, next := w.wordsChanged(words, first)
				change := changedBlock{Changes: []oneChange{{target.start + from, target.start + to, with}}}
				name := "an edit in a " + shape.name + ", " + marks
				t, c := tallyOf(name), newClock()
				answered, err := changeBlock(engine, "edit blocks", block, stored.text, change, c)
				t.changes++
				if len(others) > 0 {
					t.equal++
				}
				if c.notes[noStretch+"a_whole_paragraph_refused_for_stored"] > 0 {
					t.refused++
				}
				if err != nil || !answered.cut {
					continue
				}
				t.pieces++
				plain := stored.block.Clone()
				at := slices.IndexFunc(all, func(p *paragraphAt) bool { return p == target })
				paragraphsIn(plain, -1)[at].node.Children[0].Text = next
				target.node.Children = []*pmdoc.Node{{Type: "text", Text: next}}
				if own {
					marked(target.node, commented)
				}
				written, err := ask(engine, request{Op: "write", Doc: blockJSON(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{plain}})})
				check(err)
				text := markWritten.ReplaceAllString(answered.text, "")
				if text != answered.text {
					t.written++
				}
				if !answered.block.EqualWithBlockIDs(block) || text != written.Markdown {
					t.differ++
					if t.differ <= show {
						fmt.Printf("DIFFERS %s\n--- stored\n%s\n--- changed %v\n--- answered\n%s\n%s\n--- right\n%s\n%s\n", name, stored.text, change.Changes, answered.text, blockJSON(answered.block), written.Markdown, blockJSON(block))
					}
				}
			}
			r := engineReader{engine}
			s := newSubjectOf(r, "rain\n\n"+stored.text+"\n\nroad\n\n"+stored.text+"\n")
			if s == nil {
				panic("a document of equal texts does not read as itself")
			}
			for _, what := range []string{"changes", "takes out", "adds"} {
				lines := strings.Split(strings.TrimSuffix(s.rendered.Markdown, "\n"), "\n")
				var with []int
				for index, line := range lines {
					if line != "rain" && line != "road" && !strings.HasPrefix(line, ":::") && !strings.HasPrefix(line, "| ---") && strings.ContainsAny(line, "abcdefghijklmnopqrstuvwxyz") {
						with = append(with, index)
					}
				}
				at := with[w.random.IntN(len(with))]
				line, equal := lines[at], 0
				for _, index := range with {
					if strings.Trim(lines[index], "->| ") == strings.Trim(line, "->| ") {
						equal++
					}
				}
				blank := at+1 < len(lines) && !strings.ContainsAny(lines[at+1], "abcdefghijklmnopqrstuvwxyz|")
				switch what {
				case "changes":
					head := len(line) - len(strings.TrimLeft(line, "->| "))
					end := len(line)
					if bar := strings.Index(line[head:], " |"); bar >= 0 {
						end = head + bar
						if w.random.IntN(2) == 0 {
							head, end = end+len(" | "), len(line)-len(" |")
						}
					}
					_, _, _, next := w.wordsChanged(line[head:end], 0)
					lines[at] = line[:head] + next + line[end:]
				case "takes out":
					until := at + 1
					if blank {
						until++
					}
					lines = slices.Delete(lines, at, until)
				case "adds":
					added := []string{line}
					if blank {
						added = []string{line, lines[at+1]}
					}
					lines = slices.Insert(lines, at, added...)
				}
				text := strings.Join(lines, "\n") + "\n"
				whole, parts := s.uploadWhole(r, text, newClock()), s.uploadParts(r, text, standsFrom, "", newClock())
				t := tallyOf("an upload that " + what + " one in a " + shape.name)
				t.changes++
				if equal > 1 {
					t.equal++
				}
				if parts.whole == "" {
					t.pieces++
				}
				if difference := sameUpload(whole, parts); difference != "" {
					t.differ++
					if t.differ <= show {
						fmt.Printf("DIFFERS an upload that %s one in a %s: %s\n--- stored\n%s\n--- new\n%s\n--- parts\n%s\n--- whole\n%s\n", what, shape.name, difference, s.rendered.Markdown, text, strings.Join(parts.texts, "\n\n"), strings.Join(whole.texts, "\n\n"))
					}
				}
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(tallies)) {
		t := tallies[name]
		fmt.Printf("EQUAL %s: changes %d, with equal places %d, from pieces %d, a place refused for its stored text %d, a mark in the written text %d, differ %d\n", name, t.changes, t.equal, t.pieces, t.refused, t.written, t.differ)
	}
}
