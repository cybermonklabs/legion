package docs

import (
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func typingDocumentTree(b *testing.B) (tree, typed *pmdoc.Node) {
	b.Helper()
	tree, err := parseInput(typingDocument())
	if err != nil {
		b.Fatal(err)
	}
	for _, block := range tree.Children {
		if block.Type == "paragraph" && len(block.Children) == 1 && strings.HasPrefix(block.Children[0].Text, "The typed paragraph") {
			return tree, block.Children[0]
		}
	}
	b.Fatal("the typing document holds no typed paragraph")
	return nil, nil
}

func BenchmarkWholeRendersOfTheTypingDocument(b *testing.B) {
	tree, typed := typingDocumentTree(b)
	words := typed.Text
	b.Run("again", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, _, err := pmdoc.RenderWithBlockOffsets(tree); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("typed", func(b *testing.B) {
		b.ReportAllocs()
		keystrokes := 0
		for b.Loop() {
			keystrokes++
			typed.Text = words + " *" + strconv.Itoa(keystrokes)
			if _, _, err := pmdoc.RenderWithBlockOffsets(tree); err != nil {
				b.Fatal(err)
			}
		}
		typed.Text = words
	})
}
