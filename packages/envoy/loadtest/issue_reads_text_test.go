package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// requirementTexts is the text of each top-level requirement block of markdown as production's
// coverage answer reads it, api's blockWords (internal/dispatch/api/results.go:1070): every text
// node under the block split into words, a word holding :// dropped, joined by single spaces.
func requirementTexts(t *testing.T, markdown string) []string {
	t.Helper()
	doc, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, block := range doc.Children {
		if block.Type != "requirement" {
			continue
		}
		var words []string
		pmdoc.Walk(block, func(node *pmdoc.Node) bool {
			if node.Type == "text" {
				for _, word := range strings.Fields(node.Text) {
					if !strings.Contains(word, "://") {
						words = append(words, word)
					}
				}
			}
			return true
		})
		texts = append(texts, strings.Join(words, " "))
	}
	return texts
}

// TestTheRequirementsTextIsOfItsCapturedSize holds the writes' requirement blocks to the size the
// capture read of each requirement's text (text_bytes, dispatch://INFRA-7290/artifact/facts-contract-md
// §6): in a text target's spec of a recorded structure (writeNewest) and in a spec the writes make
// of the requirements alone (madeSpecText), each requirement's text as the coverage answer reads
// it (blockWords) is text_bytes long, for sizes from one byte to hundreds, while the version keeps
// its size; and a requirement of text_bytes 0, an old writes.json's, is today's text. Its negative
// control is a requirement whose text the version's size cannot hold, which is refused rather
// than answered at another size.
func TestTheRequirementsTextIsOfItsCapturedSize(t *testing.T) {
	t.Parallel()
	requirements := func(sizes ...int) []writesRequirement {
		out := make([]writesRequirement, len(sizes))
		for index, size := range sizes {
			out[index].TextBytes = size
		}
		return out
	}
	structure := []writesBlock{
		{Type: "heading", Bytes: 40},
		{Type: "paragraph", Bytes: 900},
		{Type: "requirement", Bytes: 150},
		{Type: "requirement", Bytes: 150},
		{Type: "bullet_list", Bytes: 300, Rows: 3},
		{Type: "requirement", Bytes: 150},
		{Type: "paragraph", Bytes: 400},
	}
	const size = 2090
	for _, sizes := range [][]int{{1, 2, 3}, {9, 64, 140}, {37, 250, 600}} {
		text, err := structuredMarkdown("PRJA-1/doc-1", size, structure, requirementIDs(typedIDs("t"), requirements(sizes...)))
		if err != nil {
			t.Fatalf("a spec of requirement texts of %v bytes: %v", sizes, err)
		}
		if len(text) != size {
			t.Errorf("a spec of requirement texts of %v bytes renders %d bytes, want %d", sizes, len(text), size)
		}
		var lengths []int
		for _, words := range requirementTexts(t, text) {
			lengths = append(lengths, len(words))
		}
		if !slices.Equal(lengths, sizes) {
			t.Errorf("the spec's requirement texts read %v bytes, want %v", lengths, sizes)
		}
	}
	for _, sizes := range [][]int{{1, 300}, {80, 5, 2000}} {
		text, err := madeSpecText("PRJA-1/doc-1", 600, requirements(sizes...))
		if err != nil {
			t.Fatalf("a made spec of requirement texts of %v bytes: %v", sizes, err)
		}
		var lengths []int
		for _, words := range requirementTexts(t, text) {
			lengths = append(lengths, len(words))
		}
		if !slices.Equal(lengths, sizes) {
			t.Errorf("the made spec's requirement texts read %v bytes, want %v", lengths, sizes)
		}
	}
	today, err := structuredMarkdown("PRJA-1/doc-1", size, structure, requirementIDs(typedIDs("t"), nil))
	if err != nil {
		t.Fatal(err)
	}
	if old, err := structuredMarkdown("PRJA-1/doc-1", size, structure, requirementIDs(typedIDs("t"), requirements(0, 0, 0))); err != nil || old != today {
		t.Errorf("a spec of requirements of text_bytes 0 = %v, and differs from today's text: %t", err, old != today)
	}

	text, err := structuredMarkdown("PRJA-1/doc-1", 200, []writesBlock{{Type: "heading", Bytes: 40}, {Type: "requirement", Bytes: 160}},
		requirementIDs(typedIDs("t"), requirements(500)))
	if err == nil {
		t.Fatalf("a spec of 200 bytes holding a requirement text of 500 answers %d bytes and no error", len(text))
	}
	t.Logf("negative control, a requirement text the version's size cannot hold: %v", err)
}
