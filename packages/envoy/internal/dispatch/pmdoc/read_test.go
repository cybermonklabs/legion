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

// A typed block written without a staged attribute must not put that attribute into Yjs, even as
// an unset key: a build that reads the block but not the attribute refuses the key itself. Each
// row reads every browser fixture that holds a block of its type with the manifest as of the
// version before the one that reads its attribute: plan_task's merges at 10, its parent at 6,
// ask's shaped at 11, the version of the release before the one that took an ask's answer out of
// the markdown, and check's ci_repo at 13. An attribute that a version reads and creates at once
// is not staged: the page admission gates it instead, keeping a page of that version read-only
// while a build before it serves (cmd/dispatch/README.md, "Two builds at once"), and the browser
// puts its unset key on every block of its type it makes (proof-editor's writtenDefault). Version
// 16 reads and creates requirement's serves and parent, plan_task's size, skills and docs, and
// check's parent at once (R21 of the issue tree's spec), so each row first takes the unset keys of
// such attributes past its version out of each fixture (dropUnsetKeysReadAndCreatedAtOnce) and
// then reads it with the older manifest; the key of a staged attribute stays, and is refused.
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
	}{{"plan_task", "merges", 10}, {"plan_task", "parent", 6}, {"ask", "shaped", 11}, {"check", "ci_repo", 13}} {
		t.Run(tc.block+"."+tc.attribute, func(t *testing.T) {
			attribute := Element{Kind: AttributeElement, Block: tc.block, Name: tc.attribute}
			if versions, declared := attribute.Versions(); !declared || versions.Since != tc.version+1 || versions.CreatableSince <= versions.Since {
				t.Fatalf("%s = %+v, %t; want it read from version %d and created from a later one", attribute, versions, declared, tc.version+1)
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
			// The keys are taken out under this build's manifest, which declares the attributes
			// the older one does not.
			docs := make([]*crdt.Doc, len(holding))
			for i, fx := range holding {
				doc := crdt.New()
				if err := crdt.ApplyUpdateV1(doc, fx.YjsUpdateV1, nil); err != nil {
					t.Fatalf("apply the browser update of fixture %s: %v", fx.Name, err)
				}
				dropUnsetKeysReadAndCreatedAtOnce(t, doc, tc.version)
				docs[i] = doc
			}
			restore, err := UseManifestForTest(manifestAsOf(t, tc.version))
			if err != nil {
				t.Fatalf("install manifest at version %d: %v", tc.version, err)
			}
			t.Cleanup(restore)
			for i, fx := range holding {
				if _, err := Read(docs[i].GetXmlFragment("prosemirror")); err != nil {
					t.Errorf("version %d reading fixture %s: %v", tc.version, fx.Name, err)
				}
			}
		})
	}
}

// dropUnsetKeysReadAndCreatedAtOnce takes out of doc each unset key of a typed block's attribute
// that the installed manifest reads and creates from one version past version: the key a page of
// that version puts on every block of the type it makes, which the page admission, not a staged
// release, keeps from a build of version. A staged attribute's key, and any key holding a value,
// stays.
func dropUnsetKeysReadAndCreatedAtOnce(t *testing.T, doc *crdt.Doc, version int) {
	t.Helper()
	type unsetKey struct {
		element *crdt.YXmlElement
		name    string
	}
	var unset []unsetKey
	var walk func(*crdt.YXmlFragment)
	walk = func(fragment *crdt.YXmlFragment) {
		for _, child := range fragment.Children() {
			element, ok := child.(*crdt.YXmlElement)
			if !ok {
				continue
			}
			for name, value := range element.GetAttributeValues() {
				versions, declared := Element{Kind: AttributeElement, Block: element.NodeName, Name: name}.Versions()
				if value == nil && declared && versions.Since == versions.CreatableSince && versions.Since > version {
					unset = append(unset, unsetKey{element: element, name: name})
				}
			}
			walk(&element.YXmlFragment)
		}
	}
	walk(doc.GetXmlFragment("prosemirror"))
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		for _, key := range unset {
			key.element.DeleteAttribute(txn, key.name)
		}
		return nil
	}); err != nil {
		t.Fatalf("take out the unset keys of attributes read and created at once past version %d: %v", version, err)
	}
}
