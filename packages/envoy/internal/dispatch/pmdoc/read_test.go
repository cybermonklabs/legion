package pmdoc

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestReadMatchesProseMirrorJSON(t *testing.T) {
	t.Parallel()
	for _, fx := range loadFixtures(t) {
		t.Run(fx.Name, func(t *testing.T) {
			doc := crdt.New()
			if err := crdt.ApplyUpdateV1(doc, fx.YjsUpdateV1, nil); err != nil {
				t.Fatalf("apply browser update: %v", err)
			}
			got, err := Read(doc.GetXmlFragment("prosemirror"))
			if err != nil {
				t.Fatal(err)
			}
			want, err := FromJSON(fx.PMJSON)
			if err != nil {
				t.Fatal(err)
			}
			if !got.EqualWithBlockIDs(want) {
				g, _ := got.JSON()
				t.Fatalf("Read() differs from browser JSON\n got: %s\nwant: %s", g, fx.PMJSON)
			}
		})
	}
}

// A typed block written without an attribute a later version added must not put that attribute
// into Yjs, even as an unset key: a build that reads the block but not the attribute refuses the
// key itself. Each row reads every browser fixture that holds a block of its type with the
// manifest as of the version before the one that reads its attribute: plan_task's steps at 4,
// its merges at 10 and its parent at 6, ask's shaped at 11, the version of the release before the
// one that took an ask's answer out of the markdown, and check's ci_check at 3 and its ci_repo at
// 13.
func TestOlderManifestsReadTypedBlockYjsFixtures(t *testing.T) {
	// Not parallel: it installs the process-wide manifest at each version.
	fixtures := loadFixtures(t)
	trees := make([]*Node, len(fixtures))
	for i, fx := range fixtures {
		tree, err := FromJSON(fx.PMJSON)
		if err != nil {
			t.Fatalf("fixture %s: %v", fx.Name, err)
		}
		trees[i] = tree
	}
	for _, tc := range []struct {
		block, attribute string
		version          int
	}{
		{"plan_task", "steps", 4}, {"plan_task", "merges", 10}, {"plan_task", "parent", 6},
		{"ask", "shaped", 11}, {"check", "ci_check", 3}, {"check", "ci_repo", 13},
	} {
		t.Run(tc.block+"."+tc.attribute, func(t *testing.T) {
			attribute := Element{Kind: AttributeElement, Block: tc.block, Name: tc.attribute}
			if versions, declared := attribute.Versions(); !declared || versions.Since != tc.version+1 {
				t.Fatalf("%s = %+v, %t; want it read from version %d", attribute, versions, declared, tc.version+1)
			}
			var holding []fixture
			for i, fx := range fixtures {
				Walk(trees[i], func(n *Node) bool {
					if n.Type != tc.block {
						return true
					}
					holding = append(holding, fx)
					return false
				})
			}
			if len(holding) == 0 {
				t.Fatalf("no fixture holds a %s block", tc.block)
			}
			restore, err := UseManifestForTest(manifestAsOf(t, tc.version))
			if err != nil {
				t.Fatalf("install manifest at version %d: %v", tc.version, err)
			}
			t.Cleanup(restore)
			for _, fx := range holding {
				doc := crdt.New()
				if err := crdt.ApplyUpdateV1(doc, fx.YjsUpdateV1, nil); err != nil {
					t.Fatalf("apply the browser update of fixture %s: %v", fx.Name, err)
				}
				if _, err := Read(doc.GetXmlFragment("prosemirror")); err != nil {
					t.Errorf("version %d reading fixture %s: %v", tc.version, fx.Name, err)
				}
			}
		})
	}
}

// newerAttribute is a row of testdata/newer-attributes.json, which gen.ts writes: an attribute of
// the typed block Block that a build reads from schema version Since, and two documents that the
// browser editor of a manifest declaring it wrote, each holding two blocks of that type, one
// parsed from markdown and one the editor's schema made. In Unset neither block sets the
// attribute; in Set the parsed one holds Value.
type newerAttribute struct {
	Block     string          `json:"block"`
	Attribute string          `json:"attribute"`
	Since     int             `json:"since"`
	Value     json.RawMessage `json:"value"`
	Unset     string          `json:"unset_yjs_update_v1_b64"`
	Set       string          `json:"set_yjs_update_v1_b64"`
}

// The browser editor writes no key for an attribute a block does not set when the build before
// the attribute's since does not read it, so that build reads the block. A value a block sets is
// still written, and that build refuses it as an attribute it does not declare. The rows are
// plan_task's steps and check's ci_check, requirement's serves and parent, plan_task's size, skills
// and docs, and check's parent: each written by this build's editor where this build's manifest
// declares it, and otherwise by an editor one schema version on, whose manifest adds it.
func TestTheBuildBeforeAnAttributeReadsABlockThatDoesNotSetIt(t *testing.T) {
	// Not parallel: it installs the process-wide manifest at each version.
	raw, err := os.ReadFile(filepath.Join("testdata", "newer-attributes.json"))
	if err != nil {
		t.Fatalf("read newer attributes: %v (run `bun run gen` in pmdoc/gen)", err)
	}
	var rows []newerAttribute
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("decode newer attributes: %v", err)
	}
	names := make([]string, len(rows))
	for index, row := range rows {
		names[index] = row.Block + "." + row.Attribute
	}
	want := []string{
		"plan_task.steps", "check.ci_check", "requirement.serves", "requirement.parent",
		"plan_task.size", "plan_task.skills", "plan_task.docs", "check.parent",
	}
	if !slices.Equal(names, want) {
		t.Fatalf("newer-attributes.json holds %v, want %v", names, want)
	}
	for _, row := range rows {
		t.Run(row.Block+"."+row.Attribute, func(t *testing.T) {
			before := row.Since - 1
			restore, err := UseManifestForTest(manifestAsOf(t, before))
			if err != nil {
				t.Fatalf("install manifest at version %d: %v", before, err)
			}
			t.Cleanup(restore)
			attribute := Element{Kind: AttributeElement, Block: row.Block, Name: row.Attribute}
			if _, declared := attribute.Versions(); declared {
				t.Fatalf("version %d declares %s, so its reading proves nothing", before, attribute)
			}

			unset, blocks := newerAttributeBlocks(t, row.Unset, row.Block)
			for index, block := range blocks {
				if _, held := block.GetAttributeValues()[row.Attribute]; held {
					t.Errorf("block %d, which does not set %s, holds a key for it", index, attribute)
				}
			}
			if _, err := Read(unset); err != nil {
				t.Errorf("version %d reading the blocks that do not set %s: %v", before, attribute, err)
			}

			set, blocks := newerAttributeBlocks(t, row.Set, row.Block)
			var value any
			if err := json.Unmarshal(row.Value, &value); err != nil {
				t.Fatalf("decode the value of %s: %v", attribute, err)
			}
			if got := blocks[0].GetAttributeValues()[row.Attribute]; !attrsEqual(Attrs{row.Attribute: got}, Attrs{row.Attribute: value}) {
				t.Errorf("the block that sets %s holds %#v, want %s", attribute, got, row.Value)
			}
			if _, err := Read(set); !errors.Is(err, ErrUnknownElement) || !slices.Equal(UnknownElements(err), []string{row.Attribute}) {
				t.Errorf("version %d reading the block that sets %s: %v, want it refused as an attribute it does not declare", before, attribute, err)
			}
		})
	}
}

// newerAttributeBlocks is the fragment that update, a base64 document of newer-attributes.json,
// writes, and its two blocks of the typed block block.
func newerAttributeBlocks(t *testing.T, update, block string) (*crdt.YXmlFragment, []*crdt.YXmlElement) {
	t.Helper()
	decoded, err := base64.StdEncoding.DecodeString(update)
	if err != nil {
		t.Fatalf("decode the browser update: %v", err)
	}
	doc := crdt.New()
	if err := crdt.ApplyUpdateV1(doc, decoded, nil); err != nil {
		t.Fatalf("apply the browser update: %v", err)
	}
	fragment := doc.GetXmlFragment("prosemirror")
	var blocks []*crdt.YXmlElement
	for _, child := range fragment.Children() {
		if element, ok := child.(*crdt.YXmlElement); ok && element.NodeName == block {
			blocks = append(blocks, element)
		}
	}
	if len(blocks) != 2 {
		t.Fatalf("the document holds %d %s blocks, want the one parsed from markdown and the one the schema made", len(blocks), block)
	}
	return fragment, blocks
}
