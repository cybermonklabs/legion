package pmdoc

import (
	"bytes"
	"slices"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func paragraphOf(children ...*Node) *Node { return &Node{Type: "paragraph", Children: children} }

func plainText(text string) *Node { return &Node{Type: "text", Text: text} }

// storedLines is a document of one paragraph for each of lines, the parts of a line each in a Yjs
// text of its own: "" is a text that holds nothing, "\n" is a line break and "img" a picture.
func storedLines(t *testing.T, lines ...[]string) (*crdt.Doc, *crdt.YXmlFragment) {
	t.Helper()
	doc := crdt.New(crdt.WithClientID(1))
	fragment := doc.GetXmlFragment("prosemirror")
	doc.Transact(func(txn *crdt.Transaction) {
		for index, line := range lines {
			paragraph := crdt.NewYXmlElement("paragraph")
			fragment.InsertElement(txn, index, paragraph)
			for at, part := range line {
				switch part {
				case "\n":
					paragraph.InsertElement(txn, at, crdt.NewYXmlElement("hardbreak"))
					continue
				case "img":
					image := crdt.NewYXmlElement("image")
					image.SetAttributeValue(txn, "src", "chart.png")
					paragraph.InsertElement(txn, at, image)
					continue
				}
				text := crdt.NewYXmlText()
				paragraph.InsertText(txn, at, text)
				text.Insert(txn, 0, part, nil)
			}
		}
	})
	return doc, fragment
}

// partOf is child as storedLines takes it.
func partOf(child any) string {
	switch child := child.(type) {
	case *crdt.YXmlText:
		return TextInTransaction(child)
	case *crdt.YXmlElement:
		if child.NodeName == "image" {
			return "img"
		}
	}
	return "\n"
}

// linesOf reads doc's paragraphs as storedLines takes them.
func linesOf(t *testing.T, fragment *crdt.YXmlFragment) [][]string {
	t.Helper()
	var lines [][]string
	for _, child := range fragment.Children() {
		line := []string{}
		for _, part := range child.(*crdt.YXmlElement).Children() {
			line = append(line, partOf(part))
		}
		lines = append(lines, line)
	}
	return lines
}

func equalLines(got, want [][]string) bool { return slices.EqualFunc(got, want, slices.Equal) }

// typedInto is the update of a page that holds doc as it is now and types words at the end of the
// text that is the part at index part of the paragraph at index line.
func typedInto(t *testing.T, doc *crdt.Doc, line, part int, words string) []byte {
	t.Helper()
	return pageUpdate(t, doc, line, func(txn *crdt.Transaction, paragraph *crdt.YXmlElement) {
		text := paragraph.Children()[part].(*crdt.YXmlText)
		text.Insert(txn, text.Len(), words, nil)
	})
}

func pageUpdate(t *testing.T, doc *crdt.Doc, line int, write func(txn *crdt.Transaction, paragraph *crdt.YXmlElement)) []byte {
	t.Helper()
	page := crdt.New(crdt.WithClientID(9))
	if err := crdt.ApplyUpdateV1(page, crdt.EncodeStateAsUpdateV1(doc, nil), nil); err != nil {
		t.Fatal(err)
	}
	before := page.StateVector()
	paragraph := page.GetXmlFragment("prosemirror").Children()[line].(*crdt.YXmlElement)
	page.Transact(func(txn *crdt.Transaction) { write(txn, paragraph) })
	return crdt.EncodeStateAsUpdateV1(page, before)
}

func TestWordsTypedIntoAnEmptiedLineStayInItBesideAnEdit(t *testing.T) {
	t.Parallel()
	above, below := paragraphOf(plainText("Above.")), paragraphOf(plainText("Below."))
	hardBreak := &Node{Type: "hardbreak"}
	line := func(want string) []*Node { return []*Node{above, paragraphOf(plainText(want)), below} }
	for _, test := range []struct {
		name  string
		start []string
		typed int
		want  []*Node
		lines [][]string
	}{
		{"the line above is changed", []string{""}, 0, []*Node{paragraphOf(plainText("Changed.")), paragraphOf(), below}, [][]string{{"Changed."}, {"XYZ"}, {"Below."}}},
		{"a line is added before it", []string{""}, 0, []*Node{above, paragraphOf(plainText("New.")), paragraphOf(), below}, [][]string{{"Above."}, {"New."}, {"XYZ"}, {"Below."}}},
		{"a line is added at the top", []string{""}, 0, []*Node{paragraphOf(plainText("New.")), above, paragraphOf(), below}, [][]string{{"New."}, {"Above."}, {"XYZ"}, {"Below."}}},
		{"the line above is deleted", []string{""}, 0, []*Node{paragraphOf(), below}, [][]string{{"XYZ"}, {"Below."}}},
		{"the line below is deleted", []string{""}, 0, []*Node{above, paragraphOf()}, [][]string{{"Above."}, {"XYZ"}}},
		{"words are written into it", []string{""}, 0, line("New."), [][]string{{"Above."}, {"New.XYZ"}, {"Below."}}},
		{"a line break is written into it", []string{""}, 0, []*Node{above, paragraphOf(hardBreak), below}, [][]string{{"Above."}, {"XYZ", "\n"}, {"Below."}}},
		{"the line above changes, and it ends with a line break", []string{"\n", ""}, 1, []*Node{paragraphOf(plainText("Changed.")), paragraphOf(hardBreak), below}, [][]string{{"Changed."}, {"\n", "XYZ"}, {"Below."}}},
		{"its line break is deleted", []string{"\n", ""}, 1, []*Node{above, paragraphOf(), below}, [][]string{{"Above."}, {"XYZ"}, {"Below."}}},
		{"the words behind its line break are changed", []string{"", "\n", "Words."}, 0, []*Node{above, paragraphOf(hardBreak, plainText("New.")), below}, [][]string{{"Above."}, {"XYZ", "\n", "New."}, {"Below."}}},
		{"words are written behind its line break", []string{"Words.", "\n", ""}, 2, []*Node{above, paragraphOf(plainText("Words."), hardBreak, plainText("New.")), below}, [][]string{{"Above."}, {"Words.", "\n", "New.", "XYZ"}, {"Below."}}},
		{"words are written in front of its line break", []string{"", "\n", "Words."}, 0, []*Node{above, paragraphOf(plainText("New."), hardBreak, plainText("Words.")), below}, [][]string{{"Above."}, {"New.", "XYZ", "\n", "Words."}, {"Below."}}},
		{"words that stand behind it are changed", []string{"", "words."}, 1, line("New words."), [][]string{{"Above."}, {"", "New words.XYZ"}, {"Below."}}},
		{"words that stand before it are changed", []string{"Words", ""}, 0, line("New words"), [][]string{{"Above."}, {"New wordsXYZ", ""}, {"Below."}}},
		{"words that stand before it are deleted", []string{"Words.", ""}, 0, []*Node{above, paragraphOf(), below}, [][]string{{"Above."}, {"XYZ", ""}, {"Below."}}},
		{"the line break between it and words is deleted", []string{"", "\n", "Words."}, 2, line("Words."), [][]string{{"Above."}, {"Words.XYZ"}, {"Below."}}},
		{"the line break between words and it is deleted", []string{"Words.", "\n", ""}, 0, line("Words."), [][]string{{"Above."}, {"Words.XYZ", ""}, {"Below."}}},
		{"the line break between words and it is deleted while the page types into it", []string{"Words.", "\n", ""}, 2, line("Words."), [][]string{{"Above."}, {"Words.", "XYZ"}, {"Below."}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			doc, fragment := storedLines(t, []string{"Above."}, test.start, []string{"Below."})
			typed := typedInto(t, doc, 1, test.typed, "XYZ")
			writeUpdate(t, doc, fragment, &Node{Type: "doc", Children: test.want})
			if err := crdt.ApplyUpdateV1(doc, typed, nil); err != nil {
				t.Fatal(err)
			}
			if got := linesOf(t, fragment); !equalLines(got, test.lines) {
				t.Errorf("with the page's words the document holds %q, want %q", got, test.lines)
			}
		})
	}
}

func TestADocumentWithEmptyTextsIsWrittenWithNoChange(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		line []string
	}{
		{"an emptied line", []string{""}},
		{"behind a line break", []string{"Words.", "\n", ""}},
		{"before a line break", []string{"", "\n", "Words."}},
		{"between two line breaks", []string{"\n", "", "\n"}},
		{"in front of words", []string{"", "Words."}},
		{"behind words", []string{"Words.", ""}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			doc, fragment := storedLines(t, []string{"Above."}, test.line)
			read, err := ReadUnshared(fragment)
			if err != nil {
				t.Fatal(err)
			}
			if read.inexact.found != 0 {
				t.Errorf("ReadUnshared calls %d parts inexact, so each edit of the document compares this line and all around it", read.inexact.found)
			}
			before := crdt.EncodeStateAsUpdateV1(doc, nil)
			writeUpdate(t, doc, fragment, read.Node())
			if after := crdt.EncodeStateAsUpdateV1(doc, nil); !bytes.Equal(before, after) {
				t.Errorf("Update of the unchanged document changed it to %q", linesOf(t, fragment))
			}
		})
	}
}

// A page of today that types into a line with an empty text in front of its words writes the whole
// line into the empty text and deletes the other one (updateYFragment of y-prosemirror). An empty
// text that the writer took out at that moment would take the line with it.
func TestALineThatAPageMovesIntoItsEmptyTextIsNotLostBesideAnEdit(t *testing.T) {
	t.Parallel()
	doc, fragment := storedLines(t, []string{"", "words."})
	typed := pageUpdate(t, doc, 0, func(txn *crdt.Transaction, paragraph *crdt.YXmlElement) {
		paragraph.Children()[0].(*crdt.YXmlText).Insert(txn, 0, "words.XYZ", nil)
		paragraph.Delete(txn, 1, 1)
	})
	writeUpdate(t, doc, fragment, &Node{Type: "doc", Children: []*Node{paragraphOf(plainText("New words."))}})
	if err := crdt.ApplyUpdateV1(doc, typed, nil); err != nil {
		t.Fatal(err)
	}
	if got, want := linesOf(t, fragment), [][]string{{"words.XYZ"}}; !equalLines(got, want) {
		t.Errorf("with the page's line the document holds %q, want %q", got, want)
	}
}

// A page of today that types in a line deletes an empty text that stands beside other parts of it
// (updateYFragment of y-prosemirror), and with the text the words that the writer put into it.
func TestAnAgentsWordsBesideAnEmptyTextOutliveAPageThatDeletesIt(t *testing.T) {
	t.Parallel()
	hardBreak := &Node{Type: "hardbreak"}
	picture := &Node{Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("chart.png")}}}
	for _, test := range []struct {
		name         string
		start        []string
		empty, typed int
		want         *Node
		line         []string
	}{
		{"behind a line break", []string{"Words.", "\n", ""}, 2, 0, paragraphOf(plainText("Words."), hardBreak, plainText("New.")), []string{"Words.XYZ", "\n", "New."}},
		{"in front of a line break", []string{"", "\n", "Words."}, 0, 2, paragraphOf(plainText("New."), hardBreak, plainText("Words.")), []string{"New.", "\n", "Words.XYZ"}},
		{"between two line breaks", []string{"Words.", "\n", "", "\n"}, 2, 0, paragraphOf(plainText("Words."), hardBreak, plainText("New."), hardBreak), []string{"Words.XYZ", "\n", "New.", "\n"}},
		{"behind a picture", []string{"Words.", "img", ""}, 2, 0, paragraphOf(plainText("Words."), picture, plainText("New.")), []string{"Words.XYZ", "img", "New."}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			doc, fragment := storedLines(t, test.start)
			typed := pageUpdate(t, doc, 0, func(txn *crdt.Transaction, paragraph *crdt.YXmlElement) {
				text := paragraph.Children()[test.typed].(*crdt.YXmlText)
				text.Insert(txn, text.Len(), "XYZ", nil)
				paragraph.Delete(txn, test.empty, 1)
			})
			writeUpdate(t, doc, fragment, &Node{Type: "doc", Children: []*Node{test.want}})
			if err := crdt.ApplyUpdateV1(doc, typed, nil); err != nil {
				t.Fatal(err)
			}
			if got := linesOf(t, fragment)[0]; !slices.Equal(got, test.line) {
				t.Errorf("with the page's words the line holds %q, want %q", got, test.line)
			}
		})
	}
}

// linesUpTo are all lines of at most length of parts.
func linesUpTo(length int, parts ...string) [][]string {
	lines := [][]string{{}}
	for from := 0; length > 0; length-- {
		upTo := len(lines)
		for _, line := range lines[from:upTo] {
			for _, part := range parts {
				lines = append(lines, append(slices.Clone(line), part))
			}
		}
		from = upTo
	}
	return lines
}

func isWords(part string) bool { return part != "" && part != "\n" && part != "img" }

// wordsFollow says whether words stand directly behind the empty text at index at of line.
func wordsFollow(line []string, at int) bool {
	next := slices.IndexFunc(line[at:], func(part string) bool { return part != "" })
	return next >= 0 && isWords(line[at+next])
}

func TestEachShortLineIsWrittenAsWantedAndKeepsTheTextsOfItsEmptyPlaces(t *testing.T) {
	t.Parallel()
	nodes := map[string]*Node{
		"a": plainText("a"), "bc": plainText("bc"), "\n": {Type: "hardbreak"},
		"img": {Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("chart.png")}}},
	}
	wants := slices.DeleteFunc(linesUpTo(3, "a", "bc", "\n", "img"), func(line []string) bool {
		for at := range line[:max(len(line)-1, 0)] {
			if isWords(line[at]) && isWords(line[at+1]) {
				return true
			}
		}
		return false
	})
	for _, start := range linesUpTo(4, "", "a", "bc", "\n") {
		for _, want := range wants {
			doc, fragment := storedLines(t, start)
			paragraph := fragment.Children()[0].(*crdt.YXmlElement)
			before := paragraph.Children()
			tree := &Node{Type: "doc", Children: []*Node{paragraphOf()}}
			for _, part := range want {
				tree.Children[0].Children = append(tree.Children[0].Children, nodes[part])
			}
			writeUpdate(t, doc, fragment, tree)
			after, line := paragraph.Children(), linesOf(t, fragment)[0]
			if got := slices.DeleteFunc(slices.Clone(line), func(part string) bool { return part == "" }); !slices.Equal(got, want) {
				t.Fatalf("%q written as %q holds %q", start, want, line)
			}
			for at, part := range start {
				if part != "" {
					continue
				}
				now := slices.Index(after, before[at])
				switch {
				case now < 0:
					next := slices.IndexFunc(before[at:], func(child crdt.XMLNode) bool {
						return !isEmptyText(child) && slices.Contains(after, child)
					})
					if wordsFollow(start, at) || next < 0 || !isWords(partOf(before[at+next])) {
						t.Fatalf("%q written as %q lost the empty text at %d and holds %q", start, want, at, line)
					}
				case line[now] == "" && wordsFollow(line, now) && !wordsFollow(start, at):
					t.Fatalf("%q written as %q put the empty text at %d in front of words: %q", start, want, at, line)
				case line[now] != "" && slices.ContainsFunc(start, func(part string) bool { return part != "" }):
					t.Fatalf("%q written as %q put words into the empty text at %d of a line that held more: %q", start, want, at, line)
				}
			}
			update := crdt.EncodeStateAsUpdateV1(doc, nil)
			writeUpdate(t, doc, fragment, tree)
			if !bytes.Equal(update, crdt.EncodeStateAsUpdateV1(doc, nil)) {
				t.Fatalf("%q written as %q holds %q, and the same write again changes it to %q", start, want, line, linesOf(t, fragment)[0])
			}
		}
	}
}

func TestALineThatIsStoredWithoutATextStaysAsItIs(t *testing.T) {
	t.Parallel()
	doc, fragment := storedLines(t, []string{"Above."}, []string{}, []string{"Below."})
	writeUpdate(t, doc, fragment, &Node{Type: "doc", Children: []*Node{paragraphOf(plainText("New above.")), paragraphOf(), paragraphOf(plainText("New below."))}})
	if got, want := linesOf(t, fragment), [][]string{{"New above."}, {}, {"New below."}}; !equalLines(got, want) {
		t.Errorf("an edit above and below it leaves %q, want %q", got, want)
	}
}
