//go:build testhooks

package documents_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// If this test fails because it is brittle, delete it.
func TestAConversionMapNamingACheckOfTheDocumentItRetiresWritesNothing(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPremortemRig(t)
	held := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue, "premortem-with-a-check.md",
		rig.Capture.Document.Markdown+"\n## The check this pre-mortem asks for\n\n:::check{#pm9}\nA check the pre-mortem document holds.\n:::\n")
	own := refs.BlockRef("dispatch://"+rig.Issue+"/artifact/"+held.Artifact.Slug, "pm9")
	entries := rig.PremortemMap()
	entries[0].Checks, entries[0].Reason = []string{own}, "The check the pre-mortem document holds."
	rig.Slug = held.Artifact.Slug
	before := rig.StoreCounts()

	for _, dryRun := range []bool{true, false} {
		_, err := rig.Convert(entries, dryRun)
		t.Logf("dry run %t: %v", dryRun, err)
		if !errors.Is(err, graphstore.ErrInvalidPointer) || !strings.Contains(err.Error(), own) {
			t.Errorf("a conversion with dry run %t whose map names %s, a check of the document it retires, is refused %v; "+
				"want the store's refusal naming the check", dryRun, own, err)
		}
		if after := rig.StoreCounts(); after != before {
			t.Errorf("a conversion with dry run %t whose map names %s left %v nodes and tuples, want the %v it found",
				dryRun, own, after, before)
		}
	}
}
