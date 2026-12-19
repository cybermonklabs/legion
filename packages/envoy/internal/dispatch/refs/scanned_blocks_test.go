package refs

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

// scannedFixture is the blocks of markdown as a version lists them: each listed text a block of its
// own, with the id given beside it and the range its text takes in markdown.
func scannedFixture(t *testing.T, markdown string, listed ...[2]string) []model.ArtifactBlock {
	t.Helper()
	blocks := make([]model.ArtifactBlock, 0, len(listed))
	for _, block := range listed {
		from := strings.Index(markdown, block[1])
		if from < 0 {
			t.Fatalf("the markdown holds no %q", block[1])
		}
		blocks = append(blocks, model.ArtifactBlock{ID: block[0], From: from, To: from + len(block[1])})
	}
	return blocks
}

// A derived index reads again every top-level block that writes a reference, beside the blocks the
// version changed and the blocks holding a link the index holds: a mention resolves anew at each
// version, so an unchanged paragraph whose `#id` and issue key named nothing when it was written
// holds both mentions once the ask and the issue exist (R10775 M3,
// dispatch://INFRA-7430/comment/1522889c-4185-47b2-8926-59fb1e2b792b). A block that writes no
// reference is the one kind left unread.
func TestScannedBlocksReadEveryBlockThatWritesAReference(t *testing.T) {
	t.Parallel()
	const ask = ":::ask{#q-rollout}\nWhich rollout does CORE-1 take?\n:::"
	markdown := "Alpha paragraph stands first.\n\nSee #q-rollout and CORE-120.\n\nGamma cites dispatch://CORE-2.\n\n" + ask + "\n"
	blocks := scannedFixture(t, markdown,
		[2]string{"alpha", "Alpha paragraph stands first."},
		[2]string{"see", "See #q-rollout and CORE-120."},
		[2]string{"gamma", "Gamma cites dispatch://CORE-2."},
		[2]string{"q-rollout", ask},
		[2]string{"question", "Which rollout does CORE-1 take?"},
	)
	cite := Target{Kind: "issue", ID: "CORE-2"}
	index := BlockIndex{
		derived: &derivation{blocks: map[string]struct{}{"q-rollout": {}}},
		links:   []indexedLink{{blockPair: blockPair{blockID: "gamma", target: cite}}},
	}
	candidates := mentions.CandidateOffsets(markdown)
	scan, ok := index.ScannedBlocks(blocks, []Target{cite}, candidates)
	if want := []int{1, 2, 3}; !ok || !slices.Equal(scan, want) {
		t.Fatalf("ScannedBlocks() = %v, %t; want %v, true: the unchanged paragraph writing #q-rollout and CORE-120, the linked block and the changed ask", scan, ok, want)
	}

	plain := "Alpha one.\n\nBravo two.\n"
	plainBlocks := scannedFixture(t, plain, [2]string{"alpha", "Alpha one."}, [2]string{"bravo", "Bravo two."})
	changed := BlockIndex{derived: &derivation{blocks: map[string]struct{}{"bravo": {}}}}
	if scan, ok := changed.ScannedBlocks(plainBlocks, nil, mentions.CandidateOffsets(plain)); !ok || !slices.Equal(scan, []int{1}) {
		t.Errorf("ScannedBlocks() of a document writing no reference = %v, %t; want the changed block alone, true", scan, ok)
	}

	for _, refused := range []struct {
		name   string
		index  BlockIndex
		blocks []model.ArtifactBlock
		held   []Target
	}{
		{"a whole read, which compared nothing", BlockIndex{links: index.links}, blocks, []Target{cite}},
		{"an own edge no block links", index, blocks, []Target{cite, {Kind: "issue", ID: "CORE-1"}}},
		{"a reference in a top-level block the version lists no id for", index, slices.Delete(slices.Clone(blocks), 1, 2), []Target{cite}},
		{"a reference after the last listed block", index, blocks[:3], []Target{cite}},
	} {
		if scan, ok := refused.index.ScannedBlocks(refused.blocks, refused.held, candidates); ok {
			t.Errorf("%s: ScannedBlocks() = %v, true; want false, so the pass reads the whole markdown", refused.name, scan)
		}
	}
}
