package pmdoc

import (
	"fmt"
	"math/rand/v2"
	"testing"
)

func TestALayoutRecordReadsBackAsWhatItWasMadeOf(t *testing.T) {
	t.Parallel()
	docs := []*Node{generatedDocument(t, 400<<10), documentOfSpans()}
	for _, corpus := range corpusMarkdown(t) {
		if doc, err := Parse(corpus.markdown); err == nil {
			docs = append(docs, doc)
		}
	}
	editor := &blockEditor{t: t, random: rand.New(rand.NewPCG(7430, 57))}
	docs = append(docs, joinedCorpora(t, editor.mint)...)
	for range 50 {
		docs = append(docs, parsedDoc(t, footnotedMarkdown(editor.random)))
	}
	recorded, blocks, bytes, refused, read := 0, 0, 0, 0, 0
	for index, doc := range docs {
		EnsureBlockIDs(doc)
		markdown, offsets, layout, err := RenderWithLayout(doc)
		if err != nil {
			continue
		}
		record := layout.Record(doc, offsets)
		if (record != nil) != layout.incremental {
			t.Errorf("document %d: a record %t of a layout that a splice can go on from %t", index, record != nil, layout.incremental)
		}
		if record == nil {
			continue
		}
		recorded, blocks, bytes = recorded+1, blocks+len(offsets), bytes+len(record)
		gotOffsets, got, ok := ReadLayoutRecord(record, doc, markdown)
		if !ok || !layoutsEqual(got, layout) || !offsetsEqual(gotOffsets, offsets) || layoutSize(got) != layoutSize(layout) {
			t.Errorf("document %d: the record reads back as %+v with %+v, %t, the rendering answered %+v with %+v", index, got, gotOffsets, ok, layout, offsets)
		}
		for range 20 {
			at := editor.random.IntN(len(record))
			if _, _, ok := ReadLayoutRecord(record[:at], doc, markdown); ok {
				t.Errorf("document %d: the first %d bytes of the record of %d read back", index, at, len(record))
			}
			damaged := append([]byte{}, record...)
			damaged[at] ^= byte(1 + editor.random.IntN(255))
			offsets, _, ok := ReadLayoutRecord(damaged, doc, markdown)
			if !ok {
				refused++
				continue
			}
			read++
			for _, offset := range offsets {
				if offset.From < 0 || offset.To < offset.From || offset.To > len(markdown) {
					t.Fatalf("document %d: with byte %d damaged, a block stands at %d to %d of a text of %d", index, at, offset.From, offset.To, len(markdown))
				}
			}
		}
	}
	t.Logf("%d of %d documents have a record, %d blocks in %d bytes; of the damaged records %d are refused and %d read", recorded, len(docs), blocks, bytes, refused, read)
	if recorded < len(docs)/2 {
		t.Error("too few documents have a record")
	}
}

func documentOfSpans() *Node {
	row := func(kind string, cells ...*Node) *Node { return &Node{Type: kind, Children: cells} }
	cell := func(kind, text string, span int) *Node {
		return &Node{Type: kind, Attrs: Attrs{Core: TableCellAttrs{Alignment: Null[string](), Colspan: Some(float64(span)), Colwidth: Null[[]float64](), Rowspan: Some(float64(span))}}, Children: []*Node{paragraph(text)}}
	}
	doc := &Node{Type: "doc"}
	for index := range 3 {
		doc.Children = append(doc.Children, paragraph(fmt.Sprintf("Before %d.", index)), &Node{Type: "table", Children: []*Node{
			row("table_header_row", cell("table_header", "h", 1)),
			row("table_row", cell("table_cell", "spans", 2+index)),
			row("table_row", cell("table_cell", "c", 1)),
		}})
	}
	return doc
}
