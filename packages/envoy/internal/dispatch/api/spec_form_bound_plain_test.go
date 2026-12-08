//go:build !race

// This file holds the read route's bound on the judgment of a document of 1 MB, which the race
// build must not compile: the detector's shadow memory and instrumentation change the heap
// allocation and the CPU time of the judging thread, whose ratio the bound reads, and the judgment
// runs on the caller's goroutine alone, so the detector has nothing in it to find.
// envoy-go-race-impossible's step "Test what the race build cannot run at all or at full size"
// runs it at full size.

package api

import (
	"context"
	"runtime"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cputest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The read route judges any document, at any setting of the roots, for any signed-in caller, so
// its judgment of the largest document holds a bound. Two documents stand on an issue, with no
// root named: one of about 1 MB (the markdown of a document holds at most 1 MiB) whose every
// statement is boundBroken, and one of as many statements, each boundClean. The work of the
// judgment of the broken one (specFormOf at actRead), the CPU time of the thread that judges it
// (cputest.OnThread), and the bytes that the process allocates during it, are each less than
// boundWorkTimes times those of the clean one, the least of two samples of each.
// TestTheReadRouteAnswersAndStopsTheJudgmentOfADocumentOfOneMebibyte checks findings and
// cancellation in the ordinary and race builds, without measuring heap or CPU time.
func TestTheReadRouteJudgesADocumentOfOneMebibyteInBoundedWork(t *testing.T) {
	// Not parallel: it reads the whole process's heap statistics (heapAllocated, runtime/metrics'
	// /gc/heap/allocs:bytes) around each judgment, which every goroutine's allocations move, collects
	// the whole process's heap first (runtime.GC), and holds the judgment's CPU time to a ratio
	// (cputest.OnThread under boundWorkTimes), which the package's parallel tests' load on the cores
	// moves.
	tree := newSpecFormTree(t, testServerOptions{})
	served := tree.deps.SpecForm
	statements := boundBrokenStatements()
	documents := map[string]model.Artifact{
		"broken": uploadFormDocument(t, tree.handler, tree.root, "broken.md", boundStatements(boundBroken, statements)),
		"clean":  uploadFormDocument(t, tree.handler, tree.root, "clean.md", boundStatements(boundClean, statements)),
	}
	awaitSettled(t, tree.database, documents["broken"].ID, documents["clean"].ID)

	// judge judges the document name and gives the CPU time of the thread that judged it, the bytes
	// the process allocated meanwhile, and the count of its findings.
	judge := func(ctx context.Context, name string) (time.Duration, uint64, int, error) {
		runtime.GC()
		before := heapAllocated()
		named := []model.AskApprovalDocument{{ArtifactID: documents[name].ID, Name: documents[name].Name, Version: 1}}
		var (
			findings int
			err      error
		)
		work := cputest.OnThread(func() {
			var result specFormResult
			if result, err = served.specFormOf(ctx, tree.database.Pool, named, actRead); err == nil {
				findings = len(result.documents[0].findings)
			}
		})
		return work, heapAllocated() - before, findings, err
	}
	t.Run("the work", func(t *testing.T) {
		work, allocated := map[string]time.Duration{}, map[string]uint64{}
		findings := 0
		for sample := range 2 {
			for _, name := range []string{"clean", "broken"} {
				each, bytes, found, err := judge(context.Background(), name)
				if err != nil {
					t.Fatalf("judge the %s document: %v", name, err)
				}
				t.Logf("the %s document: %v of CPU, %.1f MB allocated", name, each, float64(bytes)/1e6)
				if name == "broken" {
					findings = found
				}
				if sample == 0 || each < work[name] {
					work[name] = each
				}
				if sample == 0 || bytes < allocated[name] {
					allocated[name] = bytes
				}
			}
		}
		if findings < statements {
			t.Fatalf("the judgment of %d broken statements gives %d findings, want one or more for each", statements, findings)
		}
		times := float64(work["broken"]) / float64(work["clean"])
		bytes := float64(allocated["broken"]) / float64(allocated["clean"])
		t.Logf("%d statements, %d findings: %.1f times the work and %.1f times the allocation of the clean document", statements, findings, times, bytes)
		if times >= boundWorkTimes || bytes >= boundWorkTimes {
			t.Errorf("the judgment of %d broken statements is %.1f times the work (%v) and %.1f times the allocation (%.1f MB) of as many clean ones, want less than %d times each",
				statements, times, work["broken"], bytes, float64(allocated["broken"])/1e6, boundWorkTimes)
		}
	})
}
