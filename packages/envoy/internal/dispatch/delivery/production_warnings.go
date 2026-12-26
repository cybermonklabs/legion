package delivery

import (
	"context"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverystore"
)

type warnedProductionRun struct {
	repo      string
	runID     int64
	jobNames  string
	applyStep string
}

func (r *Reconcile) warnOfRunsThatCountAsNoDeploy(ctx context.Context, settings DeliverySettings, now time.Time) error {
	production := settings.Production()
	read, err := listRunsWithJobsStartedIn(ctx, r.pool, settings.DeployRepo, deliverydata.DeliveryRunKindDeploy, "main", "",
		now.Add(-BackfillWindow), now, production.JudgedJobNames())
	if err != nil {
		return err
	}
	judged := deliverydata.ProductionApplies(read.Runs, read.Jobs, production)
	names := strings.Join(production.JobNames, "\x00")
	jobsStoredBy := now.Add(-ReconcileInterval)
	settled := func(run deliverydata.DeliveryRun) bool {
		return run.CompletedAt == nil || !run.CompletedAt.After(jobsStoredBy)
	}
	for _, missing := range judged.Unmatched {
		run := missing.Run
		if !settled(run) || !r.firstToWarn(ctx, warnedProductionRun{repo: run.Repo, runID: run.RunID, jobNames: names}, production.JobNames) {
			continue
		}
		attributes := []any{"repo", run.Repo, "run_id", run.RunID, "configured_job_names", production.JobNames}
		if jobs, err := deliverystore.ListRunJobs(ctx, r.pool, run.Repo, run.RunID); err != nil {
			attributes = append(attributes, "job_names_seen", missing.JobNames, "job_names_read_error", err)
		} else {
			seen := make([]string, len(jobs))
			for i, job := range jobs {
				seen[i] = job.Name
			}
			attributes = append(attributes, "job_names_seen", seen)
		}
		r.logger().Warn("dispatch delivery: a successfully concluded run has no job matching the configured production_job_names -- it will never count as a deploy", attributes...)
	}
	for _, run := range judged.StepMissing {
		key := warnedProductionRun{repo: run.Repo, runID: run.RunID, jobNames: names, applyStep: *production.ApplyStep}
		if !settled(run) || !r.firstToWarn(ctx, key, production.JobNames) {
			continue
		}
		r.logger().Warn("dispatch delivery: a run's production job succeeded but lists no step named the configured production_apply_step_name -- it will never count as a deploy",
			"repo", run.Repo, "run_id", run.RunID, "configured_job_names", production.JobNames, "configured_apply_step", *production.ApplyStep)
	}
	return nil
}

func (r *Reconcile) firstToWarn(ctx context.Context, key warnedProductionRun, jobNames []string) bool {
	if _, warned := r.warnedRuns[key]; warned {
		return false
	}
	if r.warnedRuns == nil {
		r.warnedRuns = map[warnedProductionRun]struct{}{}
	}
	r.warnedRuns[key] = struct{}{}
	written, err := deliverystore.RecordRunWarning(ctx, r.pool, key.repo, key.runID, jobNames, key.applyStep)
	if err == nil && !written {
		return false
	}
	if err != nil {
		r.logger().Warn("dispatch delivery: could not record a configuration warning for every process, so this process logs it whether or not another already has",
			"repo", key.repo, "run_id", key.runID, "error", err)
	}
	return true
}
