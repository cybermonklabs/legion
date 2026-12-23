package mergewindow_test

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// legionVerification is the deployment's approval check: the Legion verification run of App
// 5341240, a run Dispatch writes, which the results routes' selection leaves out of CI's evidence.
var legionVerification = mergewindow.ApprovalCheck{Name: "Legion verification", AppID: 5341240}

// harnessWindowApp is the App of the harness's GitHub client, whose runs of the window's own check
// the evaluator posts.
const harnessWindowApp = 1

// The window judges a head's checks from Dispatch's CI record by GitHub's rule alone
// (cievents.WindowView), never through the selection's filter of the runs Dispatch writes. With the
// approval check Legion verification of App 5341240 configured and test, the window's own check and
// the approval check required: the trusted App's passing run of the approval check at the head is
// in the window's view, and the ask for a read of it that the view's record makes
// (delivery.CIWindow.RecordHead) brings the read the window takes the approval from; a failing run
// of the window's own check (merge-window) holds nothing, and the view holds it in no set
// (mergewindow.IsMergeOutputCheck, which delivery's windowView applies); a failing test holds the
// pull request. The window reads GitHub here
// only through the refresh, never a complete pass, whose list of the open pull requests would read
// the approval whatever the view held, so the approval comes from the view's ask alone. Mutants:
// the view built from the selection's input with the list of the runs Dispatch writes
// (cievents.SelectionInput with cievents.DispatchChecks), which leaves the approval run out of the
// view, so no read is asked and no approval taken (both rows fail); IsMergeOutputCheck not applied to
// the view (merge-window in its failed set; both rows fail); a failing run not read as failed (test
// running, not failed; the second row fails).
func TestTheWindowJudgesItsChecksOutsideTheSelectionFilter(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	for _, row := range []struct {
		name string
		// test is the conclusion of the head's run of test.
		test cievidence.Conclusion
		// passed and failed are the names the recorded view of the head passes and fails, and
		// readiness what the window posts of #1 there, the head's short SHA in place of %s.
		passed, failed []string
		readiness      string
	}{
		{"a failing run of the window's own check", cievidence.ConclusionSuccess, []string{legionVerification.Name, "test"}, nil,
			"approval check Legion verification passed at %s"},
		{"a failing test", cievidence.ConclusionFailure, []string{legionVerification.Name}, []string{"test"},
			"not ready: the required check test failed at %s"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := mergewindowtest.NewHarness(t, storetest.Open(t), mergewindowtest.WithApprovalCheck(legionVerification))
			h.RequireChecks("test", checknames.MergeWindowCheck, legionVerification.Name)
			h.Issue("ACME-1", "ACME", 2, "A")
			head := h.Commit(h.Origin.SHA("main"), "add a file", map[string]string{"outside.txt": "outside the selection\n"})
			short := head[:7]
			h.Open(1, "ACME-1", head, "b1", "main")
			h.CI.Add(head,
				cievidence.CheckRun{ID: 101, Name: "test", AppID: 15368, AppSlug: "github-actions", CheckSuiteID: 1,
					Status: cievidence.RunCompleted, Conclusion: row.test},
				// The run the fake GitHub's read of #1 answers (GitHub.node), so the record and the read
				// hold one run of the approval check.
				cievidence.CheckRun{ID: 9001, Name: legionVerification.Name, AppID: legionVerification.AppID, CheckSuiteID: 2,
					Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess},
				cievidence.CheckRun{ID: 102, Name: checknames.MergeWindowCheck, AppID: harnessWindowApp, CheckSuiteID: 3,
					Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionFailure})
			h.SettleAsRecorded(1, head)
			h.Refresh()

			view, failedColumn := recordedWindowView(t, h, 1, head)
			if got := slices.Sorted(maps.Keys(view.Passed)); !slices.Equal(got, row.passed) {
				t.Errorf("the window's view of %s passes %v, want %v", short, got, row.passed)
			}
			if got := slices.Sorted(maps.Keys(view.Failed)); !slices.Equal(got, row.failed) || !slices.Equal(failedColumn, row.failed) {
				t.Errorf("the window's view of %s fails %v, its failed_checks %v; want both %v", short, got, failedColumn, row.failed)
			}
			for _, set := range []map[string]string{view.Passed, view.Failed, view.Running, view.NotPassed} {
				if detail, held := set[checknames.MergeWindowCheck]; held {
					t.Errorf("the window's view of %s holds its own check %s (%q), want it in no set", short, checknames.MergeWindowCheck, detail)
				}
			}
			if !slices.Contains(view.Runs, cievents.RunRef{ID: 9001, Name: legionVerification.Name, Status: "completed", Conclusion: "success"}) {
				t.Errorf("the window's view of %s keeps the runs %+v, want the approval check's run 9001 among them", short, view.Runs)
			}

			h.Pass()
			run, posted := h.GitHub.LatestCheckRun(head)
			readiness := strings.ReplaceAll(row.readiness, "%s", short)
			switch {
			case !posted:
				t.Fatalf("the window posted no check run at %s, want #1 %q", short, readiness)
			case !strings.Contains(run.Summary, "#1 (") || !strings.Contains(run.Summary, "; "+readiness+")"):
				t.Fatalf("at %s the window posted %+v, want #1 %q", short, run, readiness)
			case row.failed == nil && run.Conclusion != "success":
				t.Fatalf("at %s the window posted %+v, want #1 free and ready on the approval check", short, run)
			}
		})
	}
}

// recordedWindowView is the view of the checks of pull request number at head that the window
// keeps in its event projection, and its failed_checks column.
func recordedWindowView(t *testing.T, h *mergewindowtest.Harness, number int, head string) (cievents.WindowChecks, []string) {
	t.Helper()
	var raw []byte
	var failed []string
	if err := h.Store.Pool.QueryRow(t.Context(), `
		select settlement, failed_checks from pull_request_event_window_checks where repo = $1 and number = $2 and head_sha = $3`,
		mergewindowtest.Repo, number, head).Scan(&raw, &failed); err != nil {
		t.Fatalf("read the window's checks of #%d at %s: %v", number, head, err)
	}
	var view cievents.WindowChecks
	if err := json.Unmarshal(raw, &view); err != nil {
		t.Fatalf("decode the window's checks of #%d at %s: %v", number, head, err)
	}
	return view, failed
}
