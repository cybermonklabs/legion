package cireports

import (
	"slices"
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

func TestEvidenceAtKeepsTheStagingReportMembers(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const label = "//x:y"
	const ref = "refs/heads/automation/merge-bot/019b0420-1234-7123-8123-123456789abc/1"
	const largeNumber = 1 << 32
	members := []citarget.GroupMember{{Number: 30, Head: baseCommit}, {Number: largeNumber, Head: formerCommit}}
	storeRun := func(commit string, attempt, checkID int64, members []citarget.GroupMember) string {
		t.Helper()
		report := targetReport(widgets, commit, checkID, "staging", "", label)
		selection := selectionHeader(widgets, commit, "", checkID+10)
		for _, header := range []*citarget.Header{&report.Header, &selection} {
			header.EventName, header.Ref, header.RunAttempt, header.Members = "push", ref, attempt, members
		}
		id := appended(t, database, report)
		selected(t, database, selection, baseCommit, []citarget.SelectedTarget{
			{Label: label, Selected: true, Tags: []string{}},
			{Label: "//x:unreached", Tags: []string{}},
		})
		return id
	}
	want := storeRun(headCommit, 1, 201, members)
	storeRun(headCommit, 1, 202, []citarget.GroupMember{{Number: 30, Head: formerCommit}, {Number: largeNumber, Head: baseCommit}})
	storeRun(headCommit, 2, 203, members)
	storeRun(otherCommit, 1, 204, members)
	run := GroupRun{Repository: widgets, Commit: headCommit, ID: 41, Attempt: 1}
	for _, member := range members {
		evidence, _, err := GroupEvidenceAt(t.Context(), database.Pool, run, member, label)
		if err != nil {
			t.Fatal(err)
		}
		if len(evidence.Reports) != 1 || evidence.Reports[0].ID != want || !slices.Equal(evidence.Reports[0].Members, members) {
			t.Fatalf("member %+v read reports %+v, want only report %s with members %+v", member, evidence.Reports, want, members)
		}
		if len(evidence.Selections) != 1 || !slices.Equal(evidence.Selections[0].Members, members) {
			t.Fatalf("member %+v read selections %+v, want one selection with members %+v", member, evidence.Selections, members)
		}
		reached, found, err := GroupReachedTargets(t.Context(), database.Pool, run, member)
		if err != nil || !found || !slices.Equal(reached, []string{label}) {
			t.Fatalf("member %+v reached %v (found=%t, err=%v), want only %s", member, reached, found, err, label)
		}
	}
	if reached, found, err := GroupReachedTargets(t.Context(), database.Pool, run, citarget.GroupMember{Number: 30, Head: otherCommit}); err != nil || found || len(reached) != 0 {
		t.Fatalf("stale head read %v (found=%t, err=%v), want no selection", reached, found, err)
	}
}
