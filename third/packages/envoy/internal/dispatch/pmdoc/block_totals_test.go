package pmdoc

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

func TestCarriedTotalsEqualMeasuredBlocks(t *testing.T) {
	t.Parallel()
	tree, err := Parse("Intro.\n\n- [ ] Work\n- [x] Done\n\n| A | B |\n| --- | --- |\n| One | Two |\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, layout, err := RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	read := func(index int) (*Node, error) { return tree.Children[index], nil }
	owned, err := layout.Schema().MeasureOwnedTotals(layout, markdown, read)
	if err != nil {
		t.Fatal(err)
	}
	got, held := owned.DocumentTotals()
	if !held || got.Blocks != 3 || got.Tasks != 2 || got.Checked != 1 || len(owned.partial.blocks) != 0 {
		t.Fatalf("owned totals=%+v held=%t", got, held)
	}
	if err := layout.MeasureBlocks(markdown, read); err != nil {
		t.Fatal(err)
	}
	want, held := layout.DocumentTotals()
	if !held || !reflect.DeepEqual(got, want) {
		t.Fatalf("owned=%+v measured=%+v held=%t", got, want, held)
	}
	copy := owned.ForEdit()
	if err := copy.MeasureBlock(markdown, 0, tree.Children[0]); err != nil {
		t.Fatal(err)
	}
	if len(owned.partial.blocks) != 0 || len(copy.partial.blocks) != 1 {
		t.Fatal("one edit changed another rendering's measured blocks")
	}
	if _, err := owned.Schema().MeasureOwnedTotals(owned, markdown+"wrong", read); !errors.Is(err, ErrSchema) {
		t.Fatalf("wrong rendering=%v", err)
	}
}

func TestTotalsMeasureARenderingWhoseLastBlockWritesNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		doc  *Node
	}{
		{"only an empty paragraph", &Node{Type: "doc", Children: []*Node{paragraph("")}}},
		{"two empty paragraphs", &Node{Type: "doc", Children: []*Node{paragraph(""), paragraph("")}}},
		{"text before an empty paragraph", &Node{Type: "doc", Children: []*Node{paragraph("First."), paragraph("")}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			markdown, _, layout, err := RenderWithLayout(row.doc)
			if err != nil {
				t.Fatal(err)
			}
			if len(row.doc.Children) == 1 && markdown != "" {
				t.Fatalf("the empty document renders as %q, want no byte", markdown)
			}
			read := func(index int) (*Node, error) { return row.doc.Children[index], nil }
			if err := layout.MeasureBlocks(markdown, read); err != nil {
				t.Fatalf("measure every block: %v", err)
			}
			want, held := layout.DocumentTotals()
			if !held {
				t.Fatal("the measured layout holds no totals")
			}
			_, _, source, err := RenderWithLayout(row.doc)
			if err != nil {
				t.Fatal(err)
			}
			owned, err := source.Schema().MeasureOwnedTotals(source, markdown, read)
			if err != nil {
				t.Fatalf("measure the document's totals: %v", err)
			}
			if got, held := owned.DocumentTotals(); !held || !reflect.DeepEqual(got, want) {
				t.Errorf("totals=%+v (held %t), want the measured blocks' %+v", got, held, want)
			}
			edit := owned.ForEdit()
			for index, block := range row.doc.Children {
				if err := edit.MeasureBlock(markdown, index, block); err != nil {
					t.Errorf("measure block %d alone: %v", index, err)
				}
			}
			if _, err := source.Schema().MeasureOwnedTotals(source, markdown+"x", read); !errors.Is(err, ErrSchema) {
				t.Errorf("another text's totals=%v, want a schema refusal", err)
			}
		})
	}
}

func TestCarriedTotalsCopiesKeepTheirOwnMeasurementState(t *testing.T) {
	t.Parallel()
	tree, err := Parse("First.\n\nSecond.\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, measured := measuredReadbackLayout(t, tree)
	totals, held := measured.DocumentTotals()
	if !held {
		t.Fatal("the fixture has no measured totals")
	}
	_, _, source, err := RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	carried := source.WithDocumentTotals(totals)
	first, second := carried.ForEdit(), carried.ForEdit()
	read := func(index int) (*Node, error) { return tree.Children[index], nil }
	if err := first.MeasureBlocks(markdown, read); err != nil {
		t.Fatal(err)
	}
	if !first.BlocksMeasured() || !carried.HoldsDocumentTotals() || !second.HoldsDocumentTotals() || source.BlocksMeasured() {
		t.Fatal("one edit published its whole-block records into another rendering")
	}
	if err := second.MeasureBlock(markdown, 1, tree.Children[1]); err != nil {
		t.Fatal(err)
	}
	if len(second.partial.blocks) != 1 || len(carried.partial.blocks) != 0 {
		t.Fatal("one edit changed another rendering's measured blocks")
	}
	if err := source.MeasureBlocks(markdown, read); err != nil {
		t.Fatal(err)
	}
	if !carried.HoldsDocumentTotals() || !second.HoldsDocumentTotals() {
		t.Fatal("measuring the source replaced an owned partial rendering's measurement state")
	}
	if got, held := second.DocumentTotals(); !held || !reflect.DeepEqual(got, totals) {
		t.Fatalf("isolated totals=%+v; want %+v", got, totals)
	}
}

func TestCarriedTotalsRefuseIncompleteCoverage(t *testing.T) {
	t.Parallel()
	tree, err := Parse("One.\n\nTwo.\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, layout, err := RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	measured, err := layout.WithMeasuredTotals(markdown, func(index int) (*Node, error) { return tree.Children[index], nil })
	if err != nil {
		t.Fatal(err)
	}
	totals, held := measured.DocumentTotals()
	if !held {
		t.Fatal("fixture has no totals")
	}
	bad := totals.clone()
	bad.Blocks++
	if layout.WithDocumentTotals(bad).HoldsDocumentTotals() {
		t.Fatal("another rendering's block count was accepted")
	}
	bad = totals.clone()
	bad.Since = nil
	if layout.WithDocumentTotals(bad).HoldsDocumentTotals() {
		t.Fatal("totals without schema coverage were accepted")
	}
	bad = totals.clone()
	bad.Tasks = -1
	if layout.WithDocumentTotals(bad).HoldsDocumentTotals() {
		t.Fatal("negative stored counts were accepted")
	}
}

func TestDocumentTotalsRetainStoredExceptionsAndIsolateCopies(t *testing.T) {
	t.Parallel()
	tree, err := Parse("First.\n\nSecond.\n")
	if err != nil {
		t.Fatal(err)
	}
	tree.Children[1].SetID("annotated")
	tree.Children[1].Attrs.carried = carriedAttrs{"futureAnnotation": "editor value"}
	markdown, _, layout := measuredReadbackLayout(t, tree)
	totals, held := layout.DocumentTotals()
	if !held || totals.StoredVersion != 1 || len(totals.Stored) != 1 || totals.Stored[0].Block != 1 {
		t.Fatalf("incomplete stored facts: held=%t totals=%+v", held, totals)
	}
	differences := totals.Stored[0].Misreads
	if len(differences) != 1 || differences[0].ID != "annotated" || differences[0].Differs == "" || differences[0].Kind == "" {
		t.Fatalf("stored differences=%+v", differences)
	}
	cloned := totals.clone()
	cloned.Stored[0].Misreads[0].ID = "changed"
	if totals.Stored[0].Misreads[0].ID != "annotated" {
		t.Fatal("cloning totals shared the stored differences")
	}
	raw, err := json.Marshal(totals)
	if err != nil {
		t.Fatal(err)
	}
	var decoded DocumentTotals
	if err := json.Unmarshal(raw, &decoded); err != nil || !reflect.DeepEqual(decoded, totals) || !decoded.valid() {
		t.Fatalf("stored JSON round trip differs: %v %+v", err, decoded)
	}
	unmeasuredMarkdown, _, unmeasured, err := RenderWithLayout(tree)
	if err != nil || unmeasuredMarkdown != markdown {
		t.Fatalf("unmeasured rendering: %v", err)
	}
	heldLayout := unmeasured.WithDocumentTotals(decoded)
	again, ok := heldLayout.DocumentTotals()
	if !ok || !reflect.DeepEqual(again.Stored, totals.Stored) {
		t.Fatal("attaching stored totals lost exception facts")
	}
	again.Stored[0].Misreads[0].Kind = "changed"
	last, _ := heldLayout.DocumentTotals()
	if last.Stored[0].Misreads[0].Kind != totals.Stored[0].Misreads[0].Kind {
		t.Fatal("reading totals exposed the retained exception slice")
	}
}

func TestDocumentTotalsRetainOriginalSpanTableMeasure(t *testing.T) {
	t.Parallel()
	tree := blocksAlone([]*Node{paragraph("First."), spliceSpanTable(), paragraph("Last.")})
	markdown, _, layout := measuredReadbackLayout(t, tree)
	totals, held := layout.DocumentTotals()
	if !held || totals.ReadSpanless != 1 || len(totals.Stored) != 1 {
		t.Fatalf("original colspan totals: held=%t totals=%+v", held, totals)
	}
	want := &StoredBlockMeasure{Spanless: 1, Since: 1}
	if totals.Stored[0].Block != 1 || !reflect.DeepEqual(totals.Stored[0].Measure, want) {
		t.Fatalf("retained colspan measure=%+v; want %+v", totals.Stored[0].Measure, want)
	}
	parsed, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	_, _, parsedLayout := measuredReadbackLayout(t, parsed)
	parsedTotals, held := parsedLayout.DocumentTotals()
	if !held || parsedTotals.ReadSpanless != 0 {
		t.Fatalf("rectangular parsed totals: held=%t totals=%+v", held, parsedTotals)
	}
	_, _, unmeasured, err := RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	owned, err := unmeasured.Schema().MeasureOwnedTotals(unmeasured, markdown, func(index int) (*Node, error) {
		return tree.Children[index], nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ownedTotals, held := owned.DocumentTotals()
	if !held || !reflect.DeepEqual(ownedTotals, totals) {
		t.Fatalf("source-owned totals=%+v; want %+v", ownedTotals, totals)
	}
}

func TestDocumentTotalsOwnExceptionalMeasure(t *testing.T) {
	t.Parallel()
	element := Element{Kind: TypedBlockElement, Name: "future"}
	block := measuredBlock{
		record: blockRecord{spanless: 3, written: 2, tasks: 2, checked: 1},
		since:  2, uncreatable: []Element{element},
		stored: blockStored{found: []misread{{id: "held", differs: "attribute", kind: "paragraph"}}},
	}
	var totals DocumentTotals
	totals.add(block, true, 1)
	want := &StoredBlockMeasure{Spanless: 3, Written: 2, Tasks: 2, Checked: 1, Since: 2, Uncreatable: []Element{element}}
	if !totals.valid() || len(totals.Stored) != 1 || !reflect.DeepEqual(totals.Stored[0].Measure, want) {
		t.Fatalf("retained scalar measure=%+v; want %+v", totals, want)
	}
	block.uncreatable[0].Name = "source changed"
	if !reflect.DeepEqual(totals.Stored[0].Measure, want) {
		t.Fatal("aggregation retained the source's uncreatable slice")
	}
	cloned := totals.clone()
	cloned.Stored[0].Measure.Tasks = 3
	cloned.Stored[0].Measure.Uncreatable[0].Name = "clone changed"
	if !reflect.DeepEqual(totals.Stored[0].Measure, want) {
		t.Fatal("cloning totals shared the scalar measure or its uncreatable slice")
	}
	raw, err := json.Marshal(totals)
	if err != nil {
		t.Fatal(err)
	}
	var decoded DocumentTotals
	if err := json.Unmarshal(raw, &decoded); err != nil || !decoded.valid() || !reflect.DeepEqual(decoded, totals) {
		t.Fatalf("scalar measure JSON round trip: %v %+v", err, decoded)
	}
}

func TestDocumentTotalsRejectIncompleteStoredExceptionFacts(t *testing.T) {
	t.Parallel()
	base := DocumentTotals{Blocks: 2, Written: 2, Reads: 2, Since: []SinceBlocks{{Since: 1, Blocks: 2}}, StoredVersion: 1}
	if !base.valid() {
		t.Fatal("plain complete totals are invalid")
	}
	for _, row := range []struct {
		name   string
		mutate func(*DocumentTotals)
	}{
		{"legacy counts without exception completeness", func(totals *DocumentTotals) { totals.StoredVersion = 0 }},
		{"future exception format", func(totals *DocumentTotals) { totals.StoredVersion = 2 }},
		{"out-of-range block", func(totals *DocumentTotals) {
			totals.Stored = []StoredBlockReading{{Block: 2, Spreads: []string{"a"}, Measure: &StoredBlockMeasure{Since: 1}}}
			totals.Spreading = 1
		}},
		{"repeated block", func(totals *DocumentTotals) {
			totals.Stored = []StoredBlockReading{{Block: 1, Spreads: []string{"a"}, Measure: &StoredBlockMeasure{Since: 1}}, {Block: 1, Spreads: []string{"b"}, Measure: &StoredBlockMeasure{Since: 1}}}
			totals.Spreading = 2
		}},
		{"empty exceptional record", func(totals *DocumentTotals) {
			totals.Stored = []StoredBlockReading{{Block: 1, Measure: &StoredBlockMeasure{Since: 1}}}
		}},
		{"missing spread facts", func(totals *DocumentTotals) { totals.Spreading = 1 }},
		{"unaccounted spread facts", func(totals *DocumentTotals) {
			totals.Stored = []StoredBlockReading{{Block: 1, Spreads: []string{"a"}, Measure: &StoredBlockMeasure{Since: 1}}}
		}},
		{"missing difference kind", func(totals *DocumentTotals) {
			totals.Stored = []StoredBlockReading{{Block: 1, Misreads: []StoredReadingDifference{{ID: "a", Differs: "custom attr"}}, Measure: &StoredBlockMeasure{Since: 1}}}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			totals := base.clone()
			row.mutate(&totals)
			if totals.valid() {
				t.Fatalf("incomplete stored facts were accepted: %+v", totals)
			}
		})
	}
}

func TestDocumentTotalsRejectIncompleteExceptionalMeasure(t *testing.T) {
	t.Parallel()
	base := DocumentTotals{
		Blocks: 1, Written: 1, Reads: 1, Since: []SinceBlocks{{Since: 1, Blocks: 1}}, StoredVersion: 1,
		Stored: []StoredBlockReading{{
			Misreads: []StoredReadingDifference{{ID: "held", Differs: "custom attr", Kind: "paragraph"}},
			Measure:  &StoredBlockMeasure{Since: 1},
		}},
	}
	if !base.valid() {
		t.Fatal("complete exceptional measure is invalid")
	}
	for _, row := range []struct {
		name   string
		mutate func(*StoredBlockMeasure)
	}{
		{"spanless below refusal sentinel", func(measure *StoredBlockMeasure) { measure.Spanless = -2 }},
		{"written below refusal sentinel", func(measure *StoredBlockMeasure) { measure.Written = -2 }},
		{"negative tasks", func(measure *StoredBlockMeasure) { measure.Tasks = -1 }},
		{"negative checked", func(measure *StoredBlockMeasure) { measure.Checked = -1 }},
		{"checked exceeds tasks", func(measure *StoredBlockMeasure) { measure.Checked = 1 }},
		{"missing schema version", func(measure *StoredBlockMeasure) { measure.Since = 0 }},
		{"negative schema version", func(measure *StoredBlockMeasure) { measure.Since = -1 }},
	} {
		t.Run(row.name, func(t *testing.T) {
			totals := base.clone()
			row.mutate(totals.Stored[0].Measure)
			if totals.valid() {
				t.Fatalf("incomplete exceptional measure was accepted: %+v", totals.Stored[0].Measure)
			}
		})
	}
	missing := base.clone()
	missing.Stored[0].Measure = nil
	if missing.valid() {
		t.Fatal("an exceptional reading without its original measure was accepted")
	}
	refused := base.clone()
	refused.Stored[0].Measure.Spanless = -1
	refused.Stored[0].Measure.Written = -1
	refused.Unrenderable = 1
	if !refused.valid() {
		t.Fatal("an exceptional reading's render-refusal sentinels were rejected")
	}
}

func TestCarriedTotalsKeepTheUnreadDocumentsSchemaVersion(t *testing.T) {
	t.Parallel()
	tree, err := Parse("Lead.\n\n:::plan_task{#held steps=\"tester\"}\nWork.\n:::\n\n[![x](i.png)](https://u.com)\n\nTail.\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, layout := measuredReadbackLayout(t, tree)
	want := DocumentSince(tree)
	if live := LiveDocumentSince(tree); live <= want {
		t.Fatalf("the linked image asks its reader for version %d, want more than the %d the text declares", live, want)
	}
	carried, err := layout.Schema().MeasureOwnedTotals(layout, markdown, func(index int) (*Node, error) {
		return tree.Children[index], nil
	})
	if err != nil {
		t.Fatal(err)
	}
	totals, held := carried.DocumentTotals()
	if !held {
		t.Fatal("the fixture has no complete totals")
	}
	_, _, source, err := RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	sparse := sparseValidationDocument(t, tree, 0)
	for name, measured := range map[string]*Layout{"records": layout, "totals": source.WithDocumentTotals(totals)} {
		got, err := measured.Since(sparse)
		if err != nil || got != want {
			t.Fatalf("%s: schema version=%d error=%v, want %d", name, got, err, want)
		}
	}
	if _, err := source.Since(sparse); !errors.Is(err, ErrStandIn) {
		t.Fatalf("unmeasured schema version error=%v, want unread-block refusal", err)
	}
	if _, read := sparse.Block(1); read {
		t.Fatal("schema-version lookup decoded the untouched task")
	}
}
