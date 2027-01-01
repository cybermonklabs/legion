//go:build testhooks

package going_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"sync"
	"testing"
)

func TestCommandBarFilesLikeTitlesOfOnePlanWhenASchemaInstallOvertakesEachCreate(t *testing.T) {
	built := pmdoc.BuiltSchemaVersion() + 1
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, built))
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Dashboard: slow first load")
	var mu sync.Mutex
	runs, installs, overtaken, since := 0, 0, false, built
	w.Server.Hooks.NearCopyGateRun = func() {
		mu.Lock()
		defer mu.Unlock()
		runs++
		if overtaken {
			overtaken = false
			return
		}
		overtaken = true
		if since == 1 {
			since = built
		} else {
			since = 1
		}
		installs++
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
			t.Errorf("install: %v", err)
		}
	}
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:create"}},
		`{"issues":[{"title":"CSV export: quote comma-containing fields in parser"},{"title":"CSV export: quote comma-containing fields in writer"},{"title":"Dashboard: slow first load"}]}`)
	path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "file these for " + apitest.CommandWitnessProject, Line: "do"})
	w.Approve(t, path)
	rows := w.Reaches(t, path, "done").Plan.Rows
	var issues int
	if err := w.Db.Pool.QueryRow(t.Context(), `select count(*) from issues where title like 'CSV export%'`).Scan(&issues); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if installs != 3 || runs != 5 {
		t.Fatalf("the check ran %d times over %d installs, want 5 over 3: each create overtaken once, and the copy refused on its first run", runs, installs)
	}
	if len(rows) != 3 || rows[0].State != "done" || rows[1].State != "done" || rows[2].State != "failed" || issues != 2 {
		t.Fatalf("rows %+v and %d stored issues, want both like titles filed once and the copy of the older issue refused", rows, issues)
	}
}
