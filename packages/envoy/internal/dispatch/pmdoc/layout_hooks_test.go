//go:build testhooks

package pmdoc

import (
	"encoding/json"
	"slices"
	"testing"
)

func schemaCopy(t *testing.T) (value BlockSchema) {
	t.Helper()
	if err := json.Unmarshal(SchemaJSON(), &value); err != nil {
		t.Fatal(err)
	}
	return value
}

//nolint:paralleltest // it installs another block schema, which the whole process reads (useTestBlockSchema).
func TestASpliceDeclinesUnderAnotherSchema(t *testing.T) {
	install := func(value BlockSchema) {
		t.Helper()
		if err := Install(value); err != nil {
			t.Fatal(err)
		}
	}
	served := schemaCopy(t)
	useTestBlockSchema(t, served)
	install(served)
	before, err := Parse("First paragraph.\n\n:::callout{kind=\"note\" title=\"Kept\"}\nBody.\n:::\n\nLast paragraph.\n")
	if err != nil {
		t.Fatal(err)
	}
	after := replaceBlocks(before, map[int]*Node{0: paragraph("Changed paragraph.")})
	kept, changed := []BlockRun{{Edit: BlockKept, Blocks: 3}}, changedRuns(3, []int{0})
	markdown, offsets, layout, err := RenderWithLayout(before)
	if err != nil {
		t.Fatal(err)
	}
	mark := ServedSchema()
	splices := func(name string, layout *Layout, markdown string, offsets []BlockOffset, want bool) {
		t.Helper()
		for _, edit := range []struct {
			name string
			runs []BlockRun
		}{{"keeping every block", kept}, {"changing one block", changed}} {
			if _, _, _, ok := layout.Splice(markdown, offsets, edit.runs, blocksOf(after), blocksOf(before)); ok != want {
				t.Errorf("%s: a splice %s answered %v, want %v", name, edit.name, ok, want)
			}
		}
	}
	spliced, splicedOffsets, splicedLayout, ok := layout.Splice(markdown, offsets, changed, blocksOf(after), nil)
	if !ok {
		t.Fatal("no splice under the schema of the render")
	}

	install(served)
	if mark != ServedSchema() {
		t.Error("an equal schema installed again reads as another one")
	}
	splices("an equal schema installed again", layout, markdown, offsets, true)
	splices("a splice's layout under an equal schema", splicedLayout, spliced, splicedOffsets, true)

	other := schemaCopy(t)
	at := slices.IndexFunc(other.Types, func(typ BlockTypeSchema) bool { return typ.Name == "callout" })
	if at < 0 {
		t.Fatal("the schema has no callout")
	}
	slices.Reverse(other.Types[at].Attributes)
	install(other)
	if again, err := Render(before); err != nil || again == markdown {
		t.Fatalf("the callout is written the same under the other schema (%v): %q", err, again)
	}
	if mark == ServedSchema() {
		t.Error("another schema reads as the one before it")
	}
	splices("another schema", layout, markdown, offsets, false)
	splices("a splice's layout under another schema", splicedLayout, spliced, splicedOffsets, false)
}
