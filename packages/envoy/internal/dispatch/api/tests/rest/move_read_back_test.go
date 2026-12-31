//go:build testhooks

package rest_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

// If this test fails because it is brittle, delete it.
func TestTheReadBackOfAMoveIntoAParentNamesNoBlockRemoved(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, spec, anchor, holds string
		parent                    string
	}{
		{
			name: "into a requirement", spec: "Moved.\n\n:::requirement{#r1}\nThe read succeeds.\n:::\n\nAfter.\n",
			anchor: "The read succeeds.", holds: ":::requirement{#r1}\nThe read succeeds.\n\nMoved.\n:::", parent: "requirement",
		},
		{
			name: "into a list item", spec: "Moved.\n\n- Parent\n- Other\n\nAfter.\n",
			anchor: "Parent", holds: "- Parent\n\n  Moved.", parent: "list_item",
		},
		{
			name: "into a quote", spec: "Moved.\n\n> Quoted.\n\nAfter.\n",
			anchor: "Quoted.", holds: "> Quoted.\n>\n> Moved.", parent: "blockquote",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler := testserver.NewTestHandler(t)
			issue := apitest.CreateInteractionIssue(t, handler, "MOVE", "Move read-back", test.spec)
			moved := testserver.ParagraphIDOf(t, handler, issue.PrimaryArtifactID, "Moved.")
			edited := apitest.ApplyEdit(t, handler, issue.PrimaryArtifactID, map[string]any{
				"ops": []map[string]any{{"op": "move", "block": moved, "after": test.anchor}},
			})
			if got := testserver.ParagraphIDOf(t, handler, issue.PrimaryArtifactID, "Moved."); got != moved {
				t.Fatalf("the moved paragraph's id after the move = %q, want %q kept", got, moved)
			}
			if markdown := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); !strings.Contains(markdown, test.holds) {
				t.Fatalf("document after the move = %q, want it to hold %q", markdown, test.holds)
			}
			into := moved + " paragraph: moved into " + test.parent + " "
			named := false
			for _, entry := range strings.Split(edited.Written, "\n\n") {
				if entry == moved+" paragraph: removed" || entry == moved+" paragraph: emptied" {
					t.Fatalf("written = %q, want no line naming the moved paragraph %s removed or emptied: the document holds it", edited.Written, moved)
				}
				if id, ok := strings.CutPrefix(entry, into); ok && id != "" && !strings.ContainsAny(id, " \n") {
					named = true
				}
			}
			if !named {
				t.Fatalf("written = %q, want the line %q naming the block it landed in by its id", edited.Written, into+"<id>")
			}
			if !strings.Contains(edited.Written, test.holds) {
				t.Fatalf("written = %q, want the parent the block landed in, holding it: %q", edited.Written, test.holds)
			}
		})
	}
}
