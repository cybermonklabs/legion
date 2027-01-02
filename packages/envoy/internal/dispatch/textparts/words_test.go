package textparts_test

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/textparts"
)

func TestWordsAnswersTheWordsThatDiffer(t *testing.T) {
	t.Parallel()
	var long []string
	for index := range 300 {
		long = append(long, fmt.Sprintf("sentence %d says something of its own.", index))
	}
	changed := func(change func(words []string)) string {
		words := append([]string(nil), long...)
		change(words)
		return strings.Join(words, " ")
	}
	stored := strings.Join(long, " ")
	for _, test := range []struct {
		name, stored, next string
		parts              [][2]string
	}{
		{name: "equal texts", stored: stored, next: stored},
		{
			name: "one place", stored: stored, next: changed(func(words []string) { words[150] = "a new one." }),
			parts: [][2]string{{"sentence 150 says something of its own", "a new one"}},
		},
		{
			name: "two places far apart", stored: stored,
			next:  changed(func(words []string) { words[20], words[280] = "a new one.", "another" }),
			parts: [][2]string{{"sentence 20 says something of its own", "a new one"}, {"sentence 280 says something of its own.", "another"}},
		},
		{
			name: "two places near each other", stored: stored,
			next: changed(func(words []string) { words[20], words[22] = "A.", "B." }),
			parts: [][2]string{{
				"sentence 20 says something of its own. sentence 21 says something of its own. sentence 22 says something of its own",
				"A. sentence 21 says something of its own. B",
			}},
		},
		{name: "words put in", stored: "a b", next: "a new b", parts: [][2]string{{"", "new "}}},
		{name: "words taken out", stored: "a new b", next: "a b", parts: [][2]string{{"new ", ""}}},
		{name: "one byte of a character", stored: "caf\u00e9 x", next: "caf\u00e8 x", parts: [][2]string{{"\u00e9", "\u00e8"}}},
		{name: "the last byte of a character", stored: "\u00e9", next: "\u0129", parts: [][2]string{{"\u00e9", "\u0129"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			parts := textparts.Words(test.stored, test.next)
			if len(parts) != len(test.parts) {
				t.Fatalf("Words answers %d parts, want %d", len(parts), len(test.parts))
			}
			var made strings.Builder
			at := 0
			for index, part := range parts {
				got := [2]string{test.stored[part.Stored.Start:part.Stored.End], test.next[part.New.Start:part.New.End]}
				if got != test.parts[index] {
					t.Errorf("part %d = %q; want %q", index, got, test.parts[index])
				}
				if !utf8.ValidString(got[0]) || !utf8.ValidString(got[1]) {
					t.Errorf("part %d = %q holds half a character", index, got)
				}
				made.WriteString(test.stored[at:part.Stored.Start] + got[1])
				at = part.Stored.End
			}
			if made.WriteString(test.stored[at:]); made.String() != test.next {
				t.Errorf("the parts make %q of the stored text, want %q", made.String(), test.next)
			}
		})
	}
}
