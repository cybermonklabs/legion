package pmdoc

import (
	"fmt"
	"testing"
)

// A lazy continuation line remains part of its code span regardless of the number of digits in
// the list marker. A paragraph-change probe must not mistake its stand-in list item for code.
func TestCodeSpanInAWideOrderedItemKeepsAHarmlessLineEnding(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		order int
		code  string
	}{
		{9999, "b\n(c)"},
		{10000, "b\n(c)"},
		{10000, "b\nc"},
	} {
		t.Run(fmt.Sprintf("%d-%q", row.order, row.code), func(t *testing.T) {
			source := fmt.Sprintf("%d. a `%s`\n", row.order, row.code)
			tree, err := Parse(source)
			if err != nil {
				t.Fatal(err)
			}
			written, err := Render(tree)
			if err != nil {
				t.Fatal(err)
			}
			if written != source {
				t.Fatalf("Render() = %q, want the source's bytes %q, whose harmless line ending stays", written, source)
			}
			back, err := Parse(written)
			if err != nil {
				t.Fatal(err)
			}
			if !back.Equal(tree) {
				t.Fatalf("the code in %q did not read back unchanged", written)
			}
		})
	}
}
