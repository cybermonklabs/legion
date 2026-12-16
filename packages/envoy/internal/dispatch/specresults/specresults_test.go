package specresults

import (
	"strings"
	"testing"
	"unicode/utf8"

	checkswire "github.com/sjawhar/envoy/dispatchwire/checks"

	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
)

// TestTheSetBoundFitsTheChecksCache: notes.MaxSetSize is the bytes of the checks cache, which
// keeps no entry larger than itself, so the judged files of a set within the bound are kept and
// read once for each commit (notes.MaxSetSize's doc).
func TestTheSetBoundFitsTheChecksCache(t *testing.T) {
	t.Parallel()
	if notes.MaxSetSize != specChecksCacheBytes {
		t.Fatalf("notes.MaxSetSize is %d and the checks cache holds %d bytes: change the two together", notes.MaxSetSize, specChecksCacheBytes)
	}
}

// TestCutObservedCountsItsBoundAfterLineFeeds: CutObserved writes each CR LF and each lone CR as
// a line feed before it counts the text against checkswire.SpecCheckObservedMax, so a job's output
// that fits the bound once its line endings are line feeds is kept whole, and a text cut past the
// bound keeps a line-fed start and end and holds no carriage return.
func TestCutObservedCountsItsBoundAfterLineFeeds(t *testing.T) {
	t.Parallel()
	const max, start = checkswire.SpecCheckObservedMax, checkswire.SpecCheckObservedStart
	for _, row := range []struct{ name, sent, kept string }{
		{"a CR LF that takes the text one past the bound", strings.Repeat("a", max-1) + "\r\n", strings.Repeat("a", max-1) + "\n"},
		{"lines that each end in CR LF", strings.Repeat("x\r\n", max/2), strings.Repeat("x\n", max/2)},
		{"a lone CR at the bound", strings.Repeat("b", max-1) + "\r", strings.Repeat("b", max-1) + "\n"},
	} {
		if got := CutObserved(row.sent); got != row.kept {
			t.Errorf("%s: CutObserved kept %d runes, cut=%v; want the text whole with line feeds (%d runes)",
				row.name, utf8.RuneCountInString(got), strings.Contains(got, checkswire.SpecCheckObservedCutNote), utf8.RuneCountInString(row.kept))
		}
	}
	cut := CutObserved(strings.Repeat("s\r", start) + strings.Repeat("m", 3*max) + strings.Repeat("e\r\n", start))
	if strings.ContainsRune(cut, '\r') || utf8.RuneCountInString(cut) != max ||
		!strings.HasPrefix(cut, strings.Repeat("s\n", start/2)) || !strings.HasSuffix(cut, strings.Repeat("e\n", start/2)) {
		t.Errorf("a text past the bound was kept as %d runes, CR held=%v; want %d runes with a line-fed start and end and no CR",
			utf8.RuneCountInString(cut), strings.ContainsRune(cut, '\r'), max)
	}
}
