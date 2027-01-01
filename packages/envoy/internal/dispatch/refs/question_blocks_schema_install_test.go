//go:build testhooks

package refs

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
)

// After an install that changes which block types wait, the question map's cache answers no
// version's blocks it scanned under the previous schema, so the read scans the version again.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAQuestionBlocksCacheAnswersNoScanFromBeforeAWaitingTypesInstall(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, 1))
	cache := NewQuestionBlocksCache()
	const markdown = ":::ask{#q1}\nShip it?\n:::\n"
	held := markdown
	if blocks, err := cache.versionBlocks("doc", 1, 1, &held, true, nil, 0); err != nil || len(blocks) != 1 {
		t.Fatalf("the scan of the version found %d question blocks (%v), want the ask", len(blocks), err)
	}
	if err := pmdoc.Install(pmdoctest.WaitingCopySchema("poll")); err != nil {
		t.Fatalf("install the schema in which poll and not ask waits: %v", err)
	}
	if fresh := pmdoc.QuestionBlocks(markdown); len(fresh) != 0 {
		t.Fatalf("a fresh scan under the installed schema finds %d question blocks, want none", len(fresh))
	}
	if _, _, cached, _ := cache.snapshot("doc", pmdoc.ServedSchema()); len(cached) != 0 {
		t.Errorf("after the install the cache answers %d versions' question blocks it scanned under the previous schema, want none", len(cached))
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAScanThatAnInstallOvertookReplacesNoScanUnderTheInstalledSchema(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, 1))
	earlier := pmdoc.ServedSchema()
	if err := pmdoc.Install(pmdoctest.WaitingCopySchema("poll")); err != nil {
		t.Fatalf("install the schema in which poll and not ask waits: %v", err)
	}
	cache := NewQuestionBlocksCache()
	cache.keep("doc", 1, 1, pmdoc.ServedSchema(), nil, 0)
	cache.keep("doc", 1, 1, earlier, []pmdoc.QuestionBlock{{ID: "q1"}}, 0)
	if _, _, held, _ := cache.snapshot("doc", pmdoc.ServedSchema()); len(held) != 1 || len(held[1].blocks) != 0 {
		t.Errorf("after a late scan under the earlier schema the cache answers %+v, want the installed schema's empty scan", held)
	}
}
