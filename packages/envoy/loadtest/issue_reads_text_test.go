package main

import (
	"regexp"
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

// TestAnAskBlockOffersTheOptionsItsAskSelected holds the writes' ask blocks to the selection the
// capture read of each one's ask (askOptioned): an ask that selected three options gets a block of
// three options that lets more than one be chosen, so setAskStates can select three, as
// production's answer of doc-73780 did in run 13 where a two-option block answered two; an ask
// that selected one keeps the two-option, one-choice block. Its negative control is the blocks
// without askOptioned, whose first ask block offers two options.
func TestAnAskBlockOffersTheOptionsItsAskSelected(t *testing.T) {
	t.Parallel()
	blocks := []writesBlock{{Type: "ask", Bytes: 400}, {Type: "paragraph", Bytes: 120}, {Type: "ask", Bytes: 400}}
	asks := []writesAsk{{State: "answered", Selected: 3}, {State: "answered", Selected: 1}}
	type block struct {
		multiple string
		options  int
	}
	read := func(markdown string) []block {
		var out []block
		for _, part := range strings.Split(markdown, ":::ask{")[1:] {
			body, _, _ := strings.Cut(part, "\n:::")
			b := block{multiple: "false"}
			if strings.Contains(body, `multiple="true"`) {
				b.multiple = "true"
			}
			for _, line := range strings.Split(body, "\n") {
				if strings.HasPrefix(line, "- ") {
					b.options++
				}
			}
			out = append(out, b)
		}
		return out
	}
	for _, row := range []struct {
		name   string
		blocks []writesBlock
		want   []block
	}{
		{"three selected: three options, more than one choosable", askOptioned(blocks, asks, nil), []block{{"true", 3}, {"false", 2}}},
		{"negative control, the blocks without askOptioned: two options", blocks, []block{{"false", 2}, {"false", 2}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			text, err := structuredMarkdown("PRJA-1/doc-1", 1200, row.blocks, typedIDs("t"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := pmdoc.Parse(text); err != nil {
				t.Fatalf("the text does not parse: %v", err)
			}
			if got := read(text); !slices.Equal(got, row.want) {
				t.Fatalf("ask blocks %+v, want %+v\n%s", got, row.want, text)
			}
		})
	}
}

// TestAnAskBlockOffersItsGroupsOptionsMultipleAndUrgency holds the writes' ask blocks to the census
// group each took (askOptioned, the shape's block_asks), in the text the upload stores: a block of a
// group of three options, multiple and high urgency, whose ask selected one, offers three options,
// lets more than one be chosen and is high; a block of a group of two options, one chosen, of
// medium urgency, whose ask selected three, offers three, one chosen, medium; and a block of no
// group whose ask selected one keeps its two options, one chosen, of low urgency. Its negative
// control is the same blocks without their groups: the first offers two options, one chosen, low,
// and the second, of a selection of three, three, more than one choosable, low.
func TestAnAskBlockOffersItsGroupsOptionsMultipleAndUrgency(t *testing.T) {
	t.Parallel()
	blocks := []writesBlock{{Type: "ask", Bytes: 400}, {Type: "paragraph", Bytes: 120}, {Type: "ask", Bytes: 400}, {Type: "ask", Bytes: 400}}
	asks := []writesAsk{{State: "open"}, {State: "answered", Selected: 3}, {State: "answered", Selected: 1}}
	groups := []*seedAskGroup{
		{askGroupFacts: askGroupFacts{N: 1, State: "open", Block: true, Options: 3, Multiple: true, Urgency: "high"}},
		{askGroupFacts: askGroupFacts{N: 1, State: "answered", Block: true, Options: 2, Urgency: "med"}},
		nil,
	}
	type block struct {
		multiple, urgency string
		options           int
	}
	urgency := regexp.MustCompile(`urgency="([a-z]+)"`)
	read := func(markdown string) []block {
		var out []block
		for _, part := range strings.Split(markdown, ":::ask{")[1:] {
			body, _, _ := strings.Cut(part, "\n:::")
			b := block{multiple: "false"}
			if strings.Contains(body, `multiple="true"`) {
				b.multiple = "true"
			}
			if match := urgency.FindStringSubmatch(body); match != nil {
				b.urgency = match[1]
			}
			for _, line := range strings.Split(body, "\n") {
				if strings.HasPrefix(line, "- ") {
					b.options++
				}
			}
			out = append(out, b)
		}
		return out
	}
	for _, row := range []struct {
		name   string
		blocks []writesBlock
		want   []block
	}{
		{"each block its group's options, multiple and urgency", askOptioned(blocks, asks, groups),
			[]block{{"true", "high", 3}, {"false", "med", 3}, {"false", "low", 2}}},
		{"negative control, the blocks without their groups", askOptioned(blocks, asks, nil),
			[]block{{"false", "low", 2}, {"true", "low", 3}, {"false", "low", 2}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			text, err := structuredMarkdown("PRJA-1/doc-1", 1600, row.blocks, typedIDs("t"))
			if err != nil {
				t.Fatal(err)
			}
			if len(text) != 1600 {
				t.Errorf("the text renders %d bytes, want 1600", len(text))
			}
			if _, err := pmdoc.Parse(text); err != nil {
				t.Fatalf("the text does not parse: %v", err)
			}
			if got := read(text); !slices.Equal(got, row.want) {
				t.Fatalf("ask blocks %+v, want %+v\n%s", got, row.want, text)
			}
		})
	}
}
