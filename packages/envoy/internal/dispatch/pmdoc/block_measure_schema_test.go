package pmdoc

import (
	"encoding/json"
	"errors"
	"testing"
)

//nolint:paralleltest // It installs a process-wide block schema.
func TestMeasuredReadbackDropsFactsAcrossSchemaInstall(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)
	before := &Node{Type: "doc", Children: []*Node{paragraph("one"), paragraph("two")}}
	markdown, _, layout := measuredReadbackLayout(t, before)
	var schema BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &schema); err != nil {
		t.Fatal(err)
	}
	changeManifestAttribute(t, &schema, "callout", "kind", func(attribute *BlockAttributeSchema) {
		attribute.CreatableSince = schema.Version + 1
	})
	if err := Install(schema); err != nil {
		t.Fatal(err)
	}
	if layout.BlocksMeasured() {
		t.Fatal("old schema measurements remain readable")
	}
	if err := layout.MeasureBlocks(markdown, func(index int) (*Node, error) { return before.Children[index], nil }); !errors.Is(err, ErrSchemaChangedTwice) {
		t.Fatalf("an old layout measured under a new schema: %v", err)
	}
	after := replaceBlocks(before, map[int]*Node{1: paragraph("changed")})
	if layout.WriteReadsBackFromBlocks(WholeDocument(before), WholeDocument(after), changedRuns(2, []int{1})) {
		t.Fatal("old schema facts decided a new schema's verdict")
	}
}
