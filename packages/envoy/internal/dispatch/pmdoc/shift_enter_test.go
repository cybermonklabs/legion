package pmdoc

import (
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

// One Shift-Enter at the end of a paragraph in the browser editor, with nothing typed after it,
// leaves the room's live document holding that paragraph with a hard break at its end, and this
// build writes the document read from it as the person sees it: the bytes the markdown had before
// the keystroke, no backslash, and the list as tight as it was (INFRA-4345 R23). The keydown goes
// to the editor proof-editor's headless harness builds (tests/marks-editor.ts), through
// gen/shift-enter.ts, whose answer testdata/engine-answers.json records as the update the Y.Doc
// then holds (shiftEnterInTheEditor); it is read here with pmdoc.Read, as a room's settlement
// reads it.
// The row requires the paragraph's last node to be a hard break, the editor's own shape, so it
// cannot pass on a tree without one. At main fa7a102e each of these wrote a backslash
// (dispatch://INFRA-4345/comment/1bac8c6c-2d68-4623-8e24-208f767b406d).
func TestAShiftEnterInTheEditorStoresNoBackslash(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, markdown, at, text string
	}{
		{"a plain paragraph", "Hello world\n", "last", "Hello world"},
		{"the last item of a tight list", "- one\n- two\n", "last", "two"},
		{"the first item of a tight list", "- one\n- two\n", "first", "one"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			live := crdt.New()
			if err := crdt.ApplyUpdateV1(live, shiftEnterInTheEditor(t, row.markdown, row.at), nil); err != nil {
				t.Fatalf("apply the editor's update: %v", err)
			}
			tree, err := Read(live.GetXmlFragment("prosemirror"))
			if err != nil {
				t.Fatalf("read the editor's document: %v", err)
			}
			if !paragraphEndsInHardBreak(tree, row.text) {
				read, _ := tree.JSON()
				t.Fatalf("the editor's document holds no paragraph %q ending in a hard break, so this row reads nothing of R23: %s", row.text, read)
			}
			rendered, err := Render(tree)
			if err != nil {
				t.Fatalf("render the editor's document: %v", err)
			}
			if rendered != row.markdown {
				t.Errorf("rendered %q, want %q: the break the Shift-Enter left is written as nothing", rendered, row.markdown)
			}
		})
	}
}

// paragraphEndsInHardBreak reports whether a paragraph of doc whose text is text ends in a hard
// break.
func paragraphEndsInHardBreak(doc *Node, text string) bool {
	if doc.Type == "paragraph" {
		last := len(doc.Children) - 1
		return last >= 0 && doc.Children[last].Type == "hardbreak" && strings.TrimSpace(TextContent(doc)) == text
	}
	for _, child := range doc.Children {
		if paragraphEndsInHardBreak(child, text) {
			return true
		}
	}
	return false
}
