package docs

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/decisionread"
)

// Cuts use the original stored bytes while their line scans agree with RenderingOutline about
// lone CRs. A heading's title stops at the CR, separators end its text, and the closing line of a
// typed block around its heading is not part of that text. CR LF retains its existing cut bytes.
func TestDecisionCutsKeepOriginalBytesAtLoneCREndings(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, markdown string
		first, second  string
	}{
		{
			name:     "lone CR headings and separators",
			markdown: "# Decisions\r\r## First\r\rBody.\r\r## Second\r\rLast.\r",
			first:    "## First\r\rBody.",
			second:   "## Second\r\rLast.",
		},
		{
			name: "lone CR typed closer",
			markdown: "# Decisions\r\r:::callout{#c kind=\"note\" title=\"T\"}\r" +
				"## First\r\rBody.\r:::\r\r## Second\r\rLast.\r",
			first:  "## First\r\rBody.",
			second: "## Second\r\rLast.",
		},
		{
			name: "LF typed closer control",
			markdown: "# Decisions\n\n:::callout{#c kind=\"note\" title=\"T\"}\n" +
				"## First\n\nBody.\n:::\n\n## Second\n\nLast.\n",
			first:  "## First\n\nBody.",
			second: "## Second\n\nLast.",
		},
		{
			// The existing cut trims the final LF and stops at the CR preceding it.
			name:     "CR LF control",
			markdown: "# Decisions\r\n\r\n## First\r\n\r\nBody.\r\n\r\n## Second\r\n\r\nLast.\r\n",
			first:    "## First\r\n\r\nBody.\r\n\r",
			second:   "## Second\r\n\r\nLast.\r",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			cuts, read := decisionCuts(row.markdown)
			if !read || len(cuts) != 2 {
				t.Fatalf("decisionCuts(%q) = %+v, read=%v, want two sections", row.markdown, cuts, read)
			}
			for _, want := range []struct{ heading, text string }{{"First", row.first}, {"Second", row.second}} {
				cut, found := cuts[sectionKey{heading: want.heading}]
				start := strings.Index(row.markdown, "## "+want.heading)
				if !found || cut.text != want.text || cut.start != start || !cut.alone {
					t.Errorf("section %q = %+v, found=%v, want %q at %d, alone", want.heading, cut, found, want.text, start)
					continue
				}
				if cut.text != row.markdown[start:start+len(want.text)] || cut.sum != decisionread.TextSum(want.text) {
					t.Errorf("section %q does not retain its original bytes and their sum: %+v", want.heading, cut)
				}
			}
		})
	}
}
