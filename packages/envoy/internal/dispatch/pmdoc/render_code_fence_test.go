package pmdoc

import (
	"math/rand/v2"
	"strings"
	"testing"
)

// oldInlineCodeFence and oldInlineCodePadding are inlineCodeFence and inlineCodePadding from
// 0c5fe89620857ab5b2a1b01947b460d2da2a0e53, render_inline.go, unchanged except for their names.
func oldInlineCodeFence(nodes []*Node, index int) (string, bool) {
	var content strings.Builder
	for _, node := range nodes[index:] {
		if node.Type != "text" || !HasMark(node, "inlineCode") {
			break
		}
		content.WriteString(node.Text)
	}
	value := content.String()
	return strings.Repeat("`", longestRun(value, '`')+1), oldInlineCodePadding(value)
}

func oldInlineCodePadding(value string) bool {
	if strings.HasPrefix(value, "`") || strings.HasSuffix(value, "`") {
		return true
	}
	return codeSpanPadded(value)
}

func codeFenceText(rng *rand.Rand) string {
	alphabet := []string{"`", "`", "a", " ", "\n"}
	var b strings.Builder
	for range rng.IntN(8) + 1 {
		b.WriteString(alphabet[rng.IntN(len(alphabet))])
	}
	return b.String()
}

// The renderer's one backward pass sizes every span's fence and padding exactly as 0c5fe896 did
// by copying the following code text: runs crossing node boundaries, all-backtick nodes, spaces,
// line feeds, non-code boundaries and marks that do not affect code membership included. A run
// opens spans in node order through one codeStretch, and gets the same answer at each.
func TestCodeSuffixesMatchTheOldInlineCodeFence(t *testing.T) {
	t.Parallel()
	nodes := []*Node{
		{Type: "text", Text: "a``", Marks: []Mark{{Type: "inlineCode"}}},
		{Type: "text", Text: "```b", Marks: []Mark{{Type: "inlineCode"}}},
	}
	if want, _ := oldInlineCodeFence(nodes, 0); want != "``````" || codeSuffixes(nodes)[0].fenceLength() != len(want) {
		t.Fatalf("a cross-node run gets a fence of %d backticks, want %q", codeSuffixes(nodes)[0].fenceLength(), want)
	}
	rng := rand.New(rand.NewPCG(9324, 0x0c5fe896))
	for sample := range 20_000 {
		nodes := make([]*Node, rng.IntN(12)+1)
		for i := range nodes {
			node := &Node{Type: "text", Text: codeFenceText(rng)}
			if rng.IntN(5) != 0 {
				node.Marks = append(node.Marks, Mark{Type: "inlineCode"})
			}
			if rng.IntN(2) == 0 {
				node.Marks = append(node.Marks, Mark{Type: "strong"})
			}
			if rng.IntN(13) == 0 {
				node = &Node{Type: "hardbreak"}
			}
			nodes[i] = node
		}
		suffixes := codeSuffixes(nodes)
		var stretch codeStretch
		for index, node := range nodes {
			if node.Type != "text" || !HasMark(node, "inlineCode") {
				continue
			}
			wantFence, wantPadded := oldInlineCodeFence(nodes, index)
			for _, got := range []codeSuffix{suffixes[index], stretch.at(nodes, index)} {
				if got.fenceLength() != len(wantFence) || got.padded() != wantPadded {
					t.Fatalf("sample %d index %d: got a fence of %d backticks padded %t, want %q %t for %#v", sample, index, got.fenceLength(), got.padded(), wantFence, wantPadded, nodes)
				}
			}
			ownFence, ownPadded := oldInlineCodeFence(nodes[index:index+1], 0)
			if own := (codeSuffix{}).after(node.Text); own.fenceLength() != len(ownFence) || own.padded() != ownPadded {
				t.Fatalf("sample %d index %d own: got a fence of %d backticks, %t, want %q %t", sample, index, own.fenceLength(), own.padded(), ownFence, ownPadded)
			}
		}
	}
}
