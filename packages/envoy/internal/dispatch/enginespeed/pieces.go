package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

var oddWords = []string{
	"#", "-", ">", "1.", "+", "=", "--", "==", "|", "$5", "a|b", "x:", ":name", "::", ":::note", "www.example.com", "https://example.com/a_b",
	"someone@example.com", "snake_case", "2*3", "a*b*c", "_lead", "[box]", "(round)", "3)", "&amp;", "&copy", "R&D", "#tag", "~", "~~", "!", "!x", "\\", "<", "<b>", "</b>", "a<b", "`", "``", "\"quoted\"", "'single'", "…", "é", "日本",
}

func (w *writer) richParagraph(footnote bool) string {
	var out []string
	for range 15 + w.random.IntN(60) {
		switch w.random.IntN(26) {
		case 0:
			out = append(out, "`"+w.word()+"`")
		case 1:
			out = append(out, "**"+w.words(1+w.random.IntN(4))+"**")
		case 2:
			out = append(out, "*"+w.words(1+w.random.IntN(3))+"*")
		case 3:
			out = append(out, "~~"+w.words(2)+"~~")
		case 4:
			out = append(out, "["+w.words(1+w.random.IntN(3))+"](https://example.com/"+w.word()+")")
		case 5:
			out = append(out, "["+w.word()+"](https://example.com/"+w.word()+" \"a title\")")
		case 6:
			out = append(out, "https://example.com/"+w.word()+".")
		case 7:
			out = append(out, "("+w.word()+"`"+w.word()+"`, "+w.word()+"**"+w.word()+"**)")
		case 8:
			if footnote {
				out = append(out, w.word()+"[^note]")
			}
		case 9, 10:
			out = append(out, "\\"+string("*_`[]<~#"[w.random.IntN(8)])+w.word())
		case 11:
			out = append(out, oddWords[w.random.IntN(28)])
		case 12:
			out = append(out, w.word()+",", w.word()+"\n"+w.word())
		case 13:
			if w.random.IntN(4) == 0 {
				out = append(out, w.word()+"\\\n"+w.word())
			}
		case 14, 15:
			out = append(out, w.phrase())
		default:
			out = append(out, w.word())
		}
	}
	out = slices.Insert(out, w.random.IntN(len(out)+1), w.phrase())
	return strings.Join(out, " ")
}

type difference struct {
	Kind   string `json:"kind"`
	Stored string `json:"stored"`
	New    string `json:"new"`
	Piece  string `json:"piece"`
	Whole  string `json:"whole_writes"`
	Alone  string `json:"piece_writes"`
}

func comparePieces(engine *mdengine.Engine, count int) {
	w := &writer{random: rand.New(rand.NewPCG(10564, 2))}
	changes := map[string]func() string{
		"another word":    func() string { return w.word() },
		"some words":      func() string { return w.words(2 + w.random.IntN(6)) },
		"words and marks": func() string { return w.word() + " `" + w.word() + "` **" + w.words(2) + "**" },
		"one backtick":    func() string { return "`" + w.word() },
		"one *":           func() string { return "*" + w.word() },
		"one [":           func() string { return "[" + w.word() },
		"opens a line":    func() string { return []string{"#", "-", ">", "1.", "+", "="}[w.random.IntN(6)] + " " + w.word() },
		"an odd word":     func() string { return oddWords[w.random.IntN(len(oddWords))] },
		"nothing":         func() string { return "" },
	}
	tried, covered, closed := map[string]int{}, map[string]int{}, map[string]int{}
	wrong := map[string][]difference{}
	uncovered, refusals := map[string]int{}, map[string]int{}
	for turn := range count {
		footnotes := []string(nil)
		if turn%3 == 0 {
			footnotes = []string{"note"}
		}
		given := w.richParagraph(len(footnotes) > 0)
		got, err := ask(engine, request{Op: "upload", Parts: []part{{Markdown: given, Footnotes: footnotes}}})
		if err != nil {
			uncovered["the stored paragraph is none"]++
			continue
		}
		if got.Parts[0].Open || len(got.Parts[0].Content) != 1 || !got.Parts[0].Same {
			uncovered["the stored paragraph is none"]++
			continue
		}
		stored := got.Parts[0].Markdown
		block := blocksOf(got.Parts[0].Content)[0]
		if block.Type != "paragraph" {
			uncovered["the stored paragraph is none"]++
			continue
		}
		find := strings.TrimRight(w.lastPhrase(), ".")
		if turn%4 == 1 {
			for _, child := range block.Children {
				if words := strings.Fields(child.Text); len(child.Marks) == 0 && len(words) > 0 && strings.Count(stored, words[0]) == 1 {
					find = words[0]
					break
				}
			}
		}
		for _, kind := range slices.Sorted(maps.Keys(changes)) {
			with := changes[kind]()
			for _, way := range []string{"edit", "upload"} {
				key := way + ", " + kind
				tried[key]++
				p, why := pieceAround(block, stored, find)
				if why == "" && way == "upload" && p.starts {
					why = "an upload that changes the first words of a paragraph"
				}
				if why != "" {
					uncovered[way+": "+why]++
					continue
				}
				small := !strings.ContainsAny(with, opensMarks)
				before, after := edges(p)
				newPiece := strings.Replace(p.text, find, with, 1)
				var wholeCall, pieceCall request
				if way == "edit" {
					wholeCall = request{Op: "edit", Parts: []part{{Markdown: stored, Footnotes: footnotes, Find: find, With: with}}}
					pieceCall = request{Op: "edit", Parts: []part{{Markdown: before + p.text + after, Footnotes: footnotes, Find: find, With: with}}}
				} else {
					wholeCall = request{Op: "upload", Parts: []part{{Markdown: stored[:p.from] + newPiece + stored[p.to:], Footnotes: footnotes}}}
					pieceCall = request{Op: "upload", Parts: []part{{Markdown: before + newPiece + after, Footnotes: footnotes}}}
				}
				whole, refused := ask(engine, wholeCall)
				alone, aloneRefused := ask(engine, pieceCall)
				if refused != nil && strings.HasPrefix(refused.Error(), "the quote stands") {
					uncovered["edit: the quote stands two times in the paragraph"]++
					continue
				}
				if refused != nil || aloneRefused != nil {
					if (refused == nil) != (aloneRefused == nil) {
						wrong[key+": a refusal"] = append(wrong[key+": a refusal"], difference{key, stored, wholeCall.Parts[0].Markdown + "\u2192" + with, pieceCall.Parts[0].Markdown, fmt.Sprint(refused), fmt.Sprint(aloneRefused)})
					}
					refusals[key]++
					continue
				}
				same, asGiven, text := samePiece(whole.Parts[0], alone.Parts[0], stored, p, before, after, before+newPiece+after)
				switch {
				case small:
					covered[key]++
					if !same {
						wrong[key+": small rule"] = append(wrong[key+": small rule"], difference{key, stored, wholeCall.Parts[0].Markdown + "\u2192" + with, pieceCall.Parts[0].Markdown, whole.Parts[0].Markdown, text})
					}
				case way == "edit" || asGiven:
					closed[key]++
					if !same {
						wrong[key+": wider rule"] = append(wrong[key+": wider rule"], difference{key, stored, wholeCall.Parts[0].Markdown + "\u2192" + with, pieceCall.Parts[0].Markdown, whole.Parts[0].Markdown, text})
					}
				case !same:
					uncovered["a mark character that the wider rule gives to the whole paragraph, and it reads otherwise"]++
				default:
					uncovered["a mark character that the wider rule gives to the whole paragraph, and it reads the same"]++
				}
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(tried)) {
		fmt.Printf("PIECES %s: changes=%d small rule covers=%d and differs=%d; wider rule covers %d more and differs=%d\n", key, tried[key], covered[key], len(wrong[key+": small rule"]), closed[key], len(wrong[key+": wider rule"]))
	}
	for _, why := range slices.Sorted(maps.Keys(uncovered)) {
		fmt.Printf("UNCOVERED %s: %d\n", why, uncovered[why])
	}
	for _, key := range slices.Sorted(maps.Keys(wrong)) {
		for _, found := range wrong[key][:min(6, len(wrong[key]))] {
			line, err := json.Marshal(found)
			check(err)
			fmt.Printf("DIFFERS %s %s\n", key, line)
		}
	}
	fmt.Printf("REFUSED %v\n", refusals)
	compareWriting(engine, count)
}

func (w *writer) lastPhrase() string { return fmt.Sprintf("mark%05d", w.marks) }

func samePiece(whole, alone writtenPart, stored string, p piece, before, after, given string) (same, asGiven bool, text string) {
	if whole.Open || alone.Open || len(whole.Content) != 1 || len(alone.Content) != 1 {
		return whole.Open == alone.Open && len(whole.Content) == len(alone.Content) && !whole.Open, alone.Markdown == given, alone.Markdown
	}
	inner, leads := strings.CutPrefix(alone.Markdown, before)
	inner, trails := strings.CutSuffix(inner, after)
	if !leads || !trails {
		return false, false, alone.Markdown
	}
	text = stored[:p.from] + inner + stored[p.to:]
	return text == whole.Markdown, alone.Markdown == given, text
}

type jsonNode struct {
	Type    string          `json:"type"`
	Attrs   json.RawMessage `json:"attrs,omitempty"`
	Marks   json.RawMessage `json:"marks,omitempty"`
	Text    string          `json:"text,omitempty"`
	Content []jsonNode      `json:"content,omitempty"`
}

func compareWriting(engine *mdengine.Engine, count int) {
	w := &writer{random: rand.New(rand.NewPCG(10564, 3))}
	same, other, none, readOther := 0, 0, 0, 0
	write := func(nodes []jsonNode) string {
		doc, err := json.Marshal(jsonNode{Type: "doc", Content: []jsonNode{{Type: "paragraph", Content: nodes}}})
		check(err)
		got, err := ask(engine, request{Op: "write", Doc: doc})
		check(err)
		return got.Markdown
	}
	edge := jsonNode{Type: "text", Text: "z"}
	for range count {
		got, err := ask(engine, request{Op: "upload", Parts: []part{{Markdown: w.richParagraph(false)}}})
		if err != nil {
			none++
			continue
		}
		if got.Parts[0].Open || len(got.Parts[0].Content) != 1 {
			none++
			continue
		}
		var block jsonNode
		check(json.Unmarshal(got.Parts[0].Content[0], &block))
		type place struct{ child, at int }
		var spaces []place
		for child, node := range block.Content {
			if node.Type != "text" || len(node.Marks) > 0 {
				continue
			}
			for at := range node.Text {
				if node.Text[at] == ' ' {
					spaces = append(spaces, place{child, at})
				}
			}
		}
		if block.Type != "paragraph" || len(spaces) < 2 {
			none++
			continue
		}
		first := w.random.IntN(len(spaces) - 1)
		second := first + 1 + w.random.IntN(len(spaces)-first-1)
		a, b := spaces[first], spaces[second]
		cut := func(from, to place, open, close bool) []jsonNode {
			var nodes []jsonNode
			for child := from.child; child <= to.child; child++ {
				node := block.Content[child]
				if node.Type == "text" {
					start, end := 0, len(node.Text)
					if child == from.child && from.at >= 0 {
						start = from.at
					}
					if child == to.child && to.at >= 0 {
						end = to.at
					}
					if open && child == from.child {
						nodes = append(nodes, jsonNode{Type: "text", Text: edge.Text + node.Text[start:end]})
						if close && child == to.child {
							nodes[len(nodes)-1].Text += " z"
						}
						continue
					}
					if close && child == to.child {
						nodes = append(nodes, jsonNode{Type: "text", Text: node.Text[start:end] + " z"})
						continue
					}
					node.Text = node.Text[start:end]
				}
				if node.Type != "text" || node.Text != "" {
					nodes = append(nodes, node)
				}
			}
			return nodes
		}
		start, end := place{0, -1}, place{len(block.Content) - 1, -1}
		lead := strings.TrimSuffix(write(cut(start, a, false, true)), " z")
		middle := strings.TrimSuffix(strings.TrimPrefix(write(cut(a, b, true, true)), "z"), " z")
		tail := strings.TrimPrefix(write(cut(b, end, true, false)), "z")
		if lead+middle+tail == got.Parts[0].Markdown {
			same++
		} else {
			other++
			if other <= 8 {
				line, err := json.Marshal([]string{got.Parts[0].Markdown, lead, middle, tail})
				check(err)
				fmt.Printf("WRITES OTHERWISE %s\n", line)
			}
		}
		back, err := ask(engine, request{Op: "upload", Parts: []part{{Markdown: "z" + middle + " z"}}})
		check(err)
		if back.Parts[0].Open || len(back.Parts[0].Content) != 1 || back.Parts[0].Markdown != "z"+middle+" z" {
			readOther++
		}
	}
	fmt.Printf("WRITING: a paragraph written in three pieces, cut at two spaces outside every mark: same as whole=%d, otherwise=%d, no two such spaces=%d; the middle piece read by itself and written again otherwise=%d\n", same, other, none, readOther)
}
