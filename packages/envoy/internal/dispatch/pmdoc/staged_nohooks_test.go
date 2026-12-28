//go:build !testhooks

package pmdoc

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

// The production build creates no element its manifest stages for the next version: only the
// testhooks build can tell a process to (CreateStagedForTest), and here createsStaged answers
// false. With the installed manifest set to one that reads a made-up typed block from this
// build's version and creates it only from the next, a write that makes that block in a document
// holding none is refused, naming the block (refuseUncreatable).
func TestTheProductionBuildRefusesToCreateAStagedElement(t *testing.T) {
	built := BuiltSchemaVersion()
	var staged BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &staged); err != nil {
		t.Fatalf("decode the embedded manifest: %v", err)
	}
	staged.Types = append(slices.Clone(staged.Types), BlockTypeSchema{
		Name: "staged", Content: BlockContentParagraphs, Render: "host", Since: built, CreatableSince: built + 1,
	})
	if err := installStoreManifest(t, staged); err != nil {
		t.Fatalf("install the manifest that stages the typed block staged: %v", err)
	}

	made := []*Node{{Type: "doc", Children: []*Node{{Type: "staged", Children: []*Node{
		{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Body."}}},
	}}}}}
	refusal := "this Dispatch build reads " + (Element{Kind: TypedBlockElement, Name: "staged"}).String() + " but cannot write it yet"
	if err := refuseUncreatable(made, nil); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), refusal) {
		t.Errorf("refuseUncreatable of a document making the staged block = %v, want ErrSchema saying %q", err, refusal)
	}
}
