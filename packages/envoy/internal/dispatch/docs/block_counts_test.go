package docs

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A version's block counts are its typed blocks by type as the blocks route lists them
// (VersionBlocks): three requirements and two checks count 3 and 2, a requirement inside a callout
// counts, and so does a block opened with four colons. A block of another type counts under none.
func TestAVersionsBlockCountsAreTheTypedBlocksTheBlocksRouteLists(t *testing.T) {
	t.Parallel()
	const stored = ":::requirement{#r1}\nThe first.\n:::\n\n" +
		"::::callout{#holder kind=\"note\" title=\"\"}\n:::requirement{#r2}\nThe second, inside a callout.\n:::\n::::\n\n" +
		"::::requirement{#r3}\nThe third, opened with four colons.\n::::\n\n" +
		":::check{#k1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\nThe first check.\n:::\n\n" +
		":::check{#k2 when=\"after_merge\"}\nThe second check.\n:::\n"
	counts, err := VersionBlockCounts(stored)
	if err != nil {
		t.Fatalf("count the version's blocks: %v", err)
	}
	if want := (model.BlockCounts{Requirement: 3, Check: 2}); counts != want {
		t.Fatalf("block counts = %+v, want %+v", counts, want)
	}
	_, blocks, err := VersionBlocks(stored)
	if err != nil {
		t.Fatalf("list the version's blocks: %v", err)
	}
	listed := map[string]int{}
	for _, block := range blocks {
		listed[block.Type]++
	}
	if counted := (model.BlockCounts{Requirement: listed["requirement"], Check: listed["check"], PlanTask: listed["plan_task"],
		Decision: listed["decision"], Ask: listed["ask"]}); counted != counts {
		t.Fatalf("the blocks route lists %v, which counts %+v, and the count is %+v", listed, counted, counts)
	}
	if empty, err := VersionBlockCounts("Plain words, no typed block.\n"); err != nil || empty != (model.BlockCounts{}) {
		t.Fatalf("a version with no typed block counts %+v (%v), want zero of each", empty, err)
	}
}
