package pmdoc

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/yuin/goldmark/ast"
)

func schemaContextFixture(t *testing.T) BlockSchema {
	t.Helper()
	var schema BlockSchema
	if err := json.Unmarshal(blockSchemaJSON, &schema); err != nil {
		t.Fatal(err)
	}
	return schema
}

func compileContextFixture(t *testing.T, schema BlockSchema) SchemaContext {
	t.Helper()
	context, err := CompileSchemaContext(schema)
	if err != nil {
		t.Fatal(err)
	}
	return context
}

//nolint:paralleltest // It publishes the process-wide manifest.
func TestSchemaContextCandidateReadsWithoutPublication(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)
	wide := schemaContextFixture(t)
	if err := Install(wide); err != nil {
		t.Fatal(err)
	}
	old := CurrentSchemaContext()
	served := SchemaJSON()
	narrow := schemaContextFixture(t)
	for index := range narrow.Types {
		if narrow.Types[index].Name == "callout" {
			narrow.Types[index].Content = BlockContentParagraphs
		}
	}
	candidate := compileContextFixture(t, narrow)
	markdown := ":::callout{}\n- nested\n:::\n\n:::plan_task{#task}\nWork.\n:::\n\nUnrelated.\n"
	if _, err := old.VersionSource(markdown); err != nil {
		t.Fatal(err)
	}
	if _, err := candidate.VersionSource(markdown); !errors.Is(err, ErrSchema) {
		t.Fatalf("candidate refusal = %v", err)
	}
	if !CurrentSchemaContext().EqualEffective(old) || !bytes.Equal(served, SchemaJSON()) {
		t.Fatal("candidate compilation or parsing published the schema")
	}
	if err := Install(narrow); err != nil {
		t.Fatal(err)
	}
	if _, err := VersionSource(markdown); !errors.Is(err, ErrSchema) {
		t.Fatalf("current refusal = %v", err)
	}
	blocks, err := old.VersionSource(markdown)
	if err != nil {
		t.Fatalf("captured old context changed: %v", err)
	}
	found := false
	for _, block := range blocks {
		found = found || block.Type == "plan_task" && block.SavedID == "task"
	}
	if !found {
		t.Fatal("old context lost the saved task")
	}
}

func TestSchemaContextPinsRecognitionDefaultsAndParents(t *testing.T) {
	t.Parallel()
	schema := schemaContextFixture(t)
	schema.Types = append(schema.Types, BlockTypeSchema{
		Name: "context_box", Content: BlockContentBlocks, Render: "host",
		Attributes: BlockAttributes{
			{Name: "title", BlockAttributeSchema: BlockAttributeSchema{Kind: BlockAttributeString, Default: "pinned"}},
			{Name: "later", BlockAttributeSchema: BlockAttributeSchema{Kind: BlockAttributeString, Default: "not-created", CreatableSince: schema.Version + 1}},
		},
	}, BlockTypeSchema{Name: "context_tail", Content: BlockContentParagraphs, Render: "host", Parents: []string{"context_box"}})
	candidate := compileContextFixture(t, schema)
	markdown := "::::context_box\nText.\n\n:::context_tail\nTail.\n:::\n::::\n"
	blocks, err := candidate.VersionSource(markdown)
	if err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 4 || blocks[0].Type != "context_box" || blocks[2].Type != "context_tail" {
		t.Fatalf("candidate blocks = %#v", blocks)
	}
	doc, err := candidate.manifest.parseMarkdown(storedVersionReader, markdown, fromStart, dropLeadingMark, true, "", readBackBudget(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := doc.Children[0].Attrs.Block["title"]; got != "pinned" {
		t.Fatalf("default title = %v", got)
	}
	if _, created := doc.Children[0].Attrs.Block["later"]; created {
		t.Fatal("candidate created a staged default")
	}
	if _, err := candidate.VersionSource(":::context_tail\nTail.\n:::\n"); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "stands only") {
		t.Fatalf("misplaced candidate tail = %v", err)
	}
	if _, err := candidate.VersionSource(":::context_box{title=\"x\"}\nText.\n:::\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := candidate.VersionSource(":::context_box{unknown=\"x\"}\nText.\n:::\n"); !errors.Is(err, ErrUnknownElement) {
		t.Fatalf("unknown attribute = %v", err)
	}
	for _, source := range []string{"a\r::x", ":::context_box{title=\"x\"}\rText.\r:::\r"} {
		doc, err := candidate.manifest.parseMarkdown(storedVersionReader, source, fromStart, dropLeadingMark, true, "", readBackBudget(), nil)
		if err != nil || doc == nil {
			t.Fatalf("candidate lone-CR read of %q = %v", source, err)
		}
	}
}

//nolint:paralleltest // It publishes the process-wide manifest.
func TestSchemaContextKeepsOneManifestThroughSourceCallback(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)
	schema := schemaContextFixture(t)
	schema.Types = append(schema.Types, BlockTypeSchema{
		Name: "context_only", Content: BlockContentParagraphs, Render: "host",
		Attributes: BlockAttributes{{Name: "number", BlockAttributeSchema: BlockAttributeSchema{Kind: BlockAttributeMinutes}}},
	})
	candidate := compileContextFixture(t, schema)
	markdown := ":::context_only{#saved number=\"7\"}\nText.\n:::\n"
	var blocks []SourceBlock
	_, err := candidate.manifest.parseMarkdown(storedVersionReader, markdown, fromStart, dropLeadingMark, true, "", readBackBudget(), func(doc *Node, root ast.Node, _ []byte, rest int, offsets markdownOffsets) {
		previous.install()
		blocks = candidate.manifest.sourceBlocks(doc, typedSpans(root), storedOffsets(markdown, markdown, rest, offsets))
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 2 || blocks[0].Typed == nil || len(blocks[0].Typed.Attributes) != 1 || blocks[0].Typed.Attributes[0].Minutes != "7" {
		t.Fatalf("source callback mixed its manifest: %#v", blocks)
	}
}

func TestSchemaContextEffectiveEqualityNormalizesSpelling(t *testing.T) {
	t.Parallel()
	omitted := schemaContextFixture(t)
	explicit := schemaContextFixture(t)
	normalizeVersions(&explicit)
	for typeIndex := range explicit.Types {
		for attrIndex := range explicit.Types[typeIndex].Attributes {
			attr := &explicit.Types[typeIndex].Attributes[attrIndex]
			if attr.Markdown == nil {
				value := true
				attr.Markdown = &value
			}
		}
	}
	a, b := compileContextFixture(t, omitted), compileContextFixture(t, explicit)
	if !a.EqualEffective(b) || a.Identity() != b.Identity() {
		t.Fatal("equivalent version and Markdown defaults changed effective identity")
	}
	if bytes.Equal(a.manifest.json, b.manifest.json) {
		t.Fatal("served schema representations unexpectedly normalized")
	}
	for index := range explicit.Types {
		if explicit.Types[index].Name == "callout" {
			explicit.Types[index].Content = BlockContentParagraphs
		}
	}
	if changed := compileContextFixture(t, explicit); a.EqualEffective(changed) || a.Identity() == changed.Identity() {
		t.Fatal("different content rules share effective identity")
	}
}

func TestSchemaContextEffectiveEqualityNormalizesListDefaults(t *testing.T) {
	t.Parallel()
	stringsSchema := schemaContextFixture(t)
	anySchema := schemaContextFixture(t)
	for _, schema := range []*BlockSchema{&stringsSchema, &anySchema} {
		schema.Types = append(schema.Types, BlockTypeSchema{
			Name: "context_list", Content: BlockContentParagraphs, Render: "host",
			Attributes: BlockAttributes{{Name: "values", BlockAttributeSchema: BlockAttributeSchema{Kind: BlockAttributeStringList}}},
		})
	}
	stringsSchema.Types[len(stringsSchema.Types)-1].Attributes[0].Default = []string{"one", "two"}
	anySchema.Types[len(anySchema.Types)-1].Attributes[0].Default = []any{"one", "two"}
	a, b := compileContextFixture(t, stringsSchema), compileContextFixture(t, anySchema)
	if !a.EqualEffective(b) || a.Identity() != b.Identity() {
		t.Fatal("equivalent list defaults changed effective identity")
	}
	b.manifest.taskContext = a.Identity()
	b.manifest.effective = append(slices.Clone(b.manifest.effective), ' ')
	if a.EqualEffective(b) {
		t.Fatal("effective equality trusted the digest instead of exact bytes")
	}
}

func TestSchemaContextEffectiveEqualityUsesBuildProjection(t *testing.T) {
	t.Parallel()
	base := schemaContextFixture(t)
	future := schemaContextFixture(t)
	base.Version++
	future.Version++
	future.Types = append(future.Types, BlockTypeSchema{
		Name: "future_context", Content: BlockContentBlocks, Render: "host",
		Since: future.Version, CreatableSince: future.Version,
	})
	if !compileContextFixture(t, base).EqualEffective(compileContextFixture(t, future)) {
		t.Fatal("build-version projection retained an unread future type")
	}
}

func TestSchemaContextZeroValueRefusesWithoutFallback(t *testing.T) {
	t.Parallel()
	var zero SchemaContext
	if zero.Identity() != (StoredTaskContext{}) {
		t.Fatal("zero context reported an identity")
	}
	if zero.EqualEffective(CurrentSchemaContext()) || zero.EqualEffective(zero) {
		t.Fatal("zero context matched a manifest")
	}
	if _, err := zero.VersionSource("Body.\n"); !errors.Is(err, ErrSchema) {
		t.Fatalf("zero VersionSource = %v", err)
	}
	if _, err := zero.StoredVersionHasTypedBlock("Body.\n", "plan_task"); !errors.Is(err, ErrSchema) {
		t.Fatalf("zero StoredVersionHasTypedBlock = %v", err)
	}
	if _, err := zero.StoredTaskIDsFromText("Body.\n").IDs(); !errors.Is(err, ErrSchema) {
		t.Fatalf("zero StoredTaskIDsFromText = %v", err)
	}
	if _, err := zero.RefreshStoredTaskIDs(&Layout{}, ""); !errors.Is(err, ErrSchema) {
		t.Fatalf("zero RefreshStoredTaskIDs = %v", err)
	}
	if _, err := zero.RefreshLayoutForSchema(&Layout{}, "", nil); !errors.Is(err, ErrSchema) {
		t.Fatalf("zero RefreshLayoutForSchema = %v", err)
	}
	if _, err := CurrentSchemaContext().StoredTaskIDsFromText("Body.\n").IDsForContext(zero); !errors.Is(err, ErrSchema) {
		t.Fatalf("zero IDsForContext = %v", err)
	}
}

//nolint:paralleltest // It publishes the process-wide manifest.
func TestSchemaContextRefreshRecomputesBlockAdmission(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)
	wide := schemaContextFixture(t)
	if err := Install(wide); err != nil {
		t.Fatal(err)
	}
	old := CurrentSchemaContext()
	doc, err := Parse(":::callout{}\n- nested\n:::\n\n:::plan_task{#task}\nWork.\n:::\n\nUnrelated.\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := layout.MeasureBlocks(markdown, func(index int) (*Node, error) { return doc.Children[index], nil }); err != nil {
		t.Fatal(err)
	}
	narrow := schemaContextFixture(t)
	for index := range narrow.Types {
		if narrow.Types[index].Name == "callout" {
			narrow.Types[index].Content = BlockContentParagraphs
		}
	}
	candidate := compileContextFixture(t, narrow)
	refreshed, err := candidate.RefreshStoredTaskIDs(layout, markdown)
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.recorded().blocks[0].flags&blockReadsBack != 0 || layout.recorded().blocks[0].flags&blockReadsBack == 0 {
		t.Fatal("candidate admission reused or mutated old block evidence")
	}
	if refreshed.StoredTaskIDs().Context() != candidate.Identity() {
		t.Fatal("refreshed inventory has another context")
	}
	if _, err := candidate.StoredTaskIDsFromText(markdown).IDsForContext(candidate); !errors.Is(err, ErrSchema) {
		t.Fatalf("candidate task refusal = %v", err)
	}
	loosened, err := old.RefreshStoredTaskIDs(refreshed, markdown)
	if err != nil {
		t.Fatal(err)
	}
	if loosened.recorded().blocks[0].flags&blockReadsBack == 0 {
		t.Fatal("loosening retained the old block refusal")
	}
	ids, err := loosened.StoredTaskIDs().IDsForContext(old)
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Collect(ids); !slices.Equal(got, []string{"task"}) {
		t.Fatalf("loosened tasks = %v", got)
	}
	if _, err := candidate.RefreshStoredTaskIDs(layout, markdown+"x"); !errors.Is(err, ErrSchema) {
		t.Fatalf("wrong rendering length = %v", err)
	}
}

//nolint:paralleltest // It publishes the process-wide manifest.
func TestSchemaContextRefreshLayoutUsesOriginalWrittenBlocks(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)
	if err := Install(schemaContextFixture(t)); err != nil {
		t.Fatal(err)
	}
	doc, err := Parse(":::callout{#box title=\"old\"}\nText.\n:::\n\n:::plan_task{#task}\nWork.\n:::\n\nUnrelated.\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	read := func(index int) (*Node, error) { return doc.Children[index], nil }
	if err := layout.MeasureBlocks(markdown, read); err != nil {
		t.Fatal(err)
	}
	schema := schemaContextFixture(t)
	for index := range schema.Types {
		if schema.Types[index].Name != "callout" {
			continue
		}
		for attr := range schema.Types[index].Attributes {
			attribute := &schema.Types[index].Attributes[attr]
			if attribute.Name == "title" {
				visible := false
				attribute.Markdown, attribute.Default = &visible, "new"
			}
		}
	}
	candidate := compileContextFixture(t, schema)
	refreshed, err := candidate.RefreshLayoutForSchema(layout, markdown, read)
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.recorded().blocks[0].flags&blockReadsAsWritten != 0 {
		t.Fatal("candidate read overwrote the original written title")
	}
	found := false
	for _, block := range refreshed.recorded().stored {
		for _, entry := range block.found {
			found = found || entry.id == "box" && entry.kind == "callout title"
		}
	}
	if !found {
		t.Fatal("candidate did not retain the original block's attribute difference")
	}
	if layout.recorded().blocks[0].flags&blockReadsAsWritten == 0 {
		t.Fatal("refresh mutated the old stored comparison")
	}
	if _, err := candidate.RefreshLayoutForSchema(layout, markdown, nil); !errors.Is(err, ErrSchema) {
		t.Fatalf("missing original block reader = %v", err)
	}
	refusal := errors.New("original reader failed")
	if _, err := candidate.RefreshLayoutForSchema(layout, markdown, func(int) (*Node, error) { return nil, refusal }); !errors.Is(err, refusal) {
		t.Fatalf("reader refusal = %v", err)
	}
}

//nolint:paralleltest // It publishes the process-wide manifest.
func TestSchemaContextRefreshPartialPreservesRendererTotals(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)
	if err := Install(schemaContextFixture(t)); err != nil {
		t.Fatal(err)
	}
	doc, err := Parse(":::callout{#box}\n- nested\n:::\n\n:::plan_task{#task}\nWork.\n:::\n\n| A | B |\n| - | - |\n| one |\n\nUnrelated.\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	read := func(index int) (*Node, error) { return doc.Children[index], nil }
	if err := layout.MeasureBlocks(markdown, read); err != nil {
		t.Fatal(err)
	}
	before, ok := layout.DocumentTotals()
	if !ok {
		t.Fatal("missing original totals")
	}
	unmeasured := *layout
	unmeasured.records = &layoutRecords{}
	partial := unmeasured.WithDocumentTotals(before)
	if err := partial.MeasureBlock(markdown, 0, doc.Children[0]); err != nil {
		t.Fatal(err)
	}
	schema := schemaContextFixture(t)
	for index := range schema.Types {
		switch schema.Types[index].Name {
		case "callout":
			schema.Types[index].Content = BlockContentParagraphs
		case "plan_task":
			schema.Types[index].CreatableSince = schema.Version + 1
		}
	}
	candidate := compileContextFixture(t, schema)
	whole, err := candidate.RefreshLayoutForSchema(layout, markdown, read)
	if err != nil {
		t.Fatal(err)
	}
	refreshed, err := candidate.RefreshLayoutForSchema(partial, markdown, read)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := refreshed.DocumentTotals()
	want, _ := whole.DocumentTotals()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("partial totals = %#v; full candidate witness = %#v", got, want)
	}
	if got.NotReadingBack != 1 || got.Uncreatable == 0 {
		t.Fatalf("candidate lost refusal or staged-element evidence: %#v", got)
	}
	if got.ReadSpanless != before.ReadSpanless || got.ReadWritten != before.ReadWritten {
		t.Fatal("candidate changed renderer-only aggregate padding")
	}
	if len(refreshed.partial.blocks) != 1 || len(partial.partial.blocks) != 1 {
		t.Fatal("candidate retained transient untouched block records")
	}
	runs := []BlockRun{{Edit: BlockChanged, Blocks: 1}, {Edit: BlockKept, Blocks: len(doc.Children) - 1}}
	kept, ok := refreshed.keptTotals(runs)
	if !ok {
		t.Fatal("held candidate block cannot be subtracted")
	}
	wantKept := want.clone()
	first := measuredBlock{record: whole.recorded().blocks[0]}
	for _, stored := range whole.recorded().stored {
		if stored.block == 0 {
			first.stored = stored
		}
	}
	for _, elements := range whole.recorded().uncreatable {
		if elements.block == 0 {
			first.elements = elements.elements
		}
	}
	wantKept.add(first, whole.writtenAt(0), -1)
	if !reflect.DeepEqual(kept, wantKept) {
		t.Fatalf("kept totals = %#v; want %#v", kept, wantKept)
	}
	if _, _, cause := refreshed.totalsStored(); cause != "refused block" {
		t.Fatalf("candidate totals admission cause = %q", cause)
	}
}

//nolint:paralleltest // It publishes the process-wide manifest.
func TestSchemaUnmeasuredWitnessSurvivesLaterMeasurement(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)
	wide := schemaContextFixture(t)
	for typeIndex := range wide.Types {
		if wide.Types[typeIndex].Name != "callout" {
			continue
		}
		for index := range wide.Types[typeIndex].Attributes {
			attribute := &wide.Types[typeIndex].Attributes[index]
			if attribute.Name == "title" {
				visible := false
				attribute.Markdown, attribute.Default = &visible, "old"
			}
		}
	}
	if err := Install(wide); err != nil {
		t.Fatal(err)
	}
	doc, err := Parse(":::callout{#box}\nText.\n:::\n\n:::plan_task{#task}\nWork.\n:::\n\nUnrelated.\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	if layout.BlocksMeasured() {
		t.Fatal("fixture has already measured its blocks")
	}
	for typeIndex := range wide.Types {
		if wide.Types[typeIndex].Name != "callout" {
			continue
		}
		for index := range wide.Types[typeIndex].Attributes {
			if wide.Types[typeIndex].Attributes[index].Name == "title" {
				wide.Types[typeIndex].Attributes[index].Default = "new"
			}
		}
	}
	candidate := compileContextFixture(t, wide)
	var refreshed *Layout
	whole, blocks, _ := RenderActivityForTest(func() {
		refreshed, err = candidate.RefreshLayoutForSchema(layout, markdown, func(index int) (*Node, error) { return doc.Children[index], nil })
	})
	if err != nil || whole != 0 || blocks != 0 {
		t.Fatalf("candidate preparation rendered %d/%d: %v", whole, blocks, err)
	}
	if refreshed.BlocksMeasured() || refreshed.records.witness.Load() == nil {
		t.Fatal("candidate discarded original evidence or eagerly measured renderer facts")
	}
	_, parts := refreshed.AddedBytesForTest()
	if parts["schema admission witness"] == 0 {
		t.Fatal("candidate original-written evidence is not counted")
	}
	candidate.publish()
	next := *doc
	next.Children = slices.Clone(doc.Children)
	next.Children[2] = &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Changed."}}}
	runs := []BlockRun{{Edit: BlockKept, Blocks: 2}, {Edit: BlockChanged, Blocks: 1}}
	markdown, _, refreshed, ok := refreshed.Splice(markdown, nil, runs, func(index int) (*Node, error) { return next.Children[index], nil })
	if !ok || refreshed == nil || refreshed.records.witness.Load() == nil || refreshed.BlocksMeasured() {
		t.Fatal("unmeasured splice discarded original candidate evidence")
	}
	doc = &next
	if err := refreshed.MeasureBlocks(markdown, func(index int) (*Node, error) { return doc.Children[index], nil }); err != nil {
		t.Fatal(err)
	}
	if !refreshed.BlocksMeasured() || refreshed.records.witness.Load() != nil {
		t.Fatal("measurement did not consume and release the candidate witness")
	}
	verdict, cause := refreshed.StoredVerdictFromBlocks(refreshed, doc, doc)
	if cause != "" || !slices.Contains(verdict.Excused, StoredMisread{Block: "box", Kind: "callout title"}) {
		t.Fatalf("candidate original-written verdict %+v, cause %q", verdict, cause)
	}
}

//nolint:paralleltest // It captures exceptional original-written comparisons under one manifest.
func TestSchemaWitnessSpliceSharesUnchangedExceptionalPayload(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)
	schema := schemaContextFixture(t)
	for index := range schema.Types {
		if schema.Types[index].Name != "callout" {
			continue
		}
		for attr := range schema.Types[index].Attributes {
			if schema.Types[index].Attributes[attr].Name == "title" {
				visible := false
				schema.Types[index].Attributes[attr].Markdown = &visible
				schema.Types[index].Attributes[attr].Default = "old"
			}
		}
	}
	if err := Install(schema); err != nil {
		t.Fatal(err)
	}
	doc, err := Parse(":::callout{#one}\nOne.\n:::\n\n:::callout{#two}\nTwo.\n:::\n\nLast.\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	for index := range schema.Types {
		if schema.Types[index].Name == "callout" {
			for attr := range schema.Types[index].Attributes {
				if schema.Types[index].Attributes[attr].Name == "title" {
					schema.Types[index].Attributes[attr].Default = "new"
				}
			}
		}
	}
	candidate := compileContextFixture(t, schema)
	layout, err = candidate.RefreshLayoutForSchema(layout, markdown, func(index int) (*Node, error) { return doc.Children[index], nil })
	if err != nil {
		t.Fatal(err)
	}
	old := layout.records.witness.Load().records
	if len(old.stored) != 2 || len(old.stored[0].found) == 0 {
		t.Fatal("the fixture retained no exceptional hidden-title comparisons")
	}
	next := *layout
	changed := map[int]*Node{2: {Type: "paragraph", Children: []*Node{{Type: "text", Text: "Last."}}}}
	witness, err := candidate.refreshWitnessForSplice(&next, markdown, []BlockRun{{Edit: BlockKept, Blocks: 2}, {Edit: BlockChanged, Blocks: 1}}, changed, old)
	if err != nil {
		t.Fatal(err)
	}
	if len(witness.records.stored) != 2 || &witness.records.stored[0].found[0] != &old.stored[0].found[0] || &witness.records.stored[1].found[0] != &old.stored[1].found[0] {
		t.Fatal("a kept holder copied or dropped its immutable exceptional payload")
	}
	if _, err := candidate.refreshWitnessForSplice(&next, markdown, []BlockRun{{Edit: BlockKept, Blocks: 2}, {Edit: BlockChanged, Blocks: 1}}, nil, old); !errors.Is(err, ErrStandIn) {
		t.Fatalf("a changed holder without original source returned %v", err)
	}
}

//nolint:paralleltest // It publishes a different manifest after capturing a renderer context.
func TestSchemaContextRendererKeepsCapturedDefaults(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)
	schema := schemaContextFixture(t)
	context := compileContextFixture(t, schema)
	doc, err := Parse(":::callout{#box}\nText.\n:::\n\nOther.\n")
	if err != nil {
		t.Fatal(err)
	}
	for index := range schema.Types {
		if schema.Types[index].Name != "callout" {
			continue
		}
		for attr := range schema.Types[index].Attributes {
			if schema.Types[index].Attributes[attr].Name == "title" {
				schema.Types[index].Attributes[attr].Default = "changed"
			}
		}
	}
	if err := Install(schema); err != nil {
		t.Fatal(err)
	}
	markdown, _, layout, err := context.RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(markdown, "changed") || layout.StoredTaskIDs().Context() != context.Identity() {
		t.Fatalf("a captured renderer followed the installed manifest: %q", markdown)
	}
	if _, _, _, err := (SchemaContext{}).RenderWithLayout(doc); !errors.Is(err, ErrSchema) {
		t.Fatalf("a missing renderer context returned %v", err)
	}
}

//nolint:paralleltest // The captured writer must not follow the published content rule.
func TestSchemaContextWrittenParseKeepsReadbackContext(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)
	wide := compileContextFixture(t, schemaContextFixture(t))
	tight := schemaContextFixture(t)
	for index := range tight.Types {
		if tight.Types[index].Name == "callout" {
			tight.Types[index].Content = BlockContentParagraphs
		}
	}
	if err := Install(tight); err != nil {
		t.Fatal(err)
	}
	const input = ":::callout{#box}\n- item\n:::\n\n:::plan_task{#task}\nWork.\n:::\n"
	tree, back, err := wide.ParseWritten(input, nil)
	if err != nil || tree == nil || back.Tree == nil {
		t.Fatalf("captured written parse/readback followed the installed rule: %v", err)
	}
	if _, _, err := CurrentSchemaContext().ParseWritten(input, nil); !errors.Is(err, ErrSchema) {
		t.Fatalf("tightened writer control returned %v", err)
	}
}

//nolint:paralleltest // The validated rendering must retain the schema that accepted its source.
func TestSchemaContextValidatedRenderingKeepsContext(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)
	wide := compileContextFixture(t, schemaContextFixture(t))
	doc, _, err := wide.ParseWritten(":::callout{#box}\n- item\n:::\n\n:::plan_task{#task}\nWork.\n:::\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	valid, err := wide.ValidateReadDocument(doc)
	if err != nil {
		t.Fatal(err)
	}
	tight := schemaContextFixture(t)
	for index := range tight.Types {
		if tight.Types[index].Name == "callout" {
			tight.Types[index].Content = BlockContentParagraphs
		}
	}
	if err := Install(tight); err != nil {
		t.Fatal(err)
	}
	text, _, layout, err := valid.RenderWithLayout()
	if err != nil || layout.StoredTaskIDs().Context() != wide.Identity() {
		t.Fatalf("validated layout lost its captured context: %v", err)
	}
	if text == "" {
		t.Fatal("validated rendering lost its source")
	}
	if _, err := CurrentSchemaContext().ValidateReadDocument(doc); !errors.Is(err, ErrSchema) {
		t.Fatalf("tight validation control returned %v", err)
	}
}

//nolint:paralleltest // The transform must use the schema that accepted its source.
func TestSchemaContextValidatedTransformsKeepContext(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)
	wide := compileContextFixture(t, schemaContextFixture(t))
	doc, _, err := wide.ParseWritten(":::callout{#box}\n- item\n:::\n\nUnrelated.\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	valid, err := wide.ValidateReadDocument(doc)
	if err != nil {
		t.Fatal(err)
	}
	tight := schemaContextFixture(t)
	for index := range tight.Types {
		if tight.Types[index].Name == "callout" {
			tight.Types[index].Content = BlockContentParagraphs
		}
	}
	if err := Install(tight); err != nil {
		t.Fatal(err)
	}
	out, err := valid.SetBlockAttributes("box", map[string]any{"title": "Changed"})
	if err != nil {
		t.Fatalf("captured attribute transform followed the installed rule: %v", err)
	}
	if _, err := wide.ValidateDocument(out, "captured transform"); err != nil {
		t.Fatal(err)
	}
	if _, err := CurrentSchemaContext().ValidateDocument(out, "tight control"); !errors.Is(err, ErrSchema) {
		t.Fatalf("tight transform control returned %v", err)
	}
	if _, err := valid.SetBlockAttributes("absent", nil); !errors.Is(err, ErrTargetNotFound) {
		t.Fatalf("missing target returned %v", err)
	}
}

//nolint:paralleltest // It publishes a tightened manifest after capturing the read-back context.
func TestSchemaContextBlockReadbacksKeepContext(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)
	wide := compileContextFixture(t, schemaContextFixture(t))
	doc, _, err := wide.ParseWritten(":::callout{#box}\n- item\n:::\n\nUnrelated.\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, layout, err := wide.RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := layout.MeasureBlocks(markdown, func(index int) (*Node, error) { return doc.Children[index], nil }); err != nil {
		t.Fatal(err)
	}
	next := cloneNode(doc)
	next.Children[0].Children[0].Children[0].Children[0].Children[0].Text = "changed"
	runs := []BlockRun{{Edit: BlockChanged, Blocks: 1}, {Edit: BlockKept, Blocks: 1}}
	if !layout.WriteReadsBackFromBlocks(doc, next, runs) {
		t.Fatal("the captured fixture does not read back before schema installation")
	}
	missingTitle := cloneNode(doc.Children[0])
	delete(missingTitle.Attrs.Block, "title")
	if read := wide.manifest.readBackBlock(missingTitle, 0, 0, layout.footnoteKeys()); read.read != nil || read.asWritten {
		t.Fatalf("an absent title must differ from the read-back's empty default: %+v", read)
	}
	tight := schemaContextFixture(t)
	for index := range tight.Types {
		if tight.Types[index].Name == "callout" {
			tight.Types[index].Content = BlockContentParagraphs
			for attribute := range tight.Types[index].Attributes {
				if tight.Types[index].Attributes[attribute].Name == "title" {
					tight.Types[index].Attributes[attribute].Default = "active default"
				}
			}
		}
	}
	if err := Install(tight); err != nil {
		t.Fatal(err)
	}
	read := wide.ReadBackBlock(next.Children[0])
	if read.Read != nil || read.Shape != nil || read.Block == nil || !strings.Contains(TextContent(read.Block), "changed") {
		t.Fatalf("captured block read-back lost the changed list: %#v", read)
	}
	if read := ReadBackBlock(next.Children[0]); !errors.Is(read.Read, ErrSchema) {
		t.Fatalf("tight block read-back control returned %#v", read)
	}
	if difference := wide.manifest.readBackBlock(next.Children[0], 0, 0, layout.footnoteKeys()); difference.read != nil || !difference.asWritten {
		t.Fatalf("captured block comparison = %+v", difference)
	}
	if !layout.WriteReadsBackFromBlocks(doc, next, runs) {
		t.Fatal("captured changed-block comparison followed the tightened manifest")
	}
	if reads, decided := layout.ReadsBackFromBlocks(doc, next, runs); !reads || !decided {
		t.Fatalf("captured changed-block parse = %v, %v", reads, decided)
	}
	if _, decided := layout.AgreeWithReadBackFromBlocks(doc, next, 0, 0, false); !decided {
		t.Fatal("captured agreement did not decide its changed block")
	}
	derivedBefore, _, err := wide.ParseWritten(":::callout{#table-box}\n| h |\n| :- |\n| old |\n| kept |\n:::\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	table := derivedBefore.Children[0].Children[0]
	keptCell := table.Children[2].Children[0]
	keptAttrs := attrsOf[TableCellAttrs](keptCell.Attrs.Core)
	keptAttrs.Alignment = Some("center")
	keptCell.Attrs.Core = keptAttrs
	unsettled := cloneNode(derivedBefore)
	changedTable := unsettled.Children[0].Children[0]
	added := cloneNode(changedTable.Children[1])
	added.Attrs = Attrs{}
	added.Children[0].Attrs = Attrs{Core: TableCellAttrs{Alignment: Null[string](), Colspan: Some(float64(1)), Rowspan: Some(float64(1)), Colwidth: Null[[]float64]()}}
	added.Children[0].Children[0].Children = []*Node{{Type: "text", Text: "new"}}
	changedTable.Children = append(changedTable.Children, added)
	EnsureBlockIDs(unsettled)
	settled := wide.SettleDerived(derivedBefore, unsettled, nil)
	rows := settled.Children[0].Children[0].Children
	if alignment := attrsOf[TableCellAttrs](rows[3].Children[0].Attrs.Core).Alignment.Value(); alignment != "left" {
		t.Fatalf("captured derived settlement left new alignment %q", alignment)
	}
	if alignment := attrsOf[TableCellAttrs](rows[2].Children[0].Attrs.Core).Alignment.Value(); alignment != "center" {
		t.Fatalf("captured derived settlement changed kept alignment to %q", alignment)
	}
	if _, known := layout.StaleSpreads(next); !known {
		t.Fatal("captured spread read-back followed the tightened manifest")
	}
	if err := layout.RefuseMisreadWrite(doc, next, nil); err != nil {
		t.Fatalf("captured whole fallback followed the tightened manifest: %v", err)
	}
	if !layout.ReadsBack(doc, next, nil) {
		t.Fatal("captured whole-read fallback followed the tightened manifest")
	}
	broken := cloneNode(next)
	broken.Children[0].Children = []*Node{{Type: "not_a_block"}}
	if err := layout.RefuseMisreadWrite(doc, broken, nil); !errors.Is(err, ErrSchema) {
		t.Fatalf("invalid captured whole fallback returned %v", err)
	}
	if read := wide.ReadBackBlock(broken.Children[0]); !errors.Is(read.Read, ErrSchema) || !errors.Is(read.Shape, ErrSchema) {
		t.Fatalf("invalid captured block returned %#v", read)
	}
	if read := (SchemaContext{}).ReadBackBlock(next.Children[0]); !errors.Is(read.Read, ErrSchema) || !errors.Is(read.Shape, ErrSchema) {
		t.Fatalf("missing block context returned %#v", read)
	}
	if _, err := wide.ParseInline("One.\n\nTwo.", NewWriteBudget()); !errors.Is(err, ErrSchema) {
		t.Fatalf("multiple inline paragraphs returned %v", err)
	}
	if _, err := (SchemaContext{}).ParseInline("Text.", NewWriteBudget()); !errors.Is(err, ErrSchema) {
		t.Fatalf("missing inline context returned %v", err)
	}
}

//nolint:paralleltest // It tightens the active schema after capturing stored-verdict context.
func TestSchemaContextStoredVerdictKeepsContext(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)
	schema := schemaContextFixture(t)
	wide := compileContextFixture(t, schema)
	doc, _, err := wide.ParseWritten(":::callout{#box}\n| h |\n| :- |\n| old |\n| kept |\n:::\n\nTail.\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	stored, _, err := wide.RenderWithBlockOffsets(doc)
	if err != nil {
		t.Fatal(err)
	}
	for index := range schema.Types {
		if schema.Types[index].Name == "callout" {
			schema.Types[index].Content = BlockContentParagraphs
		}
	}
	if err := Install(schema); err != nil {
		t.Fatal(err)
	}
	verdict, err := wide.RefuseMisreadStored(nil, "", doc, stored)
	if err != nil || verdict.Refusal != nil || len(verdict.Excused) != 0 {
		t.Fatalf("captured stored verdict = %+v, %v", verdict, err)
	}
	if control, err := RefuseMisreadStored(nil, "", doc, stored); err != nil || !errors.Is(control.Refusal, ErrSchema) {
		t.Fatalf("tightened stored control = %+v, %v", control, err)
	}
	refused := cloneNode(doc)
	keptCell := refused.Children[0].Children[0].Children[2].Children[0]
	keptAttrs := attrsOf[TableCellAttrs](keptCell.Attrs.Core)
	keptAttrs.Alignment = Some("center")
	keptCell.Attrs.Core = keptAttrs
	refused.Children[0].Children = append(refused.Children[0].Children, &Node{
		Type: "paragraph", Attrs: Attrs{BlockID: Some("unread")},
		Children: []*Node{{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some("<div>x</div>")}}}, {Type: "text", Text: " after."}},
	})
	prior, _, err := wide.RenderWithBlockOffsets(refused)
	if err != nil {
		t.Fatal(err)
	}
	next := cloneNode(refused)
	next.Children[1].Children[0].Text = "Changed tail."
	final, _, err := wide.RenderWithBlockOffsets(next)
	if err != nil {
		t.Fatal(err)
	}
	aligned := StoredMisread{Block: keptCell.ID(), Kind: "table_cell alignment"}
	want := []StoredMisread{{Block: "unread", Kind: ErrBlockHTML.Error()}, aligned}
	verdict, err = wide.RefuseMisreadStored(refused, prior, next, final)
	if err != nil || verdict.Refusal != nil || !slices.Equal(verdict.Excused, want) {
		t.Fatalf("captured recursive refusal = %+v, %v, want %+v", verdict, err, want)
	}
	next.Children[0].Children = next.Children[0].Children[:len(next.Children[0].Children)-1]
	final, _, err = wide.RenderWithBlockOffsets(next)
	if err != nil {
		t.Fatal(err)
	}
	verdict, err = wide.RefuseMisreadStored(refused, prior, next, final)
	if err != nil || verdict.Refusal != nil || !slices.Equal(verdict.Excused, []StoredMisread{aligned}) {
		t.Fatalf("captured refusal removal = %+v, %v, want %+v", verdict, err, []StoredMisread{aligned})
	}
	verdict, err = wide.RefuseMisreadStored(doc, stored, refused, prior)
	if err != nil || !errors.Is(verdict.Refusal, ErrBlockHTML) {
		t.Fatalf("new unreadable block = %+v, %v", verdict, err)
	}
	if _, err := (SchemaContext{}).RefuseMisreadStored(nil, "", doc, stored); !errors.Is(err, ErrSchema) {
		t.Fatalf("missing stored-verdict context returned %v", err)
	}
}
