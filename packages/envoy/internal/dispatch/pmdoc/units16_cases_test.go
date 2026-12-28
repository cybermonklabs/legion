package pmdoc

import (
	"testing"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text/units16cases"
)

func TestPmdocReadsTheUTF16CasesAsADisplayPosition(t *testing.T) {
	t.Parallel()
	read := func(cut string) string { return string([]rune(cut)) }
	for _, c := range units16cases.Read(t, "../text/testdata/cases/units16.json") {
		value := c.Text
		at, end := c.Display.Offset, c.Display.Offset
		if c.Display.Inside {
			_, width := utf8.DecodeRuneInString(value[at:])
			end += width
		}

		before, beforeErr := slice16(value, 0, c.Position)
		after, afterErr := slice16(value, c.Position, c.Units)
		if c.Display.Inside {
			if beforeErr == nil || afterErr == nil {
				t.Errorf("slice16(%q) to and from %d = %q, %v and %q, %v; want both refused inside a pair (display inside)", value, c.Position, before, beforeErr, after, afterErr)
			}
		} else if beforeErr != nil || afterErr != nil || before != read(value[:at]) || after != read(value[at:]) {
			t.Errorf("slice16(%q) to and from %d = %q, %v and %q, %v; want %q and %q, cut at byte %d (display)",
				value, c.Position, before, beforeErr, after, afterErr, read(value[:at]), read(value[at:]), at)
		}

		for _, window := range []struct {
			from, to int
			want     string
		}{
			{0, c.Position, read(value[:end])},
			{c.Position, c.Units, read(value[at:])},
			{c.Position, c.Position, read(value[at:end])},
		} {
			if got := context16(value, window.from, window.to); got != window.want {
				t.Errorf("context16(%q, %d, %d) = %q, want %q (display %d, inside %t)", value, window.from, window.to, got, window.want, at, c.Display.Inside)
			}
		}
	}
}
