package pmdoc

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

func containerBeside(t *testing.T, mint func() string, kind string, children []*Node) *Node {
	t.Helper()
	paragraph := func(index int) *Node {
		text := fmt.Sprintf("Paragraph %d stands beside the container. ", index) + strings.Repeat("No edit changes it. ", 60)
		return &Node{Type: "paragraph", Attrs: Attrs{BlockID: Some(mint())}, Children: []*Node{{Type: "text", Text: text}}}
	}
	attributes := map[string]string{"callout": " kind=\"note\""}[kind]
	container := parsedDoc(t, ":::"+kind+"{#held"+attributes+"}\nText.\n:::\n").Children[0]
	container.SetID(mint())
	definition := func(block *Node) bool { return block.Type == "footnote_definition" }
	doc := &Node{Type: "doc", Children: []*Node{paragraph(1), paragraph(2), container, paragraph(3), paragraph(4)}}
	for _, child := range children {
		if definition(child) {
			doc.Children = append(doc.Children, child)
		}
	}
	container.Children = slices.DeleteFunc(slices.Clone(children), definition)
	return doc
}

//nolint:paralleltest // it replaces the default logger with logtest.SetDefault.
func TestAContainersChangedChildrenAnswerForItsDocument(t *testing.T) {
	logtest.SetDefault(t, &logtest.Recorder{})
	editor := &blockEditor{t: t, random: rand.New(rand.NewPCG(7430, 4))}
	sources := joinedCorpora(t, editor.mint)
	for seed := range uint64(120) {
		doc, err := ParseWithBlockIDs(footnotedMarkdown(rand.New(rand.NewPCG(7430, seed))), editor.mint)
		if err != nil {
			t.Fatal(err)
		}
		sources = append(sources, doc)
	}
	containers, refused, taken, operations, whole, known, checked, inPart := 0, 0, 0, 0, 0, 0, 0, 0
	for index, source := range sources {
		EnsureBlockIDs(source)
		held := slices.DeleteFunc(slices.Clone(source.Children), func(block *Node) bool { return block.Type == "frontmatter" })
		kind := []string{"callout", "plan_task"}[index%2]
		if kind == "plan_task" {
			held = slices.DeleteFunc(held, func(block *Node) bool { return block.Type != "paragraph" })
			held = slices.Insert(held, 0, parsedDoc(t, "Status: open.\n").Children[0])
			held[0].Attrs.BlockID = Some(editor.mint())
			if index%8 == 1 {
				held[0].Children = nil
			} else if index%8 == 5 {
				held[0].Children = []*Node{{Type: "text"}}
			}
		}
		if index%6 == 2 && len(held) > 0 {
			held[len(held)/2].Attrs.BlockID = Attr[string]{}
		}
		doc := containerBeside(t, editor.mint, kind, held)
		if err := doc.Validate(); err != nil {
			t.Logf("source %d stands in no %s: %v", index, kind, err)
			continue
		}
		before, ok := readWhole(t, fmt.Sprintf("source %d", index), doc)
		if !ok || !before.Layout.reading.Known() {
			t.Logf("source %d does not read back in a %s as written", index, kind)
			continue
		}
		containers++
		for step := range 4 {
			at := slices.IndexFunc(before.Tree.Children, func(block *Node) bool { return block.Type == kind })
			after := &Node{Type: "doc", Children: slices.Clone(before.Tree.Children)}
			beside, kinds := editor.random.IntN(6), []string{"text beside it"}
			if beside > 0 {
				inside, next := &Node{Type: "doc", Children: before.Tree.Children[at].Children}, *before.Tree.Children[at]
				edited, names := editor.edit(inside, 1+editor.random.IntN(2))
				next.Children = sharingUnchangedBlocks(inside, edited).Children
				if step == 3 && index%8 == 0 {
					misread := &Node{Type: "code_block", Attrs: Attrs{BlockID: Some(editor.mint()), Core: CodeBlockAttrs{Language: Some("")}}}
					next.Children = slices.Insert(next.Children, editor.random.IntN(len(next.Children)+1), misread)
					names = append(names, "code that names an empty language")
				}
				after.Children[at], kinds = &next, names
				if answersForTheWholeOfEach(t, fmt.Sprintf("source %d, a %s, step %d, %v", index, kind, step, kinds), before.Tree.Children[at], &next) {
					inPart++
				}
			}
			if beside < 2 {
				added := parsedDoc(t, "Added beside the container.\n").Children[0]
				added.SetID(editor.mint())
				after.Children = slices.Insert(after.Children, at+editor.random.IntN(2), added)
			}
			if after.Validate() != nil {
				continue
			}
			name := fmt.Sprintf("source %d, a %s, step %d, %v", index, kind, step, kinds)
			kept := readsBlocksOfAnyLengthOf(before.Tree, before)
			got, want := RefuseMisreadWrite(before.Tree, after, kept), RefuseMisreadWrite(before.Tree, after, nil)
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("%s: the changed children answer %v for the operation, the whole document %v", name, got, want)
			}
			end, rendered := readWhole(t, name, after)
			if rendered {
				if reading := before.ReadChanges(end, before.RunsTo(after), nil); reading.Known() {
					known++
					if reading != end.Layout.reading {
						t.Errorf("%s: the changed children say %+v of the document, the whole document %+v", name, reading, end.Layout.reading)
					}
				}
				if checksWhatItsOperationRead(t, name, end, kept) {
					checked++
				}
			}
			if want != nil {
				refused++
				continue
			}
			taken++
			if kept.Tree == nil {
				operations++
			}
			if !rendered || !end.Layout.reading.Known() {
				continue
			}
			whole++
			before = end
		}
	}
	t.Logf("%d containers: %d operations taken, %d of them by their changed children, and %d refused; %d documents read back as written, %d of them by their changed children; %d edits checked after their operation; %d pairs of containers read in part", containers, taken, operations, refused, whole, known, checked, inPart)
	if containers < 200 || taken < 500 || 2*operations < taken || 3*known < whole || refused < 40 || checked < 300 || inPart < 100 {
		t.Error("too few containers, operations, refusals or answers by the changed children to compare")
	}
}

func answersForTheWholeOfEach(t *testing.T, name string, before, after *Node) (inPart bool) {
	t.Helper()
	inPart = true
	readBefore, readAfter := ReadBackBlockPair(before, after, &NodeReads{}, func(block *Node) BlockReadBack {
		inPart = false
		return ReadBackBlock(block)
	})
	for _, side := range []struct {
		block *Node
		read  BlockReadBack
	}{{before, readBefore}, {after, readAfter}} {
		whole := ReadBackBlock(side.block)
		if (side.read.Read == nil) != (whole.Read == nil) || (side.read.Shape == nil) != (whole.Shape == nil) {
			t.Errorf("%s: the pair answers %+v for a container, and the whole container %+v", name, side.read, whole)
		}
	}
	return inPart
}

//nolint:paralleltest // it reads what the whole process allocates, which a parallel test would add to.
func TestLaterOperationsCopyNothingOfAnEarlierPlace(t *testing.T) {
	long := strings.Repeat("A long child of the callout. ", 7000) + "End."
	for _, test := range []struct{ name, beside string }{
		{"a callout with a long first child", ":::callout{#c1 kind=\"note\" title=\"\"}\n" + long + "\n\nMiddle.\n\nLast.\n:::\n\n"},
		{"a callout with a long marked child before its last list", ":::callout{#c1 kind=\"note\" title=\"\"}\nFirst.\n\n" + long + "\n\n- last\n:::\n\n"},
		{"a table of many rows", "| a | b |\n| --- | --- |\n" + strings.Repeat("| one | two |\n", 4000) + "\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			rest := strings.Repeat("A long paragraph after the block. ", 16000) + "End."
			doc := parsedDoc(t, "Before.\n\n"+test.beside+rest+"\n\nAfter.\n")
			Walk(doc, func(node *Node) bool {
				for index, child := range node.Children {
					if child.Type == "text" && child.Text == long {
						comment := Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("m1"), By: Some("user:alice")}}}
						node.Children = slices.Replace(node.Children, index, index+1,
							&Node{Type: "text", Text: long[:7], Marks: []Mark{comment}}, &Node{Type: "text", Text: long[7:]})
						break
					}
				}
				return true
			})
			start, rendered := readWhole(t, "the document", doc)
			if !rendered || !start.Layout.reading.Known() {
				t.Fatal("the document does not read back as written")
			}
			allocated := func(operations int) int {
				added := parsedDoc(t, strings.Repeat("Added.\n\n", operations)).Children
				doc, kept := start.Tree, ValidDocument{doc: start.Tree}.ReadBacksOf(start)
				var before, after runtime.MemStats
				runtime.ReadMemStats(&before)
				for index, block := range added {
					at := len(doc.Children)
					if index == 0 {
						at = 1
					}
					next := *doc
					next.Children = slices.Insert(slices.Clone(doc.Children), at, block)
					if err := RefuseMisreadWrite(doc, &next, kept); err != nil {
						t.Fatal(err)
					}
					doc = &next
				}
				runtime.ReadMemStats(&after)
				if kept.Tree != nil {
					t.Fatal("an operation has read the whole text, want its blocks alone")
				}
				return int(after.TotalAlloc - before.TotalAlloc)
			}
			if few, many := allocated(10), allocated(40); many-few > 30*32<<10 {
				t.Errorf("10 operations after an edit beside the block allocate %d bytes, and 40 %d, want at most 32 KiB for each", few, many)
			}
		})
	}
}

func TestWhichChildrenOfAContainerAreRead(t *testing.T) {
	t.Parallel()
	const (
		inner = "First.\n\nSecond.\n\nThird.\n\n- a\n\n* b\n\nSixth.\n\nSeventh.\n\nEighth.\n\nNinth."
		lists = "- a\n\nSecond.\n\nThird.\n\nFourth.\n\nFifth.\n\nSixth.\n\nSeventh.\n\nEighth.\n\n- b"
		last  = "First.\n\nSecond.\n\nThird.\n\nFourth.\n\nFifth.\n\nSixth.\n\nSeventh.\n\n- a\n\n* b"
		count = 9
	)
	word := func(at int) func([]*Node) []*Node {
		return func(children []*Node) []*Node {
			children[at] = &Node{Type: "paragraph", Attrs: children[at].Attrs, Children: []*Node{{Type: "text", Text: "Changed."}}}
			return children
		}
	}
	code := func(text string) func([]*Node) []*Node {
		return func(children []*Node) []*Node {
			children[7] = &Node{Type: "code_block", Attrs: children[7].Attrs, Children: []*Node{{Type: "text", Text: text}}}
			return children
		}
	}
	nothing := func(children []*Node) []*Node { return children }
	for _, test := range []struct {
		name, inner string
		edit        func([]*Node) []*Node
		want        []int
	}{
		{"nothing", inner, nothing, []int{0, 8}},
		{"the first child", inner, word(0), []int{0, 1, 8}},
		{"the last child", inner, word(8), []int{0, 7, 8}},
		{"a child between paragraphs", inner, word(7), []int{0, 6, 7, 8}},
		{"a child after lists", inner, word(5), []int{0, 2, 3, 4, 5, 6, 8}},
		{"a child before lists", inner, word(2), []int{0, 1, 2, 3, 4, 5, 8}},
		{"a deleted child", inner, func(children []*Node) []*Node { return slices.Delete(children, 6, 7) }, []int{0, 5, 6, 7}},
		{"an added child", inner, func(children []*Node) []*Node {
			return slices.Insert(children, 7, parsedDoc(t, "Added.\n").Children[0])
		}, []int{0, 6, 7, 8, 9}},
		{"two children apart", inner, func(children []*Node) []*Node { return word(7)(word(0)(children)) }, []int{0, 1, 6, 7, 8}},
		{"two children added apart", inner, func(children []*Node) []*Node {
			added := parsedDoc(t, "Added.\n\nAdded.\n").Children
			return slices.Insert(slices.Insert(children, 7, added[0]), 1, added[1])
		}, []int{0, 1, 2, 7, 8, 9, 10}},
		{"a code block", inner, code("plain"), []int{0, 6, 7, 8}},
		{"a code block whose colons would close the container", inner, code(":::"), nil},
		{"every child", inner, func(children []*Node) []*Node {
			for at := range children {
				children = word(at)(children)
			}
			return children
		}, nil},
		{"nothing between two lists of one kind", lists, nothing, []int{0, 7, 8}},
		{"nothing between two lists of different kinds", strings.Replace(lists, "- b", "1. b", 1), nothing, []int{0, 7, 8}},
		{"a child between two lists", lists, word(5), []int{0, 4, 5, 6, 7, 8}},
		{"nothing before two lists of one kind at the end", last, nothing, []int{0, 6, 7, 8}},
		{"a child emptied between two lists at the end", "First.\n\nSecond.\n\nThird.\n\nFourth.\n\nFifth.\n\nSixth.\n\n- a\n\nEighth.\n\n* b", func(children []*Node) []*Node {
			children[7] = &Node{Type: "paragraph", Attrs: children[7].Attrs}
			return children
		}, []int{0, 5, 6, 7, 8}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			before := parsedDoc(t, ":::callout{#c1 kind=\"note\"}\n"+test.inner+"\n:::\n").Children[0]
			if len(before.Children) != count {
				t.Fatalf("the container holds %d children, want %d", len(before.Children), count)
			}
			after := *before
			after.Children = test.edit(slices.Clone(before.Children))

			container := blockSpan{0, 1}
			parted := partedBlocks(changedWindow{old: container, next: container}, []*Node{before}, []*Node{&after}, nil)

			if (len(parted) == 1) != (test.want != nil) {
				t.Fatalf("the container is read in part: %t, want %t", len(parted) == 1, test.want != nil)
			}
			if len(parted) == 1 && !slices.Equal(parted[0].next, test.want) {
				t.Errorf("the children %v are read, want %v", parted[0].next, test.want)
			}
		})
	}
}

func TestWhichRowsOfATableAreRead(t *testing.T) {
	t.Parallel()
	const rows = 150
	head := "| a |\n| --- |\n"
	table := parsedDoc(t, head+strings.Repeat("| cell |\n", rows)).Children[0]
	EnsureBlockIDs(&Node{Type: "doc", Children: []*Node{table}})
	rowsOf := func(count int) []*Node {
		added := parsedDoc(t, head+strings.Repeat("| added |\n", count)).Children[0].Children[1:]
		EnsureBlockIDs(&Node{Type: "doc", Children: added})
		return added
	}
	change := func(children []*Node, first, end int) {
		for row, next := range rowsOf(end - first) {
			next.Attrs.BlockID = children[first+row].Attrs.BlockID
			children[first+row] = next
		}
	}
	through := func(first, end int, more ...int) []int {
		return append(appendSpan([]int{0}, blockSpan{first, end}), more...)
	}
	for _, test := range []struct {
		name string
		edit func([]*Node) []*Node
		want []int
	}{
		{"two rows added apart", func(children []*Node) []*Node {
			added := rowsOf(2)
			return slices.Insert(slices.Insert(children, 140, added[0]), 5, added[1])
		}, []int{0, 5, 6, 141}},
		{"a row added and one deleted further on", func(children []*Node) []*Node {
			return slices.Delete(slices.Insert(children, 5, rowsOf(1)[0]), 140, 141)
		}, []int{0, 5}},
		{"more rows added than the search reaches over", func(children []*Node) []*Node {
			return slices.Insert(children, 5, rowsOf(100)...)
		}, through(5, 106)},
		{"more rows changed than the search reaches over, and one further on", func(children []*Node) []*Node {
			change(children, 10, 110)
			change(children, 140, 141)
			return children
		}, through(10, 110, 140)},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			after := *table
			after.Children = test.edit(slices.Clone(table.Children))

			_, read, ok := partsToRead(table, &after, nil)

			if !ok || !slices.Equal(read, test.want) {
				t.Errorf("the rows %v are read in part: %t, want %v", read, ok, test.want)
			}
		})
	}
}

func TestAChildThatIsNotReadHasTheTextItHadBefore(t *testing.T) {
	t.Parallel()
	doc := parsedDoc(t, "Before.\n\n:::callout{#c1 kind=\"note\" title=\"\"}\nFirst.\n\nSecond.\n\nThird.\n\nFourth.\n\nFifth.\n\nSixth.\n\nSeventh.\n:::\n\nAfter.\n\n"+strings.Repeat("A paragraph that no edit changes.\n\n", 10))
	EnsureBlockIDs(doc)
	before, ok := readWhole(t, "before the edit", doc)
	if !ok || !before.Layout.reading.Known() {
		t.Fatal("the document does not read back as written")
	}
	edited := cloneNode(doc)
	edited.Children[1].Children[3].Children[0].Text = "Changed."
	after, ok := readWhole(t, "after the edit", edited)
	if !ok {
		t.Fatal("the edited document has no rendering")
	}
	for name, test := range map[string]struct {
		written, in string
		known       bool
	}{
		"as written":                        {"Changed.", "Changed.", true},
		"another word in an unread child":   {"Second.", "Sunken.", false},
		"another word after the read ones":  {"Sixth.", "Sunny.", false},
		"another fence":                     {":::callout", "::::callout", false},
		"a word of the child that was read": {"Changed.", "Chanced.", false},
	} {
		as := *after
		as.Markdown = strings.Replace(after.Markdown, test.written, test.in, 1)
		if got := before.ReadChanges(&as, before.RunsTo(edited), nil); got.Known() != test.known {
			t.Errorf("%s: the changed children answer for the text: %t, want %t", name, got.Known(), test.known)
		}
	}
}

func TestAContainerIsReadWholeWhereAChildHasNoID(t *testing.T) {
	t.Parallel()
	doc := parsedDoc(t, "Before.\n\n:::callout{#c1 kind=\"note\" title=\"\"}\nFirst.\n\n> One.\n>\n> Two.\n\nThird.\n\nFourth.\n\nFifth.\n\nSixth.\n\nSeventh.\n:::\n\nAfter.\n\n"+strings.Repeat("A paragraph that no edit changes.\n\n", 10))
	EnsureBlockIDs(doc)
	quote, third := doc.Children[1].Children[1], doc.Children[1].Children[2]
	quote.Attrs.BlockID, third.Attrs.BlockID = Attr[string]{}, Attr[string]{}
	before, ok := readWhole(t, "before the edit", doc)
	if !ok || !before.Layout.reading.Known() {
		t.Fatal("the document does not read back as written")
	}
	edited := cloneNode(doc)
	edited.Children[1].Children[4].Children[0].Text = "Changed."
	after, ok := readWhole(t, "after the edit", edited)
	if !ok {
		t.Fatal("the edited document has no rendering")
	}
	if reading := before.ReadChanges(after, before.RunsTo(edited), nil); !reading.Known() || reading != after.Layout.reading {
		t.Errorf("the changed blocks say %+v of the document, the whole document %+v", reading, after.Layout.reading)
	}
}

func TestAContainerIsReadWholeWhereAnUnreadChildHoldsLinesOfHTML(t *testing.T) {
	t.Parallel()
	before := parsedDoc(t, ":::callout{#c1 kind=\"note\" title=\"\"}\nFirst.\n\nSecond.\n\nThird.\n\nFourth.\n\nFifth.\n\nSixth.\n:::\n").Children[0]
	wide := "<i>\n\n" + strings.Repeat("| a ", 200) + "|\n" + strings.Repeat("| - ", 200) + "|" + strings.Repeat("\n| x |", 60)
	before.Children[4].Children = append(before.Children[4].Children, &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(wide)}}})
	after := cloneNode(before)
	after.Children[1].Children[0].Text = "Changed."
	if whole := ReadBackBlock(after); !errors.Is(whole.Read, ErrTablePadding) {
		t.Fatalf("the whole container reads back as %+v, want %v", whole, ErrTablePadding)
	}
	if _, read := ReadBackBlockPair(before, after, &NodeReads{}, ReadBackBlock); !errors.Is(read.Read, ErrTablePadding) {
		t.Errorf("the changed children answer %+v, want %v", read, ErrTablePadding)
	}
}
