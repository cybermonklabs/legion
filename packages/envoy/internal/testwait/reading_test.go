package testwait

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// readingLimit is the most bytes a give-up line prints of its last reading, readingCut included.
const readingLimit = 4 << 10

// readingCut ends a last reading that its bound cut, as shared.Describe writes it.
const readingCut = "<the reading is cut here, at 4 KiB>"

// A give-up line prints at most 4 KiB of its last reading, counted as the line prints it, where
// announce writes each newline and carriage return as two bytes. A reading cut there ends with the
// mark that says so, holds no raw newline or carriage return and no escape cut in half, cuts no
// rune in half, and keeps an invalid byte as it is: for 4096 newlines, 4096 carriage returns,
// two-byte runes and newlines whose cut falls inside a newline's escape, a reading whose cut falls
// inside the text an earlier part of it wrote, and an invalid byte before the cut. A short reading
// prints whole.
func TestAGiveUpsLastReadingStaysWithinItsBound(t *testing.T) {
	keep := readingLimit - len(readingCut)
	runesPrefix, earlierPrefix := strings.Repeat("x", (keep-3)%4), strings.Repeat("x", keep%2)
	for _, row := range []struct {
		why     string
		reading any
		opens   string
	}{
		{"4096 newlines", strings.Repeat("\n", 4096), `\n`},
		{"4096 carriage returns", strings.Repeat("\r", 4096), `\r`},
		// Each "é\n" prints 4 bytes, the two of é and the two of the escape: the x's put the cut
		// between the escape's backslash and its n.
		{"two-byte runes and newlines, the cut inside a newline's escape", runesPrefix + strings.Repeat("é\n", 2048), runesPrefix + "é"},
		// The first string prints whole and the second does not fit, so the cut falls back inside the
		// first, between an escape's backslash and its n.
		{"a cut inside the text an earlier part of the reading wrote", []string{earlierPrefix + strings.Repeat("\n", 2040), strings.Repeat("y", 100)}, "[" + earlierPrefix + `\n`},
		{"an invalid byte before the cut", "\xff" + strings.Repeat("\n", 4096), "\xff"},
	} {
		printed := lastRead(t, row.reading)
		body, cut := strings.CutSuffix(printed, readingCut)
		if len(printed) > readingLimit || !cut {
			t.Errorf("%s: the give-up line printed a reading of %d bytes that ends %q, want at most %d ending with %q", row.why, len(printed), printed[max(0, len(printed)-60):], readingLimit, readingCut)
		}
		if strings.ContainsAny(printed, "\r\n") {
			t.Errorf("%s: the give-up line printed a raw newline or carriage return in its reading, want each escaped: %q", row.why, printed[:min(len(printed), 60)])
		}
		if half := halfEscape(body); half >= 0 {
			t.Errorf("%s: the reading holds an escape cut in half at byte %d, want every backslash followed by its n or r: ...%q", row.why, half, body[max(0, half-20):])
		}
		if !strings.HasPrefix(body, row.opens) || !utf8.ValidString(body[len(row.opens):]) {
			t.Errorf("%s: the reading opens %q, want %q, then whole runes; it ends %q", row.why, body[:min(len(body), 20)], row.opens, body[max(0, len(body)-20):])
		}
	}
	if got, want := lastRead(t, "a\nb\rc"), `a\nb\rc`; got != want {
		t.Errorf("a short reading printed %q, want it whole, its newline and carriage return escaped: %q", got, want)
	}
}

// lastRead is the last reading as the give-up line that announce writes prints it.
func lastRead(t *testing.T, reading any) string {
	t.Helper()
	text := announce(t.Name(), "a reading that never holds", beforeTheDeadline, func() string { return describe(reading) })
	_, printed, ok := strings.Cut(text, "; last read: ")
	if !ok {
		t.Fatalf("the give-up line holds no last reading: %s", text)
	}
	return printed
}

// halfEscape is the index in text of the first backslash not followed by an n or an r, or -1. The
// readings of TestAGiveUpsLastReadingStaysWithinItsBound hold no backslash of their own.
func halfEscape(text string) int {
	for i := 0; i < len(text); i++ {
		if text[i] != '\\' {
			continue
		}
		if i+1 == len(text) || (text[i+1] != 'n' && text[i+1] != 'r') {
			return i
		}
		i++ // the escape's n or r
	}
	return -1
}
