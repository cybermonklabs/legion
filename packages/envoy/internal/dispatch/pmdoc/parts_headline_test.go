package pmdoc

import (
	"strings"
	"testing"
)

func TestPartsHeadlineIsSetBackIntoASourceHoldingATag(t *testing.T) {
	t.Parallel()
	const start, stop = "\ue000", "\ue001"
	source := "The reviewer flagged [the bold claim in the change notes](https://example.com/x) about " +
		"packages/envoy/internal/search.go and <b>asked</b> us to look again."
	headline := "notes](https://example com x) about packages envoy internal " +
		start + "search" + stop + " go and  asked  us"
	split := strings.NewReplacer("example.com/x", "example com x", "packages/envoy/internal/search.go", "packages envoy internal search go").Replace(source)
	placed, ok := PartsHeadline(headline, split, source, start, stop)
	if !ok {
		t.Fatal("PartsHeadline answered no headline for a cut holding a tag")
	}
	if strings.Contains(placed, "<b>") {
		t.Errorf("the headline holds the tag in full: %q", placed)
	}
	snippet := SearchSnippet(placed, source, start, stop, DisplayBody).Markdown
	if !strings.Contains(snippet, start+"search"+stop) {
		t.Errorf("the snippet marks no search: %q", snippet)
	}
	if !strings.Contains(snippet, "[the bold claim in the change notes](https://example.com/x)") {
		t.Errorf("the snippet does not widen the cut to the link's whole text: %q", snippet)
	}
	if strings.HasPrefix(snippet, "notes](") {
		t.Errorf("the snippet starts inside the link: %q", snippet)
	}
}
