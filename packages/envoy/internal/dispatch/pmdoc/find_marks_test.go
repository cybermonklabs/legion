package pmdoc

import (
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

var findMarksAbsentKeys = []MarkRef{
	{Type: "proofComment", ID: "\x00findmarks-absent"},
	{Type: "dispatchAsk", ID: ""},
}

func frozenFindMark(doc *Node, markType, id string) (Range, string, bool) {
	spans := MarkSpans(doc, markType, id)
	if len(spans) == 0 {
		return Range{}, "", false
	}
	return spans[0], frozenQuote(doc, spans[0]), true
}

func frozenQuote(doc *Node, marked Range) string {
	var quote strings.Builder
	last := -1
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		if pos >= marked.To {
			return false
		}
		if node.Type != "text" || pos < marked.From {
			return true
		}
		if last >= 0 && pos != last {
			quote.WriteByte(' ')
		}
		quote.WriteString(node.Text)
		last = end
		return true
	})
	return nulAsReplacement(quote.String())
}

func frozenMarkAttrs(doc *Node, markType, id string) (MarkAttrs, bool) {
	var attrs MarkAttrs
	found := false
	walk(doc, func(node *Node, _ []int, _, _ int) bool {
		if node.Type != "text" {
			return true
		}
		for _, mark := range node.Marks {
			if markHasID(mark, markType, id) {
				attrs = cloneMarkAttrs(mark.Attrs)
				found = true
				return false
			}
		}
		return true
	})
	return attrs, found
}

func assertFindMarksMatchesOracle(t testing.TB, name string, doc *Node, keys []MarkRef) int {
	t.Helper()
	query := make([]MarkRef, 0, len(keys)+len(findMarksAbsentKeys)+1)
	query = append(query, keys...)
	query = append(query, findMarksAbsentKeys...)
	if len(keys) > 0 {
		query = append(query, keys[0])
	}
	got, places := FindMarks(doc, query), FindMarkPlaces(doc, query)
	splits := make(map[MarkRef]bool)
	for _, mark := range ListMarks(doc) {
		splits[mark.MarkRef] = mark.Split
	}
	asked := make(map[MarkRef]bool, len(query))
	found := 0
	for index, key := range query {
		r, quote, ok := frozenFindMark(doc, key.Type, key.ID)
		attrs, attrsOK := frozenMarkAttrs(doc, key.Type, key.ID)
		if ok && !asked[key] {
			found++
		}
		asked[key] = true
		if oneRange, oneQuote, oneOK := FindMark(doc, key.Type, key.ID); oneRange != r || oneQuote != quote || oneOK != ok {
			t.Errorf("%s: key %d (%s): FindMark range %v, quote of %d bytes, found %t; the frozen FindMark range %v, quote of %d bytes, found %t",
				name, index, key.Type, oneRange, len(oneQuote), oneOK, r, len(quote), ok)
		}
		if oneAttrs, oneOK := FindMarkAttrs(doc, key.Type, key.ID); oneOK != attrsOK || !reflect.DeepEqual(oneAttrs, attrs) {
			t.Errorf("%s: key %d (%s): FindMarkAttrs = %#v, found %t; frozen lookup = %#v, found %t",
				name, index, key.Type, oneAttrs, oneOK, attrs, attrsOK)
		}
		hit, hitOK := got[key]
		if hitOK != ok {
			t.Errorf("%s: key %d (%s): FindMarks found it %t, the frozen FindMark %t", name, index, key.Type, hitOK, ok)
			continue
		}
		if !ok {
			continue
		}
		spans := MarkSpans(doc, key.Type, key.ID)
		if splits[key] != (len(spans) > 1) {
			t.Errorf("%s: key %d (%s): ListMarks says split %t of a mark on %d places", name, index, key.Type, splits[key], len(spans))
		}
		if len(places[key]) != len(spans) {
			t.Errorf("%s: key %d (%s): FindMarkPlaces found %d places, MarkSpans %d", name, index, key.Type, len(places[key]), len(spans))
		} else if !reflect.DeepEqual(places[key][0], hit) {
			t.Errorf("%s: key %d (%s): FindMarkPlaces' first place is %v, FindMarks' %v", name, index, key.Type, places[key][0].Range, hit.Range)
		} else {
			for at, place := range places[key][1:] {
				if place.Range != spans[at+1] || place.Quote != frozenQuote(doc, spans[at+1]) {
					t.Errorf("%s: key %d (%s): FindMarkPlaces' place %d is %v with a quote of %d bytes, want %v with one of %d", name, index, key.Type,
						at+1, place.Range, len(place.Quote), spans[at+1], len(frozenQuote(doc, spans[at+1])))
				}
			}
		}
		if hit.Range != r {
			t.Errorf("%s: key %d (%s): FindMarks range %v, the frozen FindMark range %v", name, index, key.Type, hit.Range, r)
		}
		if hit.Quote != quote {
			t.Errorf("%s: key %d (%s): FindMarks quote of %d bytes, the frozen FindMark quote of %d bytes, first differing at byte %d",
				name, index, key.Type, len(hit.Quote), len(quote), firstDifferingByte(hit.Quote, quote))
		}
		if !attrsOK || !reflect.DeepEqual(hit.Attrs, attrs) {
			t.Errorf("%s: key %d (%s): FindMarks attributes = %#v; frozen lookup = %#v, found %t",
				name, index, key.Type, hit.Attrs, attrs, attrsOK)
		}
	}
	for key := range got {
		if !asked[key] {
			t.Errorf("%s: FindMarks answered a %s key it was not asked for", name, key.Type)
		}
	}
	return found
}

func firstDifferingByte(left, right string) int {
	limit := min(len(left), len(right))
	for index := range limit {
		if left[index] != right[index] {
			return index
		}
	}
	return limit
}

func TestFindMarksMatchesFindMarkOnHandBuiltTrees(t *testing.T) {
	t.Parallel()
	comment := func(id string) Mark {
		return Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some(id), By: Some("user:alice")}}}
	}
	run := func(text string, marks ...Mark) *Node { return &Node{Type: "text", Text: text, Marks: marks} }
	node := func(nodeType string, children ...*Node) *Node { return &Node{Type: nodeType, Children: children} }
	paragraph := func(children ...*Node) *Node { return node("paragraph", children...) }
	doc := func(children ...*Node) *Node { return node("doc", children...) }
	key := func(markType, id string) MarkRef { return MarkRef{Type: markType, ID: id} }
	c1, c2 := comment("c1"), comment("c2")

	type want struct {
		key   MarkRef
		quote string
		by    string
	}
	for _, test := range []struct {
		name string
		doc  *Node
		want []want
	}{
		{
			name: "two marks of one type overlap",
			doc:  doc(paragraph(run("quick ", c1), run("brown", c1, c2), run(" fox", c2))),
			want: []want{{key: key("proofComment", "c1"), quote: "quick brown"}, {key: key("proofComment", "c2"), quote: "brown fox"}},
		},
		{
			name: "one identity twice on a run and one behind another of its type",
			doc: doc(paragraph(
				run("one", comment("c1"), Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c1"), By: Some("user:bob")}}}),
				run(" two", comment("c0"), comment("c3")),
			)),
			want: []want{
				{key: key("proofComment", "c1"), quote: "one", by: "user:alice"},
				{key: key("proofComment", "c3"), quote: " two"},
				{key: key("proofComment", "c0"), quote: " two"},
			},
		},
		{
			name: "a mark split into several spans",
			doc:  doc(paragraph(run("a", c1), run("b"), run("c", c1)), paragraph(run("d", c1))),
			want: []want{{key: key("proofComment", "c1"), quote: "a"}},
		},
		{
			name: "a non-string id",
			doc: doc(paragraph(
				run("x", comment("7")),
				run("y", Mark{Type: "proofComment", Attrs: decodeMarkAttrs("proofComment", map[string]any{"id": float64(7), "by": "user:alice"}, false)}),
				run("z", comment("7")),
			)),
			want: []want{{key: key("proofComment", "7"), quote: "x"}},
		},
		{
			name: "leaf nodes between runs",
			doc: doc(
				paragraph(run("a", c1), node("hardbreak"), run("b", c1), node("image"), run("c", c1), node("html"), run("d", c1), node("footnote_reference"), run("e", c1)),
				node("hr"),
				paragraph(run("f", c1)),
			),
			want: []want{{key: key("proofComment", "c1"), quote: "a b c d e f"}},
		},
		{
			name: "an empty marked run in another block",
			doc:  doc(paragraph(run("a", c1)), paragraph(run("", c1)), paragraph(run("b", c1))),
			want: []want{{key: key("proofComment", "c1"), quote: "a  b"}},
		},
		{
			name: "an empty marked run inside one block",
			doc:  doc(paragraph(run("a", c1), run("", c1), run("b", c1))),
			want: []want{{key: key("proofComment", "c1"), quote: "ab"}},
		},
		{
			name: "an empty unmarked run ends the span",
			doc:  doc(paragraph(run("a", c1), run(""), run("b", c1))),
			want: []want{{key: key("proofComment", "c1"), quote: "a"}},
		},
		{
			name: "an empty marked run ending the span",
			doc:  doc(paragraph(run("a", c1)), paragraph(run("", c1)), paragraph(run("z"))),
			want: []want{{key: key("proofComment", "c1"), quote: "a"}},
		},
		{
			name: "an empty marked run ending the document",
			doc:  doc(paragraph(run("a", c1)), paragraph(run("", c1))),
			want: []want{{key: key("proofComment", "c1"), quote: "a"}},
		},
		{
			name: "across list items",
			doc: doc(node("bullet_list",
				node("list_item", paragraph(run("one", c1))),
				node("list_item", paragraph(run("two", c1)), node("ordered_list", node("list_item", paragraph(run("three", c1))))),
			)),
			want: []want{{key: key("proofComment", "c1"), quote: "one two three"}},
		},
		{
			name: "across table cells",
			doc: doc(node("table",
				node("table_header_row", node("table_header", paragraph(run("h1", c2))), node("table_header", paragraph(run("h2", c2)))),
				node("table_row", node("table_cell", paragraph(run("c1", c2))), node("table_cell", paragraph(run("x")))),
			)),
			want: []want{{key: key("proofComment", "c2"), quote: "h1 h2 c1"}},
		},
		{
			name: "a NUL",
			doc:  doc(paragraph(run("a\x00b", c1))),
			want: []want{{key: key("proofComment", "c1"), quote: "a\uFFFDb"}},
		},
		{
			name: "astral characters",
			doc:  doc(paragraph(run("pre 😀 "), run("😀𝔸", c1), run(" 𝔸 post", c2))),
			want: []want{{key: key("proofComment", "c1"), quote: "😀𝔸"}, {key: key("proofComment", "c2"), quote: " 𝔸 post"}},
		},
		{
			name: "identities of every type",
			doc: doc(
				paragraph(
					run("a", Mark{Type: "dispatchAsk", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("q1")}}}),
					run("b", Mark{Type: "dispatchAsk", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("q1")}}}, c1),
					run("c", c1, Mark{Type: "proofSuggestion", Attrs: MarkAttrs{Core: SuggestionMarkAttrs{ID: Some("s1"), Kind: Some("replace")}}}),
				),
				paragraph(run("d", Mark{Type: "proofSuggestion", Attrs: MarkAttrs{Core: SuggestionMarkAttrs{ID: Some("s1"), Kind: Some("replace")}}})),
			),
			want: []want{
				{key: key("proofSuggestion", "s1"), quote: "c d"},
				{key: key("proofComment", "c1"), quote: "bc"},
				{key: key("dispatchAsk", "q1"), quote: "ab"},
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			keys := make([]MarkRef, len(test.want))
			for index, want := range test.want {
				keys[index] = want.key
			}
			if found := assertFindMarksMatchesOracle(t, test.name, test.doc, keys); found != len(keys) {
				t.Fatalf("found %d of %d keys", found, len(keys))
			}
			got := FindMarks(test.doc, keys)
			for _, want := range test.want {
				hit := got[want.key]
				if hit.Quote != want.quote {
					t.Errorf("%s %s: quote %q, want %q", want.key.Type, want.key.ID, hit.Quote, want.quote)
				}
				if by := hit.Attrs.By().Value(); want.by != "" && by != want.by {
					t.Errorf("%s %s: by %v, want %q", want.key.Type, want.key.ID, by, want.by)
				}
			}
		})
	}

	t.Run("FindMarkAttrs returns a copy", func(t *testing.T) {
		mark := Mark{Type: "proofComment", Attrs: decodeMarkAttrs("proofComment", map[string]any{
			"id": "c1", "by": "user:alice", "future": "v",
		}, false)}
		tree := doc(paragraph(run("a", mark)))
		attrs, ok := FindMarkAttrs(tree, "proofComment", "c1")
		if !ok {
			t.Fatal("FindMarkAttrs found no c1")
		}
		attrs.carried["future"] = "mallory"
		if hit := FindMarks(tree, []MarkRef{key("proofComment", "c1")})[key("proofComment", "c1")]; hit.Attrs.carried["future"] != "v" {
			t.Fatalf("changing FindMarkAttrs' result changed FindMarks' read of the tree's mark to %v", hit.Attrs)
		}
		if again, _ := FindMarkAttrs(tree, "proofComment", "c1"); again.carried["future"] != "v" {
			t.Fatalf("changing FindMarkAttrs' result changed a later FindMarkAttrs read to %v", again)
		}
	})
}

func TestBlocksContainingGivesEachShortestGroupOfBlocksThatHoldsTheQuote(t *testing.T) {
	t.Parallel()
	mark := Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c1")}}}
	for _, row := range []struct {
		name, quote string
		blocks      []string
		want        []string
	}{
		{name: "a run in one block", blocks: []string{"the blue"}, quote: "blue"},
		{name: "no block holds it", blocks: []string{"bl", "ue"}, quote: "blue"},
		{name: "the first block", blocks: []string{"blue", "red"}, quote: "blue", want: []string{"blue"}},
		{name: "the last block, wider than the quote", blocks: []string{"red", "the blue!"}, quote: "blue", want: []string{"the blue!"}},
		{name: "two blocks together", blocks: []string{"blue", "sky"}, quote: "blue sky", want: []string{"blue sky"}},
		{name: "two blocks of four, two times", blocks: []string{"blue", "sky", "blue", "sky"}, quote: "blue sky", want: []string{"blue sky", "blue sky"}},
		{name: "each of three blocks", blocks: []string{"blue", "blue", "blue"}, quote: "blue", want: []string{"blue", "blue", "blue"}},
		{name: "a block that holds it alone, before a longer group", blocks: []string{"b b", "b"}, quote: "b b", want: []string{"b b"}},
		{name: "a block that holds it alone, inside a longer group", blocks: []string{"b", "b b"}, quote: "b b", want: []string{"b b"}},
		{name: "an empty block between", blocks: []string{"blue", "", "red"}, quote: "red", want: []string{"red"}},
		{name: "behind a NUL", blocks: []string{"\x00", "blue"}, quote: "blue", want: []string{"blue"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			doc := &Node{Type: "doc"}
			for _, text := range row.blocks {
				block := &Node{Type: "paragraph"}
				if text != "" {
					block.Children = []*Node{{Type: "text", Text: text, Marks: []Mark{mark}}}
				}
				doc.Children = append(doc.Children, block)
			}
			key := MarkRef{Type: "proofComment", ID: "c1"}
			runs := FindMarkPlaces(doc, []MarkRef{key})[key]
			if len(runs) != 1 {
				t.Fatalf("the marked blocks give %d runs, want one", len(runs))
			}
			var got []string
			for _, group := range runs[0].BlocksContaining(row.quote) {
				got = append(got, group.Quote)
				if inRange := frozenQuote(doc, group.Range); inRange != group.Quote {
					t.Errorf("the group %q lies at %v, which holds %q", group.Quote, group.Range, inRange)
				}
			}
			if !reflect.DeepEqual(got, row.want) {
				t.Errorf("the groups are %q, want %q", got, row.want)
			}
		})
	}
}

type namedMarkdown struct {
	name     string
	markdown string
}

func corpusMarkdown(t testing.TB) []namedMarkdown {
	t.Helper()
	paths, err := filepath.Glob("testdata/corpus/*.md")
	if err != nil || len(paths) == 0 {
		t.Fatalf("corpus: %v (%d documents)", err, len(paths))
	}
	documents := make([]namedMarkdown, 0, len(paths))
	for _, path := range paths {
		markdown, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		documents = append(documents, namedMarkdown{name: filepath.Base(path), markdown: string(markdown)})
	}
	return documents
}

func anchorCorpusMarkdown(t *testing.T) []namedMarkdown {
	t.Helper()
	root := os.Getenv("PMDOC_ANCHOR_CORPUS")
	if root == "" {
		t.Skip("PMDOC_ANCHOR_CORPUS unset; point it at a directory of markdown documents")
	}
	var documents []namedMarkdown
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Ext(path) != ".md" {
			return err
		}
		markdown, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		name, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		documents = append(documents, namedMarkdown{name: name, markdown: string(markdown)})
		return nil
	})
	if err != nil {
		t.Fatalf("read PMDOC_ANCHOR_CORPUS: %v", err)
	}
	if len(documents) == 0 {
		t.Fatal("PMDOC_ANCHOR_CORPUS holds no *.md document")
	}
	return documents
}

var realSizeDocuments = []struct {
	name  string
	bytes int
	seed  int64
}{
	{name: "150KB", bytes: 150_000, seed: 1},
	{name: "400KB", bytes: 400_000, seed: 2},
}

func parseRealSize(t testing.TB, bytes int, seed int64) *Node {
	t.Helper()
	doc, err := Parse(realSizeMarkdown(bytes, seed))
	if err != nil {
		t.Fatalf("parse the %d-byte document of seed %d: %v", bytes, seed, err)
	}
	return doc
}

var realSizeWords = []string{
	"anchor", "quote", "naïve", "café", "𝔸lpha", "😀", "document", "reader", "writes", "comment",
	"between", "blocks", "every", "run", "mark", "server", "browser", "table", "list", "heading",
	"suggestion", "ask", "walk", "position", "text", "fragment", "update", "version", "über",
	"résumé", "the", "of", "a", "and", "keeps", "reads", "once",
}

func realSizeMarkdown(targetBytes int, seed int64) string {
	rng := rand.New(rand.NewPCG(uint64(seed), 0x9e3779b97f4a7c15))
	word := func() string { return realSizeWords[rng.IntN(len(realSizeWords))] }
	words := func(count int) string {
		parts := make([]string, count)
		for index := range parts {
			parts[index] = word()
		}
		return strings.Join(parts, " ")
	}
	link := 0
	sentence := func() string {
		count := 6 + rng.IntN(11)
		parts := make([]string, 0, count)
		for len(parts) < count {
			switch rng.IntN(14) {
			case 0:
				parts = append(parts, "`"+word()+"`")
			case 1:
				parts = append(parts, "**"+words(1+rng.IntN(3))+"**")
			case 2:
				parts = append(parts, "*"+words(1+rng.IntN(2))+"*")
			case 3:
				link++
				parts = append(parts, fmt.Sprintf("[%s](https://example.com/p/%d)", words(1+rng.IntN(3)), link))
			default:
				parts = append(parts, word())
			}
		}
		text := strings.Join(parts, " ")
		first, width := utf8.DecodeRuneInString(text)
		return string(unicode.ToUpper(first)) + text[width:] + "."
	}
	paragraph := func() string {
		sentences := make([]string, 2+rng.IntN(4))
		for index := range sentences {
			sentences[index] = sentence()
		}
		return strings.Join(sentences, " ")
	}
	bulletList := func() string {
		var lines []string
		for range 2 + rng.IntN(4) {
			lines = append(lines, "- "+sentence())
			if rng.IntN(3) == 0 {
				for range 1 + rng.IntN(3) {
					lines = append(lines, "  - "+sentence())
				}
			}
		}
		return strings.Join(lines, "\n")
	}
	orderedList := func() string {
		var lines []string
		for index := range 2 + rng.IntN(4) {
			lines = append(lines, fmt.Sprintf("%d. %s", index+1, sentence()))
			if rng.IntN(4) == 0 {
				lines = append(lines, "   - "+sentence())
			}
		}
		return strings.Join(lines, "\n")
	}
	table := func() string {
		lines := []string{"| Name | Value | Note |", "| --- | --- | --- |"}
		for range 2 + rng.IntN(4) {
			lines = append(lines, fmt.Sprintf("| %s | %d | %s `%s` |", word(), rng.IntN(1000), words(2+rng.IntN(4)), word()))
		}
		return strings.Join(lines, "\n")
	}
	codeBlock := func(section int) string {
		return fmt.Sprintf("```go\nfunc section%d(reader string) string {\n\t// %s\n\treturn reader + %q\n}\n```", section, words(4), words(3))
	}

	var blocks []string
	size := 0
	add := func(block string) {
		blocks = append(blocks, block)
		size += len(block) + 2
	}
	for section := 1; size < targetBytes; section++ {
		add(fmt.Sprintf("## Section %d", section))
		for range 1 + rng.IntN(3) {
			add(paragraph())
		}
		if rng.IntN(2) == 0 {
			add(bulletList())
		}
		if rng.IntN(3) == 0 {
			add(orderedList())
		}
		for subsection := 1; subsection <= 1+rng.IntN(2); subsection++ {
			add(fmt.Sprintf("### Subsection %d.%d", section, subsection))
			add(paragraph())
			switch rng.IntN(3) {
			case 0:
				add(table())
			case 1:
				add(codeBlock(section))
			}
			add(paragraph())
		}
	}
	return strings.Join(blocks, "\n\n") + "\n"
}

type anchorTextblock struct {
	node    *Node
	inTable bool
	length  int
}

func anchorTextblocks(doc *Node) []anchorTextblock {
	var blocks []anchorTextblock
	var visit func(node *Node, inTable bool)
	visit = func(node *Node, inTable bool) {
		if isTextblock(node.Type) {
			length := 0
			for _, child := range node.Children {
				if child.Type == "text" {
					length += utf8.RuneCountInString(child.Text)
				}
			}
			if length > 0 {
				blocks = append(blocks, anchorTextblock{node: node, inTable: inTable, length: length})
			}
			return
		}
		if node.Type == "table_cell" || node.Type == "table_header" {
			inTable = true
		}
		for _, child := range node.Children {
			visit(child, inTable)
		}
	}
	visit(doc, false)
	return blocks
}

func markTextblock(block *Node, from, to int, mark Mark) {
	children := make([]*Node, 0, len(block.Children)+2)
	piece := func(source *Node, text string) *Node {
		out := &Node{Type: "text", Text: text, Marks: make([]Mark, len(source.Marks))}
		for index, existing := range source.Marks {
			out.Marks[index] = Mark{Type: existing.Type, Attrs: cloneMarkAttrs(existing.Attrs)}
		}
		return out
	}
	offset := 0
	for _, child := range block.Children {
		if child.Type != "text" {
			children = append(children, child)
			continue
		}
		length := utf8.RuneCountInString(child.Text)
		start, end := max(from, offset), min(to, offset+length)
		if start >= end {
			children = append(children, child)
			offset += length
			continue
		}
		startByte, endByte := codePointByte(child.Text, start-offset), codePointByte(child.Text, end-offset)
		if startByte > 0 {
			children = append(children, piece(child, child.Text[:startByte]))
		}
		marked := piece(child, child.Text[startByte:endByte])
		marked.Marks = append(marked.Marks, Mark{Type: mark.Type, Attrs: cloneMarkAttrs(mark.Attrs)})
		sortMarks(marked.Marks)
		children = append(children, marked)
		if endByte < len(child.Text) {
			children = append(children, piece(child, child.Text[endByte:]))
		}
		offset += length
	}
	block.Children = children
}

func codePointByte(text string, count int) int {
	offset := 0
	for range count {
		_, width := utf8.DecodeRuneInString(text[offset:])
		offset += width
	}
	return offset
}

type anchorPlacement struct {
	block    int
	from, to int
	mark     Mark
}

func placeAnchorMarks(doc *Node, count int, seed int64) []MarkRef {
	rng := rand.New(rand.NewPCG(uint64(seed), 0x6a09e667f3bcc909))
	blocks := anchorTextblocks(doc)
	if len(blocks) == 0 {
		return nil
	}
	types := []string{"proofComment", "proofSuggestion", "dispatchAsk"}
	authors := []string{"user:alice", "user:bob", "session:01a0"}
	fit := func(markType string, indexes ...int) string {
		for _, index := range indexes {
			if !MarkAllowedInTextblock(markType, blocks[index].node.Type) {
				return "proofComment"
			}
		}
		return markType
	}
	pick := func(keep func(anchorTextblock) bool) int {
		var candidates []int
		for index, block := range blocks {
			if keep(block) {
				candidates = append(candidates, index)
			}
		}
		if len(candidates) == 0 {
			return -1
		}
		return candidates[rng.IntN(len(candidates))]
	}
	within := func(length int) (int, int) {
		if length == 1 {
			return 0, 1
		}
		from := rng.IntN(length - 1)
		return from, min(length, from+1+rng.IntN(40))
	}

	var refs []MarkRef
	var placements []anchorPlacement
	type writtenMark struct {
		mark   Mark
		blocks []int
	}
	var written []writtenMark
	overlaps := 0
	newMark := func(markType string, index int) Mark {
		id := fmt.Sprintf("m%04x-%d", rng.IntN(1<<16), index)
		mark := Mark{Type: markType, Attrs: decodeMarkAttrs(markType, map[string]any{"id": id, "by": authors[rng.IntN(len(authors))]}, false)}
		refs = append(refs, MarkRef{Type: markType, ID: id})
		return mark
	}
	place := func(block, from, to int, mark Mark) {
		markTextblock(blocks[block].node, from, to, mark)
		placements = append(placements, anchorPlacement{block: block, from: from, to: to, mark: mark})
	}
	inOne := func(index, block int, markType string) {
		from, to := within(blocks[block].length)
		mark := newMark(fit(markType, block), index)
		place(block, from, to, mark)
		written = append(written, writtenMark{mark: mark, blocks: []int{block}})
	}

	for index := range count {
		markType := types[rng.IntN(len(types))]
		block := -1
		switch index % 7 {
		case 1:
			if len(blocks) >= 2 {
				first := rng.IntN(len(blocks) - 1)
				second := first + 1
				mark := newMark(fit(markType, first, second), index)
				from := max(0, blocks[first].length-1-rng.IntN(min(blocks[first].length, 20)))
				markTextblock(blocks[first].node, from, blocks[first].length, mark)
				markTextblock(blocks[second].node, 0, 1+rng.IntN(min(blocks[second].length, 20)), mark)
				written = append(written, writtenMark{mark: mark, blocks: []int{first, second}})
				continue
			}
		case 2:
			block = pick(func(block anchorTextblock) bool { return block.inTable })
		case 3:
			block = pick(func(block anchorTextblock) bool { return block.node.Type == "code_block" })
		case 4:
			block = pick(func(block anchorTextblock) bool { return block.node.Type == "heading" })
		case 5:
			if len(placements) > 0 {
				earlier := placements[rng.IntN(len(placements))]
				overlapType := earlier.mark.Type
				if overlaps%2 == 1 {
					for _, other := range types {
						if other != earlier.mark.Type && MarkAllowedInTextblock(other, blocks[earlier.block].node.Type) {
							overlapType = other
							break
						}
					}
				}
				overlaps++
				from := earlier.from + (earlier.to-earlier.from)/2
				to := min(blocks[earlier.block].length, earlier.to+1+rng.IntN(8))
				mark := newMark(overlapType, index)
				place(earlier.block, from, to, mark)
				written = append(written, writtenMark{mark: mark, blocks: []int{earlier.block}})
				continue
			}
		case 6:
			if len(written) > 0 {
				again := written[rng.IntN(len(written))]
				block = pick(func(candidate anchorTextblock) bool {
					for _, used := range again.blocks {
						if blocks[used].node == candidate.node {
							return false
						}
					}
					return MarkAllowedInTextblock(again.mark.Type, candidate.node.Type)
				})
				if block >= 0 {
					from, to := within(blocks[block].length)
					place(block, from, to, again.mark)
					continue
				}
			}
		}
		if block < 0 {
			block = pick(func(block anchorTextblock) bool { return block.node.Type == "paragraph" && !block.inTable })
		}
		if block < 0 {
			block = rng.IntN(len(blocks))
		}
		inOne(index, block, markType)
	}
	return refs
}

func anchorShapes(doc *Node) (split, crossing, sameTypeOverlaps int) {
	type progress struct {
		lastRun         int
		textblock       *Node
		split, crossing bool
	}
	identities := map[MarkRef]*progress{}
	run := 0
	var visit func(node, textblock *Node)
	visit = func(node, textblock *Node) {
		if isTextblock(node.Type) {
			textblock = node
		}
		if node.Type != "text" {
			for _, child := range node.Children {
				visit(child, textblock)
			}
			return
		}
		run++
		types := map[string]bool{}
		overlapping := false
		for _, mark := range node.Marks {
			if !anchorMarkTypes[mark.Type] {
				continue
			}
			overlapping = overlapping || types[mark.Type]
			types[mark.Type] = true
			id, ok := mark.Attrs.ID().Get()
			if !ok {
				continue
			}
			ref := MarkRef{Type: mark.Type, ID: id}
			seen := identities[ref]
			switch {
			case seen == nil:
				identities[ref] = &progress{lastRun: run, textblock: textblock}
			case seen.lastRun == run:
			case seen.lastRun == run-1:
				seen.crossing = seen.crossing || !seen.split && seen.textblock != textblock
				seen.lastRun = run
			default:
				seen.split = true
				seen.lastRun = run
			}
		}
		if overlapping {
			sameTypeOverlaps++
		}
	}
	visit(doc, nil)
	for _, seen := range identities {
		if seen.split {
			split++
		}
		if seen.crossing {
			crossing++
		}
	}
	return split, crossing, sameTypeOverlaps
}

func TestFindMarksMatchesFindMarkOnCorpus(t *testing.T) {
	t.Parallel()
	for _, document := range corpusMarkdown(t) {
		for _, count := range []int{1, 6, 20} {
			doc, err := Parse(document.markdown)
			if err != nil {
				t.Fatalf("%s: %v", document.name, err)
			}
			refs := placeAnchorMarks(doc, count, int64(count))
			assertFindMarksMatchesOracle(t, fmt.Sprintf("%s at %d marks", document.name, count), doc, refs)
		}
	}
}

func TestFindMarksMatchesFindMarkOnRealSizeDocuments(t *testing.T) {
	t.Parallel()
	for _, size := range realSizeDocuments {
		for _, count := range []int{12, 47, 80} {
			t.Run(fmt.Sprintf("%s/%d", size.name, count), func(t *testing.T) {
				t.Parallel()
				doc := parseRealSize(t, size.bytes, size.seed)
				refs := placeAnchorMarks(doc, count, size.seed*1000+int64(count))
				if found := assertFindMarksMatchesOracle(t, size.name, doc, refs); found != len(refs) {
					t.Fatalf("found %d of the %d marks placed", found, len(refs))
				}
				split, crossing, overlaps := anchorShapes(doc)
				if split == 0 || crossing == 0 || overlaps == 0 {
					t.Fatalf("%d split, %d cross-block and %d same-type overlapping marks: want each shape present", split, crossing, overlaps)
				}
			})
		}
	}
}

func TestFindMarksMatchesFindMarkOnAnchorCorpus(t *testing.T) {
	t.Parallel()
	for _, document := range anchorCorpusMarkdown(t) {
		t.Run(document.name, func(t *testing.T) {
			checked := 0
			for _, count := range []int{12, 47, 80} {
				doc, err := Parse(document.markdown)
				if err != nil {
					t.Logf("%s: skipped, Parse refused it (%T)", document.name, err)
					return
				}
				refs := placeAnchorMarks(doc, count, int64(count))
				checked += assertFindMarksMatchesOracle(t, fmt.Sprintf("%s at %d marks", document.name, count), doc, refs)
			}
			t.Logf("%s: %d marks checked", document.name, checked)
		})
	}
}

func FuzzFindMarks(f *testing.F) {
	for index, document := range corpusMarkdown(f) {
		if len(document.markdown) <= 16<<10 {
			f.Add(int64(index), 6, document.markdown)
		}
	}
	f.Fuzz(func(t *testing.T, seed int64, count int, markdown string) {
		if len(markdown) > 16<<10 {
			return
		}
		doc, err := Parse(markdown)
		if err != nil {
			return
		}
		count = int(uint(count) % 41)
		assertFindMarksMatchesOracle(t, "fuzzed document", doc, placeAnchorMarks(doc, count, seed))
	})
}
