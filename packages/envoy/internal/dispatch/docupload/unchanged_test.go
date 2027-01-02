package docupload_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/docupload"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestAnUploadedParagraphIsUnchangedWhereItHoldsWhatTheLiveOneReadsAs(t *testing.T) {
	t.Parallel()
	text := func(words string, marks ...pmdoc.Mark) *pmdoc.Node {
		return &pmdoc.Node{Type: "text", Text: words, Marks: marks}
	}
	paragraph := func(children ...*pmdoc.Node) *pmdoc.Node {
		block := &pmdoc.Node{Type: "paragraph", Children: children}
		block.SetID("live")
		return block
	}
	address := "https://example.com/a"
	link := pmdoc.Mark{Type: "link", Attrs: pmdoc.MarkAttrs{Core: pmdoc.LinkAttrs{Href: pmdoc.Some(address)}}}
	underscored := pmdoc.Mark{Type: "strong", Attrs: pmdoc.MarkAttrs{Core: pmdoc.StrongAttrs{Marker: pmdoc.Some("_")}}}
	comment := pmdoc.Mark{Type: "proofComment", Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some("c1")}}}
	for _, test := range []struct {
		name      string
		live      *pmdoc.Node
		next      string
		unchanged bool
		asked     int
	}{
		{name: "the same words", live: paragraph(text("The words.")), next: "The words.", unchanged: true},
		{name: "a comment on a word", live: paragraph(text("The "), text("words", comment), text(".")), next: "The words.", unchanged: true},
		{name: "another word", live: paragraph(text("The words.")), next: "The other words."},
		{name: "a word less at the end", live: paragraph(text("The words stay.")), next: "The words"},
		{name: "a longer word", live: paragraph(text("The word stays.")), next: "The words stay."},
		{name: "a mark that the editor writes otherwise", live: paragraph(text("The "), text("words", underscored), text(".")), next: "The **words**.", unchanged: true, asked: 1},
		{name: "a word made bold", live: paragraph(text("The words.")), next: "The **words**.", asked: 1},
		{name: "a link of its own address", live: paragraph(text("See "), text(address, link), text(" today.")), next: "See " + address + " today.", unchanged: true},
		{name: "an address that the live block holds as text", live: paragraph(text("See " + address + " today.")), next: "See " + address + " today.", unchanged: true, asked: 1},
		{name: "a blank at the end", live: paragraph(text("The words. ")), next: "The words.", asked: 1},
		{name: "another place behind the words", live: paragraph(text("See "), text("this", link), text(".")), next: "See [this](https://example.com/b).", asked: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			read, err := pmdoc.Parse(test.next + "\n")
			if err != nil {
				t.Fatal(err)
			}
			codec := &counted{Codec: doctext.Go()}
			got, err := docupload.Unchanged(t.Context(), codec, read.Children[0], test.live)
			if err != nil || got != test.unchanged {
				t.Errorf("answers %t (%v), want %t", got, err, test.unchanged)
			}
			if want := pmdoc.UnchangedUploadedBlock(read.Children[0], test.live); got != want {
				t.Errorf("answers %t, and the Go copy's own comparison %t", got, want)
			}
			if len(codec.pieces) != test.asked {
				t.Errorf("read %d pieces, want %d", len(codec.pieces), test.asked)
			}
		})
	}
}
