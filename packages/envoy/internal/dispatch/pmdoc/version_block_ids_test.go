package pmdoc

import (
	"bytes"
	"crypto/sha1"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The artifact a stamped version belongs to in this file, and another document's.
const (
	stampedArtifact = "f2b4a2a4-5a1f-4e4a-9d3b-6f5a0b9c1d2e"
	otherArtifact   = "0b0f9c6e-3d84-4a22-8c41-2f6d5e7a8b90"
)

// stampedPaths is the block id of every block of markdown, read as a past version and stamped for
// artifactID, by the block's path from the document: the indexes of the children walked to reach
// it, joined by dots. It answers the tree beside them, so a test can read one block's own content.
func stampedPaths(t *testing.T, artifactID, markdown string) (map[string]string, *Node) {
	t.Helper()
	tree := ReadForDisplay(markdown, DisplayVersion)
	if err := StampVersionBlockIDs(artifactID, tree); err != nil {
		t.Fatalf("stamp %q: %v", markdown, err)
	}
	ids := make(map[string]string)
	var walk func(node *Node, path string, root bool)
	walk = func(node *Node, path string, root bool) {
		if !root && !isInlineNodeType(node.Type) {
			id := node.ID()
			ids[path] = id
		}
		for index, child := range node.Children {
			step := strconv.Itoa(index)
			if path != "" {
				step = path + "." + step
			}
			walk(child, step, false)
		}
	}
	walk(tree, "", true)
	return ids, tree
}

// stampedIDs is stampedPaths' ids alone.
func stampedIDs(t *testing.T, artifactID, markdown string) map[string]string {
	t.Helper()
	ids, _ := stampedPaths(t, artifactID, markdown)
	return ids
}

// requireStampedID fails t unless the block at path holds want.
func requireStampedID(t *testing.T, what string, ids map[string]string, path, want string) {
	t.Helper()
	if got := ids[path]; got != want {
		t.Errorf("%s: the block at %s is %q, want %q", what, path, got, want)
	}
}

// nestedVersion is a document of every shape a block id stands on: a heading, a paragraph, a
// bullet list of two items, a quote holding a paragraph, a table of a header row and a row, and a
// callout the markdown names.
const nestedVersion = "# Head\n\nA paragraph.\n\n- One\n- Two\n\n> Quoted.\n\n" +
	"| Name | Value |\n| --- | --- |\n| a | 1 |\n\n" +
	":::callout{#note kind=\"note\" title=\"\"}\nKept.\n:::\n"

// A past version's blocks take ids derived from the artifact and their own content: the same ids
// at every stamp, one id to a block, the id the markdown writes where it writes one, and an id
// that follows a block's content and its rank among the blocks of that content rather than where
// the block stands.
func TestAVersionsBlocksTakeIDsDerivedFromTheArtifactAndTheirContent(t *testing.T) {
	t.Parallel()
	for _, held := range []struct {
		name  string
		check func(t *testing.T)
	}{
		{
			name: "every block holds one id, nested blocks, list items, table rows and cells included",
			check: func(t *testing.T) {
				ids, tree := stampedPaths(t, stampedArtifact, nestedVersion)
				var types []string
				Walk(tree, func(node *Node) bool {
					if node.Type != "doc" && !isInlineNodeType(node.Type) {
						types = append(types, node.Type)
					}
					return true
				})
				for _, want := range []string{"heading", "paragraph", "bullet_list", "list_item", "blockquote", "table", "table_row", "table_cell", "callout"} {
					if !slices.Contains(types, want) {
						t.Fatalf("the document holds no %s: %v", want, types)
					}
				}
				at := make(map[string]string, len(ids))
				for path, id := range ids {
					if id == "" {
						t.Errorf("the block at %s holds no id", path)
						continue
					}
					if other, repeated := at[id]; repeated {
						t.Errorf("the blocks at %s and %s both hold %q", other, path, id)
						continue
					}
					at[id] = path
				}
				again := stampedIDs(t, stampedArtifact, nestedVersion)
				for path, id := range ids {
					requireStampedID(t, "the second stamp", again, path, id)
				}
			},
		},
		{
			name: "a written id is kept",
			check: func(t *testing.T) {
				ids := stampedIDs(t, stampedArtifact, ":::callout{#note kind=\"note\" title=\"\"}\nKept.\n:::\n")
				requireStampedID(t, "a typed block the markdown names", ids, "0", "note")
			},
		},
		{
			name: "one id written on two blocks: the first keeps it, the second takes a derived id",
			check: func(t *testing.T) {
				const repeated = ":::callout{#region kind=\"note\" title=\"\"}\nEast.\n:::\n\n" +
					":::callout{#region kind=\"note\" title=\"\"}\nWest.\n:::\n"
				ids := stampedIDs(t, stampedArtifact, repeated)
				requireStampedID(t, "the first holder", ids, "0", "region")
				if ids["1"] == "" || ids["1"] == "region" {
					t.Errorf("the second holder is %q, want an id of its own", ids["1"])
				}
				requireStampedID(t, "the second holder at the second stamp", stampedIDs(t, stampedArtifact, repeated), "1", ids["1"])
			},
		},
		{
			name: "two blocks of equal content take ranks 0 and 1",
			check: func(t *testing.T) {
				twice := stampedIDs(t, stampedArtifact, "Same.\n\nSame.\n\nTail.\n")
				if twice["0"] == twice["1"] {
					t.Fatalf("the two equal paragraphs both hold %q", twice["0"])
				}
				once := stampedIDs(t, stampedArtifact, "Same.\n\nTail.\n")
				requireStampedID(t, "rank 0 of one paragraph of that content", once, "0", twice["0"])
			},
		},
		{
			name: "a moved block keeps its id",
			check: func(t *testing.T) {
				before := stampedIDs(t, stampedArtifact, "A.\n\nB.\n\nC.\n")
				after := stampedIDs(t, stampedArtifact, "B.\n\nA.\n\nC.\n")
				requireStampedID(t, "the paragraph that moved", after, "1", before["0"])
				requireStampedID(t, "the paragraph it moved past", after, "0", before["1"])
				requireStampedID(t, "the paragraph that did not move", after, "2", before["2"])
			},
		},
		{
			name: "the first of two equal paragraphs deleted: the one left takes rank 0's id",
			check: func(t *testing.T) {
				before := stampedIDs(t, stampedArtifact, "Same.\n\nSame.\n\nTail.\n")
				after := stampedIDs(t, stampedArtifact, "Same.\n\nTail.\n")
				requireStampedID(t, "the paragraph left", after, "0", before["0"])
			},
		},
		{
			name: "a changed block takes a new id",
			check: func(t *testing.T) {
				before := stampedIDs(t, stampedArtifact, "A.\n\nTail.\n")
				after := stampedIDs(t, stampedArtifact, "A, reworded.\n\nTail.\n")
				if after["0"] == before["0"] {
					t.Errorf("the reworded paragraph keeps %q", after["0"])
				}
				requireStampedID(t, "the paragraph beside it", after, "1", before["1"])
			},
		},
		{
			name: "a list with one changed item takes a new id and its unchanged items keep theirs",
			check: func(t *testing.T) {
				before := stampedIDs(t, stampedArtifact, "- One\n- Two\n- Three\n")
				after := stampedIDs(t, stampedArtifact, "- One\n- Two, reworded\n- Three\n")
				if after["0"] == before["0"] {
					t.Errorf("the list whose item changed keeps %q", after["0"])
				}
				requireStampedID(t, "the first item", after, "0.0", before["0.0"])
				requireStampedID(t, "the first item's paragraph", after, "0.0.0", before["0.0.0"])
				requireStampedID(t, "the third item", after, "0.2", before["0.2"])
				if after["0.1"] == before["0.1"] {
					t.Errorf("the item that changed keeps %q", after["0.1"])
				}
			},
		},
		{
			name: "another artifact id gives none of the same derived ids",
			check: func(t *testing.T) {
				mine := stampedIDs(t, stampedArtifact, nestedVersion)
				theirs := stampedIDs(t, otherArtifact, nestedVersion)
				for path, id := range mine {
					if id == "note" {
						requireStampedID(t, "the typed block of the other artifact", theirs, path, "note")
						continue
					}
					if theirs[path] == id {
						t.Errorf("the block at %s holds %q under both artifacts", path, id)
					}
				}
			},
		},
		{
			name: "a typed block whose written id is another block's derived id keeps it, and that block takes its next try",
			check: func(t *testing.T) {
				const plain = "A paragraph.\n\n:::callout{#note kind=\"note\" title=\"\"}\nKept.\n:::\n"
				derived := stampedIDs(t, stampedArtifact, plain)["0"]
				if derived == "" {
					t.Fatal("the paragraph took no derived id")
				}
				written := "A paragraph.\n\n:::callout{#" + derived + " kind=\"note\" title=\"\"}\nKept.\n:::\n"
				ids, tree := stampedPaths(t, stampedArtifact, written)
				requireStampedID(t, "the typed block naming the derived id", ids, "1", derived)
				_, digests, err := blockDigests(tree.Children[0])
				if err != nil {
					t.Fatalf("read the paragraph's content: %v", err)
				}
				requireStampedID(t, "the paragraph whose first try the typed block holds", ids, "0",
					derivedBlockID(sha1.New(), stampedArtifact, digests[0], 0, 1))
			},
		},
		{
			name: "a stamp never writes into the encoded bytes it was given",
			check: func(t *testing.T) {
				encoded, err := json.Marshal(ReadForDisplay(nestedVersion, DisplayVersion).toDisplayJSON())
				if err != nil {
					t.Fatalf("encode the display tree: %v", err)
				}
				kept := bytes.Clone(encoded)
				stamped, err := VersionDisplayTree(stampedArtifact, encoded)
				if err != nil {
					t.Fatalf("stamp the encoded tree: %v", err)
				}
				if !bytes.Equal(encoded, kept) {
					t.Errorf("the stamp wrote into the bytes it was given:\n\t%s\nwant\n\t%s", encoded, kept)
				}
				if !strings.Contains(string(stamped), `"blockId"`) || bytes.Equal(stamped, kept) {
					t.Errorf("the stamped tree is\n\t%s\nwant the same tree with every block named", stamped)
				}
			},
		},
		{
			name: "a derived id is the one the version's naming fixed for good",
			check: func(t *testing.T) {
				// A reader may have written a derived id down, so a change to how a block's
				// content is named, which gives every block of every version another id, fails
				// here. The id is the list's: its own encoding and its children's digests,
				// three levels deep, with an attribute and a mark among them.
				ids := stampedIDs(t, stampedArtifact, "- One **two**\n")
				requireStampedID(t, "the list of one item holding a strong word", ids, "0", "18d141af-69e4-5568-a150-c54cb5f16fd7")
			},
		},
		{
			name: "a derived id names the block's canonical content: names in order, one form for each number",
			check: func(t *testing.T) {
				// An item of an ordered list starting at 3, whose paragraph links a word and holds
				// an attribute map no markdown writes, its names out of order and its number of
				// either type. The digest of a block reads each node's canonical bytes, a zero
				// byte and its children's digests (blockDigests), so these bytes and the id are
				// what the name of a past version's block holds, fixed for good.
				want := []string{
					`{"type":"ordered_list","attrs":{"order":3}}`,
					`{"type":"list_item","attrs":{"spread":false}}`,
					`{"type":"paragraph","attrs":{"zz":{"a":1.5,"b":2}}}`,
					`{"type":"text","text":"See "}`,
					`{"type":"text","text":"note","marks":[{"type":"link","attrs":{"href":"https://notes.example/n","title":"Note"}}]}`,
				}
				for _, number := range []any{int64(2), float64(2)} {
					tree := ReadForDisplay("3. See [note](https://notes.example/n \"Note\")\n", DisplayVersion)
					tree.Children[0].Children[0].Children[0].Attrs.carried = carriedAttrs{"zz": map[string]any{"b": number, "a": 1.5}}
					var got []string
					Walk(tree.Children[0], func(node *Node) bool {
						content, err := node.canonicalContent()
						if err != nil {
							t.Fatalf("encode a %s: %v", node.Type, err)
						}
						got = append(got, string(content))
						return true
					})
					if !slices.Equal(got, want) {
						t.Errorf("with the number a %T, the canonical bytes are\n\t%s\nwant\n\t%s", number, strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
					}
					if err := StampVersionBlockIDs(stampedArtifact, tree); err != nil {
						t.Fatalf("stamp: %v", err)
					}
					const pinned = "22e46ec4-1a43-541d-b783-58906e7e206d"
					if id := tree.Children[0].Children[0].ID(); id != pinned {
						t.Errorf("with the number a %T, the list item is %q, want %q", number, id, pinned)
					}
				}
			},
		},
	} {
		t.Run(held.name, func(t *testing.T) {
			t.Parallel()
			held.check(t)
		})
	}
}
