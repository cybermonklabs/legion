package pmdoc

import (
	"bytes"
	"cmp"
)

// ReadingRecord is a TextReading in the values that a store keeps, with what it holds for: the
// SHA-256 of the text, the Digest of the block schema and the number of the code that counted. Of
// turns it back into a TextReading.
type ReadingRecord struct {
	TextSHA256             []byte
	SchemaDigest           string
	RendererVersion        int
	Elements, Nodes, Cells int
}

// ReadingRecord is the reading that l holds of markdown, the text that l was made with. It is false
// where l holds none, and where no edit can start from it: an edit of a document with two footnotes
// of one label reads the whole text.
func (l *Layout) ReadingRecord(markdown string) (ReadingRecord, bool) {
	if l == nil || !l.reading.known || l.sharesFootnoteKeys() {
		return ReadingRecord{}, false
	}
	sum := TextSum(markdown)
	counts := l.reading.counts
	return ReadingRecord{
		TextSHA256: sum[:], SchemaDigest: l.reading.schema.Digest(), RendererVersion: cmp.Or(l.reading.reader, RendererVersion),
		Elements: counts.elements, Nodes: counts.nodes, Cells: counts.cells,
	}, true
}

// Of is the reading that r records, where it is one that the code with the number reader would make of
// markdown under the served schema, and the zero TextReading otherwise. Two documents can render to one text that only
// one of them reads back as, so the caller must know that markdown is of the document r was made of.
func (r ReadingRecord) Of(markdown string, reader int) TextReading {
	schema := ServedSchema()
	if r.RendererVersion != reader || r.SchemaDigest != schema.Digest() {
		return TextReading{}
	}
	if sum := TextSum(markdown); !bytes.Equal(r.TextSHA256, sum[:]) {
		return TextReading{}
	}
	return readingOf(schema, markdown, textCounts{elements: r.Elements, nodes: r.Nodes, cells: r.Cells}).CountedBy(reader)
}
