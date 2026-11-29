package evals

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
)

// factsMarks is the Legion days the issue_facts changes of issue logged after seq mark, each as a
// pass's report names a day (line): the day of each change's t_old and of its t_new, where set.
// The facts' trigger records its changes in the change log's outbox, so this moves them into the
// log first, as the refresher's pass does before it reads.
func (r *refresherRig) factsMarks(t *testing.T, seq int64, project, issue string) []string {
	t.Helper()
	if _, err := delivery.DrainPending(t.Context(), r.database.Pool); err != nil {
		t.Fatalf("drain the change log's outbox: %v", err)
	}
	changes, err := delivery.ChangesSince(t.Context(), r.database.Pool, seq, 1000)
	if err != nil {
		t.Fatalf("read the changes after %d: %v", seq, err)
	}
	marked := []string{}
	for _, change := range changes {
		if change.Kind != delivery.ChangeKindIssueFacts || change.Repo != project || change.Ref != issue {
			continue
		}
		for _, at := range []*time.Time{change.TOld, change.TNew} {
			if at != nil {
				marked = append(marked, line(walkLegion, project, measures.Midnight(*at)))
			}
		}
	}
	slices.Sort(marked)
	return slices.Compact(marked)
}

// closeMarkProblems is what is wrong with the days one change of an issue's facts marked, against
// the issue's close days the change moved between, each a pass's report line: a day marked that is
// none of them, which counts no change of the issue, and a close day left unmarked. An open
// issue's change wants no day at all.
func closeMarkProblems(marked, closes []string) []string {
	var problems []string
	for _, day := range marked {
		if !slices.Contains(closes, day) {
			problems = append(problems, "marks "+day+", which is no close day of the issue")
		}
	}
	for _, day := range closes {
		if !slices.Contains(marked, day) {
			problems = append(problems, "leaves the close day "+day+" unmarked")
		}
	}
	return problems
}

// TestAFactsChangeMarksAndRewritesTheIssuesCloseDaysAlone: over the hand-written Legion history of
// EVAL, once every day is walked, each change of an issue's stored facts marks the Legion days
// that count the issue, its close day before the change and after it, and the pass after it
// rewrites a row of each of those days and no row of any other (expectDays; dispatch://INFRA-2916,
// R26 and check k29, whose reads of the stamps
// TestACloseMovedThirtyDaysReadsTheStampsOfItsCloseDaysAlone bounds):
//   - EVAL-3, closed on the history's third day, gains work on its first and second days: the
//     change marks its close day alone, and that day alone is rewritten;
//   - its close moves to the fifth day: the change marks the third and the fifth, and those two
//     alone are rewritten, neither of its two work days;
//   - EVAL-4, open, gains work on two days: the change marks no day and nothing is rewritten.
//
// The negative control is a change naming EVAL-3's work days in place of its close days: the pass
// must rewrite those two days, which count no change of the issue, and the same judgements, of the
// marks and of the days the pass wrote (dayProblems), must find it wrong.
func TestAFactsChangeMarksAndRewritesTheIssuesCloseDaysAlone(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	history := r.seedLegionEval(t)
	r.settle(t)
	r.pass(t)
	workFirst, workLast := legionHistoryDay(1).Add(20*time.Hour), history.d1.Add(6*time.Hour)
	closedLater := legionHistoryDay(5).Add(9 * time.Hour)
	legionDay := func(day time.Time) string { return line(walkLegion, "EVAL", measures.Midnight(day)) }

	worked := history.rows["EVAL-3"]
	worked.WorkFirstAt, worked.WorkLastAt, worked.WorkHours = &workFirst, &workLast, 5
	moved := worked
	moved.ClosedAt = &closedLater
	open := history.rows["EVAL-4"]
	open.WorkFirstAt, open.WorkLastAt, open.WorkHours = &workFirst, &workLast, 5
	steps := []struct {
		what   string
		row    string
		write  func()
		closes []string
	}{
		{"EVAL-3 gains work on two days and its close stands", "EVAL-3", func() {
			history.rows["EVAL-3"] = worked
			r.writeFacts(t, history, "EVAL-3")
		}, []string{legionDay(history.d2)}},
		{"EVAL-3's close moves two days on", "EVAL-3", func() {
			history.rows["EVAL-3"] = moved
			r.writeFacts(t, history, "EVAL-3")
		}, []string{legionDay(history.d2), legionDay(closedLater)}},
		{"EVAL-4 gains work on two days and stays open", "EVAL-4", func() {
			history.rows["EVAL-4"] = open
			r.writeFacts(t, history, "EVAL-4")
		}, nil},
	}
	before := r.dayRows(t)
	marks := 0
	for _, step := range steps {
		seq := r.latestSeq(t)
		step.write()
		marked := r.factsMarks(t, seq, "EVAL", step.row)
		marks += len(marked)
		for _, problem := range closeMarkProblems(marked, step.closes) {
			t.Errorf("%s: the change %s (marked %v, the close days are %v)", step.what, problem, marked, step.closes)
		}
		t.Logf("%s: the change marked %v; the close days are %v", step.what, marked, step.closes)
		before = r.expectDays(t, step.what, before, step.closes, step.closes)
	}
	if marks == 0 {
		t.Fatal("the changes marked no day, so the judgement read nothing")
	}

	// The negative control: a change of EVAL-3 naming its work days, which no day row counts it on.
	// The pass reads it and writes the days it names, so that the judgements, which are the ones
	// the steps above passed, are shown to find a change that names other days than the close
	// days wrong.
	seq := r.latestSeq(t)
	r.exec(t, "log a change naming EVAL-3's work days", `select delivery_change_log_pending('issue_facts', null, 'EVAL', 'EVAL-3', $1, $2)`,
		workFirst, workLast)
	marked := r.factsMarks(t, seq, "EVAL", "EVAL-3")
	controlBefore := r.dayRows(t)
	report, _ := r.pass(t)
	for _, day := range []string{legionDay(workFirst), legionDay(workLast)} {
		if !slices.Contains(report.sorted(), day) {
			t.Errorf("the pass of the change naming EVAL-3's work days wrote %v, not %s, so the negative control did not reach it", report.sorted(), day)
		}
	}
	closes := []string{legionDay(closedLater)}
	markProblems := closeMarkProblems(marked, closes)
	dayFaults := dayProblems("the negative control", report, controlBefore, r.dayRows(t), closes, nil)
	if len(markProblems) == 0 || len(dayFaults) == 0 {
		t.Errorf("a change marking EVAL-3's work days %v, whose pass wrote %v, passes as one marking its close day (mark problems %v, day problems %v), so the judgements prove nothing",
			marked, report.sorted(), markProblems, dayFaults)
	}
	t.Logf("%d changes judged, %d days marked. The negative control marked %v and its pass wrote %v, found wrong: %s; %d judgements of the days",
		len(steps), marks, marked, report.sorted(), strings.Join(markProblems, "; "), len(dayFaults))
}

// seedEarlyCloses adds to history, before its first walk, an issue of each of closes, EVAL-<n>,
// opened on the history's day -45, started the day after and closed at 9:00 on its day, the root of
// a tree of its own in acme/web with three hours of work, and stores their facts.
func (r *refresherRig) seedEarlyCloses(t *testing.T, history *legionEval, closes map[int]time.Time) {
	t.Helper()
	opened, started := legionHistoryDay(-45), legionHistoryDay(-44)
	var keys []string
	for _, number := range slices.Sorted(maps.Keys(closes)) {
		key := fmt.Sprintf("EVAL-%d", number)
		r.exec(t, "the issue "+key, `
			insert into issues (key, project_key, number, title, status, rank, repo, created_by, created_at)
			values ($1, 'EVAL', $2, 'An issue', 'in_progress', $3, 'acme/web', $4::jsonb, $5)
		`, key, number, fmt.Sprintf("%08d", number), history.actor, opened)
		closed := closes[number].Add(9 * time.Hour)
		history.rows[key] = legionfacts.Row{Project: "EVAL", Issue: key, ClosedFacts: metrics.ClosedFacts{IssueFacts: metrics.IssueFacts{
			OpenedAt: opened, ClosedAt: &closed, Root: true, Tree: key, WorkHours: 3,
			StartedAt: &started, PhaseHours: map[string]float64{}, Bars: map[string]metrics.BarPart{}, IdleByRole: map[string]float64{},
		}}}
		keys = append(keys, key)
	}
	r.writeFacts(t, history, keys...)
}

// TestACloseMovedThirtyDaysReadsTheStampsOfItsCloseDaysAlone: over the hand-written Legion history
// of EVAL with two more issues closed long before it (EVAL-6 on the history's day -41 and EVAL-5
// on its day -36, so no series' first input day moves with them), once every day is walked,
// EVAL-5's close moves 30 days on, to day -6. The change marks the two close days alone, and the
// pass that reads it writes the two close days, a row of each and of no other day.
func TestACloseMovedThirtyDaysReadsTheStampsOfItsCloseDaysAlone(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx := t.Context()
	history := r.seedLegionEval(t)
	from, to := legionHistoryDay(-36), legionHistoryDay(-6)
	r.seedEarlyCloses(t, history, map[int]time.Time{5: from, 6: legionHistoryDay(-41)})
	r.settle(t)
	r.pass(t)
	closes := []string{line(walkLegion, "EVAL", from), line(walkLegion, "EVAL", to)}
	moved := history.rows["EVAL-5"]
	closedAt := to.Add(9 * time.Hour)
	moved.ClosedAt = &closedAt
	history.rows["EVAL-5"] = moved
	seq := r.latestSeq(t)
	r.writeFacts(t, history, "EVAL-5")
	if problems := closeMarkProblems(r.factsMarks(t, seq, "EVAL", "EVAL-5"), closes); len(problems) > 0 {
		t.Fatalf("the change of EVAL-5's close %v", problems)
	}

	before := r.dayRows(t)
	report, _ := r.refreshIn(ctx, t, nil)
	for _, problem := range dayProblems("the pass of EVAL-5's moved close", report, before, r.dayRows(t), closes, closes) {
		t.Error(problem)
	}
}
