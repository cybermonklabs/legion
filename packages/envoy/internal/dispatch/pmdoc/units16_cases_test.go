package pmdoc

import (
	"encoding/json"
	"os"
	"strconv"
	"testing"
	"unicode/utf8"
)

// TestPmdocReadsTheUTF16CasesAsADisplayPosition reads the shared UTF-16 cases
// (packages/envoy/internal/dispatch/text/testdata/cases/units16.json, whose text is written as the
// inside of a Go string literal) as pmdoc reads a position: as a display position, which clamps,
// against each row's display column. A slice from the text's start to the row's position, and one
// from the position to the text's end (slice16), is refused exactly where the position falls
// inside a surrogate pair, and otherwise cuts at the display offset: -1 at the text's start, one
// past the end at its end. A context (context16) is never refused: it cuts at the display offset,
// and where the position falls inside a character it holds that character whole, on whichever side
// of the window the position stands. Each cut reads a byte that is not UTF-8 as U+FFFD, as every
// read of a text does.
func TestPmdocReadsTheUTF16CasesAsADisplayPosition(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../text/testdata/cases/units16.json")
	if err != nil {
		t.Fatalf("read the UTF-16 cases: %v", err)
	}
	var cases []struct {
		Text     string `json:"text"`
		Position int    `json:"position"`
		Display  struct {
			Offset int  `json:"offset"`
			Inside bool `json:"inside"`
		} `json:"display"`
		Units int `json:"units"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("read %d UTF-16 cases: %v", len(cases), err)
	}
	// read is a cut of a text as a read answers it, each byte that is not UTF-8 as U+FFFD.
	read := func(cut string) string { return string([]rune(cut)) }
	for _, c := range cases {
		value, err := strconv.Unquote(`"` + c.Text + `"`)
		if err != nil {
			t.Fatalf("the text %q is not the inside of a Go string literal: %v", c.Text, err)
		}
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
