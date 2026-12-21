package cireports

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/citarget"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// race runs count writes at once, each made by write with its index, and answers each write's
// error, by index.
func race(count int, write func(index int) error) []error {
	errs := make([]error, count)
	start := make(chan struct{})
	var wait sync.WaitGroup
	for index := range errs {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			errs[index] = write(index)
		}()
	}
	close(start)
	wait.Wait()
	return errs
}

// TestReportBoundsAreStoredBounds holds the two stored bounds: MaxTargetRows rows of one target at
// one commit, and MaxSelectionReports selection reports at one commit, each counted under the
// repository's name without case. A write past a bound stores none of its rows, commits a
// permanent mark and is refused; a mark withholds a pass, but a stored failure still fails and a
// report at a commit whose selections are marked still decides.
func TestReportBoundsAreStoredBounds(t *testing.T) {
	t.Parallel()
	spellings := []string{widgets, "Acme/Widgets"}

	t.Run("A8 racing batches under the name's case variants store exactly up to the per-target bound, and one more is refused whole, marking each target it carried", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		const full, carried, room, racing = "//example:checks_test", "//example:other_test", 4, 12
		batch := func(index int, invocation string, labels ...string) citarget.Report {
			return targetReport(spellings[index%len(spellings)], headCommit, 811, invocation, "", labels...)
		}
		for index := range citarget.MaxTargetRows - room {
			appended(t, database, batch(index, fmt.Sprintf("bound-%d", index), full))
		}
		stored := 0
		for _, err := range race(racing, func(index int) error {
			_, err := AppendTarget(t.Context(), database.Pool, project, batch(index, fmt.Sprintf("race-%d", index), full))
			return err
		}) {
			if err == nil {
				stored++
				continue
			}
			requireBound(t, err, "target", citarget.MaxTargetRows, headCommit, []string{full})
		}
		rows := count(t, database, `select count(*) from ci_target_rows where target = $1`, full)
		if stored != room || rows != citarget.MaxTargetRows {
			t.Fatalf("racing batches stored %d of %d free rows; the target holds %d rows, want %d", stored, room, rows, citarget.MaxTargetRows)
		}
		// Each spelling is refused twice: its marks are written once.
		for index := range 2 * len(spellings) {
			_, err := AppendTarget(t.Context(), database.Pool, project, batch(index, "past-the-bound", full, carried))
			requireBound(t, err, "target", citarget.MaxTargetRows, headCommit, []string{full, carried})
			headers := count(t, database, `select count(*) from ci_target_reports`)
			rows := count(t, database, `select count(*) from ci_target_rows`)
			if headers != citarget.MaxTargetRows || rows != citarget.MaxTargetRows {
				t.Fatalf("a refused batch partly stored: headers=%d rows=%d, want %d each", headers, rows, citarget.MaxTargetRows)
			}
		}
		requireMarks := func(what string) {
			t.Helper()
			for _, spelling := range spellings {
				if marks := overflowMarks(t, database, "target", spelling, headCommit); !slices.Equal(marks, []string{full, carried}) {
					t.Fatalf("%s: the target marks of %s are %q, want one for each target its refused batches carried", what, spelling, marks)
				}
			}
		}
		requireMarks("after the refusals")
		appended(t, database, batch(1, "later", carried))
		requireMarks("after a later batch of a marked target was stored")
	})

	t.Run("A8 racing selection reports under the name's case variants and three configurations store exactly up to the per-commit bound, and one more is refused whole, marking the commit", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		const room, racing = 4, 12
		write := func(index int) error {
			header := selectionHeader(spellings[index%len(spellings)], headCommit, []string{"", "race", "natslive"}[index%3], int64(1000+index))
			_, err := AppendSelection(t.Context(), database.Pool, project, header, baseCommit, notSelected("//example:checks_test"))
			return err
		}
		for index := range citarget.MaxSelectionReports - room {
			if err := write(index); err != nil {
				t.Fatalf("selection report %d within the bound: %v", index, err)
			}
		}
		stored := 0
		for _, err := range race(racing, func(index int) error { return write(citarget.MaxSelectionReports + index) }) {
			if err == nil {
				stored++
				continue
			}
			requireBound(t, err, "selection", citarget.MaxSelectionReports, headCommit, nil)
		}
		headers := count(t, database, `select count(*) from ci_selection_reports`)
		if stored != room || headers != citarget.MaxSelectionReports {
			t.Fatalf("racing reports stored %d of %d free reports; the commit holds %d, want %d", stored, room, headers, citarget.MaxSelectionReports)
		}
		// Each spelling is refused twice: its mark is written once.
		for index := range 2 * len(spellings) {
			requireBound(t, write(index), "selection", citarget.MaxSelectionReports, headCommit, nil)
			headers := count(t, database, `select count(*) from ci_selection_reports`)
			rows := count(t, database, `select count(*) from ci_selection_rows`)
			if headers != citarget.MaxSelectionReports || rows != citarget.MaxSelectionReports {
				t.Fatalf("a refused selection partly stored: headers=%d rows=%d, want %d each", headers, rows, citarget.MaxSelectionReports)
			}
		}
		for _, spelling := range spellings {
			if marks := overflowMarks(t, database, "selection", spelling, headCommit); !slices.Equal(marks, []string{""}) {
				t.Fatalf("the selection marks of %s are %q, want the commit's one", spelling, marks)
			}
		}
	})

	t.Run("D14 the per-target bound derives at exactly its rows, and a refused batch leaves each target it carried no pass but keeps a stored failure", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		const passed, failing, carried = "//example:checks_test", "//example:failing_test", "//example:carried_test"
		bound := fmt.Sprint(citarget.MaxTargetRows)
		for index := range citarget.MaxTargetRows {
			failed := ""
			if index == 0 {
				failed = failing
			}
			appended(t, database, targetReport(widgets, headCommit, 801, fmt.Sprintf("bound-%d", index), failed, passed, failing))
		}
		requireState(t, database, widgets, headCommit, citarget.Selector{Target: passed}, citarget.StatePass)
		requireState(t, database, widgets, headCommit, citarget.Selector{Target: failing}, citarget.StateFail)
		requireState(t, database, widgets, headCommit, citarget.Selector{Target: carried}, citarget.StateNoResult)
		_, err := AppendTarget(t.Context(), database.Pool, project, targetReport(widgets, headCommit, 801, "past-the-bound", "", passed, failing, carried))
		requireBound(t, err, "target", citarget.MaxTargetRows, headCommit, []string{carried, passed, failing})
		if marks := overflowMarks(t, database, "target", widgets, headCommit); !slices.Equal(marks, []string{carried, passed, failing}) {
			t.Fatalf("the target marks are %q, want one for each target the refused batch carried", marks)
		}
		if headers, rows := count(t, database, `select count(*) from ci_target_reports`), count(t, database, `select count(*) from ci_target_rows`); headers != citarget.MaxTargetRows || rows != 2*citarget.MaxTargetRows {
			t.Fatalf("the refused batch partly stored: headers=%d rows=%d, want %d and %d", headers, rows, citarget.MaxTargetRows, 2*citarget.MaxTargetRows)
		}
		appended(t, database, targetReport(widgets, headCommit, 801, "later", "", carried))
		requireState(t, database, widgets, headCommit, citarget.Selector{Target: passed}, citarget.StateNoResult, bound, headCommit)
		requireState(t, database, widgets, headCommit, citarget.Selector{Target: carried}, citarget.StateNoResult, bound, headCommit)
		requireState(t, database, widgets, headCommit, citarget.Selector{Target: failing}, citarget.StateFail)
	})

	t.Run("D14 the per-commit selection bound derives at exactly its reports, and a refused report withholds the commit's nonselection but not a report there", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		const label = "//example:checks_test"
		sel := citarget.Selector{Target: label}
		for index := range citarget.MaxSelectionReports {
			selected(t, database, selectionHeader(widgets, headCommit, "", int64(2000+index)), baseCommit, notSelected(label))
		}
		requireState(t, database, widgets, headCommit, sel, citarget.StateNotSelected)
		_, err := AppendSelection(t.Context(), database.Pool, project, selectionHeader(widgets, headCommit, "", 3000), baseCommit, notSelected(label))
		requireBound(t, err, "selection", citarget.MaxSelectionReports, headCommit, nil)
		requireState(t, database, widgets, headCommit, sel, citarget.StateNoResult, fmt.Sprint(citarget.MaxSelectionReports), headCommit)
		appended(t, database, targetReport(widgets, headCommit, 804, "head", "", label))
		requireState(t, database, widgets, headCommit, sel, citarget.StatePass)
	})
}

// TestAReportIsImmutable: each of the five tables refuses an update and a delete of a row the
// writers stored, and keeps the row.
func TestAReportIsImmutable(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	appended(t, database, targetReport(widgets, headCommit, 1, "one", "", "//x:y"))
	for index := range citarget.MaxSelectionReports {
		selected(t, database, selectionHeader(widgets, headCommit, "", int64(index+1)), baseCommit, notSelected("//x:y"))
	}
	_, err := AppendSelection(t.Context(), database.Pool, project, selectionHeader(widgets, headCommit, "", 999), baseCommit, notSelected("//x:y"))
	requireBound(t, err, "selection", citarget.MaxSelectionReports, headCommit, nil)
	for _, row := range []struct{ table, column string }{
		{"ci_target_reports", "job"},
		{"ci_target_rows", "target"},
		{"ci_selection_reports", "base_sha"},
		{"ci_selection_rows", "selected"},
		{"ci_report_overflow", "target"},
	} {
		held := count(t, database, "select count(*) from "+row.table)
		if held == 0 {
			t.Fatalf("%s holds no row to change", row.table)
		}
		for _, statement := range []string{
			fmt.Sprintf("update %s set %s = %s", row.table, row.column, row.column),
			"delete from " + row.table,
		} {
			if _, err := database.Pool.Exec(t.Context(), statement); err == nil || !strings.Contains(err.Error(), "immutable") {
				t.Fatalf("%s: %v, want the refusal of an immutable report", statement, err)
			}
		}
		if after := count(t, database, "select count(*) from "+row.table); after != held {
			t.Fatalf("%s held %d rows and holds %d after the refused writes", row.table, held, after)
		}
	}
}

// TestAContradictoryDuplicateIsRefusedWhole: a batch of an invocation already stored that
// observes one of its targets otherwise is refused before any row is stored, the targets it
// agrees on and the ones it adds included. A retry that observes the same, in another spelling,
// is stored again, and so is the contradicting batch under another invocation.
func TestAContradictoryDuplicateIsRefusedWhole(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const first, second, added = "//x:first_test", "//x:second_test", "//x:added_test"
	appended(t, database, targetReport(widgets, headCommit, 7, "invocation", "", first, second))
	retry := targetReport(widgets, headCommit, 7, "invocation", "", "@@"+first, "@@"+second)
	for index := range retry.Records {
		retry.Records[index].Tags, retry.Records[index].Cases = nil, nil
	}
	appended(t, database, retry)
	tables := func() [3]int64 {
		return [3]int64{
			count(t, database, `select count(*) from ci_target_reports`),
			count(t, database, `select count(*) from ci_target_rows`),
			count(t, database, `select count(*) from ci_report_overflow`),
		}
	}
	held := tables()
	if held != [3]int64{2, 4, 0} {
		t.Fatalf("the report and its retry left reports, rows and marks %v, want [2 4 0]", held)
	}
	contradicting := targetReport(widgets, headCommit, 7, "invocation", second, first, second, added)
	_, err := AppendTarget(t.Context(), database.Pool, project, contradicting)
	var contradiction *ContradictionError
	if !errors.As(err, &contradiction) || contradiction.Target != second {
		t.Fatalf("the contradicting batch: %v, want a contradiction of %s", err, second)
	}
	if !strings.Contains(contradiction.Error(), second) {
		t.Fatalf("the refusal's words %q omit the target %s", contradiction.Error(), second)
	}
	if after := tables(); after != held {
		t.Fatalf("the refused batch changed reports, rows and marks from %v to %v", held, after)
	}
	contradicting.Invocation = "another-invocation"
	appended(t, database, contradicting)
}

// TestAReportIsStoredInTheSpellingTheReadsCompare: a selection that names its target in Bazel's
// main-repository spelling, in a configuration padded and named with ci, and a target report in a
// configuration named with ci, are each read by a selector of the plain label and of race, the
// configuration's key. A batch of the stored invocation that observes the target otherwise, in
// another spelling of that configuration, is a contradiction.
func TestAReportIsStoredInTheSpellingTheReadsCompare(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const label = "//x:y"
	inAny, inRace := citarget.Selector{Target: label}, citarget.Selector{Target: label, Config: "race"}
	selected(t, database, selectionHeader(widgets, headCommit, " race  ci ", 12), baseCommit, notSelected("@@"+label))
	requireState(t, database, widgets, headCommit, inAny, citarget.StateNotSelected, "did not select")
	requireState(t, database, widgets, headCommit, inRace, citarget.StateNotSelected, "did not select")

	report := targetReport(widgets, baseCommit, 11, "invocation", "", label)
	report.Configuration = "ci race"
	appended(t, database, report)
	requireState(t, database, widgets, baseCommit, inRace, citarget.StatePass)

	contradicting := targetReport(widgets, baseCommit, 11, "invocation", label, label)
	contradicting.Configuration = "race"
	_, err := AppendTarget(t.Context(), database.Pool, project, contradicting)
	var contradiction *ContradictionError
	if !errors.As(err, &contradiction) || contradiction.Target != label {
		t.Fatalf("a batch of the invocation that fails %s, its configuration spelled otherwise: %v, want a contradiction of %s", label, err, label)
	}
}

// TestAReportMarksTheIssuesWhoseHeadItIs: a report at the head of an open pull request, or at one
// of its former heads, marks the check states owed of the issue it is attributed to once, and so
// do a selection report and a refusal at a bound there. A report at a commit that is no head marks
// nothing.
func TestAReportMarksTheIssuesWhoseHeadItIs(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const issue = "ACME-1"
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`insert into projects (key, name, default_assignee) values ($1, 'Acme', 'alice')`, []any{project}},
		{`insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, $2, 1, 'Widgets', '{"kind":"user","id":"alice"}', 'U')`, []any{issue, project}},
		{`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at,
				merged_at, attribution_rule)
			values ($1, 7, $2, 'legion/work', 'main', 'open', $3, now(), now(), null, 0)`, []any{widgets, headCommit, issue}},
		{`insert into pull_request_former_heads (repo, number, head_sha) values ($1, 7, $2)`, []any{widgets, formerCommit}},
	} {
		if _, err := database.Pool.Exec(t.Context(), statement.sql, statement.args...); err != nil {
			t.Fatalf("%s: %v", statement.sql, err)
		}
	}
	marks := func() int64 {
		return count(t, database, `select count(*) from check_states_owed where issue_key = $1`, issue)
	}
	requireMarked := func(what string, write func()) {
		t.Helper()
		before := marks()
		write()
		if after := marks(); after != before+1 {
			t.Fatalf("%s left %d marks of %s, want one", what, after-before, issue)
		}
	}
	requireMarked("a report at the head", func() {
		appended(t, database, targetReport("Acme/Widgets", headCommit, 1, "head", "", "//x:y"))
	})
	requireMarked("a report at the former head", func() {
		appended(t, database, targetReport(widgets, formerCommit, 2, "former", "", "//x:y"))
	})
	requireMarked("a selection report at the head", func() {
		selected(t, database, selectionHeader(widgets, headCommit, "", 3), baseCommit, notSelected("//x:y"))
	})
	for index := range citarget.MaxSelectionReports {
		selected(t, database, selectionHeader(widgets, formerCommit, "", int64(100+index)), baseCommit, notSelected("//x:y"))
	}
	requireMarked("a refusal at the former head's selection bound", func() {
		_, err := AppendSelection(t.Context(), database.Pool, project, selectionHeader(widgets, formerCommit, "", 999), baseCommit, notSelected("//x:y"))
		requireBound(t, err, "selection", citarget.MaxSelectionReports, formerCommit, nil)
	})
	all := `select count(*) from check_states_owed`
	before := count(t, database, all)
	appended(t, database, targetReport(widgets, otherCommit, 4, "other", "", "//x:y"))
	if after := count(t, database, all); after != before {
		t.Fatalf("a report at a commit that is no head left %d marks", after-before)
	}
}
