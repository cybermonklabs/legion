package mentions

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

// TestAKeptHeadIsTheCutOfItsOwnText holds each head HeadRefs keeps to the cut it stands for: a
// text cut twice answers the second time what headOf cuts afresh, and one text cut under two sets
// of origins - a dashboard URL across the cut, which one set reads as a reference and the other as
// text - answers each its own head, before and after both are kept, so no entry answers for a
// read it was not cut for.
func TestAKeptHeadIsTheCutOfItsOwnText(t *testing.T) {
	served := text.NewOrigins("https://dispatch.example")
	address := "https://dispatch.example/issues/CORE-1234"
	crossing := strings.Repeat("a", 150) + " " + address + " " + strings.Repeat("b", 400)
	fresh := func(value string, limit int, ellipsis string, origins text.Origins) string {
		keep := limit - len([]rune(ellipsis))
		window := text.HeadRunes(value, limit+longestWholeReferenceRunes)
		cut := len(text.HeadRunes(value, keep))
		_, mark := text.WithoutLeadingMark(value)
		return headOf(window, len(window) < len(value), cut, mark, ellipsis, origins) + ellipsis
	}
	reads := []struct {
		name    string
		value   string
		origins text.Origins
	}{
		{"a dashboard URL across the cut, read as a reference", crossing, served},
		{"the same text, its URL read as text", crossing, text.Origins{}},
		{"keys across the cut", strings.Repeat("CORE-1 ", 60), served},
		{"links across the cut", strings.Repeat("[x](dispatch://CORE-1)", 20), text.Origins{}},
	}
	heads := make([]string, len(reads))
	for index, read := range reads {
		heads[index] = HeadRefs(read.value, 160, "…", read.origins)
		if want := fresh(read.value, 160, "…", read.origins); heads[index] != want {
			t.Fatalf("%s: the first cut is %q, want %q, the cut made afresh", read.name, heads[index], want)
		}
	}
	if heads[0] == heads[1] {
		t.Fatalf("UNKNOWN: the text whose dashboard URL crosses the cut is cut alike under both origins (%q), so this test tells no kept head of one from the other's", heads[0])
	}
	for index, read := range reads {
		if again := HeadRefs(read.value, 160, "…", read.origins); again != heads[index] {
			t.Errorf("%s: cut again it is %q, want %q, its own cut", read.name, again, heads[index])
		}
	}
}
