package pmdoc

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unsafe"
)

//nolint:paralleltest // ScanWork counts the whole process.
func TestStoredTaskIDsFinalStripStagePrecedence(t *testing.T) {
	var schema BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &schema); err != nil {
		t.Fatal(err)
	}
	for index := range schema.Types {
		typ := &schema.Types[index]
		switch typ.Name {
		case "ask":
			typ.Attributes = append(slices.Clone(typ.Attributes), BlockAttribute{Name: "transient", BlockAttributeSchema: BlockAttributeSchema{Kind: BlockAttributeEnum, Choices: []string{"\x00"}, Server: true, Since: 1, CreatableSince: 1}})
		case "callout":
			typ.Content = BlockContentParagraphs
		}
	}
	context, err := CompileSchemaContext(schema)
	if err != nil {
		t.Fatal(err)
	}
	badAsk := ":::ask{#a transient=\"\x00\"}\nWhich?\n:::"
	goodAsk := ":::ask{#a}\nWhich?\n:::"
	code := "```&amp;\nx\n```"
	task := ":::plan_task{#kept}\nKeep.\n:::"
	for _, row := range []struct {
		name      string
		before    []string
		after     string
		changed   int
		wantError string
		wantClass error
		wantIDs   []string
	}{
		{name: "repaired refusal reveals unaffected holder", before: []string{badAsk, code, task}, after: goodAsk, wantError: "backslash escape or a character reference", wantClass: ErrSchema},
		{name: "later refusal walk precedes earlier conversion", before: []string{badAsk, "x[^&auml;]", "[^&AUML;]: d", code, task}, after: goodAsk, wantError: "backslash escape or a character reference", wantClass: ErrSchema},
		{name: "later refusal walk precedes earlier validation", before: []string{badAsk, ":::callout{kind=\"note\"}\n# Heading\n:::", code, task}, after: goodAsk, wantError: "backslash escape or a character reference", wantClass: ErrSchema},
		{name: "conversion revealed after repaired refusal", before: []string{badAsk, "x[^&auml;]", "[^&AUML;]: d", task}, after: goodAsk, wantError: "only as written", wantClass: ErrSchema},
		{name: "validation revealed after repaired refusal", before: []string{badAsk, ":::callout{kind=\"note\"}\n# Heading\n:::", task}, after: goodAsk, wantError: "requires one or more paragraphs", wantClass: ErrSchema},
		{name: "changed holder diagnostic uses document line", before: []string{"Intro.\nSecond intro line.", ":::ask{#a transient=\"\x00\"}\nWhich?\n    :::callout{kind=\"note\"}\nNext.\n:::", task}, after: ":::ask{#a}\nWhich?\n    :::callout{kind=\"note\"}\nNext.\n:::", changed: 1, wantError: "line 6,", wantClass: ErrSchema},
		{name: "structural nesting precedes repaired holder", before: []string{badAsk, strings.Repeat("> ", maxNesting+1) + "Too deep.", task}, after: goodAsk, wantError: "opens a block inside", wantClass: ErrSchema},
		{name: "last cumulative table error precedes holder refusal", before: []string{badAsk, strings.TrimSuffix(tablePaddingBomb(225), "\n"), strings.TrimSuffix(tablePaddingBomb(225), "\n"), strings.TrimSuffix(tablePaddingBomb(225), "\n"), task}, after: goodAsk, wantError: "table 3 writes", wantClass: ErrTablePadding},
		{name: "gate absent suppresses unchanged refusal", before: []string{":::ask{#a answer=\"plan_task\"}\nWhich?\n:::", code}, after: goodAsk},
		{name: "repaired refusal admits nested duplicate occurrences", before: []string{badAsk, "> :::plan_task{#nested}\n> Keep.\n> :::", task, task}, after: goodAsk, wantIDs: []string{"nested", "kept", "kept"}},
		{name: "kept holder line survives shorter opener", before: []string{badAsk, "Context\n    :::callout{kind=\"note\"}\nBody.", task}, after: goodAsk, wantError: "line 6,", wantClass: ErrSchema},
	} {
		t.Run(row.name, func(t *testing.T) {
			pieces := slices.Clone(row.before)
			for range 32 {
				pieces = append(pieces, strings.Repeat("An untouched paragraph keeps its ordinary words. ", 8))
			}
			beforeText, before := storedTaskStageLayout(pieces)
			context.recordTaskIDs(before, beforeText)
			if _, err := before.StoredTaskIDs().IDsForContext(context); err == nil {
				t.Fatal("pre-strip fixture must retain a stored-reader refusal")
			}
			if before.tasks.whole == nil || before.tasks.whole.stages == nil {
				t.Fatal("pre-strip refused rendering retains no parser-stage provenance")
			}
			if got := before.tasks.whole.stages.refusal(); fmt.Sprint(got) != fmt.Sprint(before.tasks.whole.refusal) {
				t.Fatalf("parser stages resolved %v, want the actual whole refusal %v", got, before.tasks.whole.refusal)
			}
			pieces[row.changed] = row.after
			afterText, after := storedTaskStageLayout(pieces)
			after.tasks = &storedTaskInventory{spelling: strings.Contains(afterText, "plan_task"), schema: context.Identity(), manifest: context.manifest}
			for _, block := range before.tasks.blocks {
				if block.block != int32(row.changed) {
					after.tasks.blocks = append(after.tasks.blocks, block)
				}
			}
			if strings.Contains(row.after, "plan_task") {
				ids, refused := context.readStoredBlockTaskIDs(row.after, row.changed == 0, after.footnoteKeys())
				at, _ := slices.BinarySearchFunc(after.tasks.blocks, int32(row.changed), func(held blockTaskIDs, target int32) int { return int(held.block - target) })
				after.tasks.blocks = slices.Insert(after.tasks.blocks, at, blockTaskIDs{block: int32(row.changed), ids: ids, refused: refused})
			}
			scanned := ScanWork()
			after = after.WithAttributeStrippedStoredTaskIDs(before, afterText, []int{row.changed})
			scanned = ScanWork() - scanned
			if scanned >= uint64(len(afterText)) {
				t.Fatalf("successful attribute-only strip scanned %d bytes of a %d-byte rendering", scanned, len(afterText))
			}
			ids, gotError := after.StoredTaskIDs().IDsForContext(context)
			var wantError error
			if strings.Contains(afterText, "plan_task") {
				_, wantError = context.VersionSource(afterText)
			}
			if fmt.Sprint(gotError) != fmt.Sprint(wantError) {
				t.Fatalf("retained error=%v, exact final VersionSource=%v", gotError, wantError)
			}
			if row.wantClass != nil {
				if !errors.Is(gotError, row.wantClass) || !strings.Contains(gotError.Error(), row.wantError) {
					t.Fatalf("post-strip refusal=%v, want %v containing %q", gotError, row.wantClass, row.wantError)
				}
				if errors.Is(gotError, ErrTablePadding) && !strings.Contains(gotError.Error(), "151200 cells") {
					t.Fatalf("post-strip padding error=%v, want the last table's cumulative 151200 cells", gotError)
				}
			} else if gotError != nil || !slices.Equal(slices.Collect(ids), row.wantIDs) {
				t.Fatalf("post-strip error=%v, want IDs %v", gotError, row.wantIDs)
			}
		})
	}
}

func storedTaskStageLayout(pieces []string) (string, *Layout) {
	layout := &Layout{manifest: active.Load()}
	end := 0
	for index, piece := range pieces {
		if index > 0 {
			end += len("\n\n")
		}
		end += len(piece)
		layout.ends = append(layout.ends, uint32(end))
	}
	return strings.Join(pieces, "\n\n") + "\n", layout
}

//nolint:paralleltest // ScanWork counts the whole process.
func TestStoredTaskIDsFinalStripCountsSharedStagePayload(t *testing.T) {
	tree := document(
		oneBlock(t, ":::ask{#a answer=\"Remove me.\"}\nWhich?\n:::\n"),
		&Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Some("&amp;")}}, Children: []*Node{{Type: "text", Text: "x"}}},
		oneBlock(t, ":::plan_task{#kept}\nKeep.\n:::\n"),
		paragraph("Tail."),
	)
	for range 32 {
		tree.Children = append(tree.Children, paragraph("An untouched paragraph keeps its ordinary words."))
	}
	EnsureBlockIDs(tree)
	markdown, offsets, before, err := RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	stripped := cloneNode(tree.Children[0])
	delete(stripped.Attrs.Block, "answer")
	next := replaceBlocks(tree, map[int]*Node{0: stripped})
	scanned := ScanWork()
	final, _, after, ok, cause, _ := before.AgentSplice(markdown, offsets, changedRuns(len(tree.Children), []int{0}), blocksOf(next))
	if !ok {
		t.Fatalf("attribute-only splice declined: %s", cause)
	}
	after = after.WithAttributeStrippedStoredTaskIDs(before, final, []int{0})
	scanned = ScanWork() - scanned
	if scanned >= uint64(len(final)) {
		t.Fatalf("attribute-only strip scanned %d of %d bytes", scanned, len(final))
	}
	checkStoredTaskIDs(t, final, after)
	unique := after.StoredTaskIDs().AddedBytesExceptForTest(before.StoredTaskIDs())
	total := after.StoredTaskIDs().AddedBytesForTest()
	minimum := int(unsafe.Sizeof(storedTaskStages{})) + cap(before.tasks.whole.stages.holders)*int(unsafe.Sizeof(storedHolderStage{}))
	if total-unique < minimum {
		t.Fatalf("shared stage payload counted %d bytes, want at least %d", total-unique, minimum)
	}
	without := *before.tasks
	whole := *before.tasks.whole
	whole.stages = nil
	without.whole = &whole
	if counted := before.StoredTaskIDs().AddedBytesForTest() - (StoredTaskIDs{&without}).AddedBytesForTest(); counted < minimum {
		t.Fatalf("retained stage payload counted %d bytes, want at least %d", counted, minimum)
	}
}
