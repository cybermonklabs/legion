//go:build testhooks

package pmdoc

import (
	"bytes"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
)

//nolint:paralleltest // it reads the process total of findWork, which a parallel test's quotes would add to.
func TestAnAmbiguousQuoteReadsTheTextOnceForAllItsPlaces(t *testing.T) {
	const runes = 4_096
	doc, err := Parse(strings.Repeat("a", runes))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	before := findWork.Load()
	_, err = NewQuoteFinder(doc).Find("a", nil)
	var ambiguous *ErrTargetAmbiguous
	if !errors.As(err, &ambiguous) || len(ambiguous.Candidates) != runes {
		t.Fatalf("a letter that the text holds %d times answers %v, want each place", runes, err)
	}
	if read := findWork.Load() - before; read != runes-41 {
		t.Errorf("the walk to the places' surroundings read %d bytes, want the %d before the last one's", read, runes-41)
	}
}

//nolint:paralleltest // it reads the process total of findWork, which a parallel test's quotes would add to.
func TestAMarkedQuoteInARepeatedTextIsNotCheckedRuneByRune(t *testing.T) {
	const runes = 4_096
	for _, row := range []struct {
		name          string
		marks, quoted []byte
		matches       int
		words         uint64
	}{
		{"a bold quote of a bold text", []byte{2}, []byte{2}, runes/2 + 1, 0},
		{"a quote with no mark", []byte{0}, nil, runes/2 + 1, 0},
		{"every second rune bold in both", []byte{2, 0}, []byte{2, 0}, runes/4 + 1, runes/2/64 + 2},
		{"a bold quote of a text that is bold up to its last rune", append(bytes.Repeat([]byte{2}, runes-1), 0), []byte{2}, runes / 2, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			flat, quote := markedText(strings.Repeat("a", runes), row.marks), markedText(strings.Repeat("a", runes/2), row.quoted)
			before := findWork.Load()
			if matches := len(normalizedMarkdownQuoteMatches(flat, &quote)); matches != row.matches {
				t.Fatalf("the quote matches %d times, want %d", matches, row.matches)
			}
			if words, most := findWork.Load()-before, (runes/2+1)*row.words; words > most {
				t.Errorf("the marks took %d words of the text, want at most %d for each of %d places", words, row.words, runes/2+1)
			}
		})
	}
}

//nolint:paralleltest // it counts the nodes that the whole process visits (CountTreeWorkForTest).
func TestAnEditQuoteThatTheFrontMatterRepeatsReadsTheFrontMatterOnce(t *testing.T) {
	read := func(words int) (nodes int) {
		doc := parseFixture(t, "---\nsays: "+strings.Repeat("x ", words)+"end\n---\n\nx y\n")
		if first := doc.Children[0].Type; first != "frontmatter" {
			t.Fatalf("the document opens with a %s, want its front matter", first)
		}
		valid := validOf(t, doc)
		defer CountTreeWorkForTest(func(count int) { nodes += count })()
		if got, err := valid.EditQuoteFinder().Find("x ", nil); err != nil || got.From != Size(doc.Children[0])+1 {
			t.Fatalf("the quote stands at %v, %v; want the start of the paragraph", got, err)
		}
		return nodes
	}
	if few, many := read(20), read(2_000); few != many {
		t.Errorf("the search visits %d nodes where the front matter holds the quote 20 times, and %d where it holds it 2,000 times", few, many)
	}
}

//nolint:paralleltest // it counts the nodes that the whole process visits (CountTreeWorkForTest).
func TestAQuoteThatEndsInASpaceReadsNoTableWhoseCellItEnds(t *testing.T) {
	const quotes = 8
	read := func(rows int) (nodes int) {
		var markdown strings.Builder
		markdown.WriteString("| Name | State |\n| --- | --- |\n")
		for row := range rows {
			fmt.Fprintf(&markdown, "| row %d done | open |\n", row)
		}
		for row := range quotes {
			fmt.Fprintf(&markdown, "\nSays that row %d done is right.\n", row)
		}
		valid := validOf(t, parseFixture(t, markdown.String()))
		whole, finder := NewQuoteFinder(valid.doc), valid.EditQuoteFinder()
		for row := range quotes {
			if row == searchesOfTheNodes+1 {
				defer CountTreeWorkForTest(func(count int) { nodes += count })()
			}
			got, err := finder.Find(fmt.Sprintf("row %d done ", row), nil)
			if want, wantErr := whole.Find(fmt.Sprintf("row %d done is right", row), nil); err != nil || wantErr != nil || got.From != want.From {
				t.Fatalf("the words of row %d stand at %v, %v; want the start of %v, %v", row, got, err, want, wantErr)
			}
		}
		return nodes
	}
	if few, many := read(20), read(2_000); few != many {
		t.Errorf("the quotes visit %d nodes beside a table of 20 rows, and %d beside one of 2,000", few, many)
	}
}

//nolint:paralleltest // it reads what the whole process allocates, which a parallel test would add to.
func TestAQuoteWithALongSpaceIsReadOnceForAllItsPlaces(t *testing.T) {
	const paragraphs, spaces = 1_024, 16_384
	finder := validOf(t, parseFixture(t, strings.Repeat("x y\n\n", paragraphs))).EditQuoteFinder()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := finder.Find("x"+strings.Repeat(" ", spaces)+"y", nil)
	runtime.ReadMemStats(&after)
	var ambiguous *ErrTargetAmbiguous
	if !errors.As(err, &ambiguous) || len(ambiguous.Candidates) != paragraphs {
		t.Fatalf("a quote that %d paragraphs hold answers %v, want each place", paragraphs, err)
	}
	if allocated, most := after.TotalAlloc-before.TotalAlloc, uint64(paragraphs*spaces); allocated > most {
		t.Errorf("the search allocated %d bytes, want at most %d: a byte for each space of the quote at each place", allocated, most)
	}
}

//nolint:paralleltest // it reads what the whole process allocates, which a parallel test would add to.
func TestAnEditFindsItsQuoteWithNoCopyOfTheText(t *testing.T) {
	const paragraphs, most = 4_096, 128 << 10
	var markdown strings.Builder
	for index := range paragraphs {
		fmt.Fprintf(&markdown, "Paragraph %d says **what** it says, and it says it in `some` more words than it would have needed.\n\n", index)
	}
	edited := validOf(t, parseFixture(t, markdown.String())).ForEdits()
	for _, quote := range []string{"Paragraph 4000 says", "Paragraph 4000 says what", "Paragraph  4000 says **what** it says"} {
		finder := edited.EditQuoteFinder()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		r, err := finder.Find(quote, nil)
		runtime.ReadMemStats(&after)
		if err != nil || finder.SpansBlocks(r) {
			t.Fatalf("the place of %q = %v, %v, want it in one paragraph", quote, r, err)
		}
		if allocated := after.TotalAlloc - before.TotalAlloc; allocated > most {
			t.Errorf("the search for %q allocated %d bytes beside a text of %d, want at most %d", quote, allocated, markdown.Len(), most)
		}
		edited.parts.texts = [2]searched[[]unitText]{}
	}
}

//nolint:paralleltest // it reads the process total of treeWork, which a parallel test's documents would add to.
func TestTheFinderOfManyCommentsPassesOverTheDocumentOnce(t *testing.T) {
	const comments = 50
	inBlocks := func(name string) string {
		var text strings.Builder
		for index := range comments {
			fmt.Fprintf(&text, "%s %d.\n\n", name, index)
		}
		return text.String()
	}
	for _, row := range []struct {
		name, text string
		most       int
	}{
		{"on paragraphs beside a table and a divider", inBlocks("Words") + "---\n\n| Key | Value |\n| --- | --- |\n| one | two |\n", 1},
		{"in one typed block", ":::requirement{#r1}\n" + inBlocks("Words") + ":::\n", 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			doc, err := Parse(row.text)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			var rows []PlaceRow
			Walk(doc, func(node *Node) bool {
				if node.Type == "paragraph" && len(rows) < comments {
					mark, block := MarkRef{Type: "proofComment", ID: fmt.Sprintf("c%d", len(rows))}, fmt.Sprintf("b%d", len(rows))
					node.Attrs.BlockID = Some(block)
					node.Children[0].Marks = []Mark{{Type: mark.Type, Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some(mark.ID)}}}}
					rows = append(rows, PlaceRow{Mark: mark, Quote: node.Children[0].Text, BlockID: block})
				}
				return true
			})
			reached := 0
			defer CountTreeWorkForTest(func(nodes int) { reached += nodes })()
			walk(doc, func(*Node, []int, int, int) bool { return true })
			once := reached
			reached = 0

			finder := NewPlaceFinder(NewQuoteFinder(doc), rows)
			for _, comment := range rows {
				if place, found, err := finder.Find(comment); err != nil || !found || place.Torn || place.Quote != comment.Quote {
					t.Fatalf("the place of %q reads %+v, found %t, error %v", comment.Quote, place, found, err)
				}
			}
			if len(rows) != comments || reached > row.most*once {
				t.Errorf("the finder of %d comments reaches %d nodes, want at most %d passes over the document's %d", len(rows), reached, row.most, once)
			}
		})
	}
}

//nolint:paralleltest // it reads the process total of findWork, which a parallel test's quotes would add to.
func TestACommentOnOneOfManySignsReadsTheirWordOnce(t *testing.T) {
	paragraph := func(texts ...*Node) *Node {
		block := &Node{Type: "paragraph", Children: texts}
		block.SetID("p1")
		return &Node{Type: "doc", Children: []*Node{block}}
	}
	comment := []Mark{{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c1"), By: Some("user:alice")}}}}
	for _, row := range []struct{ name, before, sign, after string }{
		{"closing signs", "", ")", ""},
		{"closing signs before a letter", "", ")", "x"},
		{"opening signs", "", "(", ""},
		{"opening signs behind a letter", "x", "(", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			read := func(signs int) uint64 {
				half := strings.Repeat(row.sign, signs/2)
				before := paragraph(&Node{Type: "text", Text: row.before + half}, &Node{Type: "text", Text: row.sign, Marks: comment}, &Node{Type: "text", Text: half + row.after + " end"})
				after := paragraph(&Node{Type: "text", Text: row.before + half + row.sign + half + row.after + " other end"})
				already := findWork.Load()
				if kept := (PlaceKeeper{}).KeepPlaces(before, after); len(ListMarks(kept)) != 0 {
					t.Fatalf("the comment on one of %d equal signs has a place after the edit", signs)
				}
				return findWork.Load() - already
			}
			few, many := read(2_000), read(4_000)
			t.Logf("the search reads %d units for 2,000 signs and %d for 4,000", few, many)
			if many > 3*few {
				t.Errorf("the search reads %d units for 2,000 signs and %d for 4,000, want about twice as many", few, many)
			}
		})
	}
}
