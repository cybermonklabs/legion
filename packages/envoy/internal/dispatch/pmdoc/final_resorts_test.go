package pmdoc

import "testing"

// Each tree is one pmdoc's own writer could spell only in its last resorts: a fused run between
// punctuation and a letter, a reordered mark run kept despite fusing, references required on both
// sides, or a code fence sized to its own span.
func TestTheWriterSpellsTreesNoEarlierSpellingReadsBack(t *testing.T) {
	t.Parallel()
	// Each row is a tree's markdown and the writer's spelling of that tree.
	for _, test := range []struct{ markdown, want string }{
		{"*(***&#120;*y***", "*(***&#x78;*y***"},
		{"*&#120;***)**", "*&#x78;***)**"},
		{"*&#32;***&#120;**", "*&#x20;***&#x78;**"},
		{"***.**&#32;***.**", "***.**&#x20;***.**"},
		{"&#120;*&#120;***(**", "&#x78;*&#x78;***(**"},
		{"*`x`*&#120;", "*`x`*&#x78;"},
		{"` `*`` ` ``*", "` `*`` ` ``*"},
	} {
		markdown := test.markdown
		doc, err := Parse(markdown + "\n")
		if err != nil {
			t.Fatalf("Parse(%q) = %v", markdown, err)
		}
		rendered, err := Render(doc)
		if err != nil {
			t.Errorf("Render(Parse(%q)) = %v", markdown, err)
			continue
		}
		if _, misread, refused, err := documentMisread(doc); misread.reason != "" || refused != nil || err != nil {
			t.Errorf("%q rendered as %q, which reads back otherwise: %q, %v, %v", markdown, rendered, misread.reason, refused, err)
			continue
		}
		if _, err := ParseForWrite(rendered, nil); err != nil {
			t.Errorf("an upload of %q is refused: %v", rendered, err)
		}
		if rendered != test.want+"\n" {
			t.Errorf("Render(Parse(%q)) = %q, want %q", markdown, rendered, test.want+"\n")
		}
	}
}
