package pmdoc

import "testing"

func TestFragmentKeepsAttentionTheEngineReadsInsideALinkDestination(t *testing.T) {
	t.Parallel()
	balanced(t, "Read [label](a*b) then", "Read [label](a*b) then")
	balanced(t, "Read [label](a`b) then", "Read [label](a`b) then")
}

func TestFragmentKeepsOnlyAttentionTheEngineLeftUnmatched(t *testing.T) {
	t.Parallel()
	balanced(t, "a***b**c* tail", "a***b**c* tail")
	balanced(t, "😀 **unfinished", "😀 unfinished")
}

func TestFragmentTailProbeLeavesNonLinksUntouched(t *testing.T) {
	t.Parallel()
	for _, fragment := range []string{
		"a](b c d",
		"x] y (z)",
		"a][r]",
		"a] [r]",
		"docs](https://example.com/do",
		"](b c d",
	} {
		balanced(t, fragment, fragment)
	}
}

func TestFragmentReadsHTMLInItsInlineContext(t *testing.T) {
	t.Parallel()
	const source = "<b> "
	inline, err := ReadInlineSyntax(source)
	if err != nil {
		t.Fatal(err)
	}
	document, err := ReadSyntax(source)
	if err != nil {
		t.Fatal(err)
	}
	if len(inline.Children) != 1 || inline.Children[0].Type != "paragraph" || len(inline.Children[0].Children) == 0 {
		t.Fatalf("inline syntax = %+v", inline)
	}
	inlineHTML := inline.Children[0].Children[0]
	if inlineHTML.Type != "html" || inlineHTML.From != 0 || inlineHTML.To != 3 || inlineHTML.Value == nil || *inlineHTML.Value != "<b>" {
		t.Fatalf("inline html = %+v, want tag [0,3)", inlineHTML)
	}
	if len(document.Children) != 1 || document.Children[0].Type != "paragraph" || len(document.Children[0].Children) != 1 {
		t.Fatalf("document syntax = %+v", document)
	}
	docHTML := document.Children[0].Children[0]
	if docHTML.Type != "html" || docHTML.From != 0 || docHTML.To != 4 || docHTML.Value == nil || *docHTML.Value != "<b> " {
		t.Fatalf("document html = %+v, want flow html [0,4)", docHTML)
	}
}
