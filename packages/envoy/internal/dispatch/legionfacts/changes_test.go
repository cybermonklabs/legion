package legionfacts

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const factsProject = "LEGION"

var factsOpened = time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)

func factsDatabase(t *testing.T) *store.Pool {
	t.Helper()
	return storetest.Open(t).Pool
}

func seedFactsIssues(t *testing.T, pool *store.Pool, numbers ...int) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, factsProject); err != nil {
		t.Fatalf("write the project the facts belong to: %v", err)
	}
	if _, err := pool.Exec(t.Context(), `
		insert into issues (key, project_key, number, title, rank, created_by, created_at)
		select $1 || '-' || n, $1, n, 'An issue with stored facts', lpad(n::text, 8, '0'),
		       '{"kind":"user","id":"alice"}'::jsonb, $3
		from unnest($2::int[]) as n
	`, factsProject, numbers, factsOpened); err != nil {
		t.Fatalf("write the issues the facts belong to: %v", err)
	}
}

func workedAt(day, hour int) time.Time {
	return time.Date(2026, 11, day, hour, 0, 0, 0, time.UTC)
}

func workedRow(issue string, first, last, closed *time.Time) Row {
	return Row{Project: factsProject, Issue: issue, ClosedFacts: metrics.ClosedFacts{IssueFacts: metrics.IssueFacts{
		OpenedAt: factsOpened, WorkFirstAt: first, WorkLastAt: last, ClosedAt: closed,
	}}}
}

func changeLogHead(t *testing.T, pool *store.Pool) int64 {
	t.Helper()
	if _, err := delivery.DrainPending(t.Context(), pool); err != nil {
		t.Fatalf("drain the change log's outbox: %v", err)
	}
	head, err := delivery.ChangesHead(t.Context(), pool)
	if err != nil {
		t.Fatalf("read the change log's head: %v", err)
	}
	return head.Seq
}

func changesLogged(t *testing.T, pool *store.Pool, seq int64) []delivery.Change {
	t.Helper()
	if _, err := delivery.DrainPending(t.Context(), pool); err != nil {
		t.Fatalf("drain the change log's outbox: %v", err)
	}
	changes, err := delivery.ChangesSince(t.Context(), pool, seq, 1000)
	if err != nil {
		t.Fatalf("read the changes after %d: %v", seq, err)
	}
	return changes
}

func markedDays(change delivery.Change) []string {
	days := []string{}
	for _, at := range []*time.Time{change.TOld, change.TNew} {
		if at != nil {
			days = append(days, at.UTC().Format(time.DateOnly))
		}
	}
	slices.Sort(days)
	return slices.Compact(days)
}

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

func TestOneFactsWriteLogsOneIssueFactsChange(t *testing.T) {
	pool := factsDatabase(t)
	seedFactsIssues(t, pool, 1)
	first, last, closed := workedAt(4, 9), workedAt(4, 17), workedAt(4, 18)
	head := changeLogHead(t, pool)

	written, err := WriteProject(t.Context(), pool, ProjectWrite{
		Project: factsProject, Rows: []Row{workedRow("LEGION-1", &first, &last, &closed)}, Whole: true,
	})
	if err != nil {
		t.Fatalf("write the facts: %v", err)
	}
	changes := changesLogged(t, pool, head)
	if len(changes) != 1 {
		t.Fatalf("one facts write logged %d changes, want one: %+v", len(changes), changes)
	}
	logged := changes[0]
	if logged.Kind != delivery.ChangeKindIssueFacts || logged.Repo != factsProject || logged.Ref != "LEGION-1" || logged.RunKind != "" {
		t.Fatalf("the change = %+v, want kind %s, repo %s, ref LEGION-1 and no run kind", logged, delivery.ChangeKindIssueFacts, factsProject)
	}
	if logged.TOld != nil || !sameTime(logged.TNew, &closed) {
		t.Fatalf("the change's moments = %v and %v, want none before (the row is new) and its close %s after",
			logged.TOld, logged.TNew, closed)
	}
	t.Logf("1 row written, %d issue changed, %d change logged: kind %s, repo %s, ref %s, marking %v",
		len(written), len(changes), logged.Kind, logged.Repo, logged.Ref, markedDays(logged))
}

func TestOneFilingsWriteLogsOneIssueFilingsChange(t *testing.T) {
	pool := factsDatabase(t)
	seedFactsIssues(t, pool, 1, 2)
	filed := workedAt(4, 10)
	filing := Filing{Project: factsProject, IssueFiling: metrics.IssueFiling{FiledIssue: metrics.FiledIssue{
		Key: "LEGION-2", At: filed, Filer: "architect", FilerIssue: "LEGION-1", FilerPhase: "design", Class: metrics.ClassInTreeAtDesign,
	}, Root: "LEGION-1"}}
	write := func(what string, filings ...Filing) []delivery.Change {
		t.Helper()
		head := changeLogHead(t, pool)
		if err := WriteFilings(t.Context(), pool, FilingsWrite{Project: factsProject, Whole: true, Filings: filings}); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return changesLogged(t, pool, head)
	}

	changes := write("write the filing", filing)
	if len(changes) != 1 {
		t.Fatalf("one filings write logged %d changes, want one: %+v", len(changes), changes)
	}
	logged := changes[0]
	if logged.Kind != delivery.ChangeKindIssueFilings || logged.Repo != factsProject || logged.Ref != "LEGION-2" || logged.RunKind != "" {
		t.Fatalf("the change = %+v, want kind %s, repo %s, ref LEGION-2 and no run kind", logged, delivery.ChangeKindIssueFilings, factsProject)
	}
	if logged.TOld != nil || !sameTime(logged.TNew, &filed) {
		t.Fatalf("the change's moments = %v and %v, want none before (the row is new) and its filing %s after", logged.TOld, logged.TNew, filed)
	}
	if again := write("write the same filing again", filing); len(again) != 0 {
		t.Errorf("a second write of the same filing logged %d changes, want none: %+v", len(again), again)
	}
	moved := filing
	moved.Class = metrics.ClassInTreeLater
	reclassed := write("write the filing under another class", moved)
	if len(reclassed) != 1 || !sameTime(reclassed[0].TOld, &filed) || !sameTime(reclassed[0].TNew, &filed) {
		t.Errorf("a write that moved the filing's class logged %+v, want one change carrying its filing %s before and after", reclassed, filed)
	}
	t.Logf("1 filing written: %d change logged, kind %s, repo %s, ref %s, marking %v; the same filing again logged none, and its class moved logged %d",
		len(changes), logged.Kind, logged.Repo, logged.Ref, markedDays(logged), len(reclassed))
}

func TestAFactsWriteThatMovesOnlyTheUpdatedTimeLogsNoChange(t *testing.T) {
	pool := factsDatabase(t)
	seedFactsIssues(t, pool, 2)
	first, last := workedAt(4, 9), workedAt(4, 17)
	row := workedRow("LEGION-2", &first, &last, nil)
	if _, err := WriteProject(t.Context(), pool, ProjectWrite{Project: factsProject, Rows: []Row{row}, Whole: true}); err != nil {
		t.Fatalf("write the facts: %v", err)
	}
	head := changeLogHead(t, pool)

	row.UpdatedAt = factsOpened.Add(48 * time.Hour)
	rewritten, err := WriteProject(t.Context(), pool, ProjectWrite{Project: factsProject, Rows: []Row{row}, Whole: true})
	if err != nil {
		t.Fatalf("write the same facts again: %v", err)
	}
	if len(rewritten) != 0 {
		t.Errorf("WriteProject rewrote %v, want nothing: the row's facts already match", rewritten)
	}
	moved, err := pool.Exec(t.Context(), `update issue_facts set updated_at = updated_at + interval '1 hour'`)
	if err != nil {
		t.Fatalf("move the row's updated_at: %v", err)
	}
	if moved.RowsAffected() != 1 {
		t.Fatalf("the update moved the updated_at of %d rows, want the one row written above: an "+
			"update that hit no row proves nothing about what the trigger ignores", moved.RowsAffected())
	}
	changes := changesLogged(t, pool, head)
	if len(changes) != 0 {
		t.Fatalf("a pass that moved only the row's time logged %+v, want nothing", changes)
	}
	t.Logf("%d rows rewritten by WriteProject, %d row's updated_at moved, %d changes logged",
		len(rewritten), moved.RowsAffected(), len(changes))
}

func TestAFactsChangeMarksTheIssuesCloseDaysAndNoWorkDay(t *testing.T) {
	pool := factsDatabase(t)
	seedFactsIssues(t, pool, 3, 4)
	first, last := workedAt(4, 22), workedAt(5, 3)
	movedFirst, movedLast := workedAt(4, 20), workedAt(5, 6)
	closed, closedLater, closedAgain := workedAt(6, 10), workedAt(8, 9), workedAt(9, 15)
	steps := []struct {
		what   string
		write  ProjectWrite
		closes []string
	}{
		{"a closed issue whose work falls on two days is written",
			ProjectWrite{Rows: []Row{workedRow("LEGION-3", &first, &last, &closed)}, Stated: []string{"LEGION-3"}},
			[]string{"2026-11-06"}},
		{"its work moves and its close stands",
			ProjectWrite{Rows: []Row{workedRow("LEGION-3", &movedFirst, &movedLast, &closed)}, Stated: []string{"LEGION-3"}},
			[]string{"2026-11-06"}},
		{"its close moves two days on",
			ProjectWrite{Rows: []Row{workedRow("LEGION-3", &movedFirst, &movedLast, &closedLater)}, Stated: []string{"LEGION-3"}},
			[]string{"2026-11-06", "2026-11-08"}},
		{"it reopens",
			ProjectWrite{Rows: []Row{workedRow("LEGION-3", &movedFirst, &movedLast, nil)}, Stated: []string{"LEGION-3"}},
			[]string{"2026-11-08"}},
		{"it closes again",
			ProjectWrite{Rows: []Row{workedRow("LEGION-3", &movedFirst, &movedLast, &closedAgain)}, Stated: []string{"LEGION-3"}},
			[]string{"2026-11-09"}},
		{"its row goes",
			ProjectWrite{Stated: []string{"LEGION-3"}},
			[]string{"2026-11-09"}},
		{"an open issue whose work falls on two days is written",
			ProjectWrite{Rows: []Row{workedRow("LEGION-4", &first, &last, nil)}, Stated: []string{"LEGION-4"}},
			nil},
		{"the open issue's work moves",
			ProjectWrite{Rows: []Row{workedRow("LEGION-4", &movedFirst, &movedLast, nil)}, Stated: []string{"LEGION-4"}},
			nil},
	}
	marks := 0
	for _, step := range steps {
		head := changeLogHead(t, pool)
		step.write.Project = factsProject
		if _, err := WriteProject(t.Context(), pool, step.write); err != nil {
			t.Fatalf("%s: write the facts: %v", step.what, err)
		}
		changes := changesLogged(t, pool, head)
		if len(changes) != 1 {
			t.Fatalf("%s: logged %d changes, want one: %+v", step.what, len(changes), changes)
		}
		marked := markedDays(changes[0])
		marks += len(marked)
		for _, problem := range closeMarkProblems(marked, step.closes) {
			t.Errorf("%s: the change %s (it marks %v, the close days are %v)", step.what, problem, marked, step.closes)
		}
		t.Logf("%s: the change carries %v and %v and marks %v; the close days are %v", step.what,
			changes[0].TOld, changes[0].TNew, marked, step.closes)
	}
	if marks == 0 {
		t.Fatal("no change marked a day, so the judgement above read nothing")
	}

	workSpan := delivery.Change{Kind: delivery.ChangeKindIssueFacts, Repo: factsProject, Ref: "LEGION-3", TOld: &movedFirst, TNew: &movedLast}
	problems := closeMarkProblems(markedDays(workSpan), []string{"2026-11-06", "2026-11-08"})
	if len(problems) == 0 {
		t.Errorf("a mark of the work's days %v passes as the close days, so the judgement proves nothing", markedDays(workSpan))
	}
	t.Logf("%d changes judged, %d days marked; the negative control, a mark of the work's days %v, is found wrong: %v",
		len(steps), marks, markedDays(workSpan), problems)
}
