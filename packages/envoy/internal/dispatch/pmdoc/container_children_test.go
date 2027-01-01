package pmdoc

import (
	"fmt"
	"math/rand/v2"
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
	containers, refused, taken, operations, whole, known := 0, 0, 0, 0, 0, 0
	for index, source := range sources {
		EnsureBlockIDs(source)
		held := slices.DeleteFunc(slices.Clone(source.Children), func(block *Node) bool { return block.Type == "frontmatter" })
		kind := []string{"callout", "plan_task"}[index%2]
		if kind == "plan_task" {
			held = slices.DeleteFunc(held, func(block *Node) bool { return block.Type != "paragraph" })
			held = slices.Insert(held, 0, parsedDoc(t, "Status: open.\n").Children[0])
			held[0].Attrs.BlockID = Some(editor.mint())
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
			container := before.Tree.Children[2]
			inside := &Node{Type: "doc", Children: container.Children}
			edited, kinds := editor.edit(inside, 1+editor.random.IntN(2))
			next := *container
			next.Children = sharingUnchangedBlocks(inside, edited).Children
			after := &Node{Type: "doc", Children: slices.Clone(before.Tree.Children)}
			after.Children[2] = &next
			if after.Validate() != nil {
				continue
			}
			name := fmt.Sprintf("source %d, a %s, step %d, %v", index, kind, step, kinds)
			kept := readsBlocksOfAnyLengthOf(before.Tree, before)
			got, want := RefuseMisreadWrite(before.Tree, after, kept), RefuseMisreadWrite(before.Tree, after, nil)
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("%s: the changed children answer %v for the operation, the whole document %v", name, got, want)
			}
			if want != nil {
				refused++
				continue
			}
			taken++
			if kept.Tree == nil {
				operations++
			}
			end, rendered := readWhole(t, name, after)
			if !rendered || !end.Layout.reading.Known() {
				continue
			}
			whole++
			if reading := before.ReadChanges(end, before.RunsTo(after)); reading.Known() {
				known++
				if reading != end.Layout.reading {
					t.Errorf("%s: the changed children count %+v, the whole document %+v", name, reading.counts, end.Layout.reading.counts)
				}
			}
			before = end
		}
	}
	t.Logf("%d containers: %d operations taken, %d of them by their changed children, and %d refused; %d documents read back as written, %d of them by their changed children", containers, taken, operations, refused, whole, known)
	if containers < 200 || taken < 500 || 2*operations < taken || 3*known < whole || refused < 10 {
		t.Error("too few containers, operations, refusals or answers by the changed children to compare")
	}
}

func TestWhichChildrenOfAContainerAreRead(t *testing.T) {
	t.Parallel()
	const (
		inner = "First.\n\nSecond.\n\nThird.\n\n- a\n\n* b\n\nSixth.\n\nSeventh.\n\nEighth.\n\nNinth."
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
	for _, test := range []struct {
		name string
		edit func([]*Node) []*Node
		want []int
	}{
		{"nothing", func(children []*Node) []*Node { return children }, []int{0, 8}},
		{"the first child", word(0), []int{0, 1, 8}},
		{"the last child", word(8), []int{0, 7, 8}},
		{"a child between paragraphs", word(7), []int{0, 6, 7, 8}},
		{"a child after lists", word(5), []int{0, 2, 3, 4, 5, 6, 8}},
		{"a child before lists", word(2), []int{0, 1, 2, 3, 4, 5, 8}},
		{"a deleted child", func(children []*Node) []*Node { return slices.Delete(children, 6, 7) }, []int{0, 5, 6, 7}},
		{"an added child", func(children []*Node) []*Node {
			return slices.Insert(children, 7, parsedDoc(t, "Added.\n").Children[0])
		}, []int{0, 6, 7, 8, 9}},
		{"a code block", code("plain"), []int{0, 6, 7, 8}},
		{"a code block whose colons would close the container", code(":::"), nil},
		{"every child", func(children []*Node) []*Node {
			for at := range children {
				children = word(at)(children)
			}
			return children
		}, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			before := parsedDoc(t, ":::callout{#c1 kind=\"note\"}\n"+inner+"\n:::\n").Children[0]
			if len(before.Children) != count {
				t.Fatalf("the container holds %d children, want %d", len(before.Children), count)
			}
			after := *before
			after.Children = test.edit(slices.Clone(before.Children))

			small, ok := new(PairReads).containerOfChangedChildren(before, &after)

			if ok != (test.want != nil) {
				t.Fatalf("the container is read in part: %t, want %t", ok, test.want != nil)
			}
			if !ok {
				return
			}
			var read []int
			for _, child := range small.Children {
				read = append(read, slices.Index(after.Children, child))
			}
			if !slices.Equal(read, test.want) {
				t.Errorf("the children %v are read, want %v", read, test.want)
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
		if got := before.ReadChanges(&as, before.RunsTo(edited)); got.Known() != test.known {
			t.Errorf("%s: the changed children answer for the text: %t, want %t", name, got.Known(), test.known)
		}
	}
}
