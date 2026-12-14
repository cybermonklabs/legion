package pmdoc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode"
)

// Dispatch's Markdown writers, Go's Render and both Proof serializers (the live editor's
// `serialize` and the headless engine's `serialize-headless`), write each editor state below as
// Markdown that both readers, Go's Parse and the browser engine, read back as the editor's tree,
// as far as Markdown can hold it (asMarkdownHoldsIt), or as the tree a row names
// (writerTreeRow.read). The states are those of gen/editor-states.ts, under its names: each a seed
// and one edit a person makes in the live editor, built here in Go as the editor held them: the
// seed parsed, then the edit made on the tree. They are an item whose first paragraph is empty, or
// holds only hard breaks, before a paragraph that holds words, which each writer writes as `[]()`
// on the marker's line, a blank line and that paragraph, so that both readers read both paragraphs
// back in the item: a plain item, an emptied task and an emptied checked task, which keep their box
// before `[]()`, tight and spread, under each marker, at the top level, in a quote, as a sub-item,
// right after a table and under an empty item, and with two or three empty paragraphs or two
// paragraphs of hard breaks alone, each written as `[]()` of its own; an empty item that Enter
// leaves at the third or fourth list level, or under an item it empties, where a line of list
// markers alone must read as neither a rule nor code and each sublist must stay under its item; a
// task whose words are deleted before a block other than a paragraph, which reads back as a plain
// item holding that block;
// a line feed typed at the end of a paragraph in a quote, whose empty line must keep the quote's
// marker so that the quote does not end there; Shift+Enter at the end of a paragraph, a hard break
// no Markdown can end a block with, which is written as nothing, and a space or a tab typed after
// it, which both writers keep; a paragraph's final run of one to three hard breaks put in as
// nodes, after words or alone in the paragraph, in each container and alone in an item's first
// paragraph over another block of the item, the whole run written as nothing; a heading's final
// run of hard breaks, by Shift+Enter or as nodes, written as nothing, so that the heading stays one
// at its level; a block after a quote, a sublist ending in words or a table in a tight item, which
// must stay a block of the item rather than read as part of the block before it; a block after a
// sublist that ends in an empty item, in a spread item, which must stay a block of that item after
// the sublist, the empty item last in it, rather than read as outside the item; and the grid of
// block pairs in an item: a table, a quote, a sublist and a code block, each followed by each kind
// of block, in a tight and a spread item whose first paragraph holds words or is empty, at the top
// level and in a quote. A few rows also give the exact Markdown each writer writes.
//
// The compared tree is each node's type, text and order, each item's checked attribute, each
// ordered list's start (itemTree), each code block's language and each heading's level. Spread is
// left out, since Markdown holds an item's spread only as blank lines between its blocks, and the
// editor can hold spread true on an item of one block, as Enter leaves it. A block that would read
// as part of a quote, a sublist or a table right before it in a tight item is written after a blank
// line, which both readers read as the item's spread, so the rows that hold one assert that item's
// spread (writerTreeRow.goSpread). The three rows of an italic space and a bold-italic emoji name a
// fault of the live editor's writing that another change fixes (writerTreeRow.liveUnreadInGo):
// Go's reader does not read that writing back there, and the engine still does.
// Each row whose tree holds an item of the first class, the six trees the engine read from first
// writings of a task (named by their rows of the browser grid) among them, also asserts the second
// writing (holdsEmptyFirstParagraphBeforeAParagraph): Go's write validation takes each writer's
// writing, and each writer writes the engine's reading of its own writing as the same bytes again.
// The task whose first paragraph holds only the opening tag of a span, written as that grid's
// first writing, is a control held to the bytes each writer writes at main and to no tree
// (writerTreeRow.bytesOnly).
func TestBothWritersKeepTheEditorsTreeForBothReaders(t *testing.T) {
	t.Parallel()
	rows := writerTreeRows(t)
	docs := make([]string, len(rows))
	renderings := make([]string, len(rows))
	renderErrs := make([]error, len(rows))
	for index, row := range rows {
		encoded, err := row.doc.JSON()
		if err != nil {
			t.Fatalf("%s: the JSON of the tree: %v", row.name, err)
		}
		docs[index] = string(encoded)
		if row.asked != "" {
			docs[index] = row.asked
		}
		renderings[index], renderErrs[index] = Render(row.doc)
	}
	const liveWriter, headlessWriter = "the live Proof editor", "the headless Proof engine"
	proofWritings := func(liveDocs, headlessDocs []string) ([]string, []string) {
		// A missing live answer skips the test before it asks the headless writer, so record that
		// batch first: both writers then take one of engine-answers.sh's five generation rounds.
		if path := os.Getenv("PMDOC_ENGINE_QUESTIONS"); path != "" {
			recordEngineQuestions(t, path, "serialize-headless", headlessDocs)
		}
		return liveProofWritings(t, liveDocs), headlessProofWritings(t, headlessDocs)
	}
	// The witness's shared seeds join the batch after the rows' trees, with no row of their own.
	docs = append(docs, twoBuildSharedSeeds(t)...)
	live, headless := proofWritings(docs, docs)
	// The engine reads every row's writings in one batch: Go's, where Go renders the tree, then
	// both Proof writers'. firstWriting is the index of each row's first writing in that batch.
	writings := make([][]treeWriting, len(rows))
	firstWriting := make([]int, len(rows))
	markdowns := make([]string, 0, 3*len(rows))
	for index, row := range rows {
		if renderErrs[index] == nil {
			writings[index] = append(writings[index], treeWriting{"Go", renderings[index], row.goWrites, row.goSpread})
		}
		writings[index] = append(writings[index],
			treeWriting{liveWriter, live[index], row.proofWrites, row.proofSpread},
			treeWriting{headlessWriter, headless[index], row.proofWrites, row.proofSpread})
		firstWriting[index] = len(markdowns)
		for _, writing := range writings[index] {
			markdowns = append(markdowns, writing.markdown)
		}
	}
	readings := engineReadings(t, markdowns)
	// The browser writers' second writings, of the engine's reading of each of their own writings,
	// in one batch each: again holds each one's index in that batch, by the index of its first
	// writing.
	class := make([]bool, len(rows))
	again := make(map[int]int)
	var liveReadings, headlessReadings []string
	for index, row := range rows {
		class[index] = holdsEmptyFirstParagraphBeforeAParagraph(row.doc) || row.secondWriting
		if !class[index] {
			continue
		}
		for offset, writing := range writings[index] {
			at := firstWriting[index] + offset
			if writing.writer == "Go" || readings[at] == nil {
				continue
			}
			encoded, err := readings[at].JSON()
			if err != nil {
				t.Fatalf("%s: the JSON of the engine's reading of %q: %v", row.name, writing.markdown, err)
			}
			if writing.writer == liveWriter {
				again[at] = len(liveReadings)
				liveReadings = append(liveReadings, string(encoded))
			} else {
				again[at] = len(headlessReadings)
				headlessReadings = append(headlessReadings, string(encoded))
			}
		}
	}
	liveAgain, headlessAgain := proofWritings(liveReadings, headlessReadings)
	for index, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if err := renderErrs[index]; err != nil {
				t.Errorf("Go does not render the tree: %v", err)
			}
			want := row.read
			if want == nil {
				want = asMarkdownHoldsIt(row.doc)
			}
			for _, writing := range writings[index] {
				wanted := want
				if writing.writer != "Go" && row.proofRead != nil {
					wanted = row.proofRead
				}
				if writing.exact != "" && writing.markdown != writing.exact {
					t.Errorf("%s writes the tree as %q, want %q", writing.writer, writing.markdown, writing.exact)
				}
				if row.bytesOnly {
					continue
				}
				if class[index] {
					if _, err := ParseForWrite(writing.markdown, nil); err != nil {
						t.Errorf("%s writes the tree as %q, which Go's write validation refuses: %v", writing.writer, writing.markdown, err)
					}
				}
				if writing.writer == liveWriter && row.liveUnreadInGo != "" {
					t.Logf("%s writes the tree as %q, which Go's reader is not asked to read back: %s", writing.writer, writing.markdown, row.liveUnreadInGo)
					continue
				}
				if back, err := Parse(writing.markdown); err != nil {
					t.Errorf("%s writes the tree as %q, which Go does not read: %v", writing.writer, writing.markdown, err)
				} else {
					writing.check(t, "Go", back, wanted)
				}
			}
			if row.bytesOnly {
				return
			}
			for offset, writing := range writings[index] {
				wanted := want
				if writing.writer != "Go" && row.proofRead != nil {
					wanted = row.proofRead
				}
				at := firstWriting[index] + offset
				engine := readings[at]
				if engine == nil {
					t.Errorf("%s writes the tree as %q, which the engine does not read", writing.writer, writing.markdown)
					continue
				}
				writing.check(t, "the engine", engine, wanted)
				if !class[index] {
					continue
				}
				var second string
				switch writing.writer {
				case "Go":
					var err error
					if second, err = Render(engine); err != nil {
						t.Errorf("Go does not render the engine's reading of %q: %v", writing.markdown, err)
						continue
					}
				case liveWriter:
					second = liveAgain[again[at]]
				default:
					second = headlessAgain[again[at]]
				}
				if second != writing.markdown {
					t.Errorf("%s writes the tree as %q, and the engine's reading of that as %q", writing.writer, writing.markdown, second)
				}
				if _, err := ParseForWrite(second, nil); err != nil {
					t.Errorf("%s writes the engine's reading as %q, which Go's write validation refuses: %v", writing.writer, second, err)
				}
			}
		})
	}
}

// The rows hold the class's whole product, which the writer record and gen/editor-states.ts hold
// too: an item that opens with a paragraph of one hard break alone or with two empty paragraphs
// before After, as a plain item, an emptied task and an emptied checked task, under each marker,
// at the top level and in a quote, tight and spread, each row named by those five coordinates.
func TestTheClassProductIsWrittenOut(t *testing.T) {
	t.Parallel()
	names := map[string]bool{}
	for _, row := range writerTreeRows(t) {
		names[row.name] = true
	}
	for _, opening := range []string{"a first paragraph of one hard break alone, ", "two empty paragraphs, "} {
		for _, kind := range []string{"a plain item", "an emptied task", "an emptied checked task"} {
			for _, marker := range []string{"`-`", "`*` right after a `-` list", "`1.`"} {
				for _, place := range []string{"top level", "in a quote"} {
					for _, spread := range []string{"tight", "spread"} {
						name := "an empty first paragraph before After: " + opening + kind + " under " + marker + ", " + place + ", " + spread
						if !names[name] {
							t.Errorf("no row is named %q", name)
						}
					}
				}
			}
		}
	}
}

// Go's Render writes each row of TestBothWritersKeepTheEditorsTreeForBothReaders whose tree holds
// an item of the class as the bytes the row gives, where it gives them, which Go's write validation
// takes and reads back as the row's tree, a task with its checked state among them, and which Go
// writes again as the same bytes. That test also asks the browser writers, whose writings it reads
// from testdata/engine-answers.json, so it can hold Go's writing to the class only once those
// answers are generated again; this one holds Go alone.
func TestGoWritesEachRowOfTheClassAsItsTree(t *testing.T) {
	t.Parallel()
	for _, row := range writerTreeRows(t) {
		if row.bytesOnly || !holdsEmptyFirstParagraphBeforeAParagraph(row.doc) {
			continue
		}
		t.Run(row.name, func(t *testing.T) {
			markdown := mustRender(t, row.doc)
			if row.goWrites != "" && markdown != row.goWrites {
				t.Errorf("Render = %q, want %q", markdown, row.goWrites)
			}
			back, err := ParseForWrite(markdown, nil)
			if err != nil {
				t.Fatalf("ParseForWrite(%q): %v", markdown, err)
			}
			want := row.read
			if want == nil {
				want = asMarkdownHoldsIt(row.doc)
			}
			treeWriting{writer: "Go", markdown: markdown}.check(t, "Go", back, want)
			if again := mustRender(t, back); again != markdown {
				t.Errorf("Render(ParseForWrite(%q)) = %q", markdown, again)
			}
		})
	}
}

// An upload of an italic space then a bold x, its two delimiter runs written fused, is taken and
// stores the italic mark on the space alone and the bold mark on x alone. The row "an italic space
// before bold x" of TestBothWritersKeepTheEditorsTreeForBothReaders writes that tree in all three
// writers and reads each writing back in both readers.
func TestAnUploadOfAnItalicSpaceThenABoldXStoresBothMarks(t *testing.T) {
	t.Parallel()
	const markdown = "*&#32;***&#120;**\n"
	emphasis := Mark{Type: "emphasis", Attrs: MarkAttrs{Core: EmphasisAttrs{Marker: Some("*")}}}
	strong := Mark{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some("*")}}}
	want := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
		{Type: "text", Text: " ", Marks: []Mark{emphasis}},
		{Type: "text", Text: "x", Marks: []Mark{strong}},
	}}}}
	got, err := ParseForWrite(markdown, nil)
	if err != nil {
		t.Fatalf("ParseForWrite(%q): %v", markdown, err)
	}
	if !got.Equal(want) {
		g, _ := got.JSON()
		w, _ := want.JSON()
		t.Fatalf("ParseForWrite(%q)\n got: %s\nwant: %s", markdown, g, w)
	}
}

// A tab under bold whose stored bold also holds the word before it is written with `*`, as a space
// inside a mark that also holds words is (spaceOnlyMark), and a tab whose bold holds the tab alone
// keeps the underscores chooseDelimiters writes, in a paragraph, a quote and a list item. The first
// tree is bold x (`*`), bold-italic `!` (bold `_`, italic `*`), bold-italic `d` (bold `*`, italic
// `_`) and the tab under bold (`*`). Render merges `!` and `d`, whose marks differ only in their
// markers, into one text that carries the marks of `!`, and that text's end keeps the bold of `d`
// (runEnds), which the tab's bold continues, so the tab is a space inside a mark that also holds
// words. The control stores `!!` as one run under the marks of `!`, so the tree Render writes is
// the first one's but for that end, and the tab's bold holds the tab alone. Each writing reads back
// in Go's reader as the tree, and the layout's splice of the block and the exchange write it as
// Render does. Only Go's writer is asked: how the browser writers write a space at the edge of a
// mark is not part of this rule.
func TestATabUnderABoldThatAlsoHoldsAMergedWordIsWrittenWithAsterisks(t *testing.T) {
	t.Parallel()
	for _, tree := range []struct {
		name  string
		nodes func() []*Node
		// line is the paragraph's line as Go writes it, after the container's markers.
		line string
	}{
		{"the tab's bold also holds d", func() []*Node { return mergedTailThenTab("d") }, "**&#120;*****!&#100;*****&#9;**"},
		{"the tab's bold holds the tab alone", func() []*Node {
			return []*Node{textNode("!!", []Mark{strongMark("_"), emphasisMark("*")}), textNode("\t", []Mark{strongMark("*")})}
		}, "***!!***__&#9;__"},
	} {
		for _, container := range inlineContainers {
			t.Run(tree.name+", in "+container.name, func(t *testing.T) {
				t.Parallel()
				doc := holdingInline(t, container.seed, tree.nodes())
				want := container.markers + tree.line + "\n"
				got, err := Render(doc)
				if err != nil {
					t.Fatalf("Render: %v", err)
				}
				if got != want {
					t.Errorf("Render writes the tree as %q, want %q", got, want)
				}
				back, err := Parse(got)
				if err != nil {
					t.Fatalf("Parse(%q): %v", got, err)
				}
				treeWriting{writer: "Go", markdown: got}.check(t, "Go", back, asMarkdownHoldsIt(doc))
				spliceBeforeAParagraph(t, container.seed, tree.nodes())
				if exchange := renderExchangeForTest(t, doc); !strings.Contains(exchange, tree.line) {
					t.Errorf("the exchange writes the paragraph otherwise than %q:\n%s", tree.line, exchange)
				}
			})
		}
	}
}

// An emoji right after a delimiter run that closes a mark with punctuation before it is written as
// itself, not as a character reference, where the run of touching marks around it holds no text of
// spaces or tabs alone that closesBeforeAstralPunctuation counts. The first tree is bold `!`, an
// italic emoji and `x`: the bold closes after `!`, and both marks hold words. The second is the
// tree `*Use **Ctrl** **C!**😀 to copy*` reads as: italic `Use `, bold-italic `Ctrl`, an italic
// space, bold-italic `C!` and italic `😀 to copy`. The bold closes after `!`, and the space stands
// between words inside all its marks' runs. Each is written in a paragraph, a quote and a list
// item, and Go's writing holds the emoji and neither of its character references.
func TestAnEmojiAfterARunOfMarksThatHoldWordsIsWrittenAsItself(t *testing.T) {
	t.Parallel()
	italic := func(value string) *Node { return textNode(value, []Mark{emphasisMark("*")}) }
	boldItalic := func(value string) *Node { return textNode(value, []Mark{strongMark("*"), emphasisMark("*")}) }
	for _, tree := range []struct {
		name  string
		nodes func() []*Node
	}{
		{"bold !, an italic emoji and x", func() []*Node {
			return []*Node{textNode("!", []Mark{strongMark("*")}), italic("😀"), textNode("x", nil)}
		}},
		{"an italic space between bold-italic words, then an italic emoji after bold-italic C!", func() []*Node {
			return []*Node{italic("Use "), boldItalic("Ctrl"), italic(" "), boldItalic("C!"), italic("😀 to copy")}
		}},
	} {
		for _, container := range inlineContainers {
			t.Run(tree.name+", in "+container.name, func(t *testing.T) {
				t.Parallel()
				got, err := Render(holdingInline(t, container.seed, tree.nodes()))
				if err != nil {
					t.Fatalf("Render: %v", err)
				}
				if !strings.Contains(got, "😀") || strings.Contains(got, "&#128512;") || strings.Contains(got, "&#x1F600;") {
					t.Errorf("Render writes the tree as %q, want the emoji itself and no character reference for it", got)
				}
			})
		}
	}
}

// The end of a text Render merges from runs whose markers differ (runEnds) outlives each copy
// asWritten and the heading writer make of that text: a U+0000 in it, written as U+FFFD in a copy
// (charactersWrittenTree); a line feed in it, after which it is written in pieces around a hard break
// (writtenLineBreaks); and a heading that holds a hard break, whose lines are written setext at
// level 2 and whose break is written as a space at level 3 (hardBreaksAsSpaces). Each tree is built
// on mergedTailThenTab, the tab's bold holding `d`, so the tab is a space inside a mark that also
// holds words and no writing of it holds an underscore. The layout's splice writes each block as
// Render does, the exchange writes no underscore either, and the U+0000 is written as the same tree
// holding U+FFFD in its place is, which asWritten copies nothing of.
func TestTheEndOfAMergedTextOutlivesEachCopyOfIt(t *testing.T) {
	t.Parallel()
	hardBreak := func() *Node {
		return &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}
	}
	for _, tree := range []struct {
		name, seed string
		nodes      func() []*Node
		// same, where set, is a tree Render writes as it writes nodes.
		same func() []*Node
		// exchanged is whether the exchange can hold the tree, which it cannot with a U+0000.
		exchanged bool
	}{
		{"a U+0000 at the merged text's end", "X\n", func() []*Node { return mergedTailThenTab("d\x00") },
			func() []*Node { return mergedTailThenTab("d\uFFFD") }, false},
		{"a line feed in the merged text", "X\n", func() []*Node { return mergedTailThenTab("a\nd") }, nil, true},
		{"a level 2 heading holding a hard break", "## X\n", func() []*Node {
			return append(mergedTailThenTab("d"), hardBreak(), textNode("y", nil))
		}, nil, true},
		{"a level 3 heading holding a hard break", "### X\n", func() []*Node {
			return append(mergedTailThenTab("d"), hardBreak(), textNode("y", nil))
		}, nil, true},
	} {
		t.Run(tree.name, func(t *testing.T) {
			t.Parallel()
			doc := holdingInline(t, tree.seed, tree.nodes())
			got, err := Render(doc)
			if err != nil {
				t.Fatalf("Render: %v", err)
			}
			if strings.Contains(got, "_") {
				t.Errorf("Render writes the tree as %q, with an underscore", got)
			}
			if tree.same != nil {
				same, err := Render(holdingInline(t, tree.seed, tree.same()))
				if err != nil {
					t.Fatalf("Render: %v", err)
				}
				if got != same {
					t.Errorf("Render writes the tree as %q, and the same tree holding U+FFFD as %q", got, same)
				}
			}
			spliceBeforeAParagraph(t, tree.seed, tree.nodes())
			if !tree.exchanged {
				return
			}
			if exchange := renderExchangeForTest(t, doc); strings.Contains(exchange, "_&#9;_") {
				t.Errorf("the exchange writes the tab's bold with underscores:\n%s", exchange)
			}
		})
	}
}

// The end of a code text Render merges from runs whose bold markers differ outlives the split of
// that text at a `|` after an odd run of backslashes in a table cell (codePipesOutOfCode): the piece
// written last takes over the end, the code's text after the `|` or the `|` itself, which loses the
// code's mark. The space after the code is under the bold the end holds, so it is a space inside a
// mark that also holds words, and the row writes no underscore. The layout's splice writes the table
// as Render does, the exchange writes the cell's paragraph with no underscore either, and the scan
// of the stored cell for such code (TableCodePipes) names the one span it names without run ends.
func TestTheEndOfAMergedCodeTextOutlivesItsSplitInATableCell(t *testing.T) {
	t.Parallel()
	code := Mark{Type: "inlineCode"}
	for _, cell := range []struct {
		name, first, last, held string
	}{
		{"the code goes on after the `|`", "a\\|b", "c", "a\\|b"},
		{"the code ends in the `|`", "a", "b\\|", "b\\|"},
	} {
		t.Run(cell.name, func(t *testing.T) {
			t.Parallel()
			cellNodes := []*Node{
				textNode(cell.first, []Mark{strongMark("_"), code}),
				textNode(cell.last, []Mark{strongMark("*"), code}),
				textNode(" ", []Mark{strongMark("*")}),
			}
			doc := holdingInline(t, "| X |\n| - |\n| c |\n", cellNodes)
			got, err := Render(doc)
			if err != nil {
				t.Fatalf("Render: %v", err)
			}
			if strings.Contains(got, "_") {
				t.Errorf("Render writes the table as %q, with an underscore", got)
			}
			spliceBeforeAParagraph(t, "| X |\n| - |\n| c |\n", cellNodes)
			if exchange := renderExchangeForTest(t, doc); strings.Contains(exchange, "_&#32;_") {
				t.Errorf("the exchange writes the space's bold with underscores:\n%s", exchange)
			}
			pipes, err := TableCodePipes(doc.Children[0])
			if err != nil {
				t.Fatalf("TableCodePipes: %v", err)
			}
			if len(pipes) != 1 || pipes[0].Code != cell.held {
				t.Errorf("TableCodePipes names %+v, want the one span %q", pipes, cell.held)
			}
		})
	}
}

// spliceBeforeAParagraph asserts that the layout's splice writes the block seed holds, with nodes
// in the textblock that holds its X, as the whole render writes it, a paragraph after the block:
// Splice declines a document of one block (G2).
func spliceBeforeAParagraph(t *testing.T, seed string, nodes []*Node) {
	t.Helper()
	seed += "\nY\n"
	spliceCase(t, "the block written again", holdingInline(t, seed, []*Node{textNode("X", nil)}), map[int]*Node{0: holdingInline(t, seed, nodes).Children[0]}, true)
}

// strongMark is a strong mark storing marker, as a transaction can set it.
func strongMark(marker string) Mark {
	return Mark{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some(marker)}}}
}

// emphasisMark is an emphasis mark storing marker, as a transaction can set it.
func emphasisMark(marker string) Mark {
	return Mark{Type: "emphasis", Attrs: MarkAttrs{Core: EmphasisAttrs{Marker: Some(marker)}}}
}

// mergedTailThenTab is bold x (`*`), bold-italic `!` (bold `_`, italic `*`), bold-italic d (bold
// `*`, italic `_`) and a tab under bold (`*`), the tab's bold continuing d's.
func mergedTailThenTab(d string) []*Node {
	return []*Node{
		textNode("x", []Mark{strongMark("*")}),
		textNode("!", []Mark{strongMark("_"), emphasisMark("*")}),
		textNode(d, []Mark{strongMark("*"), emphasisMark("_")}),
		textNode("\t", []Mark{strongMark("*")}),
	}
}

// holdingInline is seed, read with block ids, with the children of the textblock that holds its X
// set to nodes (setInline).
func holdingInline(t *testing.T, seed string, nodes []*Node) *Node {
	t.Helper()
	doc, err := ParseWithBlockIDs(seed, counterBlockIDs())
	if err != nil {
		t.Fatalf("ParseWithBlockIDs(%q): %v", seed, err)
	}
	setInline(nodes)(t, doc)
	return doc
}

// setInline is the edit that sets the children of the textblock that holds the document's X to
// nodes.
func setInline(nodes []*Node) treeEdit {
	return func(t *testing.T, doc *Node) {
		t.Helper()
		path := wordPath(t, doc, "X")
		path[len(path)-2].Children = nodes
	}
}

// inlineContainers is the containers a paragraph set with setInline stands in: each with its seed,
// whose X is that paragraph's, and the markers Go writes before the paragraph's line.
var inlineContainers = []struct{ name, seed, markers string }{
	{"a paragraph", "X\n", ""},
	{"a quote", "> X\n", "> "},
	{"a list item", "- X\n", "- "},
}

// spreadWant is what a test asserts of the spread one item reads back with
// (itemHoldingBlockAfterContainer).
type spreadWant int

const (
	// spreadUnasserted asserts nothing.
	spreadUnasserted spreadWant = iota
	// readsSpread asserts that the item reads back spread: its writer writes a blank line between
	// the block and the one after it, which both readers read as spread.
	readsSpread
	// readsTight asserts that the item reads back tight.
	readsTight
)

// writerTreeRow is one editor state of TestBothWritersKeepTheEditorsTreeForBothReaders.
type writerTreeRow struct {
	name string
	// doc is the tree the editor held.
	doc *Node
	// asked, where set, is the document JSON the browser writers are asked to write in place of
	// doc's: a seed of cmd/dispatch's two-build witness, spelled as that test looks up its writings,
	// which doc's own JSON spells with attributes the seed leaves out.
	asked string
	// read, where set, is the tree every writer's Markdown reads back as, in place of doc as
	// Markdown holds it: where a paragraph written as nothing reads back as no paragraph at all, and
	// for each row of the class of an item's empty first paragraph before a paragraph, written out
	// by hand.
	read *Node
	// bytesOnly makes the row assert only the exact Markdown each writer writes (goWrites and
	// proofWrites), and no reading of it.
	bytesOnly bool
	// secondWriting makes a row outside the class assert the second writing too: an R8 tree, whose
	// code lines of only spaces or tabs each writer must write so that it writes the engine's
	// reading of them the same again.
	secondWriting bool
	// proofRead is the browser writers' expected tree where Milkdown moves an edge space out of a
	// mark holding words. Go keeps that mark, so its expected tree is still read, or doc as
	// Markdown holds it.
	proofRead *Node
	// goWrites and proofWrites are the exact Markdown Go's Render and the Proof editor write for
	// doc, compared where set.
	goWrites, proofWrites string
	// goSpread and proofSpread are the spread the item itemHoldingBlockAfterContainer finds reads
	// back with from Go's and from the Proof editor's Markdown.
	goSpread, proofSpread spreadWant
	// liveUnreadInGo, where set, is why the live Proof editor's Markdown is not read back in Go's
	// reader: a fault of that writer that another change fixes. The engine still reads it back, and
	// Go's reader still reads back the other writers' Markdown.
	liveUnreadInGo string
}

// treeWriting is the Markdown one writer writes for a row's tree, with what the row asserts of it.
type treeWriting struct {
	writer, markdown, exact string
	spread                  spreadWant
}

// check asserts that reader reads writing back as want, which is the tree its writer wrote as
// Markdown holds it, and that the item itemHoldingBlockAfterContainer finds reads back with the
// spread the row asserts.
func (writing treeWriting) check(t *testing.T, reader string, reading, want *Node) {
	t.Helper()
	for _, kind := range []string{"hr", "code_block"} {
		if read, held := countNodes(reading, kind), countNodes(want, kind); read > held {
			t.Errorf("%s writes the tree as %q, which %s reads back with %d %s nodes where the tree holds %d", writing.writer, writing.markdown, reader, read, kind, held)
		}
	}
	if got, wantTree := itemTreeOf(reading), itemTreeOf(want); !reflect.DeepEqual(got, wantTree) {
		t.Errorf("%s writes the tree as %q, which %s reads back as\n\t%s\nwant\n\t%s", writing.writer, writing.markdown, reader, got, wantTree)
	}
	if got, wantMarks := textMarkTypes(reading), textMarkTypes(want); !reflect.DeepEqual(got, wantMarks) {
		t.Errorf("%s writes the tree as %q, which %s reads back with text marks %v, want %v", writing.writer, writing.markdown, reader, got, wantMarks)
	}
	if got, wantLanguages := codeLanguages(reading), codeLanguages(want); !slices.Equal(got, wantLanguages) {
		t.Errorf("%s writes the tree as %q, which %s reads back with code languages %q, want %q", writing.writer, writing.markdown, reader, got, wantLanguages)
	}
	if got, wantLevels := headingLevels(reading), headingLevels(want); !slices.Equal(got, wantLevels) {
		t.Errorf("%s writes the tree as %q, which %s reads back with heading levels %v, want %v", writing.writer, writing.markdown, reader, got, wantLevels)
	}
	if writing.spread == spreadUnasserted {
		return
	}
	item := itemHoldingBlockAfterContainer(reading)
	if item == nil {
		t.Errorf("%s writes the tree as %q, which %s reads back with no item holding a table, a quote or a list before another block", writing.writer, writing.markdown, reader)
		return
	}
	if spread, wantSpread := listSpread(item).Value(), writing.spread == readsSpread; spread != wantSpread {
		t.Errorf("%s writes the tree as %q, which %s reads back with the item holding a block after a table, a quote or a list spread %v, want %v", writing.writer, writing.markdown, reader, spread, wantSpread)
	}
}

// textMarkTypes is each text's mark types in document order. itemTree checks their text and
// placement; this also detects a writer dropping a space's bold or italic mark.
func textMarkTypes(node *Node) [][]string {
	var texts [][]string
	Walk(node, func(each *Node) bool {
		if each.Type == "text" {
			var marks []string
			for _, mark := range each.Marks {
				marks = append(marks, mark.Type)
			}
			slices.Sort(marks)
			texts = append(texts, marks)
		}
		return true
	})
	return texts
}

// countNodes is the number of nodes of type kind at or under node.
func countNodes(node *Node, kind string) int {
	count := 0
	Walk(node, func(each *Node) bool {
		if each.Type == kind {
			count++
		}
		return true
	})
	return count
}

// codeLanguages is the language of each code block at or under node, in document order, with an
// absent or null language as the empty one: the attribute itemTree leaves out.
func codeLanguages(node *Node) []string {
	var languages []string
	Walk(node, func(each *Node) bool {
		if each.Type == "code_block" {
			language, _ := attrsOf[CodeBlockAttrs](each.Attrs.Core).Language.Get()
			languages = append(languages, language)
		}
		return true
	})
	return languages
}

// headingLevels is the level of each heading at or under node, in document order: the attribute
// itemTree leaves out.
func headingLevels(node *Node) []int {
	var levels []int
	Walk(node, func(each *Node) bool {
		if each.Type == "heading" {
			levels = append(levels, HeadingLevel(each))
		}
		return true
	})
	return levels
}

func ancestorSpreadRows(t *testing.T) []writerTreeRow {
	t.Helper()
	ordered := func(start float64, items ...*Node) *Node {
		return &Node{Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(start), Spread: Some(false)}}, Children: items}
	}
	var rows []writerTreeRow
	for _, tail := range []struct {
		name, seed, goWrites, proofWrites string
		read                              *Node
	}{
		{"code", "```text\nx\n```\n", "```text\nx\n```\n", "```text\nx\n```\n",
			&Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Some("text")}}, Children: []*Node{{Type: "text", Text: "x"}}}},
		{"empty list", "- Z\n", "- \n", "*\n", bulletList(false, listItem(false, paragraph("")))},
		{"h1 with an internal hard break", "h\\\nend\n===\n", "h\\\nend\n===\n", "h\\\nend\n===\n",
			&Node{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{Level: Some(1.0)}}, Children: []*Node{
				{Type: "text", Text: "h"}, {Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}, {Type: "text", Text: "end"},
			}}},
	} {
		for _, place := range []string{"bullet", "quoted", "two ordered ancestors"} {
			var checked any
			box, run := "", 2
			switch place {
			case "quoted":
				checked, box, run = true, "[x] ", 3
			case "two ordered ancestors":
				checked, box = false, "[ ] "
			}
			opening := "X\n\n   Y"
			edits := []treeEdit{deleting("X"), deleting("Y")}
			paragraphs := []*Node{paragraph(""), paragraph("")}
			if run == 3 {
				opening += "\n\n   V"
				edits = []treeEdit{insertingBreaks("X", 1, true, noSoftBreak), deleting("Y"), insertingBreaks("V", 2, true, noSoftBreak)}
				paragraphs = append(paragraphs, paragraph(""))
			}
			if tail.name == "empty list" {
				edits = append(edits, deleting("Z"))
			}
			inner := "2. " + box + opening + "\n\n" + indented(tail.seed, 3)
			links := "2. " + box + strings.Repeat("[]()\n\n   ", run-1) + "[]()\n\n"
			seed := "- outer\n\n" + indented(inner, 2) + "\n  outside\n"
			gap := "\n"
			if tail.name == "empty list" {
				gap = ""
			}
			goWrites := "- outer\n\n" + indented(links+indented(tail.goWrites, 3), 2) + gap + "  outside\n"
			proofWrites := "* outer\n\n" + indented(links+indented(tail.proofWrites, 3), 2) + gap + "  outside\n"
			read := &Node{Type: "doc", Children: []*Node{bulletList(false, listItem(false,
				paragraph("outer"), ordered(2, taskItem(checked, append(paragraphs, cloneNode(tail.read))...)), paragraph("outside")))}}
			controlInner := "2. " + box + opening + "\n"
			if tail.name != "code" {
				controlInner += "\n"
			}
			goControl := "- outer\n\n" + indented(controlInner+indented(tail.goWrites, 3), 2) + "  outside\n"
			proofControl := "* outer\n\n" + indented(controlInner+indented(tail.proofWrites, 3), 2) + "  outside\n"
			if place == "quoted" {
				seed, goWrites, proofWrites = quoted(seed), quoted(goWrites), quoted(proofWrites)
				goControl, proofControl = quoted(goControl), quoted(proofControl)
				read = &Node{Type: "doc", Children: []*Node{{Type: "blockquote", Children: read.Children}}}
			} else if place == "two ordered ancestors" {
				wrap := func(markdown, marker, last string) string {
					markdown = strings.Replace(markdown, marker+" outer", "2. outer", 1)
					markdown = strings.ReplaceAll(markdown, "\n  ", "\n   ")
					return "1. top\n\n" + indented(markdown, 3) + last
				}
				seed = wrap(seed, "-", "\n   end\n")
				goWrites = wrap(goWrites, "-", "\n   end\n")
				proofWrites = wrap(proofWrites, "*", "\n   end\n")
				goControl, proofControl = wrap(goControl, "-", "\n   end\n"), wrap(proofControl, "*", "\n   end\n")
				read = &Node{Type: "doc", Children: []*Node{ordered(1, listItem(false, paragraph("top"),
					ordered(2, read.Children[0].Children...), paragraph("end")))}}
			}
			doc, err := ParseWithBlockIDs(seed, counterBlockIDs())
			if err != nil {
				t.Fatalf("ParseWithBlockIDs(%q): %v", seed, err)
			}
			control := cloneNode(doc)
			if tail.name == "empty list" {
				deleting("Z")(t, control)
			}
			tightening(t, control)
			rows = append(rows, writerTreeRow{name: "ancestor spread control: " + tail.name + ", " + place, doc: control,
				bytesOnly: true, goWrites: goControl, proofWrites: proofControl})
			for _, edit := range edits {
				edit(t, doc)
			}
			tightening(t, doc)
			rows = append(rows, writerTreeRow{name: "ancestor spread: " + tail.name + ", " + place,
				doc: doc, read: read, goWrites: goWrites, proofWrites: proofWrites})
		}
	}
	for _, inQuote := range []bool{false, true} {
		seed := "- W\n  - X\n\n    Y\n\n  After\n"
		goWrites, proofWrites := "- - []()\n\n    []()\n\n  After\n", "* * []()\n\n    []()\n\n  After\n"
		where := "at top level"
		read := &Node{Type: "doc", Children: []*Node{bulletList(false,
			listItem(false, paragraph(""), bulletList(false, listItem(false, paragraph(""), paragraph(""))), paragraph("After")))}}
		if inQuote {
			seed, goWrites, proofWrites, where = quoted(seed), quoted(goWrites), quoted(proofWrites), "in a quote"
			read = &Node{Type: "doc", Children: []*Node{{Type: "blockquote", Children: read.Children}}}
		}
		doc, err := ParseWithBlockIDs(seed, counterBlockIDs())
		if err != nil {
			t.Fatal(err)
		}
		for _, word := range []string{"W", "X", "Y"} {
			deleting(word)(t, doc)
		}
		tightening(t, doc)
		rows = append(rows, writerTreeRow{name: "ancestor spread: an empty outer item " + where,
			doc: doc, read: read, goWrites: goWrites, proofWrites: proofWrites})
		seed = "- outer\n\n  2. X\n\n  outside\n"
		goWrites, proofWrites = "- outer\n\n  2. \n  outside\n", "* outer\n\n  2.\n  outside\n"
		if inQuote {
			seed, goWrites, proofWrites = quoted(seed), quoted(goWrites), quoted(proofWrites)
		}
		doc, err = ParseWithBlockIDs(seed, counterBlockIDs())
		if err != nil {
			t.Fatal(err)
		}
		deleting("X")(t, doc)
		tightening(t, doc)
		rows = append(rows, writerTreeRow{name: "ancestor spread control: an ordered empty item " + where,
			doc: doc, bytesOnly: true, goWrites: goWrites, proofWrites: proofWrites})
	}
	for _, start := range []int{1, 2} {
		gap := ""
		if start == 2 {
			gap = "\n"
		}
		seed := fmt.Sprintf("- outer\n\n  %d. X\n\n     After\n\n     ```text\n     x\n     ```\n\n  outside\n", start)
		doc, err := ParseWithBlockIDs(seed, counterBlockIDs())
		if err != nil {
			t.Fatal(err)
		}
		deleting("X")(t, doc)
		tightening(t, doc)
		goWrites := fmt.Sprintf("- outer\n%s  %d. []()\n\n     After\n\n     ```text\n     x\n     ```\n%s  outside\n", gap, start, gap)
		rows = append(rows, writerTreeRow{
			name: fmt.Sprintf("ancestor spread: a nonempty second paragraph, sublist starts at %d", start),
			doc:  doc, goWrites: goWrites, proofWrites: "*" + goWrites[1:],
			read: &Node{Type: "doc", Children: []*Node{bulletList(false, listItem(false,
				paragraph("outer"), ordered(float64(start), listItem(false, paragraph(""), paragraph("After"),
					&Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Some("text")}}, Children: []*Node{{Type: "text", Text: "x"}}})), paragraph("outside")))}},
		})
	}
	return rows
}

// holdsEmptyFirstParagraphBeforeAParagraph reports whether node holds, at or under it, a list item
// whose first child is a paragraph that holds nothing but hard breaks, if anything, and whose second
// child is a paragraph, empty or not: the class each writer writes as `[]()` on the marker's line.
// It reads the tree as the editor held it, with none of the writers' own predicates, so that a
// writer that leaves an item of the class out of its rule still meets the second writing's
// assertion.
func holdsEmptyFirstParagraphBeforeAParagraph(node *Node) bool {
	return opensTheClass(node) || slices.ContainsFunc(node.Children, holdsEmptyFirstParagraphBeforeAParagraph)
}

// opensTheClass reports whether node itself is a list item of the class: its first child a
// paragraph that holds nothing but hard breaks, if anything, and its second a paragraph.
func opensTheClass(node *Node) bool {
	return node.Type == "list_item" && len(node.Children) > 1 && node.Children[0].Type == "paragraph" && node.Children[1].Type == "paragraph" &&
		!slices.ContainsFunc(node.Children[0].Children, func(child *Node) bool { return child.Type != "hardbreak" })
}

// itemHoldingBlockAfterContainer is the first list item at or under node, in document order, that
// holds a table, a quote, a list or a footnote definition followed by another block: the item
// whose spread a blank line between the two decides.
func itemHoldingBlockAfterContainer(node *Node) *Node {
	if node.Type == "list_item" {
		for _, child := range node.Children[:max(len(node.Children)-1, 0)] {
			if child.Type == "table" || child.Type == "blockquote" || isList(child) || child.Type == "footnote_definition" {
				return node
			}
		}
	}
	for _, child := range node.Children {
		if item := itemHoldingBlockAfterContainer(child); item != nil {
			return item
		}
	}
	return nil
}

// asMarkdownHoldsIt is doc as Markdown can hold it, which is the tree both readers read back from
// either writer's Markdown. CommonMark has no form for a hard break at the end of a block, and takes
// the whitespace off a paragraph's end, so each paragraph and each heading loses its trailing hard
// breaks, and each paragraph then the whitespace at the end of its last text (a line feed typed as
// text), and that text where nothing is left of it, but for a text of U+0020 spaces or U+0009 tabs
// alone, which the writers keep as character references. Every empty paragraph is kept: one that
// a writer writes as nothing and no reader fills in, such as a paragraph of hard breaks alone
// between two paragraphs, reads back as no paragraph at all, so its row names the tree both
// readers read (writerTreeRow.read). A task item whose first paragraph is empty reads back as a
// plain item, but for one of the class, an empty first paragraph followed by a paragraph, whose box
// both writers write before `[]()`. Both readers read every strong and emphasis mark with the marker
// `*`, so texts whose marks differ only in a stored marker read back as one text (readMarkers). doc
// is left as it is: each node above a change is a copy.
func asMarkdownHoldsIt(doc *Node) *Node {
	if len(doc.Children) == 0 {
		return doc
	}
	children := make([]*Node, 0, len(doc.Children))
	for _, child := range doc.Children {
		children = append(children, asMarkdownHoldsIt(child))
	}
	// Both writers write a heading's final run of hard breaks as nothing, as a paragraph's: a
	// heading of level 1 or 2 that held one would be written setext, its last line ending in a
	// backslash, and one of level 3 to 6 with a trailing space for it.
	if doc.Type == "paragraph" || doc.Type == "heading" {
		for len(children) > 0 && children[len(children)-1].Type == "hardbreak" {
			children = children[:len(children)-1]
		}
	}
	if doc.Type == "paragraph" {
		// A text of spaces or tabs alone is written with character references, keeping its spaces,
		// its tabs and any mark on them, after a hard break and in a task's first paragraph too. Line
		// feeds do not qualify; CommonMark still takes those off the paragraph's end.
		last := len(children) - 1
		onlySpacesOrTabs := last >= 0 && children[last].Type == "text" &&
			children[last].Text != "" && strings.Trim(children[last].Text, " \t") == ""
		if last >= 0 && children[last].Type == "text" && !onlySpacesOrTabs {
			trimmed := *children[last]
			trimmed.Text = strings.TrimRightFunc(trimmed.Text, unicode.IsSpace)
			if trimmed.Text == "" {
				children = children[:last]
			} else {
				children[last] = &trimmed
			}
		}
	}
	if doc.Type == "paragraph" || doc.Type == "heading" {
		children = readMarkers(children)
	}
	copied := *doc
	copied.Children = children
	opensEmpty := doc.Type == "list_item" && len(children) > 0 && children[0].Type == "paragraph" && len(children[0].Children) == 0
	// A box on the marker's line before a block other than a paragraph would read back as that
	// block's text, so both writers write such a task, its first paragraph empty once its final run of
	// hard breaks is taken off, as a plain item. Before a paragraph the empty paragraph is written as
	// `[]()`, which the box stands before, and both readers read the task back.
	if opensEmpty && !opensTheClass(&copied) {
		copied.Attrs = doc.Attrs.WithoutTaskChecked()
	}
	return &copied
}

// readMarkers is texts, a textblock's children, as both readers read them back: each strong and
// emphasis mark with the marker `*`, which Parse gives every one, and each run of adjacent texts
// whose marks are then identical joined into one text (joinTexts). A text whose marks change is a
// copy, and texts is left as it is.
func readMarkers(texts []*Node) []*Node {
	out := make([]*Node, len(texts))
	for index, node := range texts {
		out[index] = node
		var marks []Mark
		for at, mark := range node.Marks {
			switch core := mark.Attrs.Core.(type) {
			case StrongAttrs:
				if core.Marker.Value() == "*" {
					continue
				}
				mark.Attrs.Core = StrongAttrs{Marker: Some("*")}
			case EmphasisAttrs:
				if core.Marker.Value() == "*" {
					continue
				}
				mark.Attrs.Core = EmphasisAttrs{Marker: Some("*")}
			default:
				continue
			}
			if marks == nil {
				marks = slices.Clone(node.Marks)
			}
			marks[at] = mark
		}
		if marks != nil {
			read := *node
			read.Marks = marks
			out[index] = &read
		}
	}
	return joinTexts(out)
}

// treeEdit is one edit the live editor made to a seed's tree, made here on Go's parse of the seed.
type treeEdit func(t *testing.T, doc *Node)

// wordPath is the path from doc down to the first text under it, in document order, that holds
// word, as the editor found the word it edited: doc, each node between, and the text.
func wordPath(t *testing.T, doc *Node, word string) []*Node {
	t.Helper()
	var find func(node *Node) []*Node
	find = func(node *Node) []*Node {
		if node.Type == "text" && strings.Contains(node.Text, word) {
			return []*Node{node}
		}
		for _, child := range node.Children {
			if path := find(child); path != nil {
				return append([]*Node{node}, path...)
			}
		}
		return nil
	}
	path := find(doc)
	if path == nil {
		t.Fatalf("no text holds %q", word)
	}
	return path
}

// deleting deletes word from the first text that holds it, and that text where nothing else is
// left of it, as the editor's deletion of the word did: deleting a paragraph's only word leaves the
// paragraph empty.
func deleting(word string) treeEdit {
	return func(t *testing.T, doc *Node) {
		t.Helper()
		path := wordPath(t, doc, word)
		text, parent := path[len(path)-1], path[len(path)-2]
		text.Text = strings.Replace(text.Text, word, "", 1)
		if text.Text == "" {
			parent.Children = slices.DeleteFunc(parent.Children, func(child *Node) bool { return child == text })
			if len(parent.Children) == 0 {
				parent.Children = nil
			}
		}
	}
}

// typing inserts typed right after the first word in document order, as typing it there did.
func typing(word, typed string) treeEdit {
	return func(t *testing.T, doc *Node) {
		t.Helper()
		path := wordPath(t, doc, word)
		text := path[len(path)-1]
		end := strings.Index(text.Text, word) + len(word)
		text.Text = text.Text[:end] + typed + text.Text[end:]
	}
}

// breaking puts count hard breaks right after the first word in document order, splitting its text
// there, as pressing Shift+Enter there did; each is a hard break as Parse makes one.
func breaking(word string, count int) treeEdit {
	return func(t *testing.T, doc *Node) {
		t.Helper()
		path := wordPath(t, doc, word)
		text, parent := path[len(path)-1], path[len(path)-2]
		end := strings.Index(text.Text, word) + len(word)
		inserted := make([]*Node, 0, count+1)
		for range count {
			inserted = append(inserted, &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}})
		}
		if rest := text.Text[end:]; rest != "" {
			inserted = append(inserted, &Node{Type: "text", Text: rest, Marks: text.Marks})
		}
		text.Text = text.Text[:end]
		parent.Children = slices.Insert(parent.Children, slices.Index(parent.Children, text)+1, inserted...)
	}
}

// breakingThenTyping puts a hard break right after the first word in document order, as pressing
// Shift+Enter there did, and then typed right after the break, as typing it there did: a text of
// its own after the break, or the start of the text the break split off.
func breakingThenTyping(word, typed string) treeEdit {
	return func(t *testing.T, doc *Node) {
		t.Helper()
		breaking(word, 1)(t, doc)
		path := wordPath(t, doc, word)
		text, parent := path[len(path)-1], path[len(path)-2]
		at := slices.Index(parent.Children, text) + 2
		if at < len(parent.Children) && parent.Children[at].Type == "text" {
			parent.Children[at].Text = typed + parent.Children[at].Text
			return
		}
		parent.Children = slices.Insert(parent.Children, at, &Node{Type: "text", Text: typed, Marks: text.Marks})
	}
}

// replacingText selects word and types typed over it, with mark where set. The text on either side
// keeps its marks, as replacing a selection in the editor does.
func replacingText(word, typed, mark string) treeEdit {
	return func(t *testing.T, doc *Node) {
		t.Helper()
		path := wordPath(t, doc, word)
		text, parent := path[len(path)-1], path[len(path)-2]
		start := strings.Index(text.Text, word)
		var inserted []*Node
		if start > 0 {
			inserted = append(inserted, &Node{Type: "text", Text: text.Text[:start], Marks: text.Marks})
		}
		replacement := &Node{Type: "text", Text: typed, Marks: text.Marks}
		if mark != "" {
			replacement.Marks = []Mark{{Type: mark}}
		}
		inserted = append(inserted, replacement)
		if end := start + len(word); end < len(text.Text) {
			inserted = append(inserted, &Node{Type: "text", Text: text.Text[end:], Marks: text.Marks})
		}
		at := slices.Index(parent.Children, text)
		parent.Children = slices.Replace(parent.Children, at, at+1, inserted...)
	}
}

// softBreak says which of the hard break nodes insertingBreaks appends is a soft line break
// (isInline), as softFirst and softLast say for gen/editor-states.ts's insert-breaks edit.
type softBreak int

const (
	// noSoftBreak makes every break hard.
	noSoftBreak softBreak = iota
	// softFirst makes the first break soft.
	softFirst
	// softLast makes the last break soft.
	softLast
)

// insertingBreaks appends count hard break nodes to word's paragraph or heading, deleting word
// first where empty, the first or the last of them a soft line break (isInline) as soft says.
// Each seed's textblock holds word alone, and each hard break has the attributes Parse gives it,
// as gen/editor-states.ts's insert-breaks transaction makes it.
func insertingBreaks(word string, count int, empty bool, soft softBreak) treeEdit {
	return func(t *testing.T, doc *Node) {
		t.Helper()
		path := wordPath(t, doc, word)
		textblock := path[len(path)-2]
		if empty {
			deleting(word)(t, doc)
		}
		textblock.Children = slices.Grow(textblock.Children, count)
		for index := range count {
			inline := soft == softFirst && index == 0 || soft == softLast && index == count-1
			textblock.Children = append(textblock.Children, &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(inline)}}})
		}
	}
}

// spreadingFrom sets spread true on the list item whose paragraph holds the first word in document
// order and on the item after it, as Enter at the end of a spread item's words leaves the two items
// it splits that item into.
func spreadingFrom(word string) treeEdit {
	return func(t *testing.T, doc *Node) {
		t.Helper()
		path := wordPath(t, doc, word)
		at := 0
		for index, node := range path {
			if node.Type == "list_item" {
				at = index
			}
		}
		if at == 0 {
			t.Fatalf("no list item holds %q", word)
		}
		list := path[at-1]
		index := slices.Index(list.Children, path[at])
		if index+1 >= len(list.Children) {
			t.Fatalf("no list item follows the one holding %q", word)
		}
		setListSpread(list.Children[index], Some(true))
		setListSpread(list.Children[index+1], Some(true))
	}
}

// tightening sets spread false on every list and list item, as gen/editor-states.ts's delete edit
// does where it tightens: the editor's Enter and Tab make tight lists.
func tightening(t *testing.T, doc *Node) {
	Walk(doc, func(node *Node) bool {
		if isList(node) || node.Type == "list_item" {
			setListSpread(node, Some(false))
		}
		return true
	})
}

// quoted is markdown inside a quote, each line behind `> `, or `>` where it is empty.
func quoted(markdown string) string {
	lines := strings.Split(markdown, "\n")
	for index, line := range lines {
		switch {
		case index == len(lines)-1 && line == "":
		case line == "":
			lines[index] = ">"
		default:
			lines[index] = "> " + line
		}
	}
	return strings.Join(lines, "\n")
}

// indented is block with each line that is not empty behind width spaces.
func indented(block string, width int) string {
	lines := strings.Split(block, "\n")
	for index, line := range lines {
		if line != "" {
			lines[index] = strings.Repeat(" ", width) + line
		}
	}
	return strings.Join(lines, "\n")
}

// bareDashAfterTable is what Go's Render writes, by the item's marker, for a tight item whose first
// paragraph is empty and which holds a table and then a list whose only item is empty: the bare `-`
// on the line right after the table's last row, which both readers read as an empty item there, and
// the item tight. The Proof editor writes a blank line before that list.
var bareDashAfterTable = map[string]string{
	"- ":  "- | a |\n  | --- |\n  | b |\n  - \n",
	"1. ": "1. | a |\n   | --- |\n   | b |\n   - \n",
}

// twoBuildSharedSeeds is the seed of each input of testdata/twobuild-shared-inputs.json, the shared
// input set of cmd/dispatch's two-build witness, in its compact JSON: the witness looks up the
// current build's browser writings of a seed by that text in engine-answers.json. This test asks
// for them and asserts no tree of them; the witness and changed-blocks.json hold their trees.
func twoBuildSharedSeeds(t *testing.T) []string {
	t.Helper()
	const path = "testdata/twobuild-shared-inputs.json"
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the two-build witness's shared inputs: %v", err)
	}
	var file struct {
		Inputs []struct {
			Name string          `json:"name"`
			Seed json.RawMessage `json:"seed"`
		} `json:"inputs"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	seeds := make([]string, len(file.Inputs))
	for index, input := range file.Inputs {
		var seed bytes.Buffer
		if err := json.Compact(&seed, input.Seed); err != nil {
			t.Fatalf("%s: input %q: the seed: %v", path, input.Name, err)
		}
		seeds[index] = seed.String()
	}
	return seeds
}

// writerTreeRows is the rows of TestBothWritersKeepTheEditorsTreeForBothReaders, named as
// gen/editor-states.ts names its states: each built from a seed that Parse reads as the tree the
// editor's seed made, then edited as the editor edited it.
func writerTreeRows(t *testing.T) []writerTreeRow {
	t.Helper()
	var rows []writerTreeRow
	add := func(row writerTreeRow, seed string, edits ...treeEdit) {
		t.Helper()
		doc, err := ParseWithBlockIDs(seed, counterBlockIDs())
		if err != nil {
			t.Fatalf("%s: ParseWithBlockIDs(%q): %v", row.name, seed, err)
		}
		for _, edit := range edits {
			edit(t, doc)
		}
		row.doc = doc
		rows = append(rows, row)
	}
	// addTree adds a row whose tree is tree, a document's JSON, which the browser writers are asked
	// to write as asked spells it, or as the tree's own JSON where asked is empty.
	addTree := func(row writerTreeRow, tree, asked string) {
		t.Helper()
		doc, err := FromJSON([]byte(tree))
		if err != nil {
			t.Fatalf("%s: FromJSON(%s): %v", row.name, tree, err)
		}
		row.doc, row.asked = doc, asked
		rows = append(rows, row)
	}

	// Main's bytes for the rows below that hold them: Go's inside a quote, which stay, with the spread
	// both readers read from them, and every writer's for a control.
	definitionWritesAtMain := map[string]struct {
		goWrites, proofWrites string
		spread                spreadWant
	}{
		"control: a definition ending in fenced code, under -, top level":                             {"- P\n  [^note]: a\n      ```\n      x\n      ```\n  tail\n", "* P\n  [^note]: a\n\n      ```\n      x\n      ```\n  tail\n", spreadUnasserted},
		"control: a definition ending in a list whose item ends in fenced code, under -, top level":   {"- P\n  [^note]: a\n      - b\n        ```\n        x\n        ```\n  tail\n", "* P\n  [^note]: a\n\n      * b\n        ```\n        x\n        ```\n  tail\n", spreadUnasserted},
		"control: a quote after a definition, under -, top level":                                     {"- P\n  [^note]: a\n  > q\n", "* P\n  [^note]: a\n  > q\n", spreadUnasserted},
		"control: fenced code after a definition, under -, top level":                                 {"- P\n  [^note]: a\n  ```\n  x\n  ```\n", "* P\n  [^note]: a\n  ```\n  x\n  ```\n", spreadUnasserted},
		"control: a definition after a definition, under -, top level":                                {"- P\n  [^note]: a\n  [^other]: b\n", "* P\n  [^note]: a\n  [^other]: b\n", spreadUnasserted},
		"a definition after the item's words, under -, in a quote":                                    {"> - P\n>   [^note]: a\n>\n>   tail\n", "", readsTight},
		"a definition after an empty first paragraph, under -, in a quote":                            {"> - [^note]: a\n>\n>   tail\n", "", readsTight},
		"a sublist ending in a definition, words in both items, under -, in a quote":                  {"> - P\n>   - Q\n>     [^note]: a\n>\n>   tail\n", "", readsTight},
		"a sublist ending in a definition, words in the item alone, under -, in a quote":              {"> - P\n>   - [^note]: a\n>\n>   tail\n", "", readsTight},
		"a sublist ending in a definition, words in the sub-item alone, under -, in a quote":          {"> - - Q\n>     [^note]: a\n>\n>   tail\n", "", readsTight},
		"a sublist ending in a definition, no words, under -, in a quote":                             {"> - - [^note]: a\n>\n>   tail\n", "", readsTight},
		"control: a definition ending in fenced code, under -, in a quote":                            {"> - P\n>   [^note]: a\n>       ```\n>       x\n>       ```\n>\n>   tail\n", "> * P\n>   [^note]: a\n>\n>       ```\n>       x\n>       ```\n>   tail\n", readsTight},
		"control: a definition ending in a list whose item ends in fenced code, under -, in a quote":  {"> - P\n>   [^note]: a\n>       - b\n>         ```\n>         x\n>         ```\n>   tail\n", "> * P\n>   [^note]: a\n>\n>       * b\n>         ```\n>         x\n>         ```\n>   tail\n", readsTight},
		"control: a quote after a definition, under -, in a quote":                                    {"> - P\n>   [^note]: a\n>   > q\n", "> * P\n>   [^note]: a\n>   > q\n", readsTight},
		"control: fenced code after a definition, under -, in a quote":                                {"> - P\n>   [^note]: a\n>   ```\n>   x\n>   ```\n", "> * P\n>   [^note]: a\n>   ```\n>   x\n>   ```\n", readsTight},
		"control: a definition after a definition, under -, in a quote":                               {"> - P\n>   [^note]: a\n>   [^other]: b\n", "> * P\n>   [^note]: a\n>   [^other]: b\n", readsTight},
		"control: a definition ending in fenced code, under *, top level":                             {"- A\n\n* P\n  [^note]: a\n      ```\n      x\n      ```\n  tail\n", "* A\n\n- P\n  [^note]: a\n\n      ```\n      x\n      ```\n  tail\n", spreadUnasserted},
		"control: a definition ending in a list whose item ends in fenced code, under *, top level":   {"- A\n\n* P\n  [^note]: a\n      - b\n        ```\n        x\n        ```\n  tail\n", "* A\n\n- P\n  [^note]: a\n\n      * b\n        ```\n        x\n        ```\n  tail\n", spreadUnasserted},
		"control: a quote after a definition, under *, top level":                                     {"- A\n\n* P\n  [^note]: a\n  > q\n", "* A\n\n- P\n  [^note]: a\n  > q\n", spreadUnasserted},
		"control: fenced code after a definition, under *, top level":                                 {"- A\n\n* P\n  [^note]: a\n  ```\n  x\n  ```\n", "* A\n\n- P\n  [^note]: a\n  ```\n  x\n  ```\n", spreadUnasserted},
		"control: a definition after a definition, under *, top level":                                {"- A\n\n* P\n  [^note]: a\n  [^other]: b\n", "* A\n\n- P\n  [^note]: a\n  [^other]: b\n", spreadUnasserted},
		"a definition after the item's words, under *, in a quote":                                    {"> - A\n> * P\n>   [^note]: a\n>\n>   tail\n", "", readsTight},
		"a definition after an empty first paragraph, under *, in a quote":                            {"> - A\n> * [^note]: a\n>\n>   tail\n", "", readsTight},
		"a sublist ending in a definition, words in both items, under *, in a quote":                  {"> - A\n> * P\n>   - Q\n>     [^note]: a\n>\n>   tail\n", "", readsTight},
		"a sublist ending in a definition, words in the item alone, under *, in a quote":              {"> - A\n> * P\n>   - [^note]: a\n>\n>   tail\n", "", readsTight},
		"a sublist ending in a definition, words in the sub-item alone, under *, in a quote":          {"> - A\n> * - Q\n>     [^note]: a\n>\n>   tail\n", "", readsTight},
		"a sublist ending in a definition, no words, under *, in a quote":                             {"> - A\n> * - [^note]: a\n>\n>   tail\n", "", readsTight},
		"control: a definition ending in fenced code, under *, in a quote":                            {"> - A\n> * P\n>   [^note]: a\n>       ```\n>       x\n>       ```\n>\n>   tail\n", "> * A\n>\n> - P\n>   [^note]: a\n>\n>       ```\n>       x\n>       ```\n>   tail\n", readsTight},
		"control: a definition ending in a list whose item ends in fenced code, under *, in a quote":  {"> - A\n> * P\n>   [^note]: a\n>       - b\n>         ```\n>         x\n>         ```\n>   tail\n", "> * A\n>\n> - P\n>   [^note]: a\n>\n>       * b\n>         ```\n>         x\n>         ```\n>   tail\n", readsTight},
		"control: a quote after a definition, under *, in a quote":                                    {"> - A\n> * P\n>   [^note]: a\n>   > q\n", "> * A\n>\n> - P\n>   [^note]: a\n>   > q\n", readsTight},
		"control: fenced code after a definition, under *, in a quote":                                {"> - A\n> * P\n>   [^note]: a\n>   ```\n>   x\n>   ```\n", "> * A\n>\n> - P\n>   [^note]: a\n>   ```\n>   x\n>   ```\n", readsTight},
		"control: a definition after a definition, under *, in a quote":                               {"> - A\n> * P\n>   [^note]: a\n>   [^other]: b\n", "> * A\n>\n> - P\n>   [^note]: a\n>   [^other]: b\n", readsTight},
		"control: a definition ending in fenced code, under 1., top level":                            {"1. P\n   [^note]: a\n       ```\n       x\n       ```\n   tail\n", "1. P\n   [^note]: a\n\n       ```\n       x\n       ```\n   tail\n", spreadUnasserted},
		"control: a definition ending in a list whose item ends in fenced code, under 1., top level":  {"1. P\n   [^note]: a\n       - b\n         ```\n         x\n         ```\n   tail\n", "1. P\n   [^note]: a\n\n       * b\n         ```\n         x\n         ```\n   tail\n", spreadUnasserted},
		"control: a quote after a definition, under 1., top level":                                    {"1. P\n   [^note]: a\n   > q\n", "1. P\n   [^note]: a\n   > q\n", spreadUnasserted},
		"control: fenced code after a definition, under 1., top level":                                {"1. P\n   [^note]: a\n   ```\n   x\n   ```\n", "1. P\n   [^note]: a\n   ```\n   x\n   ```\n", spreadUnasserted},
		"control: a definition after a definition, under 1., top level":                               {"1. P\n   [^note]: a\n   [^other]: b\n", "1. P\n   [^note]: a\n   [^other]: b\n", spreadUnasserted},
		"a definition after the item's words, under 1., in a quote":                                   {"> 1. P\n>    [^note]: a\n>\n>    tail\n", "", readsTight},
		"a definition after an empty first paragraph, under 1., in a quote":                           {"> 1. [^note]: a\n>\n>    tail\n", "", readsTight},
		"a sublist ending in a definition, words in both items, under 1., in a quote":                 {"> 1. P\n>    - Q\n>      [^note]: a\n>\n>    tail\n", "", readsTight},
		"a sublist ending in a definition, words in the item alone, under 1., in a quote":             {"> 1. P\n>    - [^note]: a\n>\n>    tail\n", "", readsTight},
		"a sublist ending in a definition, words in the sub-item alone, under 1., in a quote":         {"> 1. - Q\n>      [^note]: a\n>\n>    tail\n", "", readsTight},
		"a sublist ending in a definition, no words, under 1., in a quote":                            {"> 1. - [^note]: a\n>\n>    tail\n", "", readsTight},
		"control: a definition ending in fenced code, under 1., in a quote":                           {"> 1. P\n>    [^note]: a\n>        ```\n>        x\n>        ```\n>\n>    tail\n", "> 1. P\n>    [^note]: a\n>\n>        ```\n>        x\n>        ```\n>    tail\n", readsTight},
		"control: a definition ending in a list whose item ends in fenced code, under 1., in a quote": {"> 1. P\n>    [^note]: a\n>        - b\n>          ```\n>          x\n>          ```\n>    tail\n", "> 1. P\n>    [^note]: a\n>\n>        * b\n>          ```\n>          x\n>          ```\n>    tail\n", readsTight},
		"control: a quote after a definition, under 1., in a quote":                                   {"> 1. P\n>    [^note]: a\n>    > q\n", "> 1. P\n>    [^note]: a\n>    > q\n", readsTight},
		"control: fenced code after a definition, under 1., in a quote":                               {"> 1. P\n>    [^note]: a\n>    ```\n>    x\n>    ```\n", "> 1. P\n>    [^note]: a\n>    ```\n>    x\n>    ```\n", readsTight},
		"control: a definition after a definition, under 1., in a quote":                              {"> 1. P\n>    [^note]: a\n>    [^other]: b\n", "> 1. P\n>    [^note]: a\n>    [^other]: b\n", readsTight},
	}
	// R5's footnote definitions: a tight item holding a definition that ends in the paragraph `a`,
	// directly or at the end of a quote, then `tail`, which no writer may write as a lazy line of `a`,
	// whether the item opens with words or an empty paragraph, or its sublist ends in an item ending
	// in such a definition or quote. The controls end the definition in fenced code, or put a block
	// after it that opens on the next line, and every writer keeps main's bytes there. Go's bytes
	// inside a quote are main's, and a tight item there reads back with the spread both readers read
	// from them.
	for _, marker := range []string{"-", "*", "1."} {
		for _, quote := range []bool{false, true} {
			indent := strings.Repeat(" ", len(marker)+1)
			for _, family := range []struct {
				name, item string
				deleted    []string
			}{
				{"a definition after the item's words", "P\n\n" + indent + "[^note]: a\n\n" + indent + "tail\n", nil},
				{"a definition after an empty first paragraph", "X\n\n" + indent + "[^note]: a\n\n" + indent + "tail\n", []string{"X"}},
				{"a sublist ending in a definition, words in both items", "P\n\n" + indent + "- Q\n\n" + indent + "  [^note]: a\n\n" + indent + "tail\n", nil},
				{"a sublist ending in a definition, words in the item alone", "P\n\n" + indent + "- Y\n\n" + indent + "  [^note]: a\n\n" + indent + "tail\n", []string{"Y"}},
				{"a sublist ending in a definition, words in the sub-item alone", "X\n\n" + indent + "- Q\n\n" + indent + "  [^note]: a\n\n" + indent + "tail\n", []string{"X"}},
				{"a sublist ending in a definition, no words", "X\n\n" + indent + "- Y\n\n" + indent + "  [^note]: a\n\n" + indent + "tail\n", []string{"X", "Y"}},
				{"a quote ending in a definition after the item's words", "P\n\n" + indent + "> [^note]: a\n\n" + indent + "tail\n", nil},
				{"a quote ending in a definition after an empty first paragraph", "X\n\n" + indent + "> [^note]: a\n\n" + indent + "tail\n", []string{"X"}},
				{"a sublist ending in a quote ending in a definition, words in both items", "P\n\n" + indent + "- Q\n\n" + indent + "  > [^note]: a\n\n" + indent + "tail\n", nil},
				{"a sublist ending in a quote ending in a definition, words in the item alone", "P\n\n" + indent + "- Y\n\n" + indent + "  > [^note]: a\n\n" + indent + "tail\n", []string{"Y"}},
				{"a sublist ending in a quote ending in a definition, words in the sub-item alone", "X\n\n" + indent + "- Q\n\n" + indent + "  > [^note]: a\n\n" + indent + "tail\n", []string{"X"}},
				{"a sublist ending in a quote ending in a definition, no words", "X\n\n" + indent + "- Y\n\n" + indent + "  > [^note]: a\n\n" + indent + "tail\n", []string{"X", "Y"}},
				{"control: a quote ending in a definition ending in fenced code", "P\n\n" + indent + "> [^note]: a\n" + indent + ">\n" + indent + ">     ```\n" + indent + ">     x\n" + indent + ">     ```\n\n" + indent + "tail\n", nil},
				{"control: a definition ending in fenced code", "P\n\n" + indent + "[^note]: a\n\n" + indent + "    ```\n" + indent + "    x\n" + indent + "    ```\n\n" + indent + "tail\n", nil},
				{"control: a definition ending in a list whose item ends in fenced code", "P\n\n" + indent + "[^note]: a\n\n" + indent + "    - b\n\n" + indent + "      ```\n" + indent + "      x\n" + indent + "      ```\n\n" + indent + "tail\n", nil},
				{"control: a quote after a definition", "P\n\n" + indent + "[^note]: a\n\n" + indent + "> q\n", nil},
				{"control: fenced code after a definition", "P\n\n" + indent + "[^note]: a\n\n" + indent + "```\n" + indent + "x\n" + indent + "```\n", nil},
				{"control: a definition after a definition", "P\n\n" + indent + "[^note]: a\n\n" + indent + "[^other]: b\n", nil},
			} {
				seed, where := marker+" "+family.item, "top level"
				if marker == "*" {
					seed = "- A\n\n" + seed
				}
				if quote {
					seed, where = quoted(seed), "in a quote"
				}
				// R5's quoted items use Go's measured main spread. The fenced-code controls keep
				// each writer's baseline: the browser's blank inside the definition spreads its item.
				row := writerTreeRow{name: family.name + ", under " + marker + ", " + where,
					goSpread: readsTight, proofSpread: readsTight}
				if !strings.HasPrefix(family.name, "control: ") {
					row.goSpread, row.proofSpread = readsSpread, readsSpread
				}
				if family.name == "control: a definition ending in fenced code" || family.name == "control: a definition ending in a list whose item ends in fenced code" {
					row.proofSpread = readsSpread
				}
				// Inside a quote, both readers take the blank line after a sublist that ends in a quote
				// ending in a definition as that sublist's end, and read the item tight, as authored,
				// from every writing but the browser writers' of a sub-item that opens empty under
				// words, which they read spread.
				if quote && strings.HasPrefix(family.name, "a sublist ending in a quote ending in a definition") {
					row.goSpread = readsTight
					if family.name != "a sublist ending in a quote ending in a definition, words in the item alone" {
						row.proofSpread = readsTight
					}
				}
				if main, held := definitionWritesAtMain[row.name]; held {
					row.goWrites = main.goWrites
					if main.spread != spreadUnasserted {
						row.goSpread = main.spread
						if !strings.HasPrefix(family.name, "control: ") {
							row.proofSpread = main.spread
						}
					}
					if strings.HasPrefix(family.name, "control: ") {
						row.proofWrites = main.proofWrites
					}
				}
				edits := []treeEdit{}
				for _, word := range family.deleted {
					edits = append(edits, deleting(word))
				}
				add(row, seed, append(edits, tightening)...)
			}
		}
	}
	// Enter at the start of Bravo leaves an empty item right before it, at its level: the seed's X,
	// deleted.
	for _, bravo := range []struct{ name, seed string }{
		{"two markers", "- Alpha\n- - X\n  - Bravo\n"},
		{"three markers", "- Alpha\n- - - X\n    - Bravo\n"},
		{"four markers", "- Alpha\n- - - - X\n      - Bravo\n"},
		{"three markers, the outer list after a bullet list (its writer's other bullet)", "- One\n\n* Alpha\n* - - X\n    - Bravo\n"},
		{"four markers, the outer list after a bullet list (its writer's other bullet)", "- One\n\n* Alpha\n* - - - X\n      - Bravo\n"},
		{"three bullet markers under an ordered item", "1. Alpha\n2. - - - X\n       - Bravo\n"},
		{"three markers under a task", "- [ ] Alpha\n- - - X\n    - Bravo\n"},
	} {
		add(writerTreeRow{name: "Enter before Bravo, " + bravo.name}, bravo.seed, deleting("X"))
		add(writerTreeRow{name: "Enter before Bravo, " + bravo.name + ", in a quote"}, quoted(bravo.seed), deleting("X"))
	}

	// Each tight row whose item holds a table and then a block that would read as one more row of
	// it, on the line right after its last row, asserts that item's spread.
	for _, deleted := range []struct {
		name, seed            string
		goSpread, proofSpread spreadWant
	}{
		{"two markers right after an item's words", "- P\n  - - X\n", spreadUnasserted, spreadUnasserted},
		{"three markers right after an item's words", "- P\n  - - - X\n", spreadUnasserted, spreadUnasserted},
		{"two markers, the inner an ordered list past 1, right after an item's words", "- P\n\n  - 2. X\n", spreadUnasserted, spreadUnasserted},
		{"an empty sub-item over a sublist past 1 as the first item", "- 2. X\n", spreadUnasserted, spreadUnasserted},
		{"an item over an ordered sublist past 1 that holds words, right after an item's words (BX made B)", "- P\n\n  - 2. BX\n", spreadUnasserted, spreadUnasserted},
		// Both writers write the list on its first item's marker line, `- - ` and `1. - `, which
		// interrupts the table, with no blank line before it.
		{"two markers right after a table in an item (`*` marker)", "- | a |\n  | - |\n  | b |\n\n  * - X\n", spreadUnasserted, spreadUnasserted},
		{"two markers right after a table in an item (ordered marker)", "- | a |\n  | - |\n  | b |\n\n  1. - X\n", spreadUnasserted, spreadUnasserted},
		// For the `*` row Go writes the bare `-` there (bareDashAfterTable); for the ordered row it
		// writes a blank line before the list (continuesTable), which reads back spread.
		{"an empty item right after a table in an item (`*` marker)", "- | a |\n  | - |\n  | b |\n\n  * X\n", readsTight, readsSpread},
		{"an empty item right after a table in an item (ordered marker)", "- | a |\n  | - |\n  | b |\n\n  1. X\n", readsSpread, readsSpread},
		// Both writers write the code block's fence on the item's marker line.
		{"an empty paragraph and a code block right after a table in an item", "- | a |\n  | - |\n  | b |\n\n  * X\n    ```\n    c\n    ```\n", spreadUnasserted, spreadUnasserted},
		{"a paragraph right after a table in an item", "- | a |\n  | - |\n  | b |\n\n  X Y\n", readsSpread, readsSpread},
	} {
		name := "X deleted (Backspace) from " + deleted.name
		add(writerTreeRow{name: name}, deleted.seed, deleting("X"))
		if strings.Contains(deleted.seed, "\n\n") {
			add(writerTreeRow{name: name + ", every list made tight", goSpread: deleted.goSpread, proofSpread: deleted.proofSpread}, deleted.seed, deleting("X"), tightening)
		}
		add(writerTreeRow{name: name + ", in a quote"}, quoted(deleted.seed), deleting("X"))
	}

	// A task whose words are deleted, before a block: its first paragraph is empty, so both writers
	// write it as a plain item, with every block it holds inside it, a code block with its content.
	for _, task := range []struct{ name, seed string }{
		{"a task before a code block, tight", "- [ ] X\n  ```\n  c\n  ```\n"},
		{"a task before a code block, spread", "- [ ] X\n\n  ```\n  c\n  ```\n"},
		{"a checked task before a code block", "- [x] X\n  ```\n  c\n  ```\n"},
		{"a task before a quote", "- [ ] X\n  > q\n"},
		{"a task before a table, spread", "- [ ] X\n\n  | a |\n  | - |\n  | b |\n"},
		{"a task after a task, before a code block", "- [ ] A\n- [ ] X\n  ```\n  c\n  ```\n"},
		{"a sub-task under words, before a quote", "- P\n  - [ ] X\n    > q\n"},
		{"a task in a quote, before a code block", "> - [ ] X\n>   ```\n>   c\n>   ```\n"},
	} {
		add(writerTreeRow{name: "X deleted (Backspace) from " + task.name}, task.seed, deleting("X"))
	}

	// An item whose first paragraph is written as nothing, empty or holding only hard breaks, before
	// a paragraph, empty or not: each writer writes the first paragraph as `[]()` on the marker's
	// line, a task's box before it, then a blank line and the paragraph, so both readers read back
	// both paragraphs in the item, and a task with its checked state. Each later paragraph of that
	// leading run is written as `[]()` of its own after a blank line, and the block after the run,
	// of any kind, after a blank line, so both readers read back every one of them. Each expected
	// tree is written out here (read).
	emptyThenAfter := func() *Node { return listItem(false, paragraph(""), paragraph("After")) }
	// emptiedTaskThenAfter is emptyThenAfter with checked as its task state, nil for a plain item.
	emptiedTaskThenAfter := func(checked any) *Node { return taskItem(checked, paragraph(""), paragraph("After")) }
	docOf := func(blocks ...*Node) *Node { return &Node{Type: "doc", Children: blocks} }
	orderedList := func(items ...*Node) *Node {
		return &Node{Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(1.0), Spread: Some(false)}}, Children: items}
	}
	const emptyFirst = "an empty first paragraph before After: "
	addClass := func(name string, read *Node, seed string, tight bool, edits ...treeEdit) {
		t.Helper()
		spread := ", spread"
		if tight {
			spread = ", tight"
			edits = append(edits, tightening)
		}
		add(writerTreeRow{name: emptyFirst + name + spread, read: read}, seed, edits...)
		if row := rows[len(rows)-1]; !holdsEmptyFirstParagraphBeforeAParagraph(row.doc) {
			t.Fatalf("%s: the edited seed holds no item of the class, so no second writing is asserted", row.name)
		}
	}
	add(writerTreeRow{
		name: "X deleted (Backspace) from a task before a paragraph",
		read: docOf(bulletList(false, taskItem(false, paragraph(""), paragraph("y")))),
	}, "- [ ] X\n\n  y\n", deleting("X"))
	add(writerTreeRow{
		name: "X deleted (Backspace) from a checked task before a paragraph",
		read: docOf(bulletList(false, taskItem(true, paragraph(""), paragraph("y")))),
	}, "- [x] X\n\n  y\n", deleting("X"))
	// Each opening of the class - an empty first paragraph, one of hard breaks alone, which R4 reads
	// back as an empty one, or two empty paragraphs - in a plain item, an emptied task and an emptied
	// checked task, under each marker, at the top level and in a quote, tight and spread: the whole
	// product, each tree named by those five coordinates (TestTheClassProductIsWrittenOut).
	for _, opening := range []struct {
		name string
		// paragraphs is how many paragraphs open the item; each is written as a word the edits delete
		// or empty with breaks.
		paragraphs int
		edits      []treeEdit
	}{
		{"", 1, []treeEdit{deleting("X")}},
		{"a first paragraph of one hard break alone, ", 1, []treeEdit{insertingBreaks("X", 1, true, noSoftBreak)}},
		{"a first paragraph of two hard breaks alone, ", 1, []treeEdit{insertingBreaks("X", 2, true, noSoftBreak)}},
		{"two empty paragraphs, ", 2, []treeEdit{deleting("X"), deleting("Y")}},
	} {
		for _, marker := range []struct {
			name, seed, indent string
			// blocks is the document's blocks as both readers read them back, around item.
			blocks func(item *Node) []*Node
		}{
			{"`-`", "- X\n\n  After\n", "  ", func(item *Node) []*Node { return []*Node{bulletList(false, item)} }},
			{"`*` right after a `-` list", "- A\n* X\n\n  After\n", "  ", func(item *Node) []*Node {
				return []*Node{bulletList(false, listItem(false, paragraph("A"))), bulletList(false, item)}
			}},
			{"`1.`", "1. X\n\n   After\n", "   ", func(item *Node) []*Node { return []*Node{orderedList(item)} }},
		} {
			for _, kind := range []struct {
				name, box string
				checked   any
			}{
				{"a plain item", "", nil}, {"an emptied task", "[ ] ", false}, {"an emptied checked task", "[x] ", true},
			} {
				seed := strings.Replace(marker.seed, "X", kind.box+"X", 1)
				item := emptiedTaskThenAfter(kind.checked)
				if opening.paragraphs == 2 {
					seed = strings.Replace(seed, "After", "Y\n\n"+marker.indent+"After", 1)
					item = taskItem(kind.checked, paragraph(""), paragraph(""), paragraph("After"))
				}
				for _, tight := range []bool{true, false} {
					name := opening.name + kind.name + " under " + marker.name
					addClass(name+", top level", docOf(marker.blocks(item)...), seed, tight, opening.edits...)
					addClass(name+", in a quote", docOf(&Node{Type: "blockquote", Children: marker.blocks(item)}), quoted(seed), tight, opening.edits...)
				}
			}
		}
	}
	for _, tight := range []bool{true, false} {
		addClass("a sub-item under words", docOf(bulletList(false, listItem(false, paragraph("P"), bulletList(false, emptyThenAfter())))),
			"- P\n  - X\n\n    After\n", tight, deleting("X"))
		addClass("the first item of a sublist under an emptied item", docOf(bulletList(false, listItem(false, paragraph(""), bulletList(false, emptyThenAfter())))),
			"- X\n  - Y\n\n    After\n", tight, deleting("X"), deleting("Y"))
		// R4: a paragraph that holds only line breaks, a soft one among them, is written the way each
		// writer writes an empty one, so this first paragraph is of the class too.
		for _, breaks := range []struct {
			name  string
			count int
			soft  softBreak
		}{
			{"one soft line break", 1, softFirst},
			{"a hard break and a soft line break", 2, softLast},
		} {
			addClass("a first paragraph of "+breaks.name+" alone", docOf(bulletList(false, emptyThenAfter())),
				"- X\n\n  After\n", tight, insertingBreaks("X", breaks.count, true, breaks.soft))
		}
		addClass("three empty paragraphs", docOf(bulletList(false, listItem(false, paragraph(""), paragraph(""), paragraph(""), paragraph("After")))),
			"- X\n\n  Y\n\n  Z\n\n  After\n", tight, deleting("X"), deleting("Y"), deleting("Z"))
		addClass("a paragraph of one hard break and one of two", docOf(bulletList(false, listItem(false, paragraph(""), paragraph(""), paragraph("After")))),
			"- X\n\n  Y\n\n  After\n", tight, insertingBreaks("X", 1, true, noSoftBreak), insertingBreaks("Y", 2, true, noSoftBreak))
	}
	table := &Node{Type: "table", Children: []*Node{
		{Type: "table_header_row", Children: []*Node{{Type: "table_header", Children: []*Node{paragraph("a")}}}},
		{Type: "table_row", Children: []*Node{{Type: "table_cell", Children: []*Node{paragraph("b")}}}},
	}}
	addClass("the first item of a sublist right after a table in an item", docOf(bulletList(false, listItem(false, paragraph("P"), table, bulletList(false, emptyThenAfter())))),
		"- P\n\n  | a |\n  | - |\n  | b |\n\n  - X\n\n    After\n", true, deleting("X"))
	// A block after the paragraph in a tight item: every writer writes the item spread, so both
	// readers read back all three blocks in it.
	addClass("an item holding a sublist after After", docOf(bulletList(false, listItem(false, paragraph(""), paragraph("After"), bulletList(false, listItem(false, paragraph("c")))))),
		"- X\n\n  After\n\n  - c\n", true, deleting("X"))
	addClass("an item holding a code block after After", docOf(bulletList(false, listItem(false, paragraph(""), paragraph("After"), &Node{Type: "code_block", Children: []*Node{{Type: "text", Text: "x"}}}))),
		"- X\n\n  After\n\n  ```\n  x\n  ```\n", true, deleting("X"))
	// An empty paragraph is a paragraph (R1): an item whose empty first paragraph is followed by
	// another empty one is of the class whatever block follows the two, and so is one holding only
	// the two.
	for _, kind := range []struct {
		name, box string
		checked   any
	}{{"a plain item", "", nil}, {"an emptied task", "[ ] ", false}, {"an emptied checked task", "[x] ", true}} {
		for _, after := range []struct {
			name, seed string
			block      func() *Node
		}{
			{"nothing", "", nil},
			{"a code block", "\n  ```\n  c\n  ```\n", func() *Node { return &Node{Type: "code_block", Children: []*Node{{Type: "text", Text: "c"}}} }},
			{"a quote", "\n  > q\n", func() *Node { return &Node{Type: "blockquote", Children: []*Node{paragraph("q")}} }},
			{"a table", "\n  | a |\n  | - |\n  | b |\n", func() *Node { return cloneNode(table) }},
			{"a list", "\n  - c\n", func() *Node { return bulletList(false, listItem(false, paragraph("c"))) }},
		} {
			blocks := []*Node{paragraph(""), paragraph("")}
			if after.block != nil {
				blocks = append(blocks, after.block())
			}
			read := docOf(bulletList(false, taskItem(kind.checked, blocks...)))
			seed := "- " + kind.box + "X\n\n  Y\n" + after.seed
			for _, tight := range []bool{true, false} {
				name, edits := "an empty paragraph before an empty one: "+kind.name+", then "+after.name+", spread", []treeEdit{deleting("X"), deleting("Y")}
				if tight {
					name, edits = strings.TrimSuffix(name, "spread")+"tight", append(edits, tightening)
				}
				add(writerTreeRow{name: name, read: read}, seed, edits...)
				if row := rows[len(rows)-1]; !holdsEmptyFirstParagraphBeforeAParagraph(row.doc) {
					t.Fatalf("%s: the edited seed holds no item of the class, so no second writing is asserted", row.name)
				}
			}
		}
	}
	// A block after the run that cannot open on the line after a paragraph takes a blank line, and
	// so does a paragraph after a sublist ending in the run, which would be a lazy line of its last
	// `[]()`; that line spreads the item holding the sublist, which each writer writes spread.
	const emptyRunJoin = "an empty run's join: "
	for _, join := range []struct {
		name, seed string
		words      []string
		read       *Node
	}{
		{"two empty paragraphs then a list starting at 2", "- X\n\n  Y\n\n  2. c\n", []string{"X", "Y"},
			docOf(bulletList(false, listItem(false, paragraph(""), paragraph(""), &Node{Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(2.0), Spread: Some(false)}}, Children: []*Node{listItem(false, paragraph("c"))}})))},
		{"two empty paragraphs then a list whose first item is empty", "- X\n\n  Y\n\n  - Z\n  - c\n", []string{"X", "Y", "Z"},
			docOf(bulletList(false, listItem(false, paragraph(""), paragraph(""), bulletList(false, listItem(false, paragraph("")), listItem(false, paragraph("c"))))))},
		{"two empty paragraphs then a level-1 heading holding a hard break between two words", "- X\n\n  Y\n\n  One\\\n  two\n  ===\n", []string{"X", "Y"},
			docOf(bulletList(false, listItem(false, paragraph(""), paragraph(""), &Node{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{Level: Some(1.0)}}, Children: []*Node{
				{Type: "text", Text: "One"}, {Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}, {Type: "text", Text: "two"},
			}})))},
		{"two empty paragraphs, a table, then a list whose first item is empty", "- X\n\n  Y\n\n  | a |\n  | - |\n  | b |\n\n  - Z\n  - c\n", []string{"X", "Y", "Z"},
			docOf(bulletList(false, listItem(false, paragraph(""), paragraph(""), cloneNode(table), bulletList(false, listItem(false, paragraph("")), listItem(false, paragraph("c"))))))},
		{"words, then a sublist whose last item holds only two empty paragraphs, then a paragraph", "- W\n  - X\n\n    Y\n\n  After\n", []string{"X", "Y"},
			docOf(bulletList(false, listItem(false, paragraph("W"), bulletList(false, listItem(false, paragraph(""), paragraph(""))), paragraph("After"))))},
		{"words, then a sublist ending in a sub-item whose last item holds only two empty paragraphs, then a paragraph", "- W\n  - P\n    - X\n\n      Y\n\n  After\n", []string{"X", "Y"},
			docOf(bulletList(false, listItem(false, paragraph("W"), bulletList(false, listItem(false, paragraph("P"), bulletList(false, listItem(false, paragraph(""), paragraph(""))))), paragraph("After"))))},
	} {
		edits := make([]treeEdit, 0, len(join.words)+1)
		for _, word := range join.words {
			edits = append(edits, deleting(word))
		}
		add(writerTreeRow{name: emptyRunJoin + join.name + ", tight", read: join.read}, join.seed, append(edits, tightening)...)
		if row := rows[len(rows)-1]; !holdsEmptyFirstParagraphBeforeAParagraph(row.doc) {
			t.Fatalf("%s: the edited seed holds no item of the class, so no second writing is asserted", row.name)
		}
	}
	rows = append(rows, ancestorSpreadRows(t)...)

	// The engine reads each of six first writings of the browser grid, of a task whose first
	// paragraph holds only a span's opening tag, as the same tree: an emptied task before After,
	// spread, of the class above. Each is named by its grid row and built as the record holds it.
	const emptiedTaskReading = `{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":true,"checked":false},"content":[{"type":"paragraph","attrs":{}},{"type":"paragraph","attrs":{},"content":[{"type":"text","text":"After"}]}]}]}]}`
	for _, gridRow := range []int{2646, 2682, 2718, 2754, 2790, 2862} {
		addTree(writerTreeRow{
			name: fmt.Sprintf("the engine's reading of the first writing of browser grid row %d", gridRow),
			read: docOf(bulletList(false, emptiedTaskThenAfter(false))),
		}, emptiedTaskReading, "")
	}
	// The tree behind that grid's first writing: the task's first paragraph holds the span's opening
	// tag as an html node, not nothing, so the task is outside the class and every writer keeps the
	// bytes it writes at main.
	addTree(writerTreeRow{
		name:        "a task whose first paragraph holds only a span's opening tag, before After (browser grid row 2646's first writing)",
		bytesOnly:   true,
		goWrites:    "- [ ] <span data-proof=\"comment\" data-id=\"c1\" data-by=\"ai:x\">\n\n  After\n",
		proofWrites: "* [ ] <span data-proof=\"comment\" data-id=\"c1\" data-by=\"ai:x\">\n\n  After\n",
	}, `{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":true,"checked":false},"content":[{"type":"paragraph","attrs":{},"content":[{"type":"html","attrs":{"value":"<span data-proof=\"comment\" data-id=\"c1\" data-by=\"ai:x\">"}}]},{"type":"paragraph","attrs":{},"content":[{"type":"text","text":"After"}]}]}]}]}`, "")

	// The seeds of cmd/dispatch's two-build witness (testdata/twobuild-writer-transition.json), each
	// asked of the browser writers as that test spells it, since it looks their writings up by it:
	// the class in and out of a quote, and around it a list item with words then a paragraph, and a
	// sublist right after words and right after a table, its only item holding words or an emptied
	// task's empty paragraph, which every writer writes as a bare marker.
	inQuote := func(block *Node) *Node { return &Node{Type: "blockquote", Children: []*Node{block}} }
	for _, seed := range []struct {
		name, json string
		read       *Node
	}{
		{"words-then-a-paragraph", `{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":true},"content":[{"type":"paragraph","content":[{"type":"text","text":"Words"}]},{"type":"paragraph","content":[{"type":"text","text":"After"}]}]}]}]}`, nil},
		{"class-tight", `{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"paragraph","content":[{"type":"text","text":"After"}]}]}]}]}`, docOf(bulletList(false, emptyThenAfter()))},
		{"class-spread", `{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":true},"content":[{"type":"paragraph"},{"type":"paragraph","content":[{"type":"text","text":"After"}]}]}]}]}`, docOf(bulletList(false, emptyThenAfter()))},
		{"class-in-a-quote-tight", `{"type":"doc","content":[{"type":"blockquote","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"paragraph","content":[{"type":"text","text":"After"}]}]}]}]}]}`, docOf(inQuote(bulletList(false, emptyThenAfter())))},
		{"class-in-a-quote-spread", `{"type":"doc","content":[{"type":"blockquote","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":true},"content":[{"type":"paragraph"},{"type":"paragraph","content":[{"type":"text","text":"After"}]}]}]}]}]}`, docOf(inQuote(bulletList(false, emptyThenAfter())))},
		{"two-empty-paragraphs", `{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"paragraph"},{"type":"paragraph","content":[{"type":"text","text":"After"}]}]}]}]}`, docOf(bulletList(false, listItem(false, paragraph(""), paragraph(""), paragraph("After"))))},
		{"hard-break-first", `{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph","content":[{"type":"hardbreak","attrs":{"isInline":false}}]},{"type":"paragraph","content":[{"type":"text","text":"After"}]}]}]}]}`, docOf(bulletList(false, emptyThenAfter()))},
		{"task-words-deleted", `{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":false,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"paragraph","content":[{"type":"text","text":"After"}]}]}]}]}`, docOf(bulletList(false, emptiedTaskThenAfter(false)))},
		{"task-words-deleted-checked", `{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":true,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"paragraph","content":[{"type":"text","text":"After"}]}]}]}]}`, docOf(bulletList(false, emptiedTaskThenAfter(true)))},
		{"two-empty-paragraphs-unchecked", `{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":false,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"paragraph"},{"type":"paragraph","content":[{"type":"text","text":"After"}]}]}]}]}`, docOf(bulletList(false, taskItem(false, paragraph(""), paragraph(""), paragraph("After"))))},
		{"two-empty-paragraphs-checked", `{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":true,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"paragraph"},{"type":"paragraph","content":[{"type":"text","text":"After"}]}]}]}]}`, docOf(bulletList(false, taskItem(true, paragraph(""), paragraph(""), paragraph("After"))))},
		{"hard-break-first-unchecked", `{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":false,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph","content":[{"type":"hardbreak","attrs":{"isInline":false}}]},{"type":"paragraph","content":[{"type":"text","text":"After"}]}]}]}]}`, docOf(bulletList(false, emptiedTaskThenAfter(false)))},
		{"hard-break-first-checked", `{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":true,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph","content":[{"type":"hardbreak","attrs":{"isInline":false}}]},{"type":"paragraph","content":[{"type":"text","text":"After"}]}]}]}]}`, docOf(bulletList(false, emptiedTaskThenAfter(true)))},
		{"two-empty-paragraphs-only", `{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"paragraph"}]}]}]}`, docOf(bulletList(false, listItem(false, paragraph(""), paragraph(""))))},
		{"two-empty-paragraphs-only-unchecked", `{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":false,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"paragraph"}]}]}]}`, docOf(bulletList(false, taskItem(false, paragraph(""), paragraph(""))))},
		{"two-empty-paragraphs-only-checked", `{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":true,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"paragraph"}]}]}]}`, docOf(bulletList(false, taskItem(true, paragraph(""), paragraph(""))))},
		{"two-empty-paragraphs-then-code", `{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"paragraph"},{"type":"code_block","content":[{"type":"text","text":"x"}]}]}]}]}`, docOf(bulletList(false, listItem(false, paragraph(""), paragraph(""), &Node{Type: "code_block", Children: []*Node{{Type: "text", Text: "x"}}})))},
		{"two-empty-paragraphs-then-code-unchecked", `{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":false,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"paragraph"},{"type":"code_block","content":[{"type":"text","text":"x"}]}]}]}]}`, docOf(bulletList(false, taskItem(false, paragraph(""), paragraph(""), &Node{Type: "code_block", Children: []*Node{{Type: "text", Text: "x"}}})))},
		{"two-empty-paragraphs-then-code-checked", `{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":true,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"paragraph"},{"type":"code_block","content":[{"type":"text","text":"x"}]}]}]}]}`, docOf(bulletList(false, taskItem(true, paragraph(""), paragraph(""), &Node{Type: "code_block", Children: []*Node{{Type: "text", Text: "x"}}})))},
		{"paragraph-ending-in-a-hard-break", `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"a"},{"type":"hardbreak","attrs":{"isInline":false}}]}]}`, nil},
		{"paragraph-ending-in-two-hard-breaks", `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"a"},{"type":"hardbreak","attrs":{"isInline":false}},{"type":"hardbreak","attrs":{"isInline":false}}]}]}`, nil},
		{"heading-ending-in-a-hard-break", `{"type":"doc","content":[{"type":"heading","attrs":{"id":"","level":1},"content":[{"type":"text","text":"h"},{"type":"hardbreak","attrs":{"isInline":false}}]}]}`, nil},
		{"seam-after-words", `{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph","content":[{"type":"text","text":"Words"}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph","content":[{"type":"text","text":"X"}]}]}]}]}]}]}`, nil},
		{"seam-after-words-emptied-task", `{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph","content":[{"type":"text","text":"Words"}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":false,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]}]}]}]}`, nil},
		{"seam-after-a-table", `{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph","content":[{"type":"text","text":"Words"}]},{"type":"table","content":[{"type":"table_header_row","content":[{"type":"table_header","attrs":{"colspan":1,"rowspan":1},"content":[{"type":"paragraph","content":[{"type":"text","text":"a"}]}]}]},{"type":"table_row","content":[{"type":"table_cell","attrs":{"colspan":1,"rowspan":1},"content":[{"type":"paragraph","content":[{"type":"text","text":"b"}]}]}]}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph","content":[{"type":"text","text":"X"}]}]}]}]}]}]}`, nil},
		{"seam-after-a-table-emptied-task", `{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph","content":[{"type":"text","text":"Words"}]},{"type":"table","content":[{"type":"table_header_row","content":[{"type":"table_header","attrs":{"colspan":1,"rowspan":1},"content":[{"type":"paragraph","content":[{"type":"text","text":"a"}]}]}]},{"type":"table_row","content":[{"type":"table_cell","attrs":{"colspan":1,"rowspan":1},"content":[{"type":"paragraph","content":[{"type":"text","text":"b"}]}]}]}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"checked":false,"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"}]}]}]}]}]}`, nil},
	} {
		addTree(writerTreeRow{name: "two-build witness seed: " + seed.name, read: seed.read}, seed.json, seed.json)
	}

	// R8: a code block holding a line of only spaces and a line of only a tab between lines of words,
	// in a footnote definition at the top level, in a list item and in a quote, and in a list item
	// inside a definition. Go writes each such line without the definition's 4 columns where no
	// quote stands between them, and its bytes, Go's base Render as the record gives them, do not
	// change; both browser writers must write the line so that both readers keep the code's text.
	for _, r8 := range []struct{ name, tree, goWrites string }{
		{"in a footnote definition at the top level",
			`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Reference"},{"type":"footnote_reference","attrs":{"label":"note"}},{"type":"text","text":"."}]},{"type":"footnote_definition","attrs":{"label":"note"},"content":[{"type":"paragraph","content":[{"type":"text","text":"Definition."}]},{"type":"code_block","attrs":{"language":null},"content":[{"type":"text","text":"before\n  \nmiddle\n\t\nafter"}]}]}]}`,
			"Reference[^note].\n\n[^note]: Definition.\n\n    ```\n    before\n  \n    middle\n\t\n    after\n    ```\n"},
		{"in a footnote definition in a list item",
			`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Reference"},{"type":"footnote_reference","attrs":{"label":"note"}},{"type":"text","text":"."}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":true,"checked":null},"content":[{"type":"paragraph","content":[{"type":"text","text":"Item."}]},{"type":"footnote_definition","attrs":{"label":"note"},"content":[{"type":"paragraph","content":[{"type":"text","text":"Definition."}]},{"type":"code_block","attrs":{"language":null},"content":[{"type":"text","text":"before\n  \nmiddle\n\t\nafter"}]}]}]}]}]}`,
			"Reference[^note].\n\n- Item.\n\n  [^note]: Definition.\n\n      ```\n      before\n    \n      middle\n  \t\n      after\n      ```\n"},
		{"in a footnote definition in a quote",
			`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Reference"},{"type":"footnote_reference","attrs":{"label":"note"}},{"type":"text","text":"."}]},{"type":"blockquote","content":[{"type":"footnote_definition","attrs":{"label":"note"},"content":[{"type":"paragraph","content":[{"type":"text","text":"Definition."}]},{"type":"code_block","attrs":{"language":null},"content":[{"type":"text","text":"before\n  \nmiddle\n\t\nafter"}]}]}]}]}`,
			"Reference[^note].\n\n> [^note]: Definition.\n>\n>     ```\n>     before\n>   \n>     middle\n> \t\n>     after\n>     ```\n"},
		{"in a list item in a footnote definition",
			`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Reference"},{"type":"footnote_reference","attrs":{"label":"note"}},{"type":"text","text":"."}]},{"type":"footnote_definition","attrs":{"label":"note"},"content":[{"type":"paragraph","content":[{"type":"text","text":"Definition."}]},{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":true,"checked":null},"content":[{"type":"paragraph","content":[{"type":"text","text":"Item."}]},{"type":"code_block","attrs":{"language":null},"content":[{"type":"text","text":"before\n  \nmiddle\n\t\nafter"}]}]}]}]}]}`,
			"Reference[^note].\n\n[^note]: Definition.\n\n    - Item.\n\n      ```\n      before\n    \n      middle\n  \t\n      after\n      ```\n"},
	} {
		addTree(writerTreeRow{
			name:          "a code block holding lines of only spaces or tabs, " + r8.name,
			goWrites:      r8.goWrites,
			secondWriting: true,
		}, r8.tree, "")
	}

	// Selecting a task's words and typing a space or a tab keeps its checkbox and every block under
	// it.
	spaceTasks := []struct{ name, seed string }{
		{"a task alone", "- [ ] foo\n"},
		{"a task before a code block", "- [ ] foo\n  ```\n  c\n  ```\n"},
		{"a task before a sublist", "- [ ] foo\n  - k\n"},
	}
	for _, task := range spaceTasks {
		add(writerTreeRow{name: "foo replaced by a space: " + task.name}, task.seed, replacingText("foo", " ", ""))
	}
	for _, task := range spaceTasks[:2] {
		add(writerTreeRow{name: "foo replaced by a tab: " + task.name}, task.seed, replacingText("foo", "\t", ""))
	}

	for _, opening := range []struct{ name, seed string }{
		{"an item whose empty first paragraph is followed by a table and then a list", "- | a |\n  | - |\n  | b |\n\n  - c\n"},
		{"an item whose empty first paragraph is followed by a fenced code block and then a list", "- ```\n  x\n  ```\n\n  - c\n"},
	} {
		add(writerTreeRow{name: opening.name + ", spread"}, opening.seed)
		add(writerTreeRow{name: opening.name + ", tight"}, opening.seed, tightening)
		add(writerTreeRow{name: opening.name + ", spread, in a quote"}, quoted(opening.seed))
		add(writerTreeRow{name: opening.name + ", tight, in a quote"}, quoted(opening.seed), tightening)
	}

	// `y` after a quote or a sublist that ends in a paragraph would read as a lazy line of that
	// paragraph, so both writers write a blank line before it, and the item holding it reads back
	// spread. Inside a quote, a sublist's item followed by that blank line reads back tight in both
	// readers, from every writer's Markdown, Go's Render's included: neither reads the line `>`
	// there as a blank line between the outer item's blocks.
	for _, after := range []struct{ name, seed string }{
		{"a quote and then y in a tight sub-item whose first paragraph is empty, bullet sublist under a bullet list", "- P\n  - > q\n\n    y\n  - b\n- Q\n"},
		{"a quote and then y in a tight sub-item whose first paragraph is empty, ordered sublist under a bullet list", "- P\n  1. > q\n\n     y\n  2. b\n- Q\n"},
		{"a quote and then y in a tight sub-item whose first paragraph is empty, bullet sublist under an ordered list", "1. P\n   - > q\n\n     y\n   - b\n2. Q\n"},
		{"a quote and then y in a tight sub-item whose first paragraph is empty, ordered sublist under an ordered list", "1. P\n   1. > q\n\n      y\n   2. b\n2. Q\n"},
		{"a quote and then y in a tight item whose first paragraph holds words", "- x\n  > q\n\n  y\n"},
		{"a sublist whose last item holds a, then y, in a tight item that holds x", "- x\n  - a\n\n  y\n"},
	} {
		add(writerTreeRow{name: after.name, goSpread: readsSpread, proofSpread: readsSpread}, after.seed, tightening)
		inQuote := readsSpread
		if strings.HasPrefix(after.name, "a sublist") {
			inQuote = readsTight
		}
		add(writerTreeRow{name: after.name + ", in a quote", goSpread: inQuote, proofSpread: inQuote}, quoted(after.seed), tightening)
	}

	// A sublist that ends in an empty item, then another block of the spread item that holds it:
	// the sublist's only words deleted, and then the item's own where the name says so, which
	// leaves the item spread. goldmark ends an item at a blank line after an empty item inside it,
	// so both writers write the next block on the line right after the empty item's marker; the
	// item's spread is left unasserted.
	for _, emptied := range []struct {
		name, seed string
		words      []string
	}{
		{"then y, in a spread item whose first paragraph is empty (k, then P, deleted)", "- P\n\n  - k\n\n  y\n", []string{"k", "P"}},
		{"then a code block, in a spread item whose first paragraph is empty (k, then P, deleted)", "- P\n\n  - k\n\n  ```\n  c\n  ```\n", []string{"k", "P"}},
		{"then y, in a spread sub-item whose first paragraph is empty, under P (k, then Q, deleted)", "- P\n\n  - Q\n\n    - k\n\n    y\n", []string{"k", "Q"}},
		{"then y, in a spread item that holds w (k deleted)", "- w\n\n  - k\n\n  y\n", []string{"k"}},
	} {
		edits := make([]treeEdit, 0, len(emptied.words))
		for _, word := range emptied.words {
			edits = append(edits, deleting(word))
		}
		name := "a sublist ending in an empty item, " + emptied.name
		add(writerTreeRow{name: name, goSpread: spreadUnasserted, proofSpread: spreadUnasserted}, emptied.seed, edits...)
		add(writerTreeRow{name: name + ", in a quote", goSpread: spreadUnasserted, proofSpread: spreadUnasserted}, quoted(emptied.seed), edits...)
	}

	// The heading handler drops its final run of hard breaks. Empty or left on one ATX line,
	// a heading opens right after the table or quote without spreading the item.
	for _, before := range []struct {
		name, block, goBlock, proofBlock string
	}{
		{"table", "| a |\n| :- |\n| b |", "| a |\n| :--- |\n| b |", "| a  |\n| :- |\n| b  |"},
		{"quote", "> q", "> q", "> q"},
	} {
		seed := "- P\n" + indented(before.block, 2) + "\n  # Zed\n"
		for _, empty := range []bool{true, false} {
			heading, goHeading, proofHeading := "a heading ending in two hard breaks", "# Zed", "# Zed"
			edit := insertingBreaks("Zed", 2, false, noSoftBreak)
			if empty {
				heading, goHeading, proofHeading = "an empty heading", "# ", "#"
				edit = deleting("Zed")
			}
			add(writerTreeRow{
				name:        "a " + before.name + " then " + heading + " in a tight item",
				goWrites:    "- P\n" + indented(before.goBlock, 2) + "\n  " + goHeading + "\n",
				proofWrites: "* P\n" + indented(before.proofBlock, 2) + "\n  " + proofHeading + "\n",
				goSpread:    readsTight,
				proofSpread: readsTight,
			}, seed, edit, tightening)
		}
	}

	// Shift+Enter puts a hard break at the caret; a second one at the end of a paragraph splits
	// it, leaving an empty paragraph after it, which a third one breaks.
	add(writerTreeRow{name: "Shift+Enter at the end of Zed: a top-level paragraph"}, "Zed\n", breaking("Zed", 1))
	// R4: a paragraph that holds only hard breaks is written the way each writer writes an empty
	// one, which is nothing where the paragraph is not an item's first, so no reader reads a
	// paragraph back in its place, nor in an empty paragraph's.
	add(writerTreeRow{
		name: "Shift+Enter twice at the end of Zed: a top-level paragraph",
		read: &Node{Type: "doc", Children: []*Node{paragraph("Zed")}},
	}, "Zed\n\nX\n", deleting("X"))
	add(writerTreeRow{
		name: "Shift+Enter three times at the end of Zed: a top-level paragraph",
		read: &Node{Type: "doc", Children: []*Node{paragraph("Zed")}},
	}, "Zed\n\nX\n", breaking("X", 1), deleting("X"))
	add(writerTreeRow{name: "Shift+Enter at the end of Zed: a list item's paragraph"}, "- Alpha\n- Zed\n", breaking("Zed", 1))
	add(writerTreeRow{name: "Shift+Enter at the end of Zed: a quote's paragraph"}, "> Zed\n", breaking("Zed", 1))
	// R4, as above: the paragraph between the two is written as nothing.
	add(writerTreeRow{
		name: "Shift+Enter in an empty paragraph between two paragraphs (X deleted first)",
		read: &Node{Type: "doc", Children: []*Node{paragraph("A"), paragraph("B")}},
	}, "A\n\nX\n\nB\n", breaking("X", 1), deleting("X"))
	add(writerTreeRow{
		name: "Shift+Enter twice in an empty paragraph between two paragraphs (X deleted first)",
		read: &Node{Type: "doc", Children: []*Node{paragraph("A"), paragraph("B")}},
	}, "A\n\nX\n\nB\n", deleting("X"))
	add(writerTreeRow{name: "Shift+Enter between Zed and More in one paragraph (the space deleted first; the control)"}, "Zed More\n", deleting(" "), breaking("Zed", 1))

	// A space or a tab typed after Shift+Enter at the end of Zed: a hard break followed only by
	// U+0020 spaces or U+0009 tabs, which all writers keep as character references, with any bold
	// mark on them.
	for _, container := range []struct{ name, seed string }{
		{"a top-level paragraph", "Zed\n"},
		{"a list item's paragraph", "- Zed\n"},
		{"a quote's paragraph", "> Zed\n"},
	} {
		add(writerTreeRow{name: "Zed, Shift+Enter and a space: " + container.name}, container.seed, breakingThenTyping("Zed", " "))
		add(writerTreeRow{name: "Zed, Shift+Enter and a tab: " + container.name}, container.seed, breakingThenTyping("Zed", "\t"))
		add(writerTreeRow{name: "Zed, Shift+Enter and a bold space: " + container.name},
			container.seed, breakingThenTyping("Zed", "X"), replacingText("X", " ", "strong"))
	}
	add(writerTreeRow{name: "a bold space alone"}, "X\n", replacingText("X", " ", "strong"))
	add(writerTreeRow{name: "a bold space between Zed and More"}, "ZedXMore\n", replacingText("X", " ", "strong"))
	add(writerTreeRow{name: "a bold tab between Zed and More"}, "ZedXMore\n", replacingText("X", "\t", "strong"))
	add(writerTreeRow{name: "a bold space and tab between Zed and More"}, "ZedXMore\n", replacingText("X", " \t", "strong"))
	add(writerTreeRow{name: "an italic space after Zed"}, "ZedX\n", replacingText("X", " ", "emphasis"))
	add(writerTreeRow{name: "a strikethrough space between Zed and More"}, "ZedXMore\n", replacingText("X", " ", "strike_through"))
	// Space-only attention marks must not merge with a neighbouring asterisk mark. The two
	// browser writers and Go use underscores for the space mark, at either end and in the middle.
	for _, space := range []struct{ name, seed, mark, goWrites, proofWrites string }{
		{"italic Zed then a bold space", "*Zed*X\n", "strong", "*Zed*__&#32;__\n", "*Zed*__&#x20;__\n"},
		{"bold Zed then an italic space and More", "**Zed**XMore\n", "emphasis", "**Zed**_&#32;_&#77;ore\n", "**Zed**_&#x20;_&#x4D;ore\n"},
		{"a bold space before italic More", "X*More*\n", "strong", "__&#32;__*More*\n", "__&#x20;__*More*\n"},
		{"a bold space between italic words", "*Zed*X*More*\n", "strong", "*Zed*__&#32;__*More*\n", "*Zed*__&#x20;__*More*\n"},
		{"an italic space before bold More", "X**More**\n", "emphasis", "_&#32;_**More**\n", "_&#x20;_**More**\n"},
		{"an italic space before bold x", "X**x**\n", "emphasis", "_&#32;_**x**\n", "_&#x20;_**x**\n"},
		{"an italic space after bold Zed", "**Zed**X\n", "emphasis", "**Zed**_&#32;_\n", "**Zed**_&#x20;_\n"},
	} {
		add(writerTreeRow{name: space.name, goWrites: space.goWrites, proofWrites: space.proofWrites},
			space.seed, replacingText("X", " ", space.mark))
	}
	for _, astral := range []struct{ name, character, hex, decimal string }{
		{"an emoji", "😀", "&#x1F600;", "&#128512;"},
		{"an astral letter", "𝐀", "&#x1D400;", "&#119808;"},
	} {
		for _, mark := range []struct{ kind, delimiter string }{
			{"strong", "**"}, {"emphasis", "*"}, {"strike_through", "~~"},
		} {
			for _, before := range []bool{true, false} {
				where, seed := "before", astral.character+"XMore\n"
				goWrites := astral.decimal + mark.delimiter + "&#32;" + mark.delimiter + "&#77;ore\n"
				proofWrites := astral.hex + mark.delimiter + "&#x20;" + mark.delimiter + "&#x4D;ore\n"
				if !before {
					where, seed = "after", "ZedX"+astral.character+"\n"
					goWrites = "Ze&#100;" + mark.delimiter + "&#32;" + mark.delimiter + astral.decimal + "\n"
					proofWrites = "Ze&#x64;" + mark.delimiter + "&#x20;" + mark.delimiter + astral.hex + "\n"
				}
				add(writerTreeRow{
					name:     astral.name + " " + where + " a " + mark.kind + " space",
					goWrites: goWrites, proofWrites: proofWrites,
				}, seed, replacingText("X", " ", mark.kind))
			}
		}
	}
	add(writerTreeRow{
		name:        "both spaces when an outer bold mark also holds words",
		goWrites:    "Ze&#100;**&#32;*&#32;*&#77;ore**\n",
		proofWrites: "Zed ***&#x20;*&#x4D;ore**\n",
	}, "Zed**X*Y*More**\n", replacingText("X", " ", ""), replacingText("Y", " ", ""))
	// Milkdown moves the outer mark's first space out; the nested space and More keep their marks.
	browserRead, err := Parse("Zed ***Y*More**\n")
	if err != nil {
		t.Fatal(err)
	}
	replacingText("Y", " ", "")(t, browserRead)
	rows[len(rows)-1].proofRead = browserRead
	add(writerTreeRow{
		name:        "a space between bold words inside italic words",
		goWrites:    "*Use&#32;****Ctrl****&#32;****C****&#32;to copy*\n",
		proofWrites: "*Use **Ctrl** **C** to copy*\n",
	}, "*Use **Ctrl** **C** to copy*\n")

	// A transaction can set an attention mark's marker to `_`, which Parse normalizes to `*`.
	// Build these runs directly so each writer receives the marker attributes the editor holds.
	bold := func(value, marker string) *Node {
		return textNode(value, []Mark{strongMark(marker)})
	}
	italic := func(value, marker string) *Node {
		return textNode(value, []Mark{emphasisMark(marker)})
	}
	for _, input := range []struct {
		name  string
		nodes []*Node
	}{
		{"italic Zed (`_`) then a bold space (`*`)", []*Node{italic("Zed", "_"), bold(" ", "*")}},
		{"bold Zed (`_`) then an italic space (`*`) and More", []*Node{bold("Zed", "_"), italic(" ", "*"), textNode("More", nil)}},
		{"a bold space (`*`) before italic More (`_`)", []*Node{bold(" ", "*"), italic("More", "_")}},
		{"an italic space (`*`) before bold More (`_`)", []*Node{italic(" ", "*"), bold("More", "_")}},
		{"a bold space (`*`) between italic Zed (`*`) and italic More (`_`)", []*Node{italic("Zed", "*"), bold(" ", "*"), italic("More", "_")}},
		{"a bold space (`*`) between italic Zed (`_`) and italic More (`*`)", []*Node{italic("Zed", "_"), bold(" ", "*"), italic("More", "*")}},
		{"an italic space (`*`) between bold Zed (`*`) and bold More (`_`)", []*Node{bold("Zed", "*"), italic(" ", "*"), bold("More", "_")}},
		{"Ze, italic d (`_`), a bold space (`*`) and More", []*Node{textNode("Ze", nil), italic("d", "_"), bold(" ", "*"), textNode("More", nil)}},
		{"snake, bold case (`_`), an italic space (`*`) and x", []*Node{textNode("snake", nil), bold("case", "_"), italic(" ", "*"), textNode("x", nil)}},
	} {
		add(writerTreeRow{name: input.name}, "X\n", setInline(input.nodes))
	}

	// A bold or italic mark whose stored marker differs from the one beside it is closed and opened
	// again, beside a mark of only spaces or tabs: bold Zed (`_`), a bold-italic space (`*`) and bold
	// More (`*`) in a paragraph, a quote and a list item, and the inputs of a generated sweep over
	// mixed markers (mixed-marker sweep), each in its own container. Every writer's Markdown reads
	// back in both readers with every mark, and no delimiter as text; goWrites is the paragraph's line
	// as Go writes it, after the container's markers. Both readers read every marker as `*`, so the
	// two Zed texts of sweep 11, whose marks differ only in their markers, read back as one text
	// (asMarkdownHoldsIt).
	boldItalic := func(value, marker string) *Node {
		return textNode(value, []Mark{strongMark(marker), emphasisMark(marker)})
	}
	for _, input := range []struct {
		name, container, goWrites string
		nodes                     []*Node
	}{
		{"bold Zed marked _, a bold-italic space marked *, bold More marked *", "", "**Ze&#100;*****&#32;*&#77;ore**", []*Node{
			bold("Zed", "_"), boldItalic(" ", "*"), bold("More", "*"),
		}},
		{"mixed-marker sweep 1: an italic double space, bold-italic x and an italic flag", "a list item", "*&#32;&#32;****x****🇺🇸*", []*Node{
			italic("  ", "*"), boldItalic("x", "_"), italic("🇺🇸", "*"),
		}},
		{"mixed-marker sweep 2: bold-italic punctuation, a bold flag, a bold-italic tab and a bold emoji", "a list item", "***!*&#127482;&#127480;*****&#9;*&#128512;**", []*Node{
			boldItalic("!", "_"), bold("🇺🇸", "_"), boldItalic("\t", "*"), bold("😀", "*"),
		}},
		{"mixed-marker sweep 3: bold d, a bold-italic double space and bold words", "a list item", "**&#100;*****&#32;&#32;*&#97; b**", []*Node{
			bold("d", "_"), boldItalic("  ", "*"), bold("a b", "*"),
		}},
		{"mixed-marker sweep 4: italic x, a bold emoji, a bold-italic double space and bold punctuation", "a list item", "*&#120;***&#128512;*****&#32;&#32;*!**", []*Node{
			italic("x", "*"), bold("😀", "_"), boldItalic("  ", "*"), bold("!", "*"),
		}},
		{"mixed-marker sweep 5: a bold emoji, a bold-italic space and a bold emoji", "a list item", "**&#128512;*****&#32;*&#128512;**", []*Node{
			bold("😀", "_"), boldItalic(" ", "*"), bold("😀", "*"),
		}},
		{"mixed-marker sweep 6: bold Zed and a flag, a bold-italic space and a bold flag", "a quote", "**Zed\U0001F1FA&#127480;*****&#32;*&#127482;\U0001F1F8**", []*Node{
			bold("Zed🇺🇸", "*"), boldItalic(" ", "_"), bold("🇺🇸", "_"),
		}},
		{"mixed-marker sweep 7: bold words, a bold-italic double space, a bold flag and strikethrough x", "a quote", "**a &#98;*****&#32;&#32;*&#127482;\U0001F1F8**~~x~~", []*Node{
			bold("a b", "_"), boldItalic("  ", "*"), bold("🇺🇸", "*"), textNode("x", []Mark{{Type: "strike_through"}}),
		}},
		{"mixed-marker sweep 8: bold words, a bold-italic tab and bold punctuation", "a quote", "**a &#98;*****&#9;*!**", []*Node{
			bold("a b", "_"), boldItalic("\t", "*"), bold("!", "*"),
		}},
		{"mixed-marker sweep 9: bold-italic d, italic x, a bold-italic tab and italic punctuation", "a quote", "***d**&#120;****&#9;**!*", []*Node{
			boldItalic("d", "*"), italic("x", "*"), boldItalic("\t", "_"), italic("!", "_"),
		}},
		{"mixed-marker sweep 10: a bold emoji, a bold-italic space and bold punctuation", "a quote", "**&#128512;*****&#32;*!**", []*Node{
			bold("😀", "_"), boldItalic(" ", "*"), bold("!", "*"),
		}},
		{"mixed-marker sweep 11: an italic double space, bold-italic words with different markers and italic words", "a paragraph", "*&#32;&#32;****ZedZed****Zed*", []*Node{
			italic("  ", "*"), boldItalic("Zed", "_"), boldItalic("Zed", "*"), italic("Zed", "*"),
		}},
		{"mixed-marker sweep 12: an italic double space, bold-italic x, italic d and bold x", "a paragraph", "*&#32;&#32;****x****d***x**", []*Node{
			italic("  ", "*"), boldItalic("x", "_"), italic("d", "*"), bold("x", "_"),
		}},
		{"mixed-marker sweep 13: an italic double space, bold-italic Zed and an italic emoji", "a paragraph", "*&#32;&#32;****Zed****😀*", []*Node{
			italic("  ", "_"), boldItalic("Zed", "*"), italic("😀", "_"),
		}},
		{"mixed-marker sweep 14: an italic space, bold-italic d and italic punctuation", "a paragraph", "*&#32;****d****!*", []*Node{
			italic(" ", "*"), boldItalic("d", "_"), italic("!", "*"),
		}},
		{"mixed-marker sweep 15: bold words, a bold-italic space and bold x", "a paragraph", "**a &#98;*****&#32;*&#120;**", []*Node{
			bold("a b", "_"), boldItalic(" ", "*"), bold("x", "*"),
		}},
		{"mixed-marker sweep 16: italic d, bold Zed, a bold-italic double space and a bold flag", "a paragraph", "*d***Ze&#100;*****&#32;&#32;*&#127482;\U0001F1F8**", []*Node{
			italic("d", "*"), bold("Zed", "_"), boldItalic("  ", "*"), bold("🇺🇸", "*"),
		}},
		{"mixed-marker sweep 17: bold-italic x, bold punctuation, a bold-italic double space and bold punctuation", "a paragraph", "***&#120;*****!*****&#32;&#32;*!**", []*Node{
			boldItalic("x", "*"), bold("!", "_"), boldItalic("  ", "*"), bold("!", "*"),
		}},
	} {
		for _, container := range inlineContainers {
			if input.container != "" && input.container != container.name {
				continue
			}
			// Each container's paragraph holds texts of its own, as each emoji edge row's does.
			nodes := make([]*Node, len(input.nodes))
			for at, node := range input.nodes {
				copied := *node
				nodes[at] = &copied
			}
			add(writerTreeRow{name: input.name + ", in " + container.name, goWrites: container.markers + input.goWrites + "\n"},
				container.seed, setInline(nodes))
		}
	}

	// An emoji, a flag or a ZWJ sequence at the edge of a word mark beside a mark of only a space, in
	// a paragraph, a quote and a list item. Go's reader counts the character as punctuation, and the
	// engine reads one UTF-16 unit of it, which is neither whitespace nor punctuation to it, so each
	// writer writes each delimiter beside it to open or close in both readers. In the last input the
	// italic covers the space and the emoji, so Milkdown moves the space out of that mark, and both
	// browser writers write the space unmarked (proofRead); Go keeps the italic on the space and
	// writes the emoji after the fused run `****` as a character reference
	// (closesBeforeAstralPunctuation). The live editor writes the `x` after `***😀***` unencoded,
	// which Go's reader reads as text: a delimiter at a punctuation boundary between a mark that
	// holds words and the text outside it, which the repair of the inline writers fixes, so for those
	// three rows the engine alone reads that writing back (liveUnreadInGo). Each row also gives the
	// exact line Go writes.
	type emojiEdge struct {
		name  string
		nodes func() []*Node
		// browserNodes, where set, is the paragraph's children as both browser writers' Markdown
		// reads back, where Milkdown moves a space out of a mark.
		browserNodes func() []*Node
		// goWrites is the paragraph's line as Go writes it, after the container's markers.
		goWrites       string
		liveUnreadInGo string
	}
	var edges []emojiEdge
	for _, character := range []struct{ name, value string }{{"an emoji", "😀"}, {"a flag", "🇺🇸"}, {"a ZWJ sequence", "👩\u200d💻"}} {
		edges = append(edges, emojiEdge{
			name: fmt.Sprintf("A, italic %sMid (%s), a bold space and x", character.value, character.name),
			nodes: func() []*Node {
				return []*Node{textNode("A", nil), italic(character.value+"Mid", "*"), bold(" ", "*"), textNode("x", nil)}
			},
			goWrites: "&#65;*" + character.value + "Mid*__&#32;__&#120;",
		})
	}
	edges = append(edges, emojiEdge{
		name: "A, an italic space, a bold emoji and x",
		nodes: func() []*Node {
			return []*Node{textNode("A", nil), italic(" ", "*"), bold("😀", "*"), textNode("x", nil)}
		},
		goWrites: "&#65;_&#32;_**&#128512;**&#120;",
	}, emojiEdge{
		name: "A, an italic space, a bold-italic emoji and x",
		nodes: func() []*Node {
			return []*Node{textNode("A", nil), italic(" ", "*"), boldItalic("😀", "*"), textNode("x", nil)}
		},
		browserNodes: func() []*Node { return []*Node{textNode("A ", nil), boldItalic("😀", "*"), textNode("x", nil)} },
		goWrites:     "&#65;*&#32;****&#128512;***&#120;",
		liveUnreadInGo: "the live editor writes the x after the bold-italic emoji unencoded, a delimiter at a punctuation " +
			"boundary between a mark that holds words and the text outside it, which the repair of the inline writers fixes",
	})
	for _, edge := range edges {
		for _, container := range inlineContainers {
			add(writerTreeRow{
				name:           "emoji edge: " + edge.name + ", in " + container.name,
				goWrites:       container.markers + edge.goWrites + "\n",
				liveUnreadInGo: edge.liveUnreadInGo,
			}, container.seed, setInline(edge.nodes()))
			if edge.browserNodes == nil {
				continue
			}
			browserRead, err := Parse(container.seed)
			if err != nil {
				t.Fatal(err)
			}
			setInline(edge.browserNodes())(t, browserRead)
			rows[len(rows)-1].proofRead = browserRead
		}
	}

	// A paragraph's final run of hard breaks, put in as nodes, as a transaction puts them in and an
	// imported or a collaborator's document can hold them, since a second Shift+Enter at a
	// paragraph's end splits the paragraph. Both writers write the whole run as nothing: one to
	// three breaks after Zed, or in a paragraph of breaks alone, at the top level and in each
	// container; and alone in an item's first paragraph over another block of the item, which must
	// stay in the item once that paragraph is written as nothing.
	hardBreaks := func(count int) string {
		if count == 1 {
			return "1 hard break"
		}
		return fmt.Sprintf("%d hard breaks", count)
	}
	for _, container := range []struct{ name, seed string }{
		{"a top-level paragraph", "Zed\n"},
		{"a quote's paragraph", "> Zed\n"},
		{"a paragraph in a quote in a quote", "> > Zed\n"},
		{"a list item's paragraph", "- Zed\n"},
		{"a list item's paragraph in a quote", "> - Zed\n"},
		{"a quote's paragraph in a list item", "- P\n  > Zed\n"},
		{"a table cell", "| Zed |\n| - |\n| c |\n"},
	} {
		for _, breaks := range []int{1, 2, 3} {
			for _, empty := range []bool{false, true} {
				where := "after Zed"
				if empty {
					where = "in a paragraph of breaks alone"
				}
				add(writerTreeRow{name: fmt.Sprintf("%s as nodes %s: %s", hardBreaks(breaks), where, container.name)}, container.seed, insertingBreaks("Zed", breaks, empty, noSoftBreak))
			}
		}
	}
	for _, over := range []struct{ what, seed string }{
		{"a sublist", "- X\n  - Kid\n"},
		{"a quote", "- X\n  > Kid\n"},
		{"a sublist, in an ordered item", "1. X\n   - Kid\n"},
		{"a sublist, in a sub-item", "- P\n  - X\n    - Kid\n"},
		{"a sublist, in a task", "- [ ] X\n  - Kid\n"},
	} {
		for _, breaks := range []int{1, 2, 3} {
			add(writerTreeRow{name: fmt.Sprintf("%s as nodes alone in an item's first paragraph, over %s", hardBreaks(breaks), over.what)}, over.seed, insertingBreaks("X", breaks, true, noSoftBreak))
		}
	}
	// A sub-item on the line right after a table in a tight item, over a sublist that opens with an
	// empty item, whose first paragraph holds only a soft line break, hard breaks that end in one, or
	// a soft line break and then a hard break: a paragraph both writers write as nothing, so the
	// sub-item writes its sublist on its marker's line, and the sublist stays in it; at the top level
	// and in a quote. The last pins Go's writing (goWrites).
	const softBreakSeed = "- P\n  | a |\n  | - |\n  | b |\n\n  - Z\n\n    -\n    - Kid\n"
	for _, holds := range []struct {
		what     string
		breaks   int
		soft     softBreak
		goWrites string
	}{
		{"only a soft line break", 1, softLast, ""},
		{"two hard breaks and a soft line break", 3, softLast, ""},
		{"a soft line break and a hard break", 2, softFirst, "- P\n  | a |\n  | --- |\n  | b |\n  - - \n    - Kid\n"},
	} {
		name := "a sub-item right after a table whose first paragraph holds " + holds.what + ", over a sublist, every list tight"
		edit := insertingBreaks("Z", holds.breaks, true, holds.soft)
		add(writerTreeRow{name: name, goWrites: holds.goWrites}, softBreakSeed, edit, tightening)
		add(writerTreeRow{name: name + ", in a quote", goWrites: quoted(holds.goWrites)}, quoted(softBreakSeed), edit, tightening)
	}

	// A heading's final run of hard breaks, by Shift+Enter at the end of Zed and as nodes, after Zed
	// or in a heading of breaks alone, at levels 1 and 2, where a heading holding a break is written
	// setext, and at level 3, where it is written ATX. Both writers write the whole run as nothing,
	// so the heading reads back a heading at its level, of its words alone.
	for level := 1; level <= 3; level++ {
		seed := strings.Repeat("#", level) + " Zed\n"
		heading := fmt.Sprintf("a level-%d heading", level)
		add(writerTreeRow{name: "Shift+Enter at the end of Zed: " + heading}, seed, breaking("Zed", 1))
		for _, breaks := range []int{1, 2} {
			for _, empty := range []bool{false, true} {
				where := "after Zed"
				if empty {
					where = "in a heading of breaks alone"
				}
				add(writerTreeRow{name: fmt.Sprintf("%s as nodes %s: %s", hardBreaks(breaks), where, heading)}, seed, insertingBreaks("Zed", breaks, empty, noSoftBreak))
			}
		}
	}

	for _, typed := range []struct{ name, seed string }{
		{"a quote's paragraph before another paragraph of the quote", "> Zed\n>\n> More\n"},
		{"a quote's last paragraph before a paragraph outside it", "> Zed\n\nOutside\n"},
		{"a quoted list's last item before a paragraph outside the quote", "> - Alpha\n> - Zed\n\nOutside\n"},
		{"a quoted list's item before the next item", "> - Zed\n> - Bravo\n"},
		{"a top-level list's item before the next item", "- Zed\n- Bravo\n"},
	} {
		add(writerTreeRow{name: "a line feed typed at the end of Zed: " + typed.name}, typed.seed, typing("Zed", "\n"))
	}
	// Typed at the start of the outer item of the Bravo line, whose first paragraph is empty.
	for _, typed := range []struct{ where, seed string }{
		{"in a quote", "> - Alpha\n> - Zed\n>   - Bravo\n> - Charlie\n"},
		{"top level", "- Alpha\n- Zed\n  - Bravo\n- Charlie\n"},
		{"three markers, in a quote", "> - Alpha\n> - Zed\n>   - - Bravo\n"},
	} {
		add(writerTreeRow{name: `"Zed\n" typed as one text at the start of the outer item of the Bravo line, ` + typed.where}, typed.seed, typing("Zed", "\n"))
	}
	for _, broken := range []struct{ where, seed string }{
		{"top level", "- Alpha\n- Zed\n  - Bravo\n"},
		{"in a quote", "> - Alpha\n> - Zed\n>   - Bravo\n"},
	} {
		add(writerTreeRow{name: "Zed and a line break at the start of the outer item of `- - Bravo`, " + broken.where}, broken.seed, breaking("Zed", 1))
	}

	// Enter at the end of Zed, in a spread item that holds a sublist, splits the item in two, the
	// new one holding an empty paragraph and the sublist, and both spread.
	for _, over := range []struct {
		name, seed string
		edits      []treeEdit
	}{
		{"an empty sub-item", "- Zed\n- - X\n", []treeEdit{deleting("X"), spreadingFrom("Zed")}},
		{"`2. Kid`", "- Zed\n- 2. Kid\n", []treeEdit{spreadingFrom("Zed")}},
		{"an empty sub-item, the list after a bullet list (its writer's other bullet)", "- One\n\n* Zed\n* - X\n", []treeEdit{deleting("X"), spreadingFrom("Zed")}},
	} {
		add(writerTreeRow{name: "Enter at the end of Zed over " + over.name}, over.seed, over.edits...)
		add(writerTreeRow{name: "Enter at the end of Zed over " + over.name + ", in a quote"}, quoted(over.seed), over.edits...)
	}

	// The grid: a block after another block in a list item, each first block followed by each
	// second, in a tight and a spread item whose first paragraph holds words or is empty (X
	// deleted), at the top level and in a quote. A second block named as an empty item, or as an
	// item opening with an empty paragraph, has its word Z deleted.
	firsts := []struct{ name, block string }{
		{"a table", "| a |\n| - |\n| b |"},
		{"a quote", "> q"},
		{"a sublist ending in words", "- a"},
		{"a code block", "```\nc\n```"},
	}
	seconds := []struct {
		name, block string
		deleted     []string
	}{
		{"a paragraph", "y", nil},
		{"a table", "| t |\n| - |\n| u |", nil},
		{"an empty item, `-`", "- Z", []string{"Z"}},
		{"an empty item, `*`", "* Z", []string{"Z"}},
		{"an empty item, ordered", "1. Z", []string{"Z"}},
		{"an item with words, `+`", "+ w", nil},
		{"an item with words, ordered", "1. w", nil},
		{"an item with words, ordered past 1", "2. w", nil},
		{"a quote", "> r", nil},
		{"a code block", "```\nd\n```", nil},
		{"a heading", "# h", nil},
		{"a rule", "***", nil},
		{"an item opening with an empty paragraph over a list, `-`", "- - Z", []string{"Z"}},
		{"an item opening with an empty paragraph over a list, `*`", "* * Z", []string{"Z"}},
		{"an item opening with an empty paragraph over a list, ordered", "1. 1. Z", []string{"Z"}},
		{"an item opening with an empty paragraph over a code block", "- Z\n  ```\n  d\n  ```", []string{"Z"}},
		{"an item opening with an empty paragraph over a quote", "- Z\n  > r", []string{"Z"}},
	}
	// The pairs whose second block, on the line right after the first, would read as part of it:
	// as a row of the table, or as a lazy line of the paragraph the quote or the sublist ends in.
	// In a tight item, each writer writes a blank line between the two, but for the two exceptions
	// below.
	keptApart := map[string]bool{
		"a table then a paragraph":                        true,
		"a table then a table":                            true,
		"a table then an empty item, `-`":                 true,
		"a table then an empty item, `*`":                 true,
		"a table then an empty item, ordered":             true,
		"a table then an item with words, ordered past 1": true,
		"a quote then a paragraph":                        true,
		"a quote then a table":                            true,
		"a quote then a quote":                            true,
		"a sublist ending in words then a paragraph":      true,
		"a sublist ending in words then a table":          true,
	}
	for _, first := range firsts {
		for _, second := range seconds {
			for _, outer := range []string{"- ", "1. "} {
				for _, words := range []string{"P", "X"} {
					for _, tight := range []bool{true, false} {
						for _, inQuote := range []bool{false, true} {
							seed := outer + words + "\n" + indented(first.block, len(outer)) + "\n\n" + indented(second.block, len(outer)) + "\n"
							kind, opening, spread, where := "bullet", "with words", "tight", ""
							if outer == "1. " {
								kind = "ordered"
							}
							var edits []treeEdit
							if words == "X" {
								opening = "with an empty first paragraph"
								edits = append(edits, deleting("X"))
							}
							for _, word := range second.deleted {
								edits = append(edits, deleting(word))
							}
							if tight {
								edits = append(edits, tightening)
							} else {
								spread = "spread"
							}
							if inQuote {
								seed, where = quoted(seed), ", in a quote"
							}
							row := writerTreeRow{name: fmt.Sprintf("grid: %s then %s, %s item %s, %s%s", first.name, second.name, kind, opening, spread, where)}
							if tight && keptApart[first.name+" then "+second.name] {
								row.goSpread, row.proofSpread = readsSpread, readsSpread
								switch {
								case first.name == "a sublist ending in words" && inQuote:
									// As for `y` after a sublist in a quote, above.
									row.goSpread, row.proofSpread = readsTight, readsTight
								case first.name == "a table" && words == "X" && strings.HasPrefix(second.name, "an empty item, `"):
									row.goSpread, row.goWrites = readsTight, bareDashAfterTable[outer]
									if inQuote {
										row.goWrites = quoted(row.goWrites)
									}
								}
							}
							add(row, seed, edits...)
						}
					}
				}
			}
		}
	}

	// The exact Markdown each writer writes for a few rows: an item's empty first paragraph before a
	// paragraph as `[]()`, the paragraph after a blank line, and each later empty paragraph before it
	// as `[]()` of its own; the markers of an empty item each on a line of their own, the quote's
	// marker on the line a line feed opens, the blank line after a table, an emptied task's block
	// inside its plain item, a text of spaces or tabs alone after a hard break, under a mark and as a
	// task's words as character references, and a heading ATX without its final hard breaks. Parse
	// reads a seed's `| - |` as a column with no alignment, whose delimiter row Go's Render writes as
	// `| --- |` and the Proof editor as `| - |`.
	written := map[string]struct{ goWrites, proofWrites string }{
		"Enter before Bravo, three markers": {"- Alpha\n- \n  - \n    - \n    - Bravo\n", "* Alpha\n*\n  *\n    *\n    * Bravo\n"},
		`"Zed\n" typed as one text at the start of the outer item of the Bravo line, in a quote`:                      {"> - Alpha\n> - Zed\n>\n>   - Bravo\n> - Charlie\n", ""},
		"Enter at the end of Zed over an empty sub-item":                                                              {"- Zed\n- \n  - \n", "* Zed\n*\n  *\n"},
		"X deleted (Backspace) from an empty item right after a table in an item (`*` marker), every list made tight": {bareDashAfterTable["- "], ""},
		"grid: a table then a paragraph, bullet item with words, tight":                                               {"- P\n  | a |\n  | --- |\n  | b |\n\n  y\n", "* P\n  | a |\n  | - |\n  | b |\n\n  y\n"},
		"grid: a table then an empty item, ordered, bullet item with words, tight":                                    {"- P\n  | a |\n  | --- |\n  | b |\n\n  1. \n", "* P\n  | a |\n  | - |\n  | b |\n\n  1.\n"},
		"2 hard breaks as nodes after Zed: a quote's paragraph":                                                       {"> Zed\n", "> Zed\n"},
		"2 hard breaks as nodes in a paragraph of breaks alone: a list item's paragraph":                              {"- \n", "*\n"},
		"X deleted (Backspace) from a task before a code block, tight":                                                {"- ```\n  c\n  ```\n", "*\n  ```\n  c\n  ```\n"},
		"Zed, Shift+Enter and a space: a quote's paragraph":                                                           {"> Zed\\\n> &#32;\n", "> Zed\\\n> &#x20;\n"},
		"Zed, Shift+Enter and a tab: a top-level paragraph":                                                           {"Zed\\\n&#9;\n", "Zed\\\n&#x9;\n"},
		"Zed, Shift+Enter and a tab: a list item's paragraph":                                                         {"- Zed\\\n  &#9;\n", "* Zed\\\n  &#x9;\n"},
		"Zed, Shift+Enter and a tab: a quote's paragraph":                                                             {"> Zed\\\n> &#9;\n", "> Zed\\\n> &#x9;\n"},
		"Shift+Enter at the end of Zed: a level-1 heading":                                                            {"# Zed\n", "# Zed\n"},
		"2 hard breaks as nodes after Zed: a level-2 heading":                                                         {"## Zed\n", "## Zed\n"},
		"foo replaced by a space: a task alone":                                                                       {"- [ ] &#32;\n", "* [ ] &#x20;\n"},
		"foo replaced by a space: a task before a code block":                                                         {"- [ ] &#32;\n  ```\n  c\n  ```\n", "* [ ] &#x20;\n  ```\n  c\n  ```\n"},
		"foo replaced by a space: a task before a sublist":                                                            {"- [ ] &#32;\n  - k\n", "* [ ] &#x20;\n  * k\n"},
		"foo replaced by a tab: a task alone":                                                                         {"- [ ] &#9;\n", "* [ ] &#x9;\n"},
		"foo replaced by a tab: a task before a code block":                                                           {"- [ ] &#9;\n  ```\n  c\n  ```\n", "* [ ] &#x9;\n  ```\n  c\n  ```\n"},
		"Zed, Shift+Enter and a bold space: a top-level paragraph":                                                    {"Zed\\\n**&#32;**\n", "Zed\\\n**&#x20;**\n"},
		"Zed, Shift+Enter and a bold space: a list item's paragraph":                                                  {"- Zed\\\n  **&#32;**\n", "* Zed\\\n  **&#x20;**\n"},
		"Zed, Shift+Enter and a bold space: a quote's paragraph":                                                      {"> Zed\\\n> **&#32;**\n", "> Zed\\\n> **&#x20;**\n"},
		"a bold space between Zed and More":                                                                           {"Ze&#100;**&#32;**&#77;ore\n", "Ze&#x64;**&#x20;**&#x4D;ore\n"},
		"a bold tab between Zed and More":                                                                             {"Ze&#100;**&#9;**&#77;ore\n", "Ze&#x64;**&#x9;**&#x4D;ore\n"},
		"a bold space and tab between Zed and More":                                                                   {"Ze&#100;**&#32;&#9;**&#77;ore\n", "Ze&#x64;**&#x20;&#x9;**&#x4D;ore\n"},
		"an italic space after Zed":                                                                                   {"Ze&#100;*&#32;*\n", "Ze&#x64;*&#x20;*\n"},
		"a strikethrough space between Zed and More":                                                                  {"Ze&#100;~~&#32;~~&#77;ore\n", "Ze&#x64;~~&#x20;~~&#x4D;ore\n"},
		"a bold space alone": {"**&#32;**\n", "**&#x20;**\n"},
		emptyFirst + "a plain item under `-`, top level, tight":                                  {"- []()\n\n  After\n", "* []()\n\n  After\n"},
		emptyFirst + "a plain item under `-`, in a quote, tight":                                 {"> - []()\n>\n>   After\n", "> * []()\n>\n>   After\n"},
		emptyFirst + "a plain item under `1.`, top level, tight":                                 {"1. []()\n\n   After\n", "1. []()\n\n   After\n"},
		emptyFirst + "an emptied task under `-`, top level, tight":                               {"- [ ] []()\n\n  After\n", "* [ ] []()\n\n  After\n"},
		emptyFirst + "an emptied checked task under `-`, top level, tight":                       {"- [x] []()\n\n  After\n", "* [x] []()\n\n  After\n"},
		emptyFirst + "an emptied checked task under `-`, in a quote, tight":                      {"> - [x] []()\n>\n>   After\n", "> * [x] []()\n>\n>   After\n"},
		emptyFirst + "an emptied task under `1.`, top level, tight":                              {"1. [ ] []()\n\n   After\n", "1. [ ] []()\n\n   After\n"},
		emptyFirst + "an emptied checked task under `1.`, top level, tight":                      {"1. [x] []()\n\n   After\n", "1. [x] []()\n\n   After\n"},
		emptyFirst + "two empty paragraphs, a plain item under `-`, top level, tight":            {"- []()\n\n  []()\n\n  After\n", "* []()\n\n  []()\n\n  After\n"},
		emptyFirst + "three empty paragraphs, tight":                                             {"- []()\n\n  []()\n\n  []()\n\n  After\n", "* []()\n\n  []()\n\n  []()\n\n  After\n"},
		emptyFirst + "two empty paragraphs, an emptied checked task under `-`, top level, tight": {"- [x] []()\n\n  []()\n\n  After\n", "* [x] []()\n\n  []()\n\n  After\n"},
		// The run's joins: the outer item of the last is written spread.
		emptyRunJoin + "two empty paragraphs then a list starting at 2, tight":                                                               {"- []()\n\n  []()\n\n  2. c\n", "* []()\n\n  []()\n\n  2. c\n"},
		emptyRunJoin + "two empty paragraphs then a list whose first item is empty, tight":                                                   {"- []()\n\n  []()\n\n  - \n  - c\n", "* []()\n\n  []()\n\n  *\n  * c\n"},
		emptyRunJoin + "two empty paragraphs then a level-1 heading holding a hard break between two words, tight":                           {"- []()\n\n  []()\n\n  One\\\n  two\n  ===\n", "* []()\n\n  []()\n\n  One\\\n  two\n  ===\n"},
		emptyRunJoin + "two empty paragraphs, a table, then a list whose first item is empty, tight":                                         {"- []()\n\n  []()\n\n  | a |\n  | --- |\n  | b |\n\n  - \n  - c\n", "* []()\n\n  []()\n\n  | a |\n  | - |\n  | b |\n\n  *\n  * c\n"},
		emptyRunJoin + "words, then a sublist whose last item holds only two empty paragraphs, then a paragraph, tight":                      {"- W\n\n  - []()\n\n    []()\n\n  After\n", "* W\n\n  * []()\n\n    []()\n\n  After\n"},
		emptyRunJoin + "words, then a sublist ending in a sub-item whose last item holds only two empty paragraphs, then a paragraph, tight": {"- W\n\n  - P\n    - []()\n\n      []()\n\n  After\n", "* W\n\n  * P\n    * []()\n\n      []()\n\n  After\n"},
	}
	for index := range rows {
		if exact, held := written[rows[index].name]; held {
			rows[index].goWrites, rows[index].proofWrites = exact.goWrites, exact.proofWrites
			delete(written, rows[index].name)
		}
	}
	for name := range written {
		t.Errorf("no row is named %q", name)
	}
	return rows
}
