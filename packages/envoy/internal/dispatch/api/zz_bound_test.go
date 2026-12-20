package api

// Scratch for INFRA-7437's near-bound timing (spec v8): never merged. Prints counts and times only.

import (
	"fmt"
	"net/http"
	"os"
	"runtime/debug"
	"strings"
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
	holds := []string{"", "0", "2"}
	if spec := os.Getenv("ZZ_HOLDS"); spec != "" {
		holds = strings.Split(spec, ",")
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
		// The uploaded markdown is what a bounded write of the tree stores, at 112x.
		pmdoc.ZZBoundStart(len(first))
		spelled, err := pmdoc.Spell(valid, pmdoc.MaxDocumentBytes)
		pmdoc.ZZBoundEnd()
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := pmdoc.ParseForWrite(spelled.Markdown, nil)
		if err != nil {
			t.Fatal(err)
		}
		parsedFirst, err := pmdoc.ZZFirstChoice(parsed)
		if err != nil {
			t.Fatal(err)
		}
		for _, hold := range holds {
			if hold == "" {
				os.Unsetenv("ZZ_HOLD")
			} else {
				os.Setenv("ZZ_HOLD", hold)
			}
			mult := 112
			pmdoc.ZZBoundStartMult(len(parsedFirst), mult)
			started := time.Now()
			response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
				"name": fmt.Sprintf("zz-bound-%d-%s.md", index, hold), "content": spelled.Markdown,
			}, "alice")
			took := time.Since(started)
			report := pmdoc.ZZBoundEnd()
			fmt.Printf("ZZUPLOAD %s, stored markdown, %dx hold=%q: crafted=%d plain=%d bytes=%d status=%d time=%v calls=%d base=%d limit=%d unit=%d stopped=%v unitAtStop=%d stoppedBlocks=%d stoppedRestores=%d readings=%d firstReadings=%d holdPasses=%d GOMAXPROCS=%s GOMEMLIMIT=%d\n",
				row.Name, mult, hold, row.Crafted, row.Plain, len(spelled.Markdown), response.Code, took, report.Calls, report.Base, report.Limit, report.Unit, report.Stopped,
				report.UnitAtStop, report.StoppedBlocks, report.StoppedRestores, report.Readings, report.FirstReadings, pmdoc.ZZHoldPasses(), os.Getenv("GOMAXPROCS"), debug.SetMemoryLimit(-1))
			// The upload's room and its settlement run after the answer; let them end before the
			// next timed upload, whose unit counts every spelling in the process.
			time.Sleep(45 * time.Second)
		}
		os.Unsetenv("ZZ_HOLD")
	}
}
