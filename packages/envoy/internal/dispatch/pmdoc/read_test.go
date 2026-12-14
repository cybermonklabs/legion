//go:build testhooks

package pmdoc

import (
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

// A typed block written without an attribute a build that reads the block may not know, a staged
// one or one its version both reads and creates, must not put that attribute into Yjs, even as an
// unset key: such a build refuses the key itself. Each row reads every browser fixture that holds
// a block of its type with the manifest as of the version before the one that reads its
// attribute: plan_task's merges at 10, its parent at 6, ask's shaped at 11, the version of the
// release before the one that took an ask's answer out of the markdown, check's ci_repo at 13,
// plan_task's size, which version 16 reads and creates with skills and docs, at 15, and
// plan_task's issue, which version 17 reads, at 16.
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
	}{{"plan_task", "merges", 10}, {"plan_task", "parent", 6}, {"ask", "shaped", 11}, {"check", "ci_repo", 13}, {"plan_task", "size", 15}, {"plan_task", "issue", 16}} {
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
