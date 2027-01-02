package pmdoc

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

type everyNameLeads struct{}

func (everyNameLeads) Issues(keys []string) (map[string]bool, error) {
	issues := make(map[string]bool, len(keys))
	for _, key := range keys {
		issues[key] = true
	}
	return issues, nil
}

func (everyNameLeads) Questions() (mentions.Questions, error) {
	questions := make(map[string]text.Ref, 10)
	for question := range 10 {
		id := fmt.Sprintf("question-%d", question)
		questions[id] = text.Ref{Kind: "ask", ID: id}
	}
	return mentions.NewQuestions(questions), nil
}

func (everyNameLeads) Items([]mentions.Prefix) (map[int]string, error) { return nil, nil }

func writeAName(doc *Node, random *rand.Rand) {
	var holders []*Node
	Walk(doc, func(node *Node) bool {
		if node.Type == "paragraph" || node.Type == "heading" || node.Type == "code_block" {
			holders = append(holders, node)
		}
		return true
	})
	if len(holders) == 0 {
		return
	}
	holder := holders[random.IntN(len(holders))]
	words := func(text string, marks ...Mark) *Node { return &Node{Type: "text", Text: text, Marks: marks} }
	link := func(href string) Mark {
		return Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(href), Title: Null[string]()}}}
	}
	key := fmt.Sprintf("CORE-%d", 1+random.IntN(99))
	name := []string{key, fmt.Sprintf("#question-%d", random.IntN(10))}[random.IntN(2)]
	written := []*Node{words(" " + name + " ")}
	if holder.Type != "code_block" {
		switch random.IntN(12) {
		case 0, 1, 2:
			written = []*Node{words(" in code "), words(name, Mark{Type: "inlineCode"})}
		case 3, 4, 5:
			written = []*Node{words(" at "), words("an address", link("dispatch://"+key+"/spec"))}
		case 6, 7:
			written = []*Node{words(" asks "), words("@alice", link("dispatch://person/alice"))}
		}
	}
	at := len(holder.Children)
	if random.IntN(2) == 0 {
		at = 0
	}
	holder.Children = slices.Insert(holder.Children, at, written...)
}

func TestTheNamesOfAnEditedTextAreThoseOfTheWholeText(t *testing.T) {
	t.Parallel()
	origins := text.NewOrigins("https://dispatch.example")
	editor := &blockEditor{t: t, random: rand.New(rand.NewPCG(7430, 41))}
	sources := joinedCorpora(t, editor.mint)
	for range 20 {
		sources = append(sources, generatedDocument(t, 20_000))
	}
	found := func(names mentions.Names) []text.Located {
		located, err := names.Mentions(everyNameLeads{})
		if err != nil {
			t.Fatal(err)
		}
		return located
	}
	edits, inParts, named := 0, 0, 0
	for index, source := range sources {
		for range 1 + len(source.Children)/2 {
			writeAName(source, editor.random)
		}
		before, ok := readWhole(t, fmt.Sprintf("source %d", index), source)
		if !ok {
			continue
		}
		var names mentions.Names
		if ends := before.Layout.BlockEnds(); ends != nil {
			names = mentions.SearchNames(before.Markdown, origins)
			var alone []text.Located
			from := 0
			for _, end := range ends {
				for _, item := range found(mentions.SearchNames(before.Markdown[from:end], origins)) {
					item.Offset += from
					alone = append(alone, item)
				}
				from = int(end)
			}
			if whole := found(names); !slices.Equal(alone, whole) {
				t.Errorf("source %d: its blocks one by one write %+v, the whole text %+v", index, alone, whole)
			}
		}
		for step := range 6 {
			tree, kinds := editor.edit(before.Tree, 1+editor.random.IntN(2))
			if step%2 == 0 {
				writeAName(tree, editor.random)
			}
			after, rendered := readWhole(t, fmt.Sprintf("source %d, step %d", index, step), tree)
			if !rendered {
				break
			}
			edited := names.Edited(after.Markdown, after.Layout.BlockEnds(), origins)
			got, want := found(edited), found(mentions.SearchNames(after.Markdown, origins))
			if !slices.Equal(got, want) {
				t.Errorf("source %d, step %d, %v: the edit finds %+v, a search of the whole text %+v", index, step, kinds, got, want)
			}
			edits++
			named += len(want)
			if before.Layout.BlockEnds() != nil && after.Layout.BlockEnds() != nil {
				inParts++
			}
			if before, names = after, edited; after.Layout.BlockEnds() == nil {
				names = mentions.Names{}
			}
		}
	}
	t.Logf("%d edits, %d of them of texts that are searched in parts, with %d names", edits, inParts, named)
	if edits < 500 || 3*inParts < edits || named < 5*edits {
		t.Error("too few edits, texts that are searched in parts or names to compare")
	}
}
