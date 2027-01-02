package blockcut_test

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/blockcut"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/textparts"
)

func storedBlock(t *testing.T, markdown string) (*pmdoc.Node, string) {
	t.Helper()
	tree, err := pmdoc.Parse(markdown + "\n")
	if err != nil {
		t.Fatal(err)
	}
	if text, err := pmdoc.Render(tree); err != nil || text != markdown+"\n" || len(tree.Children) != 1 {
		t.Fatalf("%q is stored as %q in %d blocks (%v)", markdown, text, len(tree.Children), err)
	}
	return tree.Children[0], markdown
}

func rangeIn(t *testing.T, text, part string) textparts.Range {
	t.Helper()
	at := strings.Index(text, part)
	if at < 0 || strings.LastIndex(text, part) != at {
		t.Fatalf("%q does not stand once in %q", part, text)
	}
	return textparts.Range{Start: at, End: at + len(part)}
}

func shown(text string, cuts []blockcut.Cut) string {
	var out []string
	for _, cut := range cuts {
		out = append(out, fmt.Sprintf("%q starts %t, ends %t, nested %t, changes %d to %d", text[cut.Text.Start:cut.Text.End], cut.Starts, cut.Ends, cut.Nested, cut.First, cut.Last))
	}
	return strings.Join(out, "\n")
}

func every(textparts.Range) bool { return true }

func none(textparts.Range) bool { return false }

func cutsOfUpload(block *pmdoc.Node, text, next string, everyEscape func(textparts.Range) bool, ends blockcut.Ends) ([]blockcut.Cut, bool) {
	return blockcut.OfUpload(block, text, next, everyEscape, ends, textparts.Words(text, next))
}

func TestAChangeIsCutAtWordsThatStandOnce(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, block string
		changes     []string
		want        string
	}{
		{"between words", "One two three. Four **five** six. Seven eight nine.", []string{"five"}, `" **five** " starts false, ends false, nested false, changes 0 to 1`},
		{"at the start of a paragraph", "One two three. Four **five** six.", []string{"One"}, `"One " starts true, ends false, nested false, changes 0 to 1`},
		{"at the end of a paragraph", "One two three. Four five six.", []string{"six"}, `" six." starts false, ends true, nested false, changes 0 to 1`},
		{"words that stand twice", "so it goes on and so it goes on and so it goes *off* and so it goes on and so it goes on", []string{"off"}, `" so it goes *off* and so it goes on and so " starts false, ends false, nested false, changes 0 to 1`},
		{"beside words that an attribute holds too", "Say aa bb **cc** and then a [link](https://example.com/x \"aa bb cc\")!", []string{"!"}, `" [link](https://example.com/x \"aa bb cc\")!" starts false, ends true, nested false, changes 0 to 1`},
		{"at the start of a list item that begins with a mark", "- one plain item\n- **another** item with words in it", []string{"another"}, `"**another** " starts true, ends false, nested true, changes 0 to 1`},
		{"two changes far apart", "Alpha beta gamma. Delta epsilon zeta. Eta theta iota. Kappa lambda mu.", []string{"beta", "theta"}, "\" beta \" starts false, ends false, nested false, changes 0 to 1\n\" theta \" starts false, ends false, nested false, changes 1 to 2"},
		{"two changes side by side", "Alpha beta gamma delta epsilon zeta.", []string{"gamma", "delta"}, `" gamma delta " starts false, ends false, nested false, changes 0 to 2`},
		{"in a list item", "- one plain item\n- another item with words in it\n- the last item", []string{"with"}, `" with " starts false, ends false, nested true, changes 0 to 1`},
		{"at the start of a list item", "- one plain item\n- another item with words in it\n- the last item", []string{"another"}, `"another " starts true, ends false, nested true, changes 0 to 1`},
		{"the sign of a list item", "- one plain item\n- another item with words in it", []string{"- o"}, ""},
		{"at the end of a list item", "- one plain item\n- another item with words in it\n- the last item", []string{"words in it"}, `" words in it" starts false, ends true, nested true, changes 0 to 1`},
		{"in the cell of a table", "| h one | h two |\n| --- | --- |\n| the first words here | other |", []string{"first"}, `" first " starts false, ends false, nested true, changes 0 to 1`},
		{"a whole cell", "| h one | h two |\n| --- | --- |\n| the first words here | other |", []string{"other"}, `"other" starts true, ends true, nested true, changes 0 to 1`},
		{"across two list items", "- one plain item\n- another item with words", []string{"item\n- another"}, ""},
		{"a heading", "## Words of a heading that is long", []string{"heading"}, ""},
		{"after letters of two bytes", "Zwölf Bären über Köln. Der *schöne* Tag.", []string{"schöne"}, `" *schöne* " starts false, ends false, nested false, changes 0 to 1`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			block, text := storedBlock(t, test.block)
			parts := make([]textparts.Part, len(test.changes))
			for index, change := range test.changes {
				at := rangeIn(t, text, change)
				parts[index] = textparts.Part{Stored: at, New: at}
			}
			cuts, ok := blockcut.OfUpload(block, text, text, every, blockcut.InPlainWords, parts)
			if got := shown(text, cuts); got != test.want || ok != (test.want != "") {
				t.Errorf("the change is cut at\n%s (%t), want\n%s", got, ok, test.want)
			}
		})
	}
}

func TestACutHoldsTheNodesOfItsText(t *testing.T) {
	t.Parallel()
	words := strings.Fields("plain words in a row, 12 apples and 7 pears zwölf 😀 *slanted* **bold** `code` [link](https://example.com/x) a\\_b \\[x] \\* 1\\. www end. (see) more, less")
	without := 0
	for seed := range uint64(400) {
		g := rand.New(rand.NewPCG(seed, 3))
		var paragraph []string
		for range 30 + g.IntN(60) {
			paragraph = append(paragraph, words[g.IntN(len(words))])
		}
		markdown := "So " + strings.Join(paragraph, " ") + " so."
		if seed%2 == 1 {
			markdown = "- an item\n- " + markdown + "\n- a last item"
		}
		tree, err := pmdoc.Parse(markdown + "\n")
		if err != nil {
			t.Fatal(err)
		}
		written, err := pmdoc.Render(tree)
		if err != nil {
			t.Fatal(err)
		}
		block, text := tree.Children[0], strings.TrimSuffix(written, "\n")
		at := len(text)/3 + g.IntN(len(text)/3)
		for text[at]&0xc0 == 0x80 {
			at++
		}
		ends := blockcut.Ends(seed % 2)
		here := textparts.Range{Start: at, End: at}
		cuts, ok := blockcut.OfUpload(block, text, text, every, ends, []textparts.Part{{Stored: here, New: here}})
		if !ok {
			without++
			continue
		}
		cut := cuts[0]
		if at < cut.Text.Start || at > cut.Text.End {
			t.Errorf("seed %d: the cut %v leaves out the change at %d", seed, cut.Text, at)
		}
		alone, err := pmdoc.Parse("z" + text[cut.Text.Start:cut.Text.End] + "z\n")
		if err != nil {
			t.Fatal(err)
		}
		if got, want := lettersOf(cut.Content), strings.TrimSuffix(strings.TrimPrefix(lettersOf(alone), "z"), "z"); got != want {
			t.Errorf("seed %d: the cut holds the letters %q, and its text %q, of %q", seed, got, text[cut.Text.Start:cut.Text.End], text[max(0, cut.Text.Start-60):min(len(text), cut.Text.End+40)])
		}
		place := pmdoc.Range{From: cut.Start + cut.Inner.From + 1, To: cut.Start + cut.Inner.To - 1}
		again, ok := blockcut.OfEdit(block, text, every, ends, []pmdoc.Range{place})
		if !ok || again[0].Text.Start > cut.Text.Start+1 || again[0].Text.End < cut.Text.End-1 || again[0].Start != cut.Start {
			t.Errorf("seed %d: an edit of the nodes %v is cut at %v (%t), and its text stands at %v", seed, place, again, ok, cut.Text)
		}
	}
	if without > 4 {
		t.Errorf("%d of 400 changes are in no cut", without)
	}
}

func TestAParagraphWithoutEveryBackslashIsCutWhole(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, block, change, want string }{
		{"a block of its own", "One two three. Four five six.", "three", "One two three. Four five six."},
		{"a list item", "- one plain item\n- another item with words in it\n- the last item", "with", "another item with words in it"},
		{"an item that begins with a mark", "- one plain item\n- **another** item with words in it", "with", "**another** item with words in it"},
		{"a finished item in a quote", "> - one plain item\n> - [x] another item with words in it", "with", "another item with words in it"},
		{"an item with a number", "9. one plain item\n10. another item with words in it", "with", "another item with words in it"},
		{"a cell", "| h one | h two |\n| --- | --- |\n| the first words here | other |", "first", "the first words here"},
		{"a cell with its own line", "| h one | h two |\n| --- | --- |\n| a \\| b and the first words | other |", "first", "a \\| b and the first words"},
		{"an item of two lines", "- one plain item\n- another item\\\n  with words in it", "words", ""},
		{"an item that begins with two blanks", "- one plain item\n- &#x20; another item with words in it", "with", "&#x20; another item with words in it"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			block, text := storedBlock(t, test.block)
			cuts, ok := blockcut.OfUpload(block, text, text, func(paragraph textparts.Range) bool {
				if got := text[paragraph.Start:paragraph.End]; got != test.want {
					t.Errorf("asked about %q, want %q", got, test.want)
				}
				return false
			}, blockcut.Anywhere, []textparts.Part{{Stored: rangeIn(t, text, test.change), New: rangeIn(t, text, test.change)}})
			if ok != (test.want != "") {
				t.Fatalf("the change is cut: %t", ok)
			}
			if !ok {
				return
			}
			if cut := cuts[0]; len(cuts) != 1 || text[cut.Text.Start:cut.Text.End] != test.want || !cut.Starts || !cut.Ends || cut.Paragraph != cut.Text {
				t.Errorf("the change is cut at\n%s, want %q", shown(text, cuts), test.want)
			}
		})
	}
}

func TestAParagraphInsideABlockIsFoundByHowOftenItsLettersStand(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, block, next, want, sent string
		seat                          blockcut.Seat
		start                         int
	}{
		{"the third of four same items", "- same words\n- same words\n- same words\n- same words", "- same words\n- same words\n- same new words\n- same words", "same words", "same new words", blockcut.Item, 31},
		{"one of two same cells", "| a one | b two |\n| --- | --- |\n| same | same |", "| a one | b two |\n| --- | --- |\n| same | same too |", "same", "same too", blockcut.Cell, 32},
		{"a ticked item", "- [x] some words\n- [ ] other words", "- [x] some new words\n- [ ] other words", "some words", "some new words", blockcut.DoneTask, 3},
		{"a later paragraph of an item", "- some words\n\n  more words\n- other words", "- some words\n\n  more new words\n- other words", "more words", "more new words", blockcut.Line, 15},
		{"a quotation that begins with a sign", "> \\* some words\n>\n> other words", "> \\* some new words\n>\n> other words", "\\* some words", "\\* some new words", blockcut.Line, 2},
		{"letters that an address has too", "- same\n- [words](https://example.com/same)", "- same new\n- [words](https://example.com/same)", "", "", "", 0},
		{"a break of the line in the change", "- some words\n- other words", "- some\n  new words\n- other words", "", "", "", 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			block, text := storedBlock(t, test.block)
			cuts, ok := cutsOfUpload(block, text, test.next, none, blockcut.Anywhere)
			if ok != (test.want != "") {
				t.Fatalf("the change is cut: %t", ok)
			}
			if !ok {
				return
			}
			cut := cuts[0]
			if got := text[cut.Text.Start:cut.Text.End]; len(cuts) != 1 || got != test.want || cut.Sent != test.sent || cut.Seat != test.seat || cut.Start != test.start {
				t.Errorf("the change is cut at %q, which becomes %q, %s, at %d", got, cut.Sent, cut.Seat, cut.Start)
			}
		})
	}
}

func TestACutEndsInMarkedWordsOnlyWhereThatIsAsked(t *testing.T) {
	t.Parallel()
	marked := "**" + strings.Repeat("Every word of this line is bold and some of it is new here. ", 12) + "The last of them.**"
	block, text := storedBlock(t, strings.Replace(marked, "new", "old", 1))
	next := strings.Replace(text, "of it is old", "of it was old", 1)
	cuts, ok := cutsOfUpload(block, text, next, every, blockcut.Anywhere)
	if !ok || cuts[0].Starts && cuts[0].Ends || cuts[0].Text.End-cuts[0].Text.Start > 200 {
		t.Fatalf("the change is cut at\n%s (%t)", shown(text, cuts), ok)
	}
	if ends, more := blockcut.Elsewhere(cuts, blockcut.Anywhere); !more || ends != blockcut.InPlainWords {
		t.Errorf("after it a stretch ends at %v (%t)", ends, more)
	}
	cuts, ok = cutsOfUpload(block, text, next, every, blockcut.InPlainWords)
	if !ok || !cuts[0].Starts || !cuts[0].Ends {
		t.Errorf("without marks the change is cut at\n%s (%t)", shown(text, cuts), ok)
	}
	if ends, more := blockcut.Elsewhere(cuts, blockcut.InPlainWords); more {
		t.Errorf("after the whole paragraph a stretch ends at %v", ends)
	}
}

func TestAChangeBehindACellsLastWordIsMovedIntoTheCell(t *testing.T) {
	t.Parallel()
	block, text := storedBlock(t, "| a one | b two |\n| --- | --- |\n| some | words |")
	at := rangeIn(t, text, "some ")
	behind := textparts.Range{Start: at.End, End: at.End}
	next := text[:at.End] + "new " + text[at.End:]
	cuts, ok := blockcut.OfUpload(block, text, next, none, blockcut.Anywhere, []textparts.Part{{Stored: behind, New: textparts.Range{Start: at.End, End: at.End + len("new ")}}})
	if !ok || text[cuts[0].Text.Start:cuts[0].Text.End] != "some" || cuts[0].Sent != "some new" {
		t.Errorf("the change is cut at\n%s (%t): %+v", shown(text, cuts), ok, cuts)
	}
}

func TestACutSaysWhatStandsInTheRestOfItsParagraph(t *testing.T) {
	t.Parallel()
	block, text := storedBlock(t, "A \\*b c. Words of it, and more. **Bold** and `a_b` 1.5 end.")
	here := rangeIn(t, text, "it,")
	cuts, ok := blockcut.OfUpload(block, text, text, every, blockcut.Anywhere, []textparts.Part{{Stored: here, New: here}})
	if !ok || text[cuts[0].Text.Start:cuts[0].Text.End] != " it, " {
		t.Fatalf("the change is cut at %+v", cuts)
	}
	if got, want := fmt.Sprintf("%q", cuts[0].Marks), `["strong" "inlineCode"]`; got != want {
		t.Errorf("around it stand %s, want %s", got, want)
	}
	if whole := (textparts.Range{End: len(text)}); cuts[0].Paragraph != whole {
		t.Errorf("its paragraph is at %+v, want %+v", cuts[0].Paragraph, whole)
	}
}

func TestTwoChangesThatMeetAtACellsEndAreNotJoined(t *testing.T) {
	t.Parallel()
	block, text := storedBlock(t, "| a | b |\n| --- | --- |\n| one | two three four |")
	at := rangeIn(t, text, "four")
	next := strings.Replace(text, "four |", "five |", 1)
	cuts, ok := blockcut.OfUpload(block, text, next, none, blockcut.Anywhere, []textparts.Part{
		{Stored: at, New: textparts.Range{Start: at.Start, End: at.Start}},
		{Stored: textparts.Range{Start: at.End, End: at.End + 1}, New: textparts.Range{Start: at.Start, End: at.Start + len("five ")}},
	})
	if ok && cuts[0].Sent != "two three five" {
		t.Errorf("the change is cut at\n%s, which becomes %q", shown(text, cuts), cuts[0].Sent)
	}
}

func lettersOf(node *pmdoc.Node) string {
	var out strings.Builder
	pmdoc.Walk(node, func(node *pmdoc.Node) bool {
		out.WriteString(node.Text)
		return true
	})
	return out.String()
}

func TestAnEditIsCutAroundItsPlace(t *testing.T) {
	t.Parallel()
	block, text := storedBlock(t, "- one plain item\n- another **new** item with words in it\n- the last item")
	const secondItem = len("one plain item") + 4 + 3
	from := secondItem + len("another ")
	cuts, ok := blockcut.OfEdit(block, text, every, blockcut.InPlainWords, []pmdoc.Range{{From: from, To: from + len("new")}})
	if got, want := shown(text, cuts), `" **new** " starts false, ends false, nested true, changes 0 to 1`; !ok || got != want {
		t.Fatalf("the edit is cut at\n%s (%t), want\n%s", got, ok, want)
	}
	if cut := cuts[0]; cut.Start != secondItem || cut.Inner != (pmdoc.Range{From: len("another"), To: len("another new ")}) || len(cut.Content.Children) != 3 {
		t.Errorf("the cut is %+v with %d nodes", cut, len(cut.Content.Children))
	}
	if _, ok := blockcut.OfEdit(block, text, every, blockcut.InPlainWords, []pmdoc.Range{{From: 3, To: from}}); ok {
		t.Error("an edit across two items has a cut")
	}
}
