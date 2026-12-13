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

func TestFragmentReadsHTMLInItsInlineContext(t *testing.T) {
	t.Parallel()
	inline, err := ReadInlineSyntax("<b> ")
	if err != nil {
		t.Fatal(err)
	}
	document, err := ReadSyntax("<details>\ntext\n</details>")
	if err != nil {
		t.Fatal(err)
	}
	if len(inline.Children) != 1 || inline.Children[0].Type != "paragraph" {
		t.Fatalf("inline syntax = %+v", inline)
	}
	if len(document.Children) != 1 || document.Children[0].Type != "html" {
		t.Fatalf("document syntax = %+v", document)
	}
}
