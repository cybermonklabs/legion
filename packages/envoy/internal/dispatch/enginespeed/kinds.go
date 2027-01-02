package main

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// kind is one kind of place at which a stretch may end: how a block that holds it is made, and where
// its changes stand, which is anywhere without places. Where names the stretches that are counted.
type kind struct {
	name   string
	where  string
	make   func(w *writer) string
	places func(w *writer, op string, block *pmdoc.Node, text string) []oneChange
	// asMade says that the blocks are stored as they were made, and not as the engine writes them.
	asMade bool
}

const (
	atCellsEnd    = "at the end of a cell"
	inMarkedRun   = "in a marked run"
	besideASign   = "in a marked run, with a lone sign outside"
	stretchesEach = 200
)

var loneSigns = []string{"*", "_", "~", "["}

var kinds = []kind{
	{"a cell with an upright line", atCellsEnd, tableWith(func(w *writer) string {
		return w.around([]string{`\|`, w.word() + `\|` + w.word(), `\| ` + w.word()}[w.random.IntN(3)])
	}), cellEnds(false), false},
	{"a cell with an upright line in code", atCellsEnd, tableWith(func(w *writer) string {
		return w.around([]string{"`" + w.word() + ` \| ` + w.word() + "`", "`" + w.word() + `\|` + "`"}[w.random.IntN(2)])
	}), cellEnds(false), false},
	{"the last cell of a row", atCellsEnd, tableWith(func(w *writer) string { return w.cell() }), cellEnds(true), false},
	{"an empty cell beside it", atCellsEnd, func(w *writer) string {
		return w.table(func() (string, string) {
			if w.random.IntN(2) == 0 {
				return "", w.cell()
			}
			return w.cell(), ""
		})
	}, cellEnds(false), false},
	{"a cell that begins or ends in bold", atCellsEnd, tableWith(func(w *writer) string { return w.withMarkedEnd("**", "**") }), cellEnds(false), false},
	{"a cell that begins or ends in a link", atCellsEnd, tableWith(func(w *writer) string {
		return w.withMarkedEnd("[", "](https://example.com/"+w.word()+")")
	}), cellEnds(false), false},
	{"a cell whose last words stand in it several times", atCellsEnd, tableWith(func(w *writer) string {
		last := w.words(1 + w.random.IntN(6))
		return strings.Join([]string{last, w.words(3), last, w.words(2), last}, " ")
	}), cellEnds(false), false},
	{"a cell of a table in a list", atCellsEnd, nested("- ", "  "), cellEnds(false), false},
	{"a cell of a table in a quotation", atCellsEnd, nested("> ", "> "), cellEnds(false), false},
	{"a marked run with a lone sign", besideASign, func(w *writer) string {
		marks := [][2]string{{"**", "**"}, {"*", "*"}, {"~~", "~~"}, {"[", "](https://example.com/" + w.word() + ")"}}[w.random.IntN(4)]
		words := strings.Fields(w.words(24 + w.random.IntN(16)))
		for range 1 + w.random.IntN(3) {
			at := w.random.IntN(len(words))
			sign := loneSigns[w.random.IntN(len(loneSigns))]
			words[at] = []string{sign + words[at], words[at] + sign, `\` + sign + words[at], words[at] + `\` + sign, sign, `\` + sign}[w.random.IntN(6)]
		}
		return w.words(4) + " " + marks[0] + strings.Join(words, " ") + marks[1] + " " + w.words(4)
	}, nil, false},
	{"a mark in a link, and the same mark new beside the link, with a bare sign outside", "pieces", func(w *writer) string {
		mark := []string{"*", "**", "_", "__"}[w.random.IntN(4)]
		return w.withBareSign(mark, w.beside("["+w.turning(mark, w.phrase())+"](https://example.com/"+w.word()+")"))
	}, atPhrase(func(w *writer) string {
		return " " + w.turning([]string{"*", "**", "_", "__"}[w.random.IntN(4)], w.word())
	}), false},
	{"a mark that the file spells otherwise, with a bare sign outside", "pieces", func(w *writer) string {
		return w.withBareSign([]string{"*", "**", "_", "__", "~~", "~"}[w.random.IntN(6)], w.beside(w.phrase()))
	}, atPhrase(func(w *writer) string {
		mark := []string{"*", "**", "_", "__", "~~", "~"}[w.random.IntN(6)]
		link := func(text string) string { return "[" + text + "](https://example.com/" + w.word() + ")" }
		inner := []string{link(w.word()), link(w.word()) + " " + w.word(), w.word() + " " + link(w.word()), `"` + w.word() + `"`, "`" + w.word() + "`", "(" + w.word() + ")", w.word(), "~" + w.word()}
		if w.random.IntN(6) == 0 {
			return link(mark + w.words(2) + mark)
		}
		return []string{"", "", w.word(), "~"}[w.random.IntN(4)] + mark + inner[w.random.IntN(len(inner))] + mark + []string{"", "", w.word()}[w.random.IntN(3)]
	}), false},
	{"words that stand again beside the same sign, once as text and once as a mark", "pieces", func(w *writer) string {
		marks := [][3]string{{`\*`, "*", "*"}, {`\_`, "_", "_"}, {`\~\~`, "~~", "~~"}, {`\[`, "[", "](https://example.com/" + w.word() + ")"}, {`\*\*`, "**", "**"}}[w.random.IntN(5)]
		phrase := w.words(1 + w.random.IntN(5))
		twice := []string{marks[0] + phrase, marks[1] + phrase + marks[2], "[" + w.word() + "](https://example.com/a \"" + phrase + "\")"}
		w.random.Shuffle(len(twice), func(i, j int) { twice[i], twice[j] = twice[j], twice[i] })
		text := w.words(w.random.IntN(8) + 1)
		for _, one := range twice {
			text += " " + one + " " + w.words(w.random.IntN(8)+1)
		}
		return []string{text, "- " + strings.Join(strings.SplitAfterN(text, " ", 9), "") + "\n- " + w.words(3), "| a |\n| --- |\n| " + text + " |"}[w.random.IntN(3)]
	}, nil, false},
	{"a list item that becomes a task or another block", "changes", func(w *writer) string {
		return "- " + w.words(5) + "\n- " + w.words(6) + "\n\n  " + w.words(5)
	}, func(w *writer, op string, block *pmdoc.Node, text string) []oneChange {
		starts := textblocksOf(block)
		if op == "upload blocks" {
			starts = nil
			for at, line := range strings.Split(text, "\n") {
				if line != "" {
					starts = append(starts, span{from: lineStarts(text)[at] + 2})
				}
			}
		}
		if len(starts) == 0 {
			return nil
		}
		at := starts[w.random.IntN(len(starts))].from
		return []oneChange{{at, at, []string{"[ ] ", "[x] ", "<!-- " + w.word() + " --> ", "1. ", "# ", " ", "> ", w.word() + " ", "**" + w.word() + "** ", "[" + w.word() + "] "}[w.random.IntN(10)]}}
	}, false},
	{"signs beside letters outside ASCII", "pieces", func(w *writer) string {
		sign := []string{"*", "_", "~", "**", "["}[w.random.IntN(5)]
		return w.withBareSign(w.wide()+sign+w.wide(), w.beside(w.phrase()))
	}, atPhrase(func(w *writer) string {
		mark := []string{"*", "**", "_", "__", "~~"}[w.random.IntN(5)]
		return []string{"", w.wide(), w.word()}[w.random.IntN(3)] + mark + []string{w.wide(), ""}[w.random.IntN(2)] + w.word() + mark + []string{"", w.wide(), " "}[w.random.IntN(3)]
	}), false},
	{"an address that ends in a sign", "changes", func(w *writer) string {
		return w.withBareSign([]string{"*", "_", "~", "**", "["}[w.random.IntN(5)], w.beside(w.phrase()))
	}, atPhrase(func(w *writer) string {
		address := "https://example.com/" + w.word() + []string{"_", "~", "._", "*", "_~", ""}[w.random.IntN(6)]
		return []string{address + " ", "<" + address + "> ", "[" + w.word() + "](" + address + ") ", "(" + address + ") ", "www.example.com/" + w.word() + "_ "}[w.random.IntN(5)]
	}), false},
	{"a sign left bare before a mark that stands behind it", "pieces", func(w *writer) string {
		marked := []string{"`" + w.word() + "`", "fo*ur* " + w.word(), "**" + w.word() + "**", "~~" + w.word() + "~~", "[" + w.word() + "](https://example.com/" + w.word() + ")", "<b>" + w.word() + "</b>"}
		return w.words(3) + " " + w.phrase() + " " + w.words(2) + " " + marked[w.random.IntN(len(marked))] + " " + w.words(3)
	}, atPhrase(func(w *writer) string {
		sign := []string{"`", "*", "_", "~~", "**", "[", "<", "``", "!["}[w.random.IntN(9)]
		needless := []string{"", "", `\!`, `\#`, `\,`, `\` + sign, `a\_b`}[w.random.IntN(7)]
		return strings.TrimSpace(needless + " " + sign + w.word())
	}), false},
	{"a paragraph with a nested list directly under it", "of a whole paragraph first in an item", func(w *writer) string {
		return "- " + w.cell() + "\n  - " + w.cell() + "\n  - " + w.cell() + "\n- " + w.cell() + "\n  1. " + w.cell()
	}, lineEnds, false},
	{"the first paragraph of an item with a box", "of a whole paragraph first in an item with a box", func(w *writer) string {
		return "- [ ] " + w.cell() + "\n- [x] " + w.cell() + "\n\n  " + w.cell() + "\n- [ ] " + w.cell() + "\n  - [x] " + w.cell()
	}, lineEnds, false},
	{"a later paragraph of an item", "of a whole paragraph later in an item", func(w *writer) string {
		return "1. " + w.cell() + "\n\n   " + w.cell() + "\n\n   " + w.cell() + "\n\n2. " + w.cell() + "\n\n   - " + w.cell() + "\n\n   " + w.cell()
	}, lineEnds, false},
	{"a paragraph of a quotation", "of a whole paragraph in a quotation", func(w *writer) string {
		return "> " + w.cell() + "\n>\n> " + w.cell() + "\n>\n> > " + w.cell()
	}, lineEnds, false},
	{"a paragraph of a typed block", "of a whole paragraph in another block", func(w *writer) string {
		return w.typedBlock(func(bool) string { return w.cell() })
	}, lineEnds, false},
	{"a whole cell", "of a whole paragraph in a cell", tableWith((*writer).cell), cellEnds(false), false},
	{"short paragraphs that stand several times", "pieces", func(w *writer) string {
		few := []string{w.word(), w.words(2), "**" + w.word() + "**", "x & y", "x y", "[" + w.word() + "](https://example.com/" + w.word() + ")"}
		one := func() string { return few[w.random.IntN(len(few))] }
		few = append(few, few[0]+" "+few[1], "`"+few[0]+"`", few[1]+".")
		switch w.random.IntN(4) {
		case 0:
			return w.table(func() (string, string) { return one(), one() })
		case 1:
			return ":::callout{#c7 kind=\"note\" title=\"" + few[0] + "\"}\n" + one() + "\n\n" + one() + "\n\n<p>\n" + few[0] + "\n</p>\n\n" + one() + "\n:::"
		case 2:
			return "> " + one() + "\n>\n> " + one() + "\n>\n> " + one() + "\n>\n> " + one()
		}
		return "- " + one() + "\n  - " + one() + "\n  - " + one() + "\n- " + one() + "\n\n  " + one() + "\n- " + one()
	}, nil, false},
	{"spellings that the file would not write", "changes", func(w *writer) string {
		return w.withBareSign([]string{"*", "**", "_", "__", "~~", "~"}[w.random.IntN(6)], w.beside(w.phrase()))
	}, atPhrase(func(w *writer) string { return w.turning([]string{"*", "**", "_", "__"}[w.random.IntN(4)], w.word()) }), true},
	{"an unusual character at the end of a paragraph", "changes", (*writer).withUnusualEnds, atUnusualEnds, false},
	{"an unusual character at the end of a paragraph, as it was typed", "changes", (*writer).withUnusualEnds, atUnusualEnds, true},
	{"what the file reads as the same but for spaces", "changes", (*writer).sameButForSpaces, atUnusualEnds, true},
}

// unusual are characters that Markdown writes otherwise at the beginning or the end of a paragraph, that are
// no letters, or that a comparison of texts can take for a blank.
var unusual = []string{
	"&#x20;", "&#x20;&#x20;", "&#x20; ", "&#32;", "&#x9;", "&nbsp;", "\u00a0", "&#xA0; ", "\u3000", "\u2028", "\u2029", "\u2003", "\u202f",
	"\ufeff", "&#xFEFF;", "\u200b", "\u200d", "\u00ad", "🙂", "👩‍💻", "e\u0301", "\u0301", "é", "—", "→", "“", "7", "0.", "-", "--", "+", "=", "==", "&", "&amp;",
	`\*`, `\_`, `\~`, "\\`", `\[`, `\]`, `\<`, `\>`, `\#`, `\|`, `\\`, `\&`, `\:`, `\-`, `\+`, `\.`, "::", "(", ")", "!", "/", "<br>", "[^note]",
}

// unusualOne is an unusual character, by itself or as it stands in bold, in code or in a link.
func (w *writer) unusualOne() string {
	one := unusual[w.random.IntN(len(unusual))]
	switch w.random.IntN(8) {
	case 0:
		return "**" + one + "**"
	case 1:
		return "`" + strings.NewReplacer("`", "", `\`, "").Replace(one) + " `"
	case 2:
		return "[" + one + "](https://example.com/" + w.word() + ")"
	case 3:
		return one + " " + unusual[w.random.IntN(len(unusual))]
	}
	return one
}

// withEnds puts two texts at the ends of some words, with a blank between or directly beside them, or in
// one mark with them.
func (w *writer) withEnds(before, after string) string {
	blank := func() string { return []string{" ", " ", ""}[w.random.IntN(3)] }
	words := w.words(2 + w.random.IntN(6))
	if w.random.IntN(6) == 0 {
		mark := []string{"**", "*", "~~"}[w.random.IntN(3)]
		return mark + before + blank() + words + blank() + after + mark
	}
	if before != "" {
		before += blank()
	}
	if after != "" {
		after = blank() + after
	}
	return before + words + after
}

// placedIn makes a block of some kind of paragraphs: by themselves, in cells, in items, in a quotation or
// in a typed block.
func (w *writer) placedIn(one func() string) string {
	switch w.random.IntN(6) {
	case 0, 1:
		return w.table(func() (string, string) { return one(), one() })
	case 2:
		return "- " + one() + "\n  - " + one() + "\n- " + one() + "\n\n  " + one()
	case 3:
		return "> " + one() + "\n>\n> " + one()
	case 4:
		return ":::callout{#c7 kind=\"note\" title=\"t\"}\n" + one() + "\n\n" + one() + "\n:::"
	}
	return one()
}

func (w *writer) withUnusualEnds() string {
	return w.placedIn(func() string {
		switch w.random.IntN(4) {
		case 0:
			return w.withEnds(w.unusualOne(), w.unusualOne())
		case 1:
			return w.withEnds("", w.unusualOne())
		case 2:
			return w.withEnds(w.unusualOne(), "")
		}
		return w.words(4)
	})
}

// sameButForSpaces makes one case of each thing that the file's function of this name leaves out: blanks at
// the ends, a mark on a blank or over the blanks beside it, a line break in code and line breaks at the end.
func (w *writer) sameButForSpaces() string {
	return w.placedIn(func() string {
		words, more := w.words(2), w.words(2)
		return []string{
			"&#x20; " + words + " " + more, words + " " + more + " &#x20;", "&#x20;" + words, words + "&#x20;",
			words + "** **" + more, words + "**&#x20;**" + more, "**&#x20;** " + words, words + " **&#x20;**",
			"**" + words + "&#x20;**" + more, "**&#x20;" + words + "** " + more, "~~" + words + "&#x20;~~ " + more, "[&#x20;" + words + "](https://example.com/a) " + more, "*" + words + "&#x20;*",
			"`" + w.word() + "&#10;" + w.word() + "` " + words, "`" + w.word() + "  " + w.word() + "` " + words, "` " + w.word() + " ` " + words, words + " ` " + w.word() + " `",
			words + "<br>", words + " <br><br>", words + "<br> &#x20;", "<br>" + words, "**" + words + "<br>**", words + " <br>" + more,
		}[w.random.IntN(23)]
	})
}

// atUnusualEnds changes what stands at an end of a paragraph: it takes away one character or a few, adds one,
// or changes the words beside it.
func atUnusualEnds(w *writer, op string, block *pmdoc.Node, text string) []oneChange {
	places := textblocksOf(block)
	if op == "upload blocks" && strings.HasPrefix(text, "|") {
		places = cellsOf(text)
	} else if op == "upload blocks" {
		places = nil
		for index, from := range lineStarts(text) {
			line := strings.TrimRight(lineOf(text, lineStarts(text), index), "\n")
			if size := len(line) - len(strings.TrimLeft(line, "-> ")); size < len(line) && !strings.HasPrefix(line, ":::") {
				places = append(places, span{from + size, from + len(line)})
			}
		}
	}
	if len(places) == 0 {
		return nil
	}
	at := places[w.random.IntN(len(places))]
	size := at.to - at.from
	few := min([]int{1, 1, 2, 3, 6, 8, 12}[w.random.IntN(7)], size)
	inner := at.from + w.random.IntN(size+1)
	switch w.random.IntN(8) {
	case 0:
		return []oneChange{{at.from, at.from + few, ""}}
	case 1:
		return []oneChange{{at.to - few, at.to, ""}}
	case 2:
		return []oneChange{{at.from, at.from, w.unusualOne() + []string{" ", ""}[w.random.IntN(2)]}}
	case 3:
		return []oneChange{{at.to, at.to, []string{" ", ""}[w.random.IntN(2)] + w.unusualOne()}}
	case 4:
		return []oneChange{{at.from, at.from + few, w.unusualOne()}}
	case 5:
		return []oneChange{{at.to - few, at.to, w.unusualOne()}}
	case 6:
		return []oneChange{{at.from, at.from, w.word() + " "}, {at.to, at.to, " " + w.word()}}
	}
	return []oneChange{{inner, inner, w.word()}}
}

func (w *writer) around(middle string) string {
	return w.words(w.random.IntN(6)+1) + " " + middle + " " + w.words(w.random.IntN(6)+1)
}

func (w *writer) cell() string {
	words := strings.Fields(w.words(3 + w.random.IntN(14)))
	for range w.random.IntN(3) {
		at := w.random.IntN(len(words))
		words[at] = []string{"`" + w.word() + "`", "**" + w.words(2) + "**", "*" + w.word() + "*", `\*` + w.word(), w.underscored()}[w.random.IntN(5)]
	}
	return strings.Join(words, " ")
}

func (w *writer) withMarkedEnd(open, closed string) string {
	marked := open + w.words(1+w.random.IntN(8)) + closed
	if w.random.IntN(2) == 0 {
		return marked + " " + w.words(1+w.random.IntN(8))
	}
	return w.words(1+w.random.IntN(8)) + " " + marked
}

func (w *writer) table(row func() (string, string)) string {
	rows := []string{"| " + w.word() + " | " + w.word() + " |", "| --- | --- |"}
	for range 1 + w.random.IntN(4) {
		left, right := row()
		rows = append(rows, "| "+left+" | "+right+" |")
	}
	return strings.Join(rows, "\n")
}

func tableWith(cell func(w *writer) string) func(w *writer) string {
	return func(w *writer) string {
		return w.table(func() (string, string) { return cell(w), cell(w) })
	}
}

func nested(first, rest string) func(w *writer) string {
	return func(w *writer) string {
		return first + strings.ReplaceAll(tableWith((*writer).cell)(w), "\n", "\n"+rest)
	}
}

// wide is a letter or a picture beyond ASCII.
func (w *writer) wide() string {
	return []string{"é", "🙂", "日", "ß", "—", "𝒳", "“"}[w.random.IntN(7)]
}

// turning puts a mark around words where its first sign may also close another one.
func (w *writer) turning(mark, words string) string {
	return []string{w.word() + mark + words + mark + w.word(), "~" + mark + words + mark, "(" + mark + `"` + words + `"` + mark + ")", `"` + mark + "`" + w.word() + "`" + mark + `"` + words}[w.random.IntN(4)]
}

// beside puts brackets, quotes, letters or nothing around words.
func (w *writer) beside(words string) string {
	around := [][2]string{{"(", ")"}, {`"`, `"`}, {"", ""}, {"~", ""}, {w.word(), ""}, {"", w.word()}}[w.random.IntN(6)]
	return around[0] + words + around[1]
}

// withBareSign puts words between others, with one of its signs alone before or after them.
func (w *writer) withBareSign(mark, words string) string {
	before, after := w.words(1+w.random.IntN(3))+" "+mark+w.words(1+w.random.IntN(3)), w.words(1+w.random.IntN(3))
	if w.random.IntN(3) == 0 {
		before, after = w.words(2+w.random.IntN(3)), w.words(1+w.random.IntN(3))+mark+" "+w.words(2)
	}
	text := before + " " + words + " " + after + " " + w.words(1+w.random.IntN(4))
	return []string{text, text, "- " + text + "\n- " + w.word(), "> " + text}[w.random.IntN(4)]
}

var phrases = regexp.MustCompile(`mark\d{5} [a-z]+`)

// atPhrase changes the lone words in a block that phrase made, or what stands directly beside them.
// One time of four it also brings a bare sign somewhere else.
func atPhrase(by func(w *writer) string) func(w *writer, op string, block *pmdoc.Node, text string) []oneChange {
	return func(w *writer, op string, block *pmdoc.Node, text string) []oneChange {
		words := phrases.FindString(text)
		at, end := strings.Index(text, words), len(text)
		if words == "" {
			return nil
		}
		if op == "edit blocks" {
			at = -1
			for _, p := range paragraphsIn(block, -1) {
				if place := strings.Index(p.flat, words); place >= 0 {
					at, end = p.start+p.unitsAt(place), p.start+p.unitsAt(len(p.flat))
				}
			}
			if at < 0 {
				return nil
			}
		}
		change := oneChange{at, at + len(words), by(w)}
		if w.random.IntN(3) == 0 {
			change.From = change.To
		}
		if op == "upload blocks" && w.random.IntN(3) == 0 {
			if closed := strings.IndexByte(text[change.To:], ')'); closed >= 0 {
				change.From = change.To + closed + 1
				change.To = change.From
			}
		}
		if w.random.IntN(4) > 0 {
			return []oneChange{change}
		}
		sign := " " + []string{"*", "**", "_", "__"}[w.random.IntN(4)] + w.word()
		return []oneChange{change, {end, end, sign}}
	}
}

// atLineEnds are texts that an upload puts at the beginning or at the end of a line, or for all of it.
var atLineEnds = []string{"\\", `\\`, "  ", " ", "", "[ ] ", "[x] ", "1. ", "# ", "- ", "> ", "***", "---", "===", ":::", "|", "[^note]", "[^none]", "[x]: https://example.com", "[x]", "`", "<!-- ", " -->", "<br>", "\t", "    "}

// lineEnds changes the first or the last letters of a paragraph, or all of them.
func lineEnds(w *writer, op string, block *pmdoc.Node, text string) []oneChange {
	lines := textblocksOf(block)
	if op == "upload blocks" {
		lines = nil
		for index, from := range lineStarts(text) {
			line := lineOf(text, lineStarts(text), index)
			if size := len(line) - len(strings.TrimLeft(line, "0123456789. ->[x]")); size < len(line) && !strings.HasPrefix(line, ":::") {
				lines = append(lines, span{from + size, from + len(strings.TrimRight(line, "\n"))})
			}
		}
	}
	if len(lines) == 0 {
		return nil
	}
	line, added := lines[w.random.IntN(len(lines))], atLineEnds[w.random.IntN(len(atLineEnds))]
	letters := min(w.random.IntN(8), line.to-line.from)
	switch w.random.IntN(5) {
	case 0:
		return []oneChange{{line.from, line.to, added}}
	case 1:
		return []oneChange{{line.from, line.from + letters, added + w.word()}}
	case 2:
		return []oneChange{{line.from, line.from, added}}
	case 3:
		return []oneChange{{line.to - letters, line.to, w.word() + added}}
	}
	return []oneChange{{line.to, line.to, added}}
}

// cellsOf gives the letters of each cell of a table's text, which stand between its upright lines.
func cellsOf(text string) []span {
	var out []span
	for at := 0; at < len(text); {
		end := len(text)
		if next := strings.IndexByte(text[at:], '\n'); next >= 0 {
			end = at + next
		}
		from := -1
		for place := at; place < end; place++ {
			if text[place] != '|' || text[place-min(place, 1)] == '\\' {
				continue
			}
			if from >= 0 && !strings.Contains(text[from:place], "---") {
				out = append(out, span{min(from+1, place), max(place-1, min(from+1, place))})
			}
			from = place + 1
		}
		at = end + 1
	}
	return out
}

// cellEnds changes the first or the last letters of one cell of a table with two cells in each row.
func cellEnds(last bool) func(w *writer, op string, block *pmdoc.Node, text string) []oneChange {
	return func(w *writer, op string, block *pmdoc.Node, text string) []oneChange {
		cells := cellsOf(text)
		if op == "edit blocks" {
			cells = textblocksOf(block)
		}
		if len(cells) < 4 {
			return nil
		}
		index := 2 + w.random.IntN(len(cells)-2)
		if last {
			index |= 1
		}
		cell := cells[min(index, len(cells)-1)]
		letters := min(w.random.IntN(12), cell.to-cell.from)
		if w.random.IntN(2) == 0 {
			letters = 0
		}
		added := w.newText()
		if w.random.IntN(2) == 0 {
			added = w.words(1 + w.random.IntN(3))
		}
		if last || w.random.IntN(3) > 0 {
			return []oneChange{{cell.to - letters, cell.to, []string{" ", ""}[w.random.IntN(2)] + added}}
		}
		return []oneChange{{cell.from, cell.from + letters, added + []string{" ", ""}[w.random.IntN(2)]}}
	}
}

// compareKinds compares the changes at each kind of place until enough stretches ended there, with
// the borders where the search puts them and where they do not belong.
func compareKinds(engine *mdengine.Engine, count int, seed uint64, show int, only string) {
	for index, one := range kinds {
		if !strings.Contains(one.name, only) {
			continue
		}
		for _, moved := range []bool{false, true} {
			sum := map[string]int{}
			for round := uint64(0); sum[one.where] < stretchesEach && round < 20; round++ {
				found := compareBlocks(engine, count, seed+uint64(index)*100+round, show, moved, &one)
				for name, value := range found {
					sum[name] += value
				}
			}
			fmt.Printf("KIND %s, borders moved %t: changes %d, from pieces %d, differ %d", one.name, moved, sum["changes"], sum["pieces"], sum["differ"])
			for _, name := range slices.Sorted(maps.Keys(sum)) {
				if name != "changes" && name != "pieces" && name != "differ" {
					fmt.Printf(", %s %d", name, sum[name])
				}
			}
			fmt.Println()
		}
	}
}
