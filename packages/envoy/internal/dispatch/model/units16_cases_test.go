package model

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text/units16cases"
)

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
