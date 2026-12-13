package docs

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestEscapedMarkerExampleKeepsBackticksInsideOneCodeSpan(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		with  string
		width int
		want  string
	}{
		{"- use `config`", 2, "\\- use `config`"},
		{"3. end`", 3, "3\\. end`"},
		{"  + ``x``", 4, "  \\+ ``x``"},
	} {
		written, err := escapedMarkerExample(row.with, row.width)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := pmdoc.Parse(written)
		if err != nil {
			t.Fatal(err)
		}
		if len(doc.Children) != 1 || len(doc.Children[0].Children) != 1 {
			t.Fatalf("example %q reads as %#v; want one code span", written, doc)
		}
		node := doc.Children[0].Children[0]
		if node.Type != "text" || node.Text != row.want || len(node.Marks) != 1 || node.Marks[0].Type != "inlineCode" {
			t.Errorf("example %q reads as %#v; want code %q", written, node, row.want)
		}
	}
}
