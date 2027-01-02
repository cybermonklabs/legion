//go:build testhooks

package pmdoc

import (
	"strings"
	"testing"
)

// Not parallel: it reads the process total of scanned bytes.
func TestTheFenceOfCodeIsFoundInOneWalk(t *testing.T) {
	var value strings.Builder
	value.WriteString("a\n")
	for length := 1; length < 400; length++ {
		value.WriteString("b" + strings.Repeat("`", length))
	}
	value.WriteString("c\n")
	doc := synthDoc(paragraphOf(typedText(value.String(), Mark{Type: "inlineCode"})))
	before := ScanWork()
	if _, err := Render(doc); err != nil {
		t.Fatal(err)
	}
	if read := ScanWork() - before; read == 0 || read > 4*uint64(value.Len()) {
		t.Errorf("the fence of %d bytes of code reads %d bytes", value.Len(), read)
	}
}
