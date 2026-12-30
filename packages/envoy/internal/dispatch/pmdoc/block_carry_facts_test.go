//go:build testhooks

package pmdoc

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestLayoutSourceFactsKeepOriginalAttributesReadingsAndWording(t *testing.T) {
	t.Parallel()
	doc := carryParsed(t, "Lead.\n\n::::decision{#d1 uncertainty=\"low\" replaced=\"true\"}\nChosen.\n\n:::reading{#r1}\nEvidence.\n:::\n::::\n\n::::ask{#q1 urgency=\"low\" multiple=\"false\"}\nWhich?\n\n- First: details\n- Second\n\n:::reading{#r2}\nAnswer.\n:::\n::::\n\nTail.\n")
	decision, ask := doc.Children[1], doc.Children[2]
	decision.Attrs.Block["uncertainty_reason"] = "source\x00reason"
	decision.Attrs.carried = carriedAttrs{"future": map[string]any{"held": "original"}}
	ask.Children[0].Children = []*Node{{Type: "text", Text: "First"}, {Type: "hardbreak"}, {Type: "text", Text: "second\rline"}}
	_, _, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	facts, ok := layout.TypedFactsTree()
	if !ok || facts == nil || len(facts.Children) != 2 {
		t.Fatalf("source facts = %#v, %t; want decision and ask", facts, ok)
	}
	if !reflect.DeepEqual(facts.Children[0].Attrs, decision.Attrs) || !reflect.DeepEqual(facts.Children[1].Attrs, ask.Attrs) {
		t.Fatalf("source attributes changed: decision %#v, ask %#v", facts.Children[0].Attrs, facts.Children[1].Attrs)
	}
	if got := TextContent(facts.Children[1].Children[0]); got != "First\nsecond\rline" {
		t.Fatalf("source question = %q, want original hard break and carriage return", got)
	}
	for index, id := range []string{"r1", "r2"} {
		_, readings := TypedContent(facts.Children[index])
		if len(readings) != 1 || readings[0].Type != "reading" || readings[0].ID() != id {
			t.Fatalf("holder %d readings = %#v, want %s", index, readings, id)
		}
	}
	content, _ := TypedContent(facts.Children[1])
	if len(content) != 2 || TextContent(content[1].Children[0].Children[0]) != "First: details" || TextContent(content[1].Children[1].Children[0]) != "Second" {
		t.Fatalf("source options changed: %#v", content)
	}
}

func TestLayoutSourceFactsBorrowGenericAttributeValuesWithoutKeepingBody(t *testing.T) {
	t.Parallel()
	doc := carryParsed(t, "Lead.\n\n:::decision{#d1}\nBody.\n:::\n\nTail.\n")
	decision := doc.Children[1]
	future := map[string]any{"image": map[string]any{"src": "https://example.com/image.png", "width": float64(320)}, "opaque": []string{"untouched"}}
	decision.Attrs.carried = carriedAttrs{"future": future}
	image := &Node{Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("https://example.com/picture.png"), Alt: Some("caption"), Title: Some("title")}, carried: carriedAttrs{"width": float64(320)}}}
	decision.Children[0].Children = append(decision.Children[0].Children, image)
	before, err := json.Marshal(doc.toJSON())
	if err != nil {
		t.Fatal(err)
	}
	_, _, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	facts, ok := layout.TypedFactsTree()
	if !ok || len(facts.Children) != 1 || len(facts.Children[0].Children) != 0 {
		t.Fatalf("decision source retained its decoded body: %#v, %t", facts, ok)
	}
	held := facts.Children[0].Attrs.carried["future"].(map[string]any)
	if !reflect.DeepEqual(held, future) || &held["opaque"].([]string)[0] != &future["opaque"].([]string)[0] {
		t.Fatal("generic source attribute value was cloned or reinterpreted")
	}
	after, err := json.Marshal(doc.toJSON())
	if err != nil || string(after) != string(before) {
		t.Fatalf("recording source facts changed incoming image or generic attributes: %s, %v; before %s", after, err, before)
	}
}

func TestLayoutPointersMatchWholeSourceAcrossCorpus(t *testing.T) {
	t.Parallel()
	count := 0
	for _, fixture := range corpusMarkdown(t) {
		t.Run(fixture.name, func(t *testing.T) {
			doc := carryParsed(t, fixture.markdown)
			EnsureBlockIDs(doc)
			_, _, layout, err := RenderWithLayout(doc)
			if err != nil {
				t.Fatal(err)
			}
			got, ok := layout.BlockPointers()
			want := BlockPointers(doc)
			if !ok || !reflect.DeepEqual(got, want) {
				t.Fatalf("source pointers = %#v, %t; whole %#v", got, ok, want)
			}
			facts, ok := layout.TypedFactsTree()
			if !ok || facts == nil {
				t.Fatal("complete rendered corpus has no source facts")
			}
			wantFacts := sourceFactsOracle(doc)
			if !reflect.DeepEqual(facts, wantFacts) {
				t.Fatalf("source facts differ: got %#v, whole %#v", facts, wantFacts)
			}
			count++
		})
	}
	t.Logf("corpus_shapes=%d", count)
}

func sourceFactsOracle(doc *Node) *Node {
	facts := &Node{Type: "doc"}
	Walk(doc, func(node *Node) bool {
		if node.Type != "decision" && !TypeWaitsOnPerson(node.Type) {
			return true
		}
		own := &Node{Type: node.Type, Attrs: node.Attrs}
		if TypeWaitsOnPerson(node.Type) {
			content, _ := TypedContent(node)
			for _, child := range content {
				part := &Node{Type: child.Type}
				if child.Type == "paragraph" {
					part.Children = []*Node{{Type: "text", Text: TextContent(child)}}
				} else if child.Type == "bullet_list" {
					for _, item := range child.Children {
						option := &Node{Type: item.Type}
						if len(item.Children) > 0 {
							option.Children = []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: TextContent(item.Children[0])}}}}
						}
						part.Children = append(part.Children, option)
					}
				}
				own.Children = append(own.Children, part)
			}
		}
		_, readings := TypedContent(node)
		for _, reading := range readings {
			if reading.Type == "reading" {
				own.Children = append(own.Children, &Node{Type: "reading", Attrs: Attrs{BlockID: Some(reading.ID())}})
			}
		}
		facts.Children = append(facts.Children, own)
		return true
	})
	return facts
}

func TestLayoutSourceFactsShareUntouchedPointerValuesAcrossSplice(t *testing.T) {
	t.Parallel()
	const target = "dispatch://CORE-1/spec#b-goal"
	doc := carryParsed(t, "Lead.\n\n:::decision{#d1 shaped=\""+target+"\"}\nChosen.\n:::\n\n:::plan_task{#task serves=\""+target+"\"}\nWork.\n:::\n\nTail.\n")
	original := doc.Children[1].Attrs.Block["shaped"].([]string)
	markdown, offsets, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	before, ok := layout.TypedFactsTree()
	if !ok || &before.Children[0].Attrs.Block["shaped"].([]string)[0] != &original[0] {
		t.Fatal("render did not borrow original block[] backing storage")
	}
	attrs, attrsOK := layout.TypedAttributesTree()
	if !attrsOK || len(attrs.Children) != 2 || &attrs.Children[1].Attrs.Block["serves"].([]string)[0] != &doc.Children[2].Attrs.Block["serves"].([]string)[0] {
		t.Fatal("complete source attributes cloned untouched plan_task block[] values")
	}
	reads := 0
	nextText, _, next, ok := layout.Splice(markdown, offsets, changedRuns(len(doc.Children), []int{0}), func(index int) (*Node, error) {
		reads++
		if index != 0 {
			t.Fatalf("splice read untouched block %d", index)
		}
		return paragraph("Changed lead."), nil
	})
	if !ok || reads != 1 || !strings.HasPrefix(nextText, "Changed lead.") {
		t.Fatalf("splice = %t, reads %d, markdown %q", ok, reads, nextText)
	}
	var after *Node
	var got []BlockPointer
	factsOK, pointersOK := false, false
	wholeRenders, blockRenders, parses := RenderActivityForTest(func() {
		after, factsOK = next.TypedFactsTree()
		got, pointersOK = next.BlockPointers()
	})
	if !factsOK || &after.Children[0].Attrs.Block["shaped"].([]string)[0] != &original[0] {
		t.Fatal("splice cloned or reparsed untouched block[] backing storage")
	}
	if wholeRenders != 0 || blockRenders != 0 || parses != 0 {
		t.Fatalf("reading source facts rendered %d whole / %d blocks and parsed %d times", wholeRenders, blockRenders, parses)
	}
	if censusUnit(*layout.census, 1) != censusUnit(*next.census, 1) || censusUnit(*layout.census, 2) != censusUnit(*next.census, 2) {
		t.Fatal("splice replaced untouched carry units")
	}
	want := BlockPointers(doc)
	if !pointersOK || !reflect.DeepEqual(got, want) || len(got) != 2 {
		t.Fatalf("untouched pointers = %#v, %t; want %#v", got, pointersOK, want)
	}
}

func TestLayoutPointersKeepFirstTypedHolderEvenWithoutPointers(t *testing.T) {
	t.Parallel()
	const target = "dispatch://CORE-1/spec#b-goal"
	doc := carryParsed(t, "Lead.\n\n:::requirement{#same}\nFirst holder.\n:::\n\n:::plan_task{#same serves=\""+target+"\"}\nSuppressed.\n:::\n\n:::plan_task{#other serves=\""+target+"\"}\nKept.\n:::\n")
	doc.Children[2].Attrs.BlockID = Some("same")
	_, _, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := layout.BlockPointers()
	if !ok || !reflect.DeepEqual(got, BlockPointers(doc)) || len(got) != 1 || got[0].Block != "other" {
		t.Fatalf("first-holder pointers = %#v, %t; want other alone", got, ok)
	}
	doc.Children = append([]*Node{{Type: "paragraph", Attrs: Attrs{BlockID: Some("other")}, Children: []*Node{{Type: "text", Text: "Untyped holder."}}}}, doc.Children...)
	_, _, layout, err = RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	got, ok = layout.BlockPointers()
	if !ok || len(got) != 1 || got[0].Block != "other" {
		t.Fatalf("untyped holder changed source pointer enumeration: %#v, %t", got, ok)
	}
}

func TestLayoutSourceAttributesAndWritePointersKeepWholeRefusals(t *testing.T) {
	t.Parallel()
	const target = "dispatch://CORE-2/spec#b-goal"
	doc := carryParsed(t, "Lead.\n\n:::plan_task{#task serves=\""+target+"\"}\nWork.\n:::\n\n:::decision{#d1 from_ask=\"dispatch://CORE-2/ask/11111111-1111-4111-8111-111111111111\"}\nChoice.\n:::\n")
	_, _, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	attributes, ok := layout.TypedAttributesTree()
	if !ok || len(attributes.Children) != 2 || attributes.Children[0].Type != "plan_task" || attributes.Children[1].Type != "decision" {
		t.Fatalf("complete source attribute holders = %#v, %t", attributes, ok)
	}
	reads := 0
	issue := func() (string, error) { reads++; return "CORE-1", nil }
	want := CheckIssueTies(doc, nil, issue)
	got := CheckIssueTies(attributes, nil, issue)
	if !errors.Is(want, ErrBlockPointer) || !errors.Is(got, ErrBlockPointer) || got.Error() != want.Error() || reads != 2 {
		t.Fatalf("source issue refusal %v, whole %v, reads %d", got, want, reads)
	}
	pointers, ok := layout.BlockPointersForWrite()
	if !ok || !reflect.DeepEqual(pointers, blockPointers(doc, true)) {
		t.Fatalf("write pointers = %#v, %t; whole %#v", pointers, ok, blockPointers(doc, true))
	}
	resolve := func(found []BlockPointer) (BlockWriting, map[string]BlockTarget, error) {
		if len(found) != 1 || found[0].Block != "task" {
			t.Fatalf("introduced pointers = %#v, want task alone", found)
		}
		return BlockWriting{Document: "CORE-1/spec", Issue: "CORE-1"}, map[string]BlockTarget{
			"CORE-2/spec#goal": {Types: []string{"plan_task"}, Document: "CORE-2/spec", Issue: "CORE-2"},
		}, nil
	}
	want = CheckBlockPointers(doc, nil, resolve)
	got = CheckBlockPointerValues(pointers, nil, resolve)
	if !errors.Is(want, ErrBlockPointer) || !errors.Is(got, ErrBlockPointer) || got.Error() != want.Error() {
		t.Fatalf("source pointer refusal %v, whole %v", got, want)
	}
	if err := CheckBlockPointerValues(pointers, pointers, func([]BlockPointer) (BlockWriting, map[string]BlockTarget, error) {
		t.Fatal("unchanged pointers made a target read")
		return BlockWriting{}, nil, nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestLayoutWritePointersIncludeQualifiedIssueNeeds(t *testing.T) {
	t.Parallel()
	doc := carryParsed(t, "Lead.\n\n:::plan_task{#task role=\"reviewer\" needs=\"dispatch://CORE-2\"}\nWork.\n:::\n")
	_, _, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	ordinary, ok := layout.BlockPointers()
	write, writeOK := layout.BlockPointersForWrite()
	if !ok || !writeOK || len(ordinary) != 0 || len(write) != 1 || write[0].Target.Kind != "issue" || write[0].Target.ID != "CORE-2" || !write[0].outsideTree {
		t.Fatalf("qualified need: ordinary %#v, %t; write %#v, %t", ordinary, ok, write, writeOK)
	}
	if !reflect.DeepEqual(write, blockPointers(doc, true)) {
		t.Fatalf("qualified need differs from whole source: %#v", write)
	}
}

//nolint:paralleltest // It installs a process-wide block schema.
func TestLayoutSourceFactsDeclineUnavailableAndChangedSchema(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)
	doc := carryParsed(t, "Lead.\n\n:::decision{#d1}\nChosen.\n:::\n")
	_, _, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	missing := *layout
	missing.census = nil
	for _, candidate := range []*Layout{nil, &missing} {
		if facts, ok := candidate.TypedFactsTree(); ok || facts != nil {
			t.Fatal("unavailable source facts were accepted")
		}
		if pointers, ok := candidate.BlockPointers(); ok || pointers != nil {
			t.Fatal("unavailable pointers were accepted")
		}
		if attrs, ok := candidate.TypedAttributesTree(); ok || attrs != nil {
			t.Fatal("unavailable typed attributes were accepted")
		}
		if pointers, ok := candidate.BlockPointersForWrite(); ok || pointers != nil {
			t.Fatal("unavailable write pointers were accepted")
		}
	}
	var schema BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &schema); err != nil {
		t.Fatal(err)
	}
	changeManifestAttribute(t, &schema, "callout", "kind", func(attribute *BlockAttributeSchema) { attribute.CreatableSince = schema.Version + 1 })
	if err := Install(schema); err != nil {
		t.Fatal(err)
	}
	if facts, ok := layout.TypedFactsTree(); ok || facts != nil {
		t.Fatal("facts from another schema were accepted")
	}
	if pointers, ok := layout.BlockPointers(); ok || pointers != nil {
		t.Fatal("pointers from another schema were accepted")
	}
	if attrs, ok := layout.TypedAttributesTree(); ok || attrs != nil {
		t.Fatal("typed attributes from another schema were accepted")
	}
	if pointers, ok := layout.BlockPointersForWrite(); ok || pointers != nil {
		t.Fatal("write pointers from another schema were accepted")
	}
	previous.install()
	broken := *layout
	units := slices.Clone(*layout.census)
	unit := *units[0].unit
	unit.source = nil
	units[0].unit = &unit
	broken.census = &units
	if facts, ok := broken.TypedFactsTree(); ok || facts != nil {
		t.Fatal("incomplete source facts were accepted as empty")
	}
	if pointers, ok := broken.BlockPointers(); ok || pointers != nil {
		t.Fatal("incomplete source pointers were accepted as empty")
	}
}
