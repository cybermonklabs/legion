package evals

// figures_jobs_test.go holds the fold of pr-ci's stored range figures after a write of one of its
// jobs (dispatch://INFRA-2918, T33): the cells of the job whose rows moved are folded again, from
// that job's rows alone, and every stored row stays the one a fold of every row writes.

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
)

// prChecksJob is a job of a PR-checks run of the rig's delivery history that concluded as
// conclusion, with the day its run started on, the day pr-ci counts it on; the first such job of
// name after skip of them.
func prChecksJob(t *testing.T, runs []delivery.DeliveryRun, jobs map[int64][]delivery.DeliveryRunJob, name string, conclusion delivery.DeliveryJobConclusion, skip int) (delivery.DeliveryRun, time.Time) {
	t.Helper()
	for _, run := range runs {
		if run.Kind != delivery.DeliveryRunKindPRChecks {
			continue
		}
		for _, job := range jobs[run.RunID] {
			if job.Name == name && job.Conclusion != nil && *job.Conclusion == conclusion {
				if skip == 0 {
					return run, measures.Midnight(run.StartedAt)
				}
				skip--
			}
		}
	}
	t.Fatalf("the history holds no PR-checks run whose job %q concluded %s", name, conclusion)
	return delivery.DeliveryRun{}, time.Time{}
}

// writeOldJobFigures rewrites every stored range row of pr-ci as a build before the prints of its
// rows wrote it: each job's entry with its cell and newest day alone, and the jobs-folded entry
// with no statistic.
func (r *refresherRig) writeOldJobFigures(t *testing.T) int {
	t.Helper()
	ctx := t.Context()
	type stored struct {
		project, repo, deployRepo, evalID string
		days                              int
		end                               time.Time
		figures                           []byte
	}
	rows, err := r.database.Pool.Query(ctx, `
		select project_key, repo, deploy_repo, eval_id, days, end_day, figures from eval_range_figures where eval_id = project_key || '/' || $1`, SlugPRCI)
	if err != nil {
		t.Fatalf("read pr-ci's stored range rows: %v", err)
	}
	var held []stored
	for rows.Next() {
		var one stored
		if err := rows.Scan(&one.project, &one.repo, &one.deployRepo, &one.evalID, &one.days, &one.end, &one.figures); err != nil {
			t.Fatal(err)
		}
		held = append(held, one)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	cell := []string{jobN, jobMedian, jobP90, jobSuccess, jobFailure, jobCancelled, jobSuccessRate, jobNewest}
	for _, one := range held {
		folded, via, err := decodeFigures(one.figures)
		if err != nil {
			t.Fatalf("decode %s's range of %d days to %s: %v", one.evalID, one.days, one.end.Format(time.DateOnly), err)
		}
		for name, stats := range folded {
			switch {
			case name == jobsFolded:
				folded[name] = nil
			case strings.HasPrefix(name, measures.JobSeriesPrefix):
				kept := Statistics{}
				for _, statistic := range cell {
					if value, has := stats[statistic]; has {
						kept[statistic] = value
					}
				}
				folded[name] = kept
			}
		}
		r.exec(t, "write a pr-ci range row as an older build", `
			update eval_range_figures set figures = $7
			where project_key = $1 and repo = $2 and deploy_repo = $3 and eval_id = $4 and days = $5 and end_day = $6`,
			one.project, one.repo, one.deployRepo, one.evalID, one.days, one.end, encodeFigures(folded, via))
	}
	return len(held)
}

// TestAPRChecksJobWriteFoldsTheCellsOfItsJobAlone (dispatch://INFRA-2918, T33): pr-ci's stored
// range figures hold the cell of each of its jobs over the range, with the print of the job's rows
// over it, and a write of one job of one PR-checks run moves that job's row of the run's day alone.
// The pass that rewrites the day folds, in each range that holds the day, the cell of that job
// alone (counted through figureTimes, which counts every cell a refold's ranges fold), each other
// job's entry kept from the range's stored row, whose print of the job's rows stands; and every
// stored row then is the fold of every row (truthFigures), byte for byte. Red where the fold folds
// every job's cell of every range that holds the day, 4.0 to 4.4 s a pass on a seed at a quarter
// of INFRA's rate.
//
// A build before the prints wrote pr-ci's ranges without them (writeOldJobFigures): a write of a
// job then folds whole the ranges that hold its day, each the row the fold of every row writes; and
// a release's rebuild then writes every other one as that fold does too.
func TestAPRChecksJobWriteFoldsTheCellsOfItsJobAlone(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	deliveries, _ := r.seedHistories(t)
	r.leaveInputsUnread(t)
	r.settle(t)
	expectTruth(t, "the first whole build", r.storedFigures(t), r.truthFigures(t))

	const job = "build / unit"
	run, day := prChecksJob(t, deliveries.Runs, deliveries.Jobs, job, delivery.DeliveryJobConclusionSuccess, 0)
	before := r.storedFigures(t)
	r.exec(t, "fail a PR-checks job", `update delivery_run_jobs set conclusion = 'failure' where repo = $1 and run_id = $2 and name = $3`, run.Repo, run.RunID, job)
	var times figureTimes
	r.refreshIn(withFigureTimes(t.Context(), &times), t, nil)
	after := r.storedFigures(t)
	expectTruth(t, "after a PR-checks job's write", after, r.truthFigures(t))
	written := 0
	for _, line := range writtenFigures(before, after) {
		if strings.HasPrefix(line, "range ") && strings.HasSuffix(line, "/"+SlugPRCI) {
			written++
		}
	}
	if written == 0 {
		t.Fatalf("the write of %s of run %d on %s wrote no stored range row of pr-ci, and the check needs one", job, run.RunID, day.Format(time.DateOnly))
	}
	if cells := times.cells.Load(); cells == 0 || cells > int64(written) {
		t.Errorf("the fold of the write of %s on %s folded %d jobs' cells, want at most one in each of the %d stored range rows of pr-ci it rewrote",
			job, day.Format(time.DateOnly), cells, written)
	}
	t.Logf("the write of %s on %s rewrote %d stored range rows of pr-ci and folded %d jobs' cells; its fold read %d day rows in %d statements",
		job, day.Format(time.DateOnly), written, times.cells.Load(), times.rows, times.reads)

	old := r.writeOldJobFigures(t)
	before = r.storedFigures(t)
	other, otherDay := prChecksJob(t, deliveries.Runs, deliveries.Jobs, job, delivery.DeliveryJobConclusionSuccess, 1)
	r.exec(t, "fail another PR-checks job", `update delivery_run_jobs set conclusion = 'failure' where repo = $1 and run_id = $2 and name = $3`, other.Repo, other.RunID, job)
	r.pass(t)
	after, truth := r.storedFigures(t), r.truthFigures(t)
	rewritten := 0
	for _, line := range writtenFigures(before, after) {
		if !after[line].same(truth[line]) {
			t.Errorf("over an older build's rows, the write of %s on %s wrote %s otherwise than the fold of every row", job, otherDay.Format(time.DateOnly), line)
		}
		if strings.HasPrefix(line, "range ") && strings.HasSuffix(line, "/"+SlugPRCI) {
			rewritten++
		}
	}
	if rewritten == 0 {
		t.Fatalf("over an older build's rows, the write of %s on %s wrote no stored range row of pr-ci", job, otherDay.Format(time.DateOnly))
	}
	r.release("another-build")
	r.settle(t)
	expectTruth(t, "a release's rebuild over an older build's rows of pr-ci", r.storedFigures(t), r.truthFigures(t))
	t.Logf("of %d range rows of pr-ci an older build wrote, the write on %s folded %d again whole and the release's rebuild the rest",
		old, otherDay.Format(time.DateOnly), rewritten)
}
