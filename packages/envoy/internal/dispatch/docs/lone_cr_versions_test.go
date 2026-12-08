package docs

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A version captured from the live room is written from the room's tree, and a browser peer can
// leave a carriage return that no line feed follows in that tree: in a text, a code span, a code
// block or inline HTML. pmdoc's readers of stored text read a raw lone CR as a line ending, so no
// such version stores one. A CR in a text is kept as a character reference, which every reader
// decodes to the CR the room holds; a CR in code or in raw HTML, where no reference is read, is
// stored as a line feed. SnapshotVersion and NamedVersion each write such a version, and each
// reader of stored text reads it as the text want spells it reads, block ids aside.
func TestLiveVersionsDoNotStoreLoneCR(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	service.settle = time.Hour
	actor := model.Actor{Kind: "user", ID: "alice"}
	for _, entry := range []struct {
		name, seed string
		edit       func(*pmdoc.Node) *pmdoc.Node
		want       string
	}{
		{"a paragraph", "a b\n", replaceRun("a b", "a\rb"), "a&#13;b\n"},
		{"a list item's paragraph", "- a b\n", replaceRun("a b", "a\rb"), "- a&#13;b\n"},
		{"a quote's paragraph", "> a b\n", replaceRun("a b", "a\rb"), "> a&#13;b\n"},
		{"a code span", "x `a b` y\n", replaceRun("a b", "a\rb"), "x `a\nb` y\n"},
		{"a list item's fenced code block", "- x\n\n  ```\n  a b\n  ```\n", replaceRun("a b", "a\rb"), "- x\n\n  ```\n  a\n  b\n  ```\n"},
		{"frontmatter", "---\ntitle: a b\n---\n\nBody.\n", replaceRun("a b", "a\rb"), "---\ntitle: a\nb\n---\n\nBody.\n"},
		{"a code block's language", "```go\nbody\n```\n", func(tree *pmdoc.Node) *pmdoc.Node {
			tree.Children[0].Attrs.Core = pmdoc.CodeBlockAttrs{Language: pmdoc.Some("g\ro")}
			return tree
		}, "```g\no\nbody\n```\n"},
		{"an empty code block's language", "```go\n```\n", func(tree *pmdoc.Node) *pmdoc.Node {
			tree.Children[0].Attrs.Core = pmdoc.CodeBlockAttrs{Language: pmdoc.Some("g\ro")}
			return tree
		}, "```g\no\n```\n"},
		{"a list item's code block language", "- x\n\n  ```go\n  body\n  ```\n", func(tree *pmdoc.Node) *pmdoc.Node {
			for _, node := range tree.Children[0].Children[0].Children {
				if node.Type == "code_block" {
					node.Attrs.Core = pmdoc.CodeBlockAttrs{Language: pmdoc.Some("g\ro")}
				}
			}
			return tree
		}, "- x\n\n  ```g\n  o\n  body\n  ```\n"},
		{"inline HTML", "x <!-- a b --> y\n", func(tree *pmdoc.Node) *pmdoc.Node {
			for _, node := range tree.Children[0].Children {
				if node.Type == "html" {
					node.Attrs.Core = pmdoc.HTMLAttrs{Value: pmdoc.Some("<!-- a\rb -->")}
				}
			}
			return tree
		}, "x <!-- a\nb --> y\n"},
	} {
		t.Run(entry.name, func(t *testing.T) {
			artifactID := createDocument(t, service.store, entry.seed)
			seedServiceText(t, service, artifactID, entry.seed)
			settleCurrentGeneration(t, service, artifactID)
			editLiveTree(t, service, artifactID, entry.edit)
			t.Run("SnapshotVersion", func(t *testing.T) {
				var snapshot VersionResult
				if err := joinedWrite(service, func(ctx context.Context) (err error) {
					snapshot, err = service.SnapshotVersion(ctx, artifactID, actor)
					return err
				}); err != nil {
					t.Fatalf("snapshot the live document: %v", err)
				}
				if !snapshot.Wrote {
					t.Fatal("the snapshot wrote no version of the edited document")
				}
				requireStoredWithoutLoneCR(t, storedVersionMarkdown(t, service.store, artifactID, snapshot.Version.Number), entry.want)
			})
			t.Run("NamedVersion", func(t *testing.T) {
				named, err := namedVersion(t, service, artifactID, "checkpoint", actor)
				if err != nil {
					t.Fatalf("name a version of the live document: %v", err)
				}
				requireStoredWithoutLoneCR(t, storedVersionMarkdown(t, service.store, artifactID, named.Version.Number), entry.want)
			})
		})
	}
}

// storedTextReaders are pmdoc's exported readers of stored text that answer a tree.
var storedTextReaders = []struct {
	name string
	read func(markdown string) (*pmdoc.Node, error)
}{
	{"Parse", pmdoc.Parse},
	{"ParseRendering", pmdoc.ParseRendering},
	{"ParseRenderingWithBlockIDs", func(markdown string) (*pmdoc.Node, error) {
		minted := 0
		return pmdoc.ParseRenderingWithBlockIDs(markdown, func() string {
			minted++
			return "minted-" + strconv.Itoa(minted)
		})
	}},
	{"ParseWithSourceStarts", func(markdown string) (*pmdoc.Node, error) {
		tree, _, err := pmdoc.ParseWithSourceStarts(markdown)
		return tree, err
	}},
}

// requireStoredWithoutLoneCR fails unless stored, the markdown a version stores, holds no carriage
// return that no line feed follows, and each of storedTextReaders reads it as the tree want reads
// as, block ids aside.
func requireStoredWithoutLoneCR(t *testing.T, stored, want string) {
	t.Helper()
	if strings.Contains(strings.ReplaceAll(stored, "\r\n", ""), "\r") {
		t.Errorf("the version stores a raw lone CR: %q", stored)
	}
	wanted, err := pmdoc.Parse(want)
	if err != nil {
		t.Fatalf("parse the wanted text %q: %v", want, err)
	}
	wantedJSON, _ := wanted.JSON()
	for _, reader := range storedTextReaders {
		tree, err := reader.read(stored)
		if err != nil {
			t.Errorf("%s refuses the stored %q: %v", reader.name, stored, err)
			continue
		}
		if !tree.Equal(wanted) {
			treeJSON, _ := tree.JSON()
			t.Errorf("%s reads the stored %q as %s, want %s, the reading of %q", reader.name, stored, treeJSON, wantedJSON, want)
		}
	}
}
