package cireports

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/citarget"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestStateAtReadsOneCommitOfOneRepository: a pass stored at the base B decides nothing at the
// head H, where the run did not select the target, and a pass of another repository at H decides
// nothing in this one. The repository is compared without case, and a selector in Bazel's
// main-repository spelling, padded with spaces, reads the reports of the plain label.
func TestStateAtReadsOneCommitOfOneRepository(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const label = "//x:y"
	sel := citarget.Selector{Target: label}
	appended(t, database, targetReport(widgets, baseCommit, 11, "base", "", label))
	selected(t, database, selectionHeader(widgets, headCommit, "", 12), baseCommit, notSelected(label))
	requireState(t, database, widgets, headCommit, sel, citarget.StateNotSelected, "did not select")
	requireState(t, database, widgets, baseCommit, sel, citarget.StatePass)

	appended(t, database, targetReport("other/repo", headCommit, 13, "other", "", label))
	requireState(t, database, "other/repo", headCommit, sel, citarget.StatePass)
	requireState(t, database, widgets, headCommit, sel, citarget.StateNotSelected)

	for _, spelled := range []string{"Acme/Widgets", "ACME/WIDGETS"} {
		requireState(t, database, spelled, headCommit, sel, citarget.StateNotSelected)
		requireState(t, database, spelled, baseCommit, sel, citarget.StatePass)
	}
	if answer := requireState(t, database, widgets, baseCommit, citarget.Selector{Target: " @@//x:y "}, citarget.StatePass); answer.Target != label {
		t.Fatalf("the padded canonical selector answered for %q, want %q", answer.Target, label)
	}
}

// TestStateAtNamesTheDecidingReport: of two check runs of one job at a commit, the newer decides,
// though it was stored first and the older one failed, and the answer carries the newer report's
// id, check run and the time the store took it.
func TestStateAtNamesTheDecidingReport(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const label = "//x:y"
	newer := appended(t, database, targetReport(widgets, headCommit, 202, "newer", "", label))
	older := appended(t, database, targetReport(widgets, headCommit, 101, "older", label, label))
	answer := requireState(t, database, widgets, headCommit, citarget.Selector{Target: label}, citarget.StatePass)
	if answer.CheckRunID != 202 || answer.ReportID != newer {
		t.Fatalf("the answer names check run %d, report %s; want the newer check run 202, report %s", answer.CheckRunID, answer.ReportID, newer)
	}
	newerAt, olderAt := recordedAt(t, database, newer), recordedAt(t, database, older)
	if newerAt.Equal(olderAt) {
		t.Fatalf("both reports were stored at %s, so the answer's time names neither alone", newerAt)
	}
	if !answer.RecordedAt.Equal(newerAt) {
		t.Fatalf("the answer was recorded at %s, want the deciding report's %s (the older report's is %s)", answer.RecordedAt, newerAt, olderAt)
	}
}
