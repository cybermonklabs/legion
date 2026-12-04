package evals

import (
	"testing"
	"time"
)

// refolds_test.go holds the checks of the `refold` records of a building rebuild's queue: a
// default move's and a register write's, which a short transaction of the refresher's turns into
// the end days its figures walk folds again (queueRefolds), and which the flip's first transaction
// refuses to flip past (refoldsQueued).

// refoldQueueProjects and refoldQueueEndDays size TestARefoldRecordQueuesEveryEndDayOfItsProjectInOneStatement:
// the projects a move at INFRA's size marks a cut of, and the end days of each.
const (
	refoldQueueProjects = 3
	refoldQueueEndDays  = 700
)

// TestARefoldRecordQueuesEveryEndDayOfItsProjectInOneStatement: a rebuild building, whose figures
// walks fold three projects, each of whose day rows begins 700 end days before the last end day
// figures are stored for, and a `refold` record of each, as a default move's page commit makes
// them (recordMovedRefolds, refoldFirst). The refresher's queue of them (queueRefolds) queues every
// end day of each project, 2,100 in all, from the day after its first day row through FigureLead
// days after today, drops the records, and logs the statement's time; the check logs how long the
// whole queue took, the measure of a move's queue at INFRA's size.
func TestARefoldRecordQueuesEveryEndDayOfItsProjectInOneStatement(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx := t.Context()
	last := refresherToday.AddDate(0, 0, FigureLead)
	first := last.AddDate(0, 0, -refoldQueueEndDays)
	var rb int64
	if err := r.database.Pool.QueryRow(ctx, `insert into eval_rebuilds (reason, built_by) values ($1, $2) returning id`, rebuildRelease, r.build).Scan(&rb); err != nil {
		t.Fatalf("begin a rebuild: %v", err)
	}
	var projects []string
	for index := range refoldQueueProjects {
		project := []string{"QALPHA", "QBRAVO", "QCHARLIE"}[index]
		projects = append(projects, project)
		r.exec(t, "the project", `insert into projects (key, name, default_assignee, next_number) values ($1, $1, 'alice', 1)`, project)
		r.exec(t, "its first day row", `insert into eval_days (project_key, eval_id, series, day, listed, built_by) values ($1, $2, 's', $3, true, 'test')`,
			project, EvalID(project, "queued"), first)
		r.exec(t, "the rebuild's figures walk of it", `insert into eval_rebuild_walks (rebuild_id, family, project_key) values ($1, $2, $3)`, rb, walkFigures, project)
	}
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := recordMovedRefolds(ctx, tx, projects); err != nil {
		t.Fatalf("record the move's refolds: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if records := r.count(t, `select count(*) from eval_rebuild_reverify where rebuild_id = $1 and family = $2`, rb, refoldFamily); records != refoldQueueProjects {
		t.Fatalf("the move recorded %d refold records, want %d", records, refoldQueueProjects)
	}
	pass := r.registry.newRefresh(r.build, r.now, r.batch)
	began := time.Now()
	if err := pass.queueRefolds(ctx); err != nil {
		t.Fatalf("queue the refold records: %v", err)
	}
	took := time.Since(began)
	queued := r.count(t, `select count(*) from eval_rebuild_reverify where rebuild_id = $1 and family = $2`, rb, walkFigures)
	if want := refoldQueueProjects * refoldQueueEndDays; queued != want {
		t.Errorf("the queue queued %d end days, want %d: each project's from the day after its first day row through %s", queued, want, last.Format(time.DateOnly))
	}
	if left := r.count(t, `select count(*) from eval_rebuild_reverify where rebuild_id = $1 and family = $2`, rb, refoldFamily); left != 0 {
		t.Errorf("the queue left %d refold records", left)
	}
	t.Logf("queued %d end days of %d projects in %v (the statement's own time is the log line's statement_ms)", queued, refoldQueueProjects, took)
}
