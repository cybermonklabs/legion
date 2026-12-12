package pmdoc

import (
	"strings"
	"testing"
)

func TestDisplayJSONWithSoftBreaksReadsASoftBreakAsTheModeSays(t *testing.T) {
	t.Parallel()
	const markdown = "first line\nsecond line\n"
	for _, lines := range []bool{false, true} {
		tree, err := DisplayJSONWithSoftBreaks(markdown, DisplayBody, lines)
		if err != nil {
			t.Fatalf("lines %v: %v", lines, err)
		}
		if got := strings.Contains(string(tree), `"hardbreak"`); got != lines {
			t.Errorf("lines %v: the tree holds a hard break %v, want %v: %s", lines, got, lines, tree)
		}
		if !lines && !strings.Contains(string(tree), "first line second line") {
			t.Errorf("with soft breaks as spaces the tree holds no %q: %s", "first line second line", tree)
		}
		// The read with soft breaks as spaces is the body's display read itself.
		if !lines {
			if want := string(DisplayJSON(markdown, DisplayBody)); string(tree) != want {
				t.Errorf("with soft breaks as spaces the tree differs from DisplayJSON's:\n got %s\nwant %s", tree, want)
			}
		}
	}
}
