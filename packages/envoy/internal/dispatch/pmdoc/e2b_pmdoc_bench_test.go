package pmdoc

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func BenchmarkE2bUncreatable(b *testing.B) {
	sentence := "It says **this** first. " + strings.TrimSpace(strings.Repeat("The quick brown fox jumps over the lazy dog. ", 11))
	var markdown strings.Builder
	for section := 0; markdown.Len() < 1000<<10; section++ {
		fmt.Fprintf(&markdown, "## Section %[1]d\n\nParagraph %[1]d. %[2]s\n\n- item %[1]d one: %[2]s\n- item %[1]d two\n\n", section, sentence)
		fmt.Fprintf(&markdown, ":::plan_task{#t%[1]d}\nTask %[1]d. %[2]s\n:::\n\n", section, sentence)
	}
	tree, err := Parse(markdown.String())
	if err != nil {
		b.Fatal(err)
	}
	blocks := slices.Clone(tree.Children)
	blocks[len(blocks)/2] = blocks[len(blocks)/2].Clone()
	after := &Node{Type: "doc", Children: blocks}
	b.Run("whole", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			if err := refuseUncreatable(after.Children, func() *Node { return tree }); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("edit", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			if err := refuseUncreatableEdit(tree, after); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkE2bMergedTable(b *testing.B) {
	var markdown strings.Builder
	markdown.WriteString("| a | b | c |\n| --- | --- | --- |\n")
	for row := range 1000 {
		fmt.Fprintf(&markdown, "| row %d | some **words** of it | and more |\n", row)
	}
	doc, err := Parse(markdown.String())
	if err != nil {
		b.Fatal(err)
	}
	before := WithBlockIDs(doc).Children[0].Clone()
	for _, at := range []int{400, 500} {
		row := before.Children[at]
		core := row.Children[0].Attrs.Core.(TableCellAttrs)
		core.Colspan = Some(2.0)
		row.Children[0].Attrs.Core = core
		row.Children = append(row.Children[:1:1], row.Children[2:]...)
	}
	for name, at := range map[string]int{"another row": 700, "the merged row": 500} {
		after := before.Clone()
		after.Children[at].Children[0].Children[0].Children[0].Text = "changed"
		b.Run(name+"/whole", func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				ReadBackBlock(before)
				ReadBackBlock(after)
			}
		})
		b.Run(name+"/pair", func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				ReadBackBlockPair(before, after, ReadBackBlock)
			}
		})
	}
}
