package telemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

type Reader struct{ client *Client }

func NewReader(cfg Config) *Reader {
	if !cfg.Reads() {
		return nil
	}
	return &Reader{client: NewClient(cfg.URL, cfg.Read)}
}

type Scope struct {
	Project string
	Visible []string
}

type IssueSegment struct {
	Project    string    `json:"project"`
	IssueKey   string    `json:"issue_key"`
	IssueType  string    `json:"issue_type"`
	Kind       string    `json:"kind"`
	Segment    string    `json:"segment"`
	Segments   uint64    `json:"segments"`
	Minutes    float64   `json:"minutes"`
	Open       uint8     `json:"open"`
	ComputedAt time.Time `json:"computed_at"`
}

type IssueStage struct {
	Project       string     `json:"project"`
	IssueKey      string     `json:"issue_key"`
	IssueType     string     `json:"issue_type"`
	Stage         string     `json:"stage"`
	Visits        uint64     `json:"visits"`
	OpenVisits    uint64     `json:"open_visits"`
	Minutes       float64    `json:"minutes"`
	SendBacks     uint64     `json:"send_backs"`
	RepeatVisits  uint64     `json:"repeat_visits"`
	RepeatMinutes float64    `json:"repeat_minutes"`
	OpenSince     *time.Time `json:"open_since"`
	ComputedAt    time.Time  `json:"computed_at"`
}

type StageStat struct {
	Project    string   `json:"project"`
	IssueType  string   `json:"issue_type"`
	Kind       string   `json:"kind"`
	Segment    string   `json:"segment"`
	Ended      uint64   `json:"ended"`
	P50Minutes *float64 `json:"p50_minutes"`
	P90Minutes *float64 `json:"p90_minutes"`
	Hours      *float64 `json:"hours"`
	Share      *float64 `json:"share"`
}

type TypeSummary struct {
	Project                string    `json:"project"`
	IssueType              string    `json:"issue_type"`
	Finished               uint64    `json:"finished"`
	FinishedLast7Days      uint64    `json:"finished_last_7_days"`
	P50HoursToFinish       *float64  `json:"p50_hours_to_finish"`
	P90HoursToFinish       *float64  `json:"p90_hours_to_finish"`
	OpenVisits             uint64    `json:"open_visits"`
	OldestOpenVisitMinutes *float64  `json:"oldest_open_visit_minutes"`
	OpenVisitMinutes       []float64 `json:"open_visit_minutes"`
	LargestSegment         *string   `json:"largest_segment"`
	LargestShare           *float64  `json:"largest_share"`
}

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

type LeadTime struct {
	Project     string   `json:"project"`
	Period      string   `json:"period"`
	PeriodStart string   `json:"period_start"`
	Merged      uint64   `json:"merged"`
	P50Minutes  *float64 `json:"p50_minutes"`
	P90Minutes  *float64 `json:"p90_minutes"`
	MaxMinutes  *float64 `json:"max_minutes"`
}

func (r *Reader) IssueSegments(ctx context.Context, scope Scope, issues []string) ([]IssueSegment, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	where, err := scopeIssuesClause(scope, issues)
	if err != nil {
		return nil, err
	}
	type row struct {
		IssueSegment
		ComputedAt storedTime `json:"computed_at"`
	}
	rows, err := query[row](ctx, r, "events.issue_segment_figures",
		"SELECT project, issue_key, issue_type, kind, segment, segments, minutes, open, computed_at\nFROM events.issue_segment_figures\nWHERE "+where+"\nORDER BY issue_key, kind, segment")
	if err != nil {
		return nil, err
	}
	segments := make([]IssueSegment, len(rows))
	for i, row := range rows {
		segments[i] = row.IssueSegment
		segments[i].ComputedAt = row.ComputedAt.value()
	}
	return segments, nil
}

func (r *Reader) IssueStages(ctx context.Context, scope Scope, issues []string) ([]IssueStage, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	where, err := scopeIssuesClause(scope, issues)
	if err != nil {
		return nil, err
	}
	type row struct {
		IssueStage
		OpenSince  storedTime `json:"open_since"`
		ComputedAt storedTime `json:"computed_at"`
	}
	rows, err := query[row](ctx, r, "events.issue_stage_figures",
		"SELECT project, issue_key, issue_type, stage, visits, open_visits, minutes, send_backs, repeat_visits, repeat_minutes, open_since, computed_at\n"+
			"FROM events.issue_stage_figures\nWHERE "+where+"\nORDER BY issue_key, stage")
	if err != nil {
		return nil, err
	}
	stages := make([]IssueStage, len(rows))
	for i, row := range rows {
		stages[i] = row.IssueStage
		stages[i].OpenSince = row.OpenSince.at
		stages[i].ComputedAt = row.ComputedAt.value()
	}
	return stages, nil
}

func (r *Reader) StageStats(ctx context.Context, scope Scope, since, until time.Time) ([]StageStat, error) {
	from, err := issuesWindowView("events.stage_stats", scope, since, until)
	if err != nil {
		return nil, err
	}
	return query[StageStat](ctx, r, "events.stage_stats",
		"SELECT project, issue_type, kind, segment, ended, p50_minutes, p90_minutes, hours, share\nFROM "+from+"\nWHERE "+scopeClause(scope)+
			"\nORDER BY issue_type, kind, segment")
}

func (r *Reader) TypeSummaries(ctx context.Context, scope Scope, since, until time.Time) ([]TypeSummary, error) {
	from, err := issuesWindowView("events.issue_type_summaries", scope, since, until)
	if err != nil {
		return nil, err
	}
	return query[TypeSummary](ctx, r, "events.issue_type_summaries",
		"SELECT project, issue_type, finished, finished_last_7_days, p50_hours_to_finish, p90_hours_to_finish, open_visits, "+
			"oldest_open_visit_minutes, open_visit_minutes, largest_segment, largest_share\nFROM "+from+"\nWHERE "+scopeClause(scope)+
			"\nORDER BY issue_type")
}

func (r *Reader) CIRuns(ctx context.Context, scope Scope, since, until time.Time) ([]CIRun, error) {
	from, err := projectWindowView("events.project_ci_runs", scope, since, until)
	if err != nil {
		return nil, err
	}
	return query[CIRun](ctx, r, "events.project_ci_runs",
		"SELECT project, repository, workflow, event, period, period_start, runs, success, failure, cancelled, success_rate, p50_minutes, p90_minutes\n"+
			"FROM "+from+"\nWHERE "+scopeClause(scope)+"\nORDER BY period, period_start, repository, workflow, event")
}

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

func (r *Reader) LeadTimes(ctx context.Context, scope Scope, since, until time.Time) ([]LeadTime, error) {
	from, err := projectWindowView("events.project_lead_times", scope, since, until)
	if err != nil {
		return nil, err
	}
	return query[LeadTime](ctx, r, "events.project_lead_times",
		"SELECT project, period, period_start, merged, p50_minutes, p90_minutes, max_minutes\nFROM "+from+"\nWHERE "+scopeClause(scope)+
			"\nORDER BY period, period_start")
}

var projectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

func checkScope(scope Scope) error {
	if !projectKey.MatchString(scope.Project) {
		return fmt.Errorf("read the event store: %q is not a project key: %s", scope.Project, contracts.ProjectKeyRule)
	}
	for _, project := range scope.Visible {
		if !projectKey.MatchString(project) {
			return fmt.Errorf("read the event store: visible project %q is not a project key: %s", project, contracts.ProjectKeyRule)
		}
	}
	return nil
}

func scopeClause(scope Scope) string {
	return "project = " + quote(scope.Project) + " AND " + viewerClause(scope.Visible)
}

var viewerClause = func(visible []string) string {
	quoted := make([]string, len(visible))
	for i, project := range visible {
		quoted[i] = quote(project)
	}
	return "has(CAST([" + strings.Join(quoted, ", ") + "] AS Array(String)), project)"
}

func scopeIssuesClause(scope Scope, issues []string) (string, error) {
	if err := checkScope(scope); err != nil {
		return "", err
	}
	quoted := make([]string, len(issues))
	for i, issue := range issues {
		if project, ok := contracts.IssueProject(issue); !ok || project != scope.Project {
			return "", fmt.Errorf("read the event store: %q is not an issue key of project %s", issue, scope.Project)
		}
		quoted[i] = quote(issue)
	}
	return scopeClause(scope) + " AND issue_key IN (" + strings.Join(quoted, ", ") + ")", nil
}

func issuesWindowView(view string, scope Scope, since, until time.Time) (string, error) {
	if err := checkScope(scope); err != nil {
		return "", err
	}
	return view + "(issues = " + quote(scope.Project+"-%") + ", since = " + quote(storeTime(since)) + ", until = " + quote(storeTime(until)) + ")", nil
}

func projectWindowView(view string, scope Scope, since, until time.Time) (string, error) {
	if err := checkScope(scope); err != nil {
		return "", err
	}
	return view + "(project = " + quote(scope.Project) + ", since = " + quote(storeTime(since)) + ", until = " + quote(storeTime(until)) + ")", nil
}

var literalEscapes = strings.NewReplacer(`\`, `\\`, `'`, `\'`)

func quote(text string) string {
	return "'" + literalEscapes.Replace(text) + "'"
}

const storedTimeLayout = "2006-01-02 15:04:05.000"

func storeTime(at time.Time) string { return at.UTC().Format(storedTimeLayout) }

type storedTime struct{ at *time.Time }

func (s *storedTime) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		s.at = nil
		return nil
	}
	var text string
	if err := json.Unmarshal(data, &text); err != nil {
		return err
	}
	at, err := time.ParseInLocation("2006-01-02 15:04:05.999999999", text, time.UTC)
	if err != nil {
		return err
	}
	s.at = &at
	return nil
}

func (s storedTime) value() time.Time {
	if s.at == nil {
		return time.Time{}
	}
	return *s.at
}

func query[T any](ctx context.Context, r *Reader, view, statement string) ([]T, error) {
	answer, err := r.client.Query(ctx, statement+"\nFORMAT JSONEachRow")
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", view, err)
	}
	var rows []T
	decoder := json.NewDecoder(strings.NewReader(answer))
	for decoder.More() {
		var row T
		if err := decoder.Decode(&row); err != nil {
			return nil, fmt.Errorf("read %s: decode a row: %w", view, err)
		}
		rows = append(rows, row)
	}
	return rows, nil
}
