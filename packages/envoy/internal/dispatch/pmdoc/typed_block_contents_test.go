package pmdoc

import (
	"strings"
	"testing"
)

// Each container directive's content is cut from its fence lines as the parser read them: a
// block's lines between its opening line and its closing fence, the line ending before the fence
// left out; a directive nested in another, at its own place; an empty block, an empty range at the
// line after its opening; a block no fence closes, its lines to its end as the parser reads it; and
// with CR LF line endings, each offset into the bytes stored.
func TestTypedBlockContentsAreCutFromTheParsersFenceLines(t *testing.T) {
	for _, tc := range []struct {
		name, markdown string
		want           []string
	}{
		{name: "a plan task", markdown: ":::plan_task{#a steps=\"implementer\"}\nDo the change.\n\nThen check it.\n:::\n",
			want: []string{"Do the change.\n\nThen check it."}},
		{name: "a check in a callout", markdown: "::::callout{kind=\"note\"}\nBefore.\n\n:::check{#k1}\nIt holds.\n:::\n::::\n",
			want: []string{"Before.\n\n:::check{#k1}\nIt holds.\n:::", "It holds."}},
		{name: "an empty block", markdown: ":::plan_task{#e}\n:::\n", want: []string{""}},
		{name: "a block no fence closes", markdown: "Intro.\n\n:::plan_task{#u}\nStill open.\n", want: []string{"Still open.\n"}},
		{name: "CR LF line endings", markdown: ":::plan_task{#c}\r\nOne.\r\nTwo.\r\n:::\r\n", want: []string{"One.\r\nTwo."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			contents, err := TypedBlockContents(tc.markdown)
			if err != nil {
				t.Fatalf("TypedBlockContents = %v", err)
			}
			if len(contents) != len(tc.want) {
				t.Fatalf("TypedBlockContents = %+v, want %d directives", contents, len(tc.want))
			}
			for index, content := range contents {
				got := tc.markdown[content.From:content.To]
				t.Logf("directive %d at %d holds %d to %d: %q", index, content.Block, content.From, content.To, got)
				if got != tc.want[index] {
					t.Errorf("directive %d holds %q, want %q", index, got, tc.want[index])
				}
				if !strings.HasPrefix(tc.markdown[content.Block:], ":::") {
					t.Errorf("directive %d starts at %d, at %q, want its opening line", index, content.Block, tc.markdown[content.Block:])
				}
			}
		})
	}
}
