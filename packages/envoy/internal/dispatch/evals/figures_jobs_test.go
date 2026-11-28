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

// jobFoldBound is the most day rows a fold of the write of one job of pr-ci reads that folds that
// job's cells alone: each row of the job's series of every key every project reads (each read once
// for each reader) over the days the ranges that hold day span, and each listed row of pr-ci of
// day, the moved day's own row.
func (r *refresherRig) jobFoldBound(t *testing.T, series string, day time.Time) (bound, every int) {
	t.Helper()
	from, to := day.AddDate(0, 0, 1-figureSpan), day.AddDate(0, 0, figureSpan-1)
	readers := `from eval_project_owners o join eval_days d on d.project_key = o.owner and d.eval_id = o.owner || '/' || $1`
	r.mustScan(t, &bound, `select count(*)::int `+readers+` where d.series = $2 and d.day between $3 and $4 or d.listed and d.day = $5`,
		SlugPRCI, series, from, to, day)
	r.mustScan(t, &every, `select count(*)::int `+readers+` where d.day between $2 and $3`, SlugPRCI, from, to)
	return bound, every
}

// mustScan scans one row of statement into into.
func (r *refresherRig) mustScan(t *testing.T, into any, statement string, args ...any) {
	t.Helper()
	if err := r.database.Pool.QueryRow(t.Context(), statement, args...).Scan(into); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

// TestAPRChecksJobWriteFoldsTheCellsOfItsJobAlone (dispatch://INFRA-2918, T33): pr-ci's stored
// range figures hold the cell of each of its jobs over the range, and a write of one job of one
// PR-checks run moves that job's row of the run's day alone. The pass that rewrites the day folds
// the stored figures in the day rows' own transaction from the rows of that job over the ranges'
// days, the day's listed rows and no other job's row (each counted through figureTimes, which
// counts every row the fold's reads answer), and every stored row then is the fold of every row
// (truthFigures), byte for byte: the cells of the other jobs it takes from the stored rows are
// those a fold of their rows writes. Red where the fold reads every job's rows of the ranges'
// days, which a fold of every job's cell over 496 ranges did for each job's write, 4.0 to 4.4 s a
// pass on a seed at a quarter of INFRA's rate.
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
	series := measures.JobSeriesPrefix + job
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
	bound, every := r.jobFoldBound(t, series, day)
	if times.rows > bound || times.rows == 0 {
		t.Errorf("the fold of the write of %s on %s read %d day rows in %d statements, want at most the %d of that job over its ranges' days and the day's listed rows, of the %d rows of pr-ci over those days",
			job, day.Format(time.DateOnly), times.rows, times.reads, bound, every)
	}
	t.Logf("the write of %s on %s rewrote %d stored range rows of pr-ci; its fold read %d day rows in %d statements (at most %d of the job and the day, %d of pr-ci over the ranges' days)",
		job, day.Format(time.DateOnly), written, times.rows, times.reads, bound, every)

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
