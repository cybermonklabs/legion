package pmdoc

import "testing"

// Each tree here holds a letter beside a delimiter run whose flanking decides how it reads back:
// `a*_*` and `*_*a`, where the `*` beside the letter would open or close a run if written as it
// stands, and `a*~*`, `*~*a` and the text `~a~~`, where a `~` run beside a `*` run pairs with a
// `~` run of either length. Render writes each so that it reads back as its tree.
func TestRenderReadsBackUnderEveryReaderASkipCouldMiss(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		doc  *Node
		want string
	}{
		{"flanking read of a*_*", parsedDoc(t, "a*_*"), "&#x61;*\\_*\n"},
		{"flanking read of *_*a", parsedDoc(t, "*_*a"), "*\\_*&#x61;\n"},
		{"stored read of a*~*", parsedDoc(t, "a*~*"), "&#x61;*\\~*\n"},
		{"stored read of *~*a", parsedDoc(t, "*~*a"), "*\\~*&#x61;\n"},
		{"stored read of the text ~a~~", &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: "~a~~"}}}}}, "\\~a\\~\\~\n"},
	}
	for _, test := range tests {
		if got, err := Render(test.doc); err != nil || got != test.want {
			t.Errorf("%s: Render = %q (%v), want %q", test.name, got, err, test.want)
		}
	}
}

func parsedDoc(t *testing.T, markdown string) *Node {
	t.Helper()
	doc, err := Parse(markdown)
	if err != nil {
		t.Fatalf("Parse(%q): %v", markdown, err)
	}
	return doc
}
