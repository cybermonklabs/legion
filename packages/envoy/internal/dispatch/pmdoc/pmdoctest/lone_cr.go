package pmdoctest

import (
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// StoredTextReaders are pmdoc's exported readers of stored text that answer a tree, each under its
// name: Parse, ParseRendering, ParseRenderingWithBlockIDs with a mint that counts the ids it gives,
// and ParseWithSourceStarts with its source starts dropped. RequireStoredWithoutLoneCR reads a
// stored text with each of them.
var StoredTextReaders = []struct {
	Name string
	Read func(markdown string) (*pmdoc.Node, error)
}{
	{"Parse", pmdoc.Parse},
	{"ParseRendering", pmdoc.ParseRendering},
	{"ParseRenderingWithBlockIDs", func(markdown string) (*pmdoc.Node, error) {
		minted := 0
		return pmdoc.ParseRenderingWithBlockIDs(markdown, nil, func() string {
			minted++
			return "minted-" + strconv.Itoa(minted)
		})
	}},
	{"ParseWithSourceStarts", func(markdown string) (*pmdoc.Node, error) {
		tree, _, err := pmdoc.ParseWithSourceStarts(markdown)
		return tree, err
	}},
}

// RequireStoredWithoutLoneCR fails t unless stored, the markdown a version stores, holds no carriage
// return that no line feed follows, and each of StoredTextReaders reads it as the tree pmdoc.Parse
// reads want as. The two trees are compared with their block ids taken off and with
// pmdoc.Node.EqualOutsideServerState, so the server's own attributes of a typed block are set
// aside too: settlement writes an ask block's state into the version it writes after the write's
// own.
func RequireStoredWithoutLoneCR(t testing.TB, stored, want string) {
	t.Helper()
	if strings.Contains(strings.ReplaceAll(stored, "\r\n", ""), "\r") {
		t.Errorf("the version stores a raw lone CR: %q", stored)
	}
	wanted, err := pmdoc.Parse(want)
	if err != nil {
		t.Fatalf("parse the wanted text %q: %v", want, err)
	}
	withoutBlockIDs(wanted)
	wantedJSON, _ := wanted.JSON()
	for _, reader := range StoredTextReaders {
		tree, err := reader.Read(stored)
		if err != nil {
			t.Errorf("%s refuses the stored %q: %v", reader.Name, stored, err)
			continue
		}
		withoutBlockIDs(tree)
		if !tree.EqualOutsideServerState(wanted) {
			treeJSON, _ := tree.JSON()
			t.Errorf("%s reads the stored %q as %s, want %s, the reading of %q", reader.Name, stored, treeJSON, wantedJSON, want)
		}
	}
}

// withoutBlockIDs takes every block id off node and the nodes under it.
func withoutBlockIDs(node *pmdoc.Node) {
	node.Attrs.BlockID = pmdoc.Attr[string]{}
	for _, child := range node.Children {
		withoutBlockIDs(child)
	}
}
