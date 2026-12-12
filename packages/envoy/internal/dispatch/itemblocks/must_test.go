package itemblocks

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// mustSplit is Split, failing t where the Markdown engine reads no syntax of body.
func mustSplit(t testing.TB, body string) []Block {
	t.Helper()
	blocks, err := Split(body)
	if err != nil {
		t.Fatalf("Split(%.80q): %v", body, err)
	}
	return blocks
}

// mustSplitRead is split, failing t where the Markdown engine reads no syntax of body.
func mustSplitRead(t testing.TB, body string) ([]Block, *pmdoc.Node) {
	t.Helper()
	blocks, doc, err := split(body)
	if err != nil {
		t.Fatalf("split(%.80q): %v", body, err)
	}
	return blocks, doc
}
