package pmdoc

import "testing"

// Each tree needs a spelling no search before finalResorts tried: a fused run
// between punctuation and a letter, a reordered mark run kept despite fusing,
// references required on both sides, or a code fence sized to its own span.
func TestTheWriterSpellsTreesNoEarlierSpellingReadsBack(t *testing.T) {
	t.Parallel()
	for _, markdown := range []string{
		"*(***&#120;*y***",
		"*&#120;***)**",
		"*&#32;***&#120;**",
		"***.**&#32;***.**",
		"&#120;*&#120;***(**",
		"*`x`*&#120;",
		"` `*`` ` ``*",
	} {
		doc, err := Parse(markdown + "\n")
		if err != nil {
			t.Fatalf("Parse(%q) = %v", markdown, err)
		}
		if deepest := deepestWholeSpelling(asWritten(doc).Children[0].Children, false); deepest != 0 {
			t.Errorf("an earlier spelling writes %q under %d readers, want none: the tree proves nothing", markdown, deepest)
			continue
		}
		rendered, err := Render(doc)
		if err != nil {
			t.Errorf("Render(Parse(%q)) = %v", markdown, err)
			continue
		}
		if _, misread, refused, err := documentMisread(doc, nil); misread.reason != "" || refused != nil || err != nil {
			t.Errorf("%q rendered as %q, which reads back otherwise: %q, %v, %v", markdown, rendered, misread.reason, refused, err)
			continue
		}
		if _, err := ParseForWrite(rendered, nil); err != nil {
			t.Errorf("an upload of %q is refused: %v", rendered, err)
		}
		if rendered != markdown+"\n" {
			t.Errorf("Render(Parse(%q)) = %q, want %q", markdown, rendered, markdown+"\n")
		}
	}
}
