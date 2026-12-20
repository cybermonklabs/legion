package api

// Scratch for INFRA-7437's near-bound timing (spec v8): never merged. Prints counts and times only.

import (
	"fmt"
	"net/http"
	"os"
	"runtime/debug"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// TestZZBoundUpload uploads each crafted document through the JSON route, as its stored markdown
// and as its first-choice markdown, and times the request in the handler (in process, so the time
// is the server's), with the scratch bound over the uploaded tree's first-choice bytes.
func TestZZBoundUpload(t *testing.T) {
	if os.Getenv("GOMAXPROCS") == "9" {
		debug.SetMemoryLimit(18 << 30)
	}
	rows, err := pmdoc.ZZBoundRows(os.Getenv("ZZ_ROWS"))
	if err != nil {
		t.Fatal(err)
	}
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	for index, row := range rows {
		valid, err := pmdoc.ValidateDocument(row.Tree, "zz")
		if err != nil {
			t.Fatal(err)
		}
		first, err := pmdoc.ZZFirstChoice(row.Tree)
		if err != nil {
			t.Fatal(err)
		}
		// The stored markdown is what a bounded write of the tree stores.
		pmdoc.ZZBoundStart(len(first))
		spelled, err := pmdoc.Spell(valid, pmdoc.MaxDocumentBytes)
		pmdoc.ZZBoundEnd()
		if err != nil {
			t.Fatal(err)
		}
		for _, upload := range []struct{ name, markdown string }{{"stored markdown", spelled.Markdown}, {"first-choice markdown", first}} {
			base := 0
			if parsed, err := pmdoc.ParseForWrite(upload.markdown, nil); err == nil {
				if parsedFirst, err := pmdoc.ZZFirstChoice(parsed); err == nil {
					base = len(parsedFirst)
				}
			}
			pmdoc.ZZBoundStart(base)
			started := time.Now()
			response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
				"name": fmt.Sprintf("zz-bound-%d-%d.md", index, len(upload.markdown)), "content": upload.markdown,
			}, "alice")
			took := time.Since(started)
			report := pmdoc.ZZBoundEnd()
			fmt.Printf("ZZUPLOAD %s, %s: crafted=%d plain=%d bytes=%d status=%d time=%v calls=%d base=%d limit=%d unit=%d stopped=%v unitAtStop=%d stoppedBlocks=%d stoppedRestores=%d readings=%d firstReadings=%d GOMAXPROCS=%s GOMEMLIMIT=%d\n",
				row.Name, upload.name, row.Crafted, row.Plain, len(upload.markdown), response.Code, took, report.Calls, report.Base, report.Limit, report.Unit, report.Stopped,
				report.UnitAtStop, report.StoppedBlocks, report.StoppedRestores, report.Readings, report.FirstReadings, os.Getenv("GOMAXPROCS"), debug.SetMemoryLimit(-1))
		}
	}
}
