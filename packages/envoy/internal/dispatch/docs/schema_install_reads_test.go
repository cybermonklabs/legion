package docs

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

// After an install that respells the document, the four reads of the room's version, BlockPath
// included, build its resident entry at most once and render the document at most once in all,
// each answering the document as the install spells it, and the block-work count records that
// render at the resident read with the cause of the install; a second read through each runs no
// render and no build.
//
//nolint:paralleltest // It installs block schemas for the whole process and records every document render (countRenders).
func TestAfterASchemaInstallTheResidentReadsRenderOnce(t *testing.T) {
	pmdoctest.UseBlockSchema(t, sizeSchema(t, true))
	const markdown = "Lead paragraph.\n\nTarget paragraph.\n\n:::plan_task{#task size=\"30\"}\nWork.\n:::\n"
	service, artifactID := newResidentReadService(t, markdown)
	if err := service.warmLiveDocument(t.Context(), artifactID); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Blocks(t.Context(), artifactID); err != nil {
		t.Fatalf("read the version before the install: %v", err)
	}
	blockID := liveTree(t, service, artifactID).Children[1].ID()
	installNow(t, service, sizeSchema(t, false))
	want := residentReadOracle(t, strings.Replace(markdown, `size="30"`, `size="30m"`, 1), blockID)
	builds := residentReadBuildCounter(t, service)
	renders := countRenders(t)
	before := builds()
	service.startBlockWork()
	want.check(t, service, artifactID)
	built, rendered := builds()-before, len(renders())
	if built > 1 || rendered > 1 {
		t.Errorf("the four reads after the install built %d resident entries and rendered %d times, want at most 1 of each", built, rendered)
	}
	work, held := readBlockWork(t, service)
	if !held {
		t.Fatal("this tree's service holds no block-work recorder")
	}
	recorded := wholeRendersOf(work)
	if len(recorded) != rendered {
		t.Errorf("the four reads rendered the document whole %d times and the block-work count recorded %+v", rendered, recorded)
	}
	for _, whole := range recorded {
		if whole.Site != "residentRead" || whole.Cause != wholeCauseSchemaInstall {
			t.Errorf("the four reads recorded the whole render %+v, want it at residentRead with cause %q", whole, wholeCauseSchemaInstall)
		}
	}
	if service.srv.GetDoc(artifactID) == nil {
		t.Fatal("the reads left no resident room, so they measured a cold read")
	}
	built, rendered = builds(), len(renders())
	want.check(t, service, artifactID)
	if more, again := builds()-built, len(renders())-rendered; more != 0 || again != 0 {
		t.Errorf("the second four reads built %d resident entries and rendered %d times, want none", more, again)
	}
}
