package pmdoc

import (
	"fmt"
	"strings"
	"testing"
)

// A code line that leaves the container of a typed block makes Go refuse the document. The
// paragraph-change rule must include that refusal, even for a line beginning with a letter.
func TestCodeSpanInsideATypedContainerDoesNotWriteARefusedLazyLine(t *testing.T) {
	t.Parallel()
	for _, container := range []struct{ name, prefix, opening string }{
		{"quote", "> ", "> "},
		{"list item", "  ", "- "},
	} {
		for _, later := range []string{"b", "(b)"} {
			t.Run(fmt.Sprintf("%s-%s", container.name, later), func(t *testing.T) {
				template := container.opening + ":::callout{#block-1 kind=\"note\" title=\"T\"}\n" + container.prefix + "x `probe`\n" + container.prefix + ":::\n"
				tree, err := Parse(template)
				if err != nil {
					t.Fatal(err)
				}
				Walk(tree, func(n *Node) bool {
					if n.Type == "text" && n.Text == "probe" {
						n.Text = "a\n" + later
					}
					return true
				})
				written, err := Render(tree)
				if err != nil {
					t.Fatal(err)
				}
				back, err := Parse(written)
				if err != nil {
					t.Fatalf("Go refuses its own code-span rendering %q: %v", written, err)
				}
				want, err := Parse(strings.Replace(template, "probe", "a "+later, 1))
				if err != nil {
					t.Fatal(err)
				}
				if !back.Equal(want) {
					got, _ := back.JSON()
					t.Fatalf("Render() = %q reads as %s, want one whole code span in the typed block", written, got)
				}
			})
		}
	}
}
