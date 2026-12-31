package refs

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

func TestScannedBlocksReadEveryBlockThatWritesAReference(t *testing.T) {
	t.Parallel()
	const body = "Plain.\n\nSee #q-later and CORE-120.\n\nCite dispatch://CORE-2.\n"
	blocks := []pmdoc.BlockOffset{
		{ID: "plain", From: 0, To: len("Plain.")},
		{ID: "unresolved", From: strings.Index(body, "See"), To: strings.Index(body, "\n\nCite")},
		{ID: "linked", From: strings.Index(body, "Cite"), To: len(body) - 1},
	}
	target := Target{Kind: "issue", ID: "CORE-2"}
	index := BlockIndex{derived: &derivation{blocks: map[string]struct{}{}}, links: []indexedLink{{blockPair: blockPair{blockID: "linked", target: target}}}}
	scan, ok := index.ScannedBlocks(blocks, []Target{target}, mentions.CandidateOffsets(body))
	if !ok || !slices.Equal(scan, []int{1, 2}) {
		t.Fatalf("scan = %v, %t, want unresolved untouched block and linked block", scan, ok)
	}
	for _, row := range []struct {
		name   string
		blocks []pmdoc.BlockOffset
		held   []Target
	}{
		{"unlisted reference", append(slices.Clone(blocks[:1]), blocks[2]), []Target{target}},
		{"own edge no block holds", blocks, []Target{target, {Kind: "issue", ID: "CORE-9"}}},
		{"reference beyond last block", blocks[:2], []Target{target}},
	} {
		if scan, ok := index.ScannedBlocks(row.blocks, row.held, mentions.CandidateOffsets(body)); ok {
			t.Errorf("%s: partial scan %v accepted", row.name, scan)
		}
	}
}
