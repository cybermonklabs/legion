package pmdoc

import (
	"bytes"
	"crypto/sha256"
)

// ReaderVersion numbers what this build's reader answers for a text. A reading that another
// version stored says nothing to this build, so a change of any answer or count raises it.
const ReaderVersion = 1

// StoredReading is a TextReading in the values that a store keeps, with what it holds for: the
// SHA-256 of the text, the Digest of the block schema and the ReaderVersion it was made with. Of
// turns it back into a TextReading.
type StoredReading struct {
	TextSHA256             []byte
	SchemaDigest           string
	ReaderVersion          int
	Elements, Nodes, Cells int
}

// StoredReading is the reading that l holds of markdown, the text that l was made with. It is false
// where l holds none.
func (l *Layout) StoredReading(markdown string) (StoredReading, bool) {
	if l == nil || !l.reading.known {
		return StoredReading{}, false
	}
	sum := sha256.Sum256([]byte(markdown))
	counts := l.reading.counts
	return StoredReading{
		TextSHA256: sum[:], SchemaDigest: l.reading.schema.Digest(), ReaderVersion: ReaderVersion,
		Elements: counts.elements, Nodes: counts.nodes, Cells: counts.cells,
	}, true
}

// Of is the reading that s stored, where it is one that this build would make of markdown under the
// served schema, and the zero TextReading otherwise. Two documents can render to one text that only
// one of them reads back as, so the caller must know that markdown is of the document s was made of.
func (s StoredReading) Of(markdown string) TextReading {
	schema := ServedSchema()
	if s.ReaderVersion != ReaderVersion || s.SchemaDigest != schema.Digest() {
		return TextReading{}
	}
	if sum := sha256.Sum256([]byte(markdown)); !bytes.Equal(s.TextSHA256, sum[:]) {
		return TextReading{}
	}
	return readingOf(schema, markdown, textCounts{elements: s.Elements, nodes: s.Nodes, cells: s.Cells})
}
