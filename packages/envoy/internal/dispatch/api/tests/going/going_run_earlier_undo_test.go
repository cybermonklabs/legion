//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

const earlierLandingWords = "Undo cannot take back this run here"

func landAsEarlierServer(t *testing.T, w testserver.CommandWitness, path string, row int, issue, before, title string, effect map[string]any) {
	t.Helper()
	run := strings.TrimPrefix(path, apitest.CommandBarRuns+"/")
	change, err := json.Marshal(map[string]any{"tool": "dispatch_issue_update", "class": "field",
		"arguments": map[string]any{"issue": issue, "title": title}})
	if err != nil {
		t.Fatal(err)
	}
	shown, err := json.Marshal(map[string]any{"item": issue, "issue": issue, "fields": []string{"title"},
		"before": map[string]any{"title": before}, "after": map[string]any{"title": title}})
	if err != nil {
		t.Fatal(err)
	}
	landed, err := json.Marshal(effect)
	if err != nil {
		t.Fatal(err)
	}
	apitest.SeedExec(t, w.Db, "store the row as an earlier server stored it", `update going_plan_rows
		set change = $3::json, shown = $4::json, needs = '{}' where run_id = $1::uuid and row = $2`, run, row, string(change), string(shown))
	apitest.SeedExec(t, w.Db, "store the landing as an earlier server stored it", `update going_plan_landings
		set effect = $3::jsonb where run_id = $1::uuid and row = $2`, run, row, string(landed))
}

func earlierFieldEffect(t *testing.T, w testserver.CommandWitness, issue, before, title string) map[string]any {
	t.Helper()
	return map[string]any{"kind": "field", "item": issue, "fields": []string{"title"}, "before": map[string]any{"title": before},
		"after": map[string]any{"title": title}, "sequence": apitest.ReadMarkedIssueState(t, w.Db, issue).LastSeq}
}

// TestAChangeThatAnEarlierServerLandedIsReversedByUndo undoes a finished run whose row and landing
// are in the form a server stored before this update: the run offers Undo, and Undo puts the
// field back.
func TestAChangeThatAnEarlierServerLandedIsReversedByUndo(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Harbour lights")
	path := w.CarryOutAll(t, "rename the harbour lights", apitest.E4Rename(t, issue, "Harbour beacons"))
	landAsEarlierServer(t, w, path, 0, issue, "Harbour lights", "Harbour beacons", earlierFieldEffect(t, w, issue, "Harbour lights", "Harbour beacons"))

	if run := readCommandRun(t, w, path); !run.Undoable || run.NoUndo != "" {
		t.Fatalf("the run an earlier server landed reads undoable %t with %q; want Undo offered and nothing said against it", run.Undoable, run.NoUndo)
	}
	undone := w.Undo(t, path, http.StatusOK)
	requireUndoField(t, undoLineOf(t, undone, 0), "title", true, "reversed")
	if title := w.IssueTitle(t, issue); title != "Harbour lights" {
		t.Fatalf("after the Undo %s is %q; want its title before the run, %q", issue, title, "Harbour lights")
	}
}

// TestARunWithAChangeThatUndoCannotReverseSaysSoAndReversesNothing reads and undoes a finished run
// that an earlier server landed, one of whose changes is a suggestion on a document, which this
// update cannot reverse: the run offers no Undo and says why, and Undo is refused in the same words
// and reverses none of its changes.
func TestARunWithAChangeThatUndoCannotReverseSaysSoAndReversesNothing(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	lights := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Harbour lights")
	rota := w.FileIssue(t, "Harbour rota")
	path := w.CarryOutAll(t, "rename the harbour lights and the rota",
		apitest.E4Rename(t, lights, "Harbour beacons"), apitest.E4Rename(t, rota, "Ferry rota"))
	landAsEarlierServer(t, w, path, 0, lights, "Harbour lights", "Harbour beacons", earlierFieldEffect(t, w, lights, "Harbour lights", "Harbour beacons"))
	landAsEarlierServer(t, w, path, 1, rota, "Harbour rota", "Ferry rota", map[string]any{"kind": "suggestion", "item": rota,
		"artifact": uuid.NewString(), "comment": uuid.NewString(), "fields": []string{"suggestion"}})

	if run := readCommandRun(t, w, path); run.Undoable || !strings.Contains(run.NoUndo, earlierLandingWords) {
		t.Fatalf("the run with a suggestion an earlier server landed reads undoable %t with %q; want no Undo and words saying %q", run.Undoable, run.NoUndo, earlierLandingWords)
	}
	req := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
	res := httptest.NewRecorder()
	w.Alice.ServeHTTP(res, req)
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, res); res.Code != http.StatusConflict || refusal.Code != "GOING_PLAN_FROM_EARLIER" ||
		!strings.Contains(refusal.Error, earlierLandingWords) {
		t.Fatalf("undo the run: %d %s; want 409 GOING_PLAN_FROM_EARLIER saying %q", res.Code, res.Body, earlierLandingWords)
	}
	for issue, title := range map[string]string{lights: "Harbour beacons", rota: "Ferry rota"} {
		if got := w.IssueTitle(t, issue); got != title {
			t.Errorf("the refused Undo left %s %q; want the run's %q, since it reverses none of the run's changes", issue, got, title)
		}
	}
	var kept int
	if err := w.Db.Pool.QueryRow(t.Context(), `select count(*) from going_plan_landings where run_id = $1::uuid and reversal is not null`,
		strings.TrimPrefix(path, apitest.CommandBarRuns+"/")).Scan(&kept); err != nil || kept != 0 {
		t.Fatalf("the refused Undo kept %d reversals (%v); want none", kept, err)
	}
}
