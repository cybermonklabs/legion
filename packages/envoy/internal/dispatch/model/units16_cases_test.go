package model

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/text/units16cases"
)

// TestEventBodyCountsTheUTF16Cases reads the shared UTF-16 cases
// (packages/envoy/internal/dispatch/text/testdata/cases/units16.json, whose text is written as the
// inside of a Go string literal) through EventBody, which carries at most
// contracts.DispatchEventBodyMax UTF-16 units of a body. Each text after enough of "a" to bring
// the body to the bound by the row's units column rides whole, and one "a" more is cut. With the
// bound put at the row's position in the text, by the bound less the position of "a" before it,
// the body rides whole where the position is at or past the text's end, and is otherwise cut at
// the row's display offset, so never inside a surrogate pair: a position inside one leaves that
// character out whole. A position of -1 puts the bound one unit before the text, so the event
// carries the "a" alone, to the bound.
func TestEventBodyCountsTheUTF16Cases(t *testing.T) {
	const limit = contracts.DispatchEventBodyMax
	for _, c := range units16cases.Read(t, "../text/testdata/cases/units16.json") {
		value := c.Text

		atTheBound := strings.Repeat("a", limit-c.Units) + value
		if carried, cut := EventBody(atTheBound); carried != atTheBound || cut {
			t.Errorf("EventBody(%q after %d of a) = %d bytes, cut %t; want the body whole, uncut (units %d)", value, limit-c.Units, len(carried), cut, c.Units)
		}
		over := "a" + atTheBound
		if carried, cut := EventBody(over); !cut || len(carried) >= len(over) || !strings.HasPrefix(over, carried) {
			t.Errorf("EventBody(%q after %d of a) = %d bytes, cut %t; want a head of the body, cut (units %d)", value, limit-c.Units+1, len(carried), cut, c.Units)
		}

		pad := strings.Repeat("a", limit-c.Position)
		body := pad + value
		want, wantCut := pad+value[:c.Display.Offset], true
		switch {
		case c.Position >= c.Units:
			want, wantCut = body, false
		case c.Position < 0:
			want = pad[:limit]
		}
		if carried, cut := EventBody(body); carried != want || cut != wantCut {
			t.Errorf("EventBody(%q after %d of a) = %q after %d of a, cut %t; want %q after them, cut %t (display %d, inside %t)",
				value, len(pad), strings.TrimLeft(carried, "a"), len(carried)-len(strings.TrimLeft(carried, "a")), cut,
				strings.TrimLeft(want, "a"), wantCut, c.Display.Offset, c.Display.Inside)
		}
	}
}
