package itemblocks

import (
	"fmt"
	"slices"
	"testing"
)

func TestZZ(t *testing.T) {
	seps := []string{"\f", "\v", "\x00", "\u0085", "\u00a0", "\u2028", "\ufeff", "\x1c", "\\", "<!-- x -->", "[^1]: n", "[1]: /u", ":::", "---", "```", "&nbsp;", "\x80", ">", "-", "#", "<p>", "1.", "- [1]: /u", "> [1]: /u", "[1]:"}
	bodies := []string{}
	for _, s := range seps {
		for _, f := range []string{"%s\n\na", "%s\na", "a\n\n%s", "a\n%s", "a\n\n%s\n\nb", "a\n%s\nb", "%sa\n\nb", "a%s\n\nb", "a\n\n%sb", "a\r%s\rb", "[1]: /u\n%s\n\na", "%s\n[1]: /u\n\na", " %s \n\na", "%s\n\n%s\n\na", "a\n\n %s\nb\n\nc", "\t%s\n\na", "a\n    %s\n\nb", "%s\r\n\r\na", "%s"} {
			args := []any{s}
			if f == "%s\n\n%s\n\na" {
				args = append(args, s)
			}
			bodies = append(bodies, fmt.Sprintf(f, args...))
		}
	}
	for _, body := range bodies {
		var hashes []string
		var want []Span
		for _, block := range splitOf(t, body) {
			hashes, want = append(hashes, block.Hash), append(want, Span{From: block.From, To: block.To})
		}
		if spans, ok := placeFrom(body, 0, hashes); !ok || !slices.Equal(spans, want) {
			_, placed := Place(body, hashes)
			t.Errorf("placeFrom(%q) = %v, %v, want %v; Place finds them: %v", body, spans, ok, want, placed)
		}
	}
}
