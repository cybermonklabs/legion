package pmdoc

import (
	"maps"
	"slices"
	"testing"
)

func TestSchemaCarryRefreshNewWaitingClassification(t *testing.T) {
	t.Parallel()
	original := schemaContextFixture(t)
	var poll BlockTypeSchema
	hidden := false
	for index := range original.Types {
		typ := &original.Types[index]
		switch typ.Name {
		case "ask":
			poll = *typ
			typ.WaitsOnPerson = false
		case readingType:
			typ.Parents = nil
			typ.Attributes = append(typ.Attributes, BlockAttribute{Name: "tone", BlockAttributeSchema: BlockAttributeSchema{Kind: BlockAttributeString, Markdown: &hidden}})
		}
	}
	poll.Name, poll.WaitsOnPerson, poll.Content = "poll", false, BlockContentBlocks
	poll.Attributes = append(slices.Clone(poll.Attributes), BlockAttribute{Name: "topic", BlockAttributeSchema: BlockAttributeSchema{Kind: BlockAttributeString, Markdown: &hidden}})
	original.Types = append(original.Types, poll)
	before := compileContextFixture(t, original)
	for index := range original.Types {
		typ := &original.Types[index]
		switch typ.Name {
		case "ask", "poll":
			typ.WaitsOnPerson, typ.Content = true, BlockContentParagraphsOptionalBulletList
		case readingType:
			typ.Parents = []string{"decision", "ask", "poll"}
		}
		for at := range typ.Attributes {
			attribute := &typ.Attributes[at]
			if attribute.Name == "topic" || typ.Name == readingType && attribute.Name == "tone" {
				attribute.Markdown, attribute.Default = nil, "new\n\"default\""
			}
		}
	}
	after := compileContextFixture(t, original)
	for _, row := range []struct {
		name, markdown string
	}{
		{"quoted", "> :::poll{#poll urgency=\"low\" state=\"open\"}\n> Which?\n>\n> - One\n> - Two\n> :::\n>\n> After.\n"},
		{"root", ":::poll{#poll urgency=\"low\" state=\"open\"}\nWhich?\n\n- One\n- Two\n:::\n\nAfter.\n"},
		{"root with readings", "::::poll{#poll urgency=\"low\" state=\"open\"}\nWhich?\n\n- One\n- Two\n\n:::reading{#first}\nFirst.\n:::\n\n:::reading{#second}\nSecond.\n:::\n::::\n\nAfter.\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tree, err := before.ParseRendering(row.markdown)
			if err != nil {
				t.Fatal(err)
			}
			var source *Node
			Walk(tree, func(node *Node) bool {
				if node.Type == "poll" {
					source = node
					node.Children[0].Children = []*Node{{Type: "text", Text: "Which"}, {Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(true)}}}, {Type: "text", Text: "option?"}}
				}
				if node.ID() == "first" {
					node.Attrs.Block = BlockValues{"tone": "retained\n\"tone\""}
				}
				return true
			})
			text, offsets, layout, err := before.RenderWithLayout(tree)
			if err != nil {
				t.Fatal(err)
			}
			read := func(index int) (*Node, error) { return tree.Children[index], nil }
			var refreshed *Layout
			whole, blocks, parses := RenderActivityForTest(func() {
				refreshed, err = after.RefreshLayoutForSchema(layout, text, read)
			})
			if err != nil || whole != 0 || blocks != 0 || parses != 0 {
				t.Fatalf("schema refresh = %v, work=%d/%d/%d", err, whole, blocks, parses)
			}
			var wording *AskWording
			if !refreshed.WalkAskWordings(func(id string, held *AskWording) {
				if id == "poll" {
					wording = held
				}
			}) || wording == nil || wording.Question != "Which\noption?" {
				t.Fatalf("refreshed source wording = %+v", wording)
			}
			_, readings := after.TypedContent(source)
			if _, earlier := before.TypedContent(source); len(earlier) != 0 || row.name == "root with readings" && len(readings) != 2 {
				t.Fatalf("admitted reading change = %d to %d", len(earlier), len(readings))
			}
			for mask := CarryMask(0); mask < 16; mask++ {
				for subset := range 4 {
					opts := CarryOptions{Mask: mask, ApproverAnswered: map[string]bool{"poll": subset&1 != 0}, Answered: map[string]bool{"poll": subset&2 != 0}}
					neutral, took := after.manifest.neutralCarry(tree, opts)
					want := text
					if took {
						want, err = after.Render(neutral)
						if err != nil {
							t.Fatalf("mask=%d subset=%d whole carry: %v", mask, subset, err)
						}
					}
					var got CarryStream
					var gotErr error
					whole, blocks, parses := RenderActivityForTest(func() {
						got, gotErr = refreshed.CarryStream(text, offsets, opts)
					})
					if gotErr != nil || got.Took != took || got.String() != want || whole != 0 || blocks != 0 || parses != 0 {
						t.Fatalf("mask=%d subset=%d carry = %q, %t, %v, work=%d/%d/%d; want %q, %t", mask, subset, got.String(), got.Took, gotErr, whole, blocks, parses, want, took)
					}
					ids := map[string]struct{}{}
					for _, id := range after.manifest.carryTypedIDs(neutral) {
						ids[id] = struct{}{}
					}
					if !maps.Equal(got.TypedIDs(), ids) {
						t.Fatalf("mask=%d subset=%d typed IDs = %v, want %v", mask, subset, got.TypedIDs(), ids)
					}
				}
			}
			for _, opts := range []CarryOptions{
				{Mask: CarryAttributes},
				{Mask: CarryAnswer, ApproverAnswered: map[string]bool{"poll": true}},
			} {
				stale, err := layout.CarryStream(text, offsets, opts)
				if err != nil || stale.Took || stale.String() != text {
					t.Fatalf("original classification control = %q, %t, %v", stale.String(), stale.Took, err)
				}
			}
		})
	}
}
