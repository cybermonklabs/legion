// Package uploadtest holds uploads of documents, each beside the text that Dispatch stores for it.
// A reader that reads only the changed parts of an upload stores that text too, so each upload also
// says how far such a reader has to reach.
package uploadtest

import (
	_ "embed"
	"encoding/json"
	"testing"
)

//go:embed testdata/uploads.json
var uploads []byte

// Need is the least that a reader of an upload's changed blocks has to know beyond those blocks and
// one neighbour on each side. Of a table it reads the changed rows, with one row on each side, under
// the table's first two lines. A later Need holds the earlier ones.
type Need string

const (
	// Nothing is a change whose blocks read the same alone as in the document.
	Nothing Need = "nothing"
	// Place is a change whose blocks read otherwise as the start of a document.
	Place Need = "place"
	// Footnotes is a change whose blocks name a footnote that stands outside them.
	Footnotes Need = "footnotes"
	// More is a change that needs further blocks, or the whole document.
	More Need = "more"
)

// Needs holds each Need, the least first.
var Needs = []Need{Nothing, Place, Footnotes, More}

// Upload is one upload over a stored document. Document is the text that Dispatch stores for
// Uploaded. Where Dispatch refuses the upload, Document is empty, Refusal is the reason, and Needs is
// More, since the reason comes from the whole text.
type Upload struct {
	Name     string `json:"name"`
	Stored   string `json:"stored"`
	Uploaded string `json:"uploaded"`
	Document string `json:"document,omitempty"`
	Refusal  string `json:"refusal,omitempty"`
	Needs    Need   `json:"needs"`
}

// Uploads returns every upload of testdata/uploads.json.
func Uploads(t testing.TB) []Upload {
	t.Helper()
	var all []Upload
	if err := json.Unmarshal(uploads, &all); err != nil {
		t.Fatalf("decode testdata/uploads.json: %v", err)
	}
	return all
}
