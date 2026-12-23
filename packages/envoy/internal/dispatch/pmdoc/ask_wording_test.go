package pmdoc

import (
	"maps"
	"strings"
	"testing"
)

// TestALayoutKeepsEachAskWordingOnce holds the ask wording records of a layout
// (Layout.WalkAskWordings): every readable ask's wording, from the census the render recorded
// before its records are measured and the same wordings once they are; a digest hit that still
// compares every field; the same record for an ask a splice keeps and a new one for the ask it
// renders; and a record that holds none of the source tree's nodes.
func TestALayoutKeepsEachAskWordingOnce(t *testing.T) {
	t.Parallel()
	doc, err := Parse("# Title\n\n:::ask{#a1 urgency=\"high\" multiple=\"false\" state=\"open\"}\nWhich?\n\n- A: a\n- B: b\n:::\n\nText.\n\n> :::ask{#a2 urgency=\"high\" multiple=\"false\" state=\"open\"}\n> Which?\n>\n> - A: a\n> - B: b\n> :::\n\n" +
		"::::decision{#d1}\nWe chose A.\n\n:::reading{#g1}\nThe agent reads it as A.\n:::\n::::\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, offsets, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	census := map[string]*AskWording{}
	if !layout.WalkAskWordings(func(id string, wording *AskWording) {
		if _, seen := census[id]; seen {
			t.Errorf("the census visits the wording of %s twice", id)
		}
		census[id] = wording
	}) {
		t.Error("a layout holding its render's census says it holds no carry units")
	}
	wordings := func(layout *Layout) map[string]*AskWording {
		found := map[string]*AskWording{}
		if !layout.WalkAskWordings(func(id string, wording *AskWording) { found[id] = wording }) {
			t.Fatal("a measured layout, or a splice of one, says its records are not measured")
		}
		return found
	}
	measureLayout(t, markdown, layout, doc)
	facts := wordings(layout)
	if len(facts) != 2 || facts["a1"] == nil || facts["a2"] == nil {
		t.Fatalf("the layout's wording records are %v, want both readable asks", facts)
	}
	if len(census) != len(facts) || !census["a1"].Equal(facts["a1"]) || !census["a2"].Equal(facts["a2"]) {
		t.Errorf("the census's wordings %v differ from the measured layout's %v", census, facts)
	}
	_, parts := layout.AddedBytesForTest()
	if parts["ask wording digests"] <= 0 {
		t.Fatalf("the layout retains ask wording but accounts for %d bytes", parts["ask wording digests"])
	}
	collision := *facts["a1"]
	collision.Question += " Different."
	if facts["a1"].Equal(&collision) {
		t.Fatal("a digest hit accepted different retained wording")
	}
	next := replaceBlocks(doc, map[int]*Node{2: paragraph("Edited text.")})
	_, _, keptLayout, ok := layout.Splice(markdown, offsets, changedRuns(5, []int{2}), func(index int) (*Node, error) {
		if index != 2 {
			t.Fatalf("an ordinary splice read unchanged block %d", index)
		}
		return next.Children[index], nil
	})
	if !ok {
		t.Fatal("the paragraph splice declined")
	}
	kept := wordings(keptLayout)
	if kept["a1"] != facts["a1"] || kept["a2"] != facts["a2"] {
		t.Fatal("an ordinary splice rebuilt unchanged ask wording")
	}
	changedAsk := *doc.Children[1]
	changedAsk.Attrs.Block = maps.Clone(changedAsk.Attrs.Block)
	changedAsk.Attrs.Block["urgency"] = "low"
	next = replaceBlocks(doc, map[int]*Node{1: &changedAsk})
	_, _, changedLayout, ok := layout.Splice(markdown, offsets, changedRuns(5, []int{1}), func(index int) (*Node, error) {
		return next.Children[index], nil
	})
	if !ok {
		t.Fatal("the ask splice declined")
	}
	changed := wordings(changedLayout)
	if changed["a1"] == nil || changed["a1"].Urgency != "low" || changed["a1"] == facts["a1"] || changed["a1"].Equal(facts["a1"]) || changed["a2"] != facts["a2"] {
		t.Fatalf("the ask splice did not replace only the changed ask's wording: a1 %+v, a2 kept %v", changed["a1"], changed["a2"] == facts["a2"])
	}
	for _, inline := range [][]*Node{
		{{Type: "text", Text: "Which\rregion?"}},
		{{Type: "text", Text: "Which\nregion?"}},
		{{Type: "text", Text: "Which"}, {Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(true)}}}, {Type: "text", Text: "region?"}},
		{{Type: "text", Text: "Which\x00region?"}},
	} {
		question := &Node{Type: "paragraph", Children: inline}
		ask := &Node{Type: "ask", Attrs: doc.Children[1].Attrs, Children: []*Node{question}}
		raw := &Node{Type: "doc", Children: []*Node{ask, paragraph("Neighbour.")}}
		rawMarkdown, _, sourceLayout, err := RenderWithLayout(raw)
		if err != nil {
			t.Fatal(err)
		}
		measureLayout(t, rawMarkdown, sourceLayout, raw)
		original := strings.TrimSpace(LineFeeds(TextContent(question)))
		recorded := wordings(sourceLayout)["a1"]
		if recorded == nil || recorded.Question != original {
			t.Fatalf("the source asks %q but its layout retains %+v", original, recorded)
		}
		inline[0].Text = "Mutated after rendering."
		if recorded.Question != original {
			t.Fatal("the wording record retained mutable source nodes")
		}
	}
}
