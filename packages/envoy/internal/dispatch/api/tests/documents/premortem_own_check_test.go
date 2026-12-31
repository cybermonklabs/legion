//go:build testhooks

package documents_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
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
	path := "/api/v1/issues/" + rig.Issue + "/artifacts/" + held.Artifact.Slug + "/premortem-convert"
	before := rig.StoreCounts()

	for _, dryRun := range []bool{true, false} {
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path,
			map[string]any{"prevented_by": entries, "dry_run": dryRun}, "alice")
		t.Logf("dry_run=%t: status=%d body=%s", dryRun, response.Code, response.Body.String())
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "INVALID_POINTER") ||
			!strings.Contains(response.Body.String(), own) {
			t.Errorf("a conversion with dry_run=%t whose map names %s, a check of the document it retires, answers %d %s; "+
				"want 400 INVALID_POINTER naming the check", dryRun, own, response.Code, response.Body.String())
		}
		if after := rig.StoreCounts(); after != before {
			t.Errorf("a conversion with dry_run=%t whose map names %s left %v nodes and tuples, want the %v it found",
				dryRun, own, after, before)
		}
	}
}
