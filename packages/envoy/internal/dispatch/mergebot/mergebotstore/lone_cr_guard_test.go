package mergebotstore_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/lonecr"
)

// RefuseMerge's guard reads a stored refusal through Postgres's regexp_replace and compares it with
// a refusal lonecr.LoneCRLineFeeds converted, so a retry of a refusal stored with a lone carriage
// return takes its row only where the two convert every input alike.
func TestTheRefusalGuardConvertsAsLoneCRLineFeedsDoes(t *testing.T) {
	t.Parallel()
	_, p := openStore(t)
	for _, input := range []struct{ name, text string }{
		{"empty", ""},
		{"no CR", `Required status check "pr-title" is failing.`},
		{"CR at the end", "Required status check \"pr-title\" is failing.\r"},
		{"CRCR", "Required status check\r\r\"pr-title\" is failing."},
		{"CRLF", "Required status check\r\n\"pr-title\" is failing."},
		{"CR CRLF", "Required status check\r\r\n\"pr-title\" is failing."},
		{"LF CR", "Required status check\n\r\"pr-title\" is failing."},
		{"literal backslash r", `Required status check\r"pr-title" is failing.`},
		{"mixed", "\rRequired status check\r\n\"pr-title\" é\ris failing.\n\\r\r"},
	} {
		var guard string
		if err := p.QueryRow(t.Context(), `select regexp_replace($1, '\r(?!\n)', chr(10), 'g')`, input.text).Scan(&guard); err != nil {
			t.Fatalf("%s: %v", input.name, err)
		}
		if want := lonecr.LoneCRLineFeeds(input.text); guard != want {
			t.Errorf("%s: the guard reads %q as %q, lonecr.LoneCRLineFeeds as %q", input.name, input.text, guard, want)
		}
	}
}
