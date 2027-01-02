package pmdoctest

import (
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var StoredTextReaders = []struct {
	Name string
	Read func(markdown string) (*pmdoc.Node, error)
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
	{"ReadPiece", func(markdown string) (*pmdoc.Node, error) {
		read := pmdoc.ReadPiece(markdown, pmdoc.PieceForm{Stored: true, Whole: true})
		return &pmdoc.Node{Type: "doc", Children: read.Blocks}, read.Refused
	}},
}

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
	wantedJSON, _ := EncodeTokenJSON(wanted)
	for _, reader := range StoredTextReaders {
		tree, err := reader.Read(stored)
		if err != nil {
			t.Errorf("%s refuses the stored %q: %v", reader.Name, stored, err)
			continue
		}
		withoutBlockIDs(tree)
		if !tree.EqualOutsideServerState(wanted) {
			treeJSON, _ := EncodeTokenJSON(tree)
			t.Errorf("%s reads the stored %q as %s, want %s, the reading of %q", reader.Name, stored, treeJSON, wantedJSON, want)
		}
	}
}

func withoutBlockIDs(node *pmdoc.Node) {
	node.Attrs.BlockID = pmdoc.Attr[string]{}
	for _, child := range node.Children {
		withoutBlockIDs(child)
	}
}
