package telemetry

import (
	"context"
	"time"
)

// CIRun is a row of events.project_ci_runs: the workflow runs of one repository, workflow and
// event that started in one UTC day (period "day") or in the whole window (period "window").
// PeriodStart is the day, YYYY-MM-DD.
type CIRun struct {
	Project     string   `json:"project"`
	Repository  string   `json:"repository"`
	Workflow    string   `json:"workflow"`
	Event       string   `json:"event"`
	Period      string   `json:"period"`
	PeriodStart string   `json:"period_start"`
	Runs        uint64   `json:"runs"`
	Success     uint64   `json:"success"`
	Failure     uint64   `json:"failure"`
	Cancelled   uint64   `json:"cancelled"`
	SuccessRate *float64 `json:"success_rate"`
	P50Minutes  *float64 `json:"p50_minutes"`
	P90Minutes  *float64 `json:"p90_minutes"`
}

// CIJob is a row of events.project_ci_jobs: the results of one job of one repository's workflow
// that completed in the window.
type CIJob struct {
	Project         string     `json:"project"`
	Repository      string     `json:"repository"`
	Workflow        string     `json:"workflow"`
	Job             string     `json:"job"`
	Results         uint64     `json:"results"`
	Success         uint64     `json:"success"`
	Failure         uint64     `json:"failure"`
	Cancelled       uint64     `json:"cancelled"`
	P50Minutes      *float64   `json:"p50_minutes"`
	P90Minutes      *float64   `json:"p90_minutes"`
	LastFailedAt    *time.Time `json:"last_failed_at"`
	LastFailedRunID *uint64    `json:"last_failed_run_id"`
}

// LeadTime is a row of events.project_lead_times: the pull requests credited to the project's
// issues that merged in one UTC day (period "day") or in the whole window (period "window"), from
// opened to merged. PeriodStart is the day, YYYY-MM-DD.
type LeadTime struct {
	Project     string   `json:"project"`
	Period      string   `json:"period"`
	PeriodStart string   `json:"period_start"`
	Merged      uint64   `json:"merged"`
	P50Minutes  *float64 `json:"p50_minutes"`
	P90Minutes  *float64 `json:"p90_minutes"`
	MaxMinutes  *float64 `json:"max_minutes"`
}

// CIRuns reads events.project_ci_runs for the scope's project and the window [since, until): a
// row for each UTC day and one for the whole window.
func (r *Reader) CIRuns(ctx context.Context, scope Scope, since, until time.Time) ([]CIRun, error) {
	from, err := projectWindowView("events.project_ci_runs", scope, since, until)
	if err != nil {
		return nil, err
	}
	return query[CIRun](ctx, r, "events.project_ci_runs",
		"SELECT project, repository, workflow, event, period, period_start, runs, success, failure, cancelled, success_rate, p50_minutes, p90_minutes\n"+
			"FROM "+from+"\nWHERE "+scopeClause(scope)+"\nORDER BY period, period_start, repository, workflow, event")
}

// CIJobs reads events.project_ci_jobs for the scope's project and the jobs that completed in the
// window [since, until).
func (r *Reader) CIJobs(ctx context.Context, scope Scope, since, until time.Time) ([]CIJob, error) {
	from, err := projectWindowView("events.project_ci_jobs", scope, since, until)
	if err != nil {
		return nil, err
	}
	type row struct {
		CIJob
		LastFailedAt storedTime `json:"last_failed_at"`
	}
	rows, err := query[row](ctx, r, "events.project_ci_jobs",
		"SELECT project, repository, workflow, job, results, success, failure, cancelled, p50_minutes, p90_minutes, last_failed_at, last_failed_run_id\n"+
			"FROM "+from+"\nWHERE "+scopeClause(scope)+"\nORDER BY repository, workflow, job")
	if err != nil {
		return nil, err
	}
	jobs := make([]CIJob, len(rows))
	for i, row := range rows {
		jobs[i] = row.CIJob
		jobs[i].LastFailedAt = row.LastFailedAt.at
	}
	return jobs, nil
}

// LeadTimes reads events.project_lead_times for the scope's project and the pull requests merged
// in the window [since, until): a row for each UTC day and one for the whole window.
func (r *Reader) LeadTimes(ctx context.Context, scope Scope, since, until time.Time) ([]LeadTime, error) {
	from, err := projectWindowView("events.project_lead_times", scope, since, until)
	if err != nil {
		return nil, err
	}
	return query[LeadTime](ctx, r, "events.project_lead_times",
		"SELECT project, period, period_start, merged, p50_minutes, p90_minutes, max_minutes\nFROM "+from+"\nWHERE "+scopeClause(scope)+
			"\nORDER BY period, period_start")
}

// projectWindowView is a read of one of Dispatch's project views, which take the project and the
// window.
func projectWindowView(view string, scope Scope, since, until time.Time) (string, error) {
	if err := checkScope(scope); err != nil {
		return "", err
	}
	return view + "(project = " + quote(scope.Project) + ", since = " + quote(storeTime(since)) + ", until = " + quote(storeTime(until)) + ")", nil
}
