//go:build cgo

package mdengine

import (
	"context"
	"slices"
	"testing"
)

// syntaxPlace is a syntax node's type and place.
type syntaxPlace struct {
	kind     string
	from, to int
}

// placesOf is every placed node of a read's syntax tree with its place, in document order.
func placesOf(node *SyntaxNode) []syntaxPlace {
	var places []syntaxPlace
	var walk func(node *SyntaxNode)
	walk = func(node *SyntaxNode) {
		if node.From >= 0 {
			places = append(places, syntaxPlace{node.Type, node.From, node.To})
		}
		for index := range node.Children {
			walk(&node.Children[index])
		}
	}
	walk(node)
	return places
}

// The parser drops the one U+FEFF a text starts with, and every place a read answers is a byte
// offset into the text as it was sent: each node of a text behind one mark stands three bytes on
// from where it stands in the text without the mark, a character outside the Basic Multilingual
// Plane before it included, and so does each block's span. A second mark is the first line's first
// character, so the line behind two marks is a paragraph that opens at the second mark's byte.
func TestPlacesOfATextBehindAByteOrderMarkCountTheMark(t *testing.T) {
	engine := startEngine(t, Config{Instances: 1}, readFixture(t).Schema)
	policy := ReadPolicy{SoftBreaks: SoftBreaksSpace, RawHTML: RawHTMLRefuse, TypedBlocks: TypedBlocksNone}
	read := func(markdown string) ReadResult {
		t.Helper()
		result, err := engine.Read(context.Background(), markdown, policy, true)
		if err != nil || result.Syntax == nil {
			t.Fatalf("Read(%q) = %+v, %v, want a syntax tree", markdown, result, err)
		}
		return result
	}
	const body = "# H\n\n😀 `ab` [x](y) 😀\n\n- item\n"
	plain, marked := read(body), read("\ufeff"+body)
	want := placesOf(plain.Syntax)
	for index := range want {
		want[index].from += 3
		want[index].to += 3
	}
	if got := placesOf(marked.Syntax); !slices.Equal(got, want) {
		t.Errorf("Read(%q) places %v, want %v, the places without the mark three bytes on", "\ufeff"+body, got, want)
	}
	if len(marked.Blocks) != len(plain.Blocks) || len(marked.Blocks) == 0 {
		t.Fatalf("Read(%q) spans %d blocks, want the %d without the mark", "\ufeff"+body, len(marked.Blocks), len(plain.Blocks))
	}
	for index, span := range marked.Blocks {
		if span.From != plain.Blocks[index].From+3 || span.To != plain.Blocks[index].To+3 {
			t.Errorf("Read(%q) spans block %v at [%d, %d), want [%d, %d)", "\ufeff"+body, span.Path, span.From, span.To,
				plain.Blocks[index].From+3, plain.Blocks[index].To+3)
		}
	}

	const twice = "\ufeff\ufeff# H\n"
	if got := placesOf(read(twice).Syntax); len(got) < 2 || got[1] != (syntaxPlace{"paragraph", 3, len(twice) - 1}) {
		t.Errorf("Read(%q) places %v, want a paragraph at [3, %d), the second mark its first character", twice, got, len(twice)-1)
	}
}
