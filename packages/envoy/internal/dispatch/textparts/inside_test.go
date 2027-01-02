package textparts_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/textparts"
)

func typedBlock(colons, inner string) (text string, blocks []textparts.Block) {
	first := colons + "callout{#c}\n"
	blocks = blocksOf(inner + "\n")
	for index := range blocks {
		blocks[index].Start += len(first)
		blocks[index].End += len(first)
	}
	return first + inner + "\n" + colons, blocks
}

func TestInsideAnswersTheBlocksThatDiffer(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, colons, stored, next string
		parts                      [][2]string
	}{
		{name: "one block", stored: "a\n\nb\n\nc", next: "a\n\nx\n\nc", parts: [][2]string{{"b\n\n", "x\n\n"}}},
		{
			name: "the first block and the last one", stored: "a\n\nb\n\nc", next: "x\n\nb\n\ny",
			parts: [][2]string{{"a\n\n", "x\n\n"}, {"c\n", "y\n"}},
		},
		{name: "every block", stored: "a\n\nb", next: "x\n\ny", parts: [][2]string{{"a\n\nb\n", "x\n\ny\n"}}},
		{name: "a block put at the end", stored: "a\n\nb", next: "a\n\nb\n\nc", parts: [][2]string{{"", "\nc\n"}}},
		{
			name: "a typed block of fewer colons put in", colons: "::::", stored: "a\n\nb", next: "a\n\n:::note{#n}\nx\n:::\n\nb",
			parts: [][2]string{{"", ":::note{#n}\nx\n:::\n\n"}},
		},
		{name: "a typed block of as many colons put in", stored: "a\n\nb", next: "a\n\n:::note{#n}\nx\n:::\n\nb"},
		{name: "a line that closes the block", stored: "a\n\nb", next: "a\n\n:::\n\nb"},
		{name: "a longer line that closes the block", stored: "a\n\nb", next: "a\n\n:::::  \n\nb"},
		{name: "nothing left", stored: "a\n\nb", next: ""},
		{name: "a fence that stays open", stored: "a\n\nb", next: "a\n\n```\n\nb"},
		{name: "a mark before the first block", stored: "a\n\nb", next: "\ufeffa\n\nb"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			colons := test.colons
			if colons == "" {
				colons = ":::"
			}
			stored, blocks := typedBlock(colons, test.stored)
			next, _ := typedBlock(colons, test.next)
			parts, ok := textparts.Inside(stored, blocks, next)
			if ok != (test.parts != nil) {
				t.Fatalf("Inside = %v, %t; want the parts %q", parts, ok, test.parts)
			}
			if len(parts) != len(test.parts) {
				t.Fatalf("Inside answers %d parts, want %d", len(parts), len(test.parts))
			}
			for index, part := range parts {
				got := [2]string{stored[part.Stored.Start:part.Stored.End], next[part.New.Start:part.New.End]}
				if got != test.parts[index] {
					t.Errorf("part %d = %q; want %q", index, got, test.parts[index])
				}
			}
		})
	}
}

func TestInsideAsksForTheWholeBlock(t *testing.T) {
	t.Parallel()
	stored, blocks := typedBlock(":::", "a\n\nb")
	for _, test := range []struct{ name, next string }{
		{"another first line", strings.Replace(stored, "#c", "#d", 1)},
		{"another closing line", stored + ":"},
		{"text after the closing line", stored + "\n\nc"},
		{"a text shorter than its two lines", ":::\n:::"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if parts, ok := textparts.Inside(stored, blocks, test.next); ok {
				t.Errorf("Inside = %v; want the whole block", parts)
			}
		})
	}
	if parts, ok := textparts.Inside("a\n\nb", blocksOf("a\n\nb\n"), "a\n\nc"); ok {
		t.Errorf("Inside = %v for a text that is no typed block; want none", parts)
	}
}
