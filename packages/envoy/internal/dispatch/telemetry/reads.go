package telemetry

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Reader reads the views whose numbers Dispatch shows, as the read login (Config.Read), a user of
// the role legion_dispatch_reader: Dispatch computes no flow number of its own, so each number its
// Legion board shows is a column of one of these reads. Each read is
// one project's, for one viewer (Scope), and reads its view by the sort key of the table under it.
type Reader struct {
	client               *Client
	exactExperimentHours bool
}

// NewReader is a reader of the deployment's store as its read login, or nil where the deployment
// configures no ClickHouse or no read login (Config.Reads): Dispatch then shows no flow number.
func NewReader(cfg Config) *Reader {
	if !cfg.Reads() {
		return nil
	}
	return &Reader{client: NewClient(cfg.URL, cfg.Read), exactExperimentHours: cfg.ExactExperimentHours}
}

// ExactExperimentHours reports whether the deployment has opted in to the exact experiment views.
func (r *Reader) ExactExperimentHours() bool { return r.exactExperimentHours }

// Scope is one project's read for one viewer: Visible is the viewer's projects as
// access.VisibleProjectsSQL computes them (model.Viewer.Sees). Every statement keeps the rows of
// Project alone and only where Visible holds it (scopeClause), so a read of a project the viewer
// does not see answers no row.
type Scope struct {
	Project string
	Visible []string
}

// IssueSegment is a row of events.issue_segment_figures: one issue's segments of one kind and
// name, as its stored timeline holds them. A time that the store's answer does not give is nil.
type IssueSegment struct {
	Project    string     `json:"project"`
	IssueKey   string     `json:"issue_key"`
	IssueType  string     `json:"issue_type"`
	Kind       string     `json:"kind"`
	Segment    string     `json:"segment"`
	Segments   uint64     `json:"segments"`
	Minutes    *float64   `json:"minutes"`
	Open       uint8      `json:"open"`
	ComputedAt *time.Time `json:"computed_at"`
}

// IssueStage is a row of events.issue_stage_figures: one issue's visits of one stage, as its
// stored timeline holds them. A time that the store's answer does not give is nil.
type IssueStage struct {
	Project       string     `json:"project"`
	IssueKey      string     `json:"issue_key"`
	IssueType     string     `json:"issue_type"`
	Stage         string     `json:"stage"`
	Visits        uint64     `json:"visits"`
	OpenVisits    uint64     `json:"open_visits"`
	Minutes       *float64   `json:"minutes"`
	SendBacks     uint64     `json:"send_backs"`
	RepeatVisits  uint64     `json:"repeat_visits"`
	RepeatMinutes *float64   `json:"repeat_minutes"`
	OpenSince     *time.Time `json:"open_since"`
	ComputedAt    *time.Time `json:"computed_at"`
}

// StageStat is a row of events.stage_stats: where the time of one issue type's issues went in the
// window, for one stage or wait.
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

// TypeSummary is a row of events.issue_type_summaries: one issue type's summary over the window.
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

// IssueSegments reads events.issue_segment_figures for issues, each an issue key of the scope's
// project, by the stored rows' key (project, issue_key). No issue is no read.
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
		segments[i].ComputedAt = row.ComputedAt.at
	}
	return segments, nil
}

// IssueStages reads events.issue_stage_figures for issues, each an issue key of the scope's
// project, by the stored rows' key (project, issue_key). No issue is no read.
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
		stages[i].ComputedAt = row.ComputedAt.at
	}
	return stages, nil
}

// StageStats reads events.stage_stats over the scope's project's issues (issues = '<project>-%')
// for the window [since, until).
func (r *Reader) StageStats(ctx context.Context, scope Scope, since, until time.Time) ([]StageStat, error) {
	from, err := issuesWindowView("events.stage_stats", scope, since, until)
	if err != nil {
		return nil, err
	}
	return query[StageStat](ctx, r, "events.stage_stats",
		"SELECT project, issue_type, kind, segment, ended, p50_minutes, p90_minutes, hours, share\nFROM "+from+"\nWHERE "+scopeClause(scope)+
			"\nORDER BY issue_type, kind, segment")
}

// TypeSummaries reads events.issue_type_summaries over the scope's project's issues (issues =
// '<project>-%') for the window [since, until).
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

// projectKey is a whole project key, the rule Dispatch creates keys by.
var projectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

// checkScope refuses a scope whose project, or one of whose visible projects, is not a project key.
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

// scopeClause is every statement's filter: the scope's project, and only where the viewer sees it
// (viewerClause).
func scopeClause(scope Scope) string {
	return "project = " + quote(scope.Project) + " AND " + viewerClause(scope.Visible)
}

// viewerClause keeps the rows of the viewer's projects alone, the set access.VisibleProjectsSQL
// computes, so a limited member's read finds no row of a project hidden from them. It is the one
// place a statement filters by the viewer, and a variable so that a test's control can drop it.
var viewerClause = func(visible []string) string {
	quoted := make([]string, len(visible))
	for i, project := range visible {
		quoted[i] = quote(project)
	}
	return "has(CAST([" + strings.Join(quoted, ", ") + "] AS Array(String)), project)"
}

// scopeIssuesClause is the filter of a read of issues of the scope's project by the stored rows'
// key: the scope's clause and the issue keys, each of which must be an issue key of that project.
func scopeIssuesClause(scope Scope, issues []string) (string, error) {
	if err := checkScope(scope); err != nil {
		return "", err
	}
	quoted := make([]string, len(issues))
	for i, issue := range issues {
		project, _, _ := strings.Cut(issue, "-")
		if !text.IsIssueKey(issue) || project != scope.Project {
			return "", fmt.Errorf("read the event store: %q is not an issue key of project %s", issue, scope.Project)
		}
		quoted[i] = quote(issue)
	}
	return scopeClause(scope) + " AND issue_key IN (" + strings.Join(quoted, ", ") + ")", nil
}

// issuesWindowView is a read of one of the timeline's window views, which take a LIKE pattern of
// issue keys: the scope's project's every issue, '<project>-%', and the window.
func issuesWindowView(view string, scope Scope, since, until time.Time) (string, error) {
	if err := checkScope(scope); err != nil {
		return "", err
	}
	return view + "(issues = " + quote(scope.Project+"-%") + ", since = " + quote(storeTime(since)) + ", until = " + quote(storeTime(until)) + ")", nil
}

// projectWindowView is a read of one of Dispatch's project views, which take the project and the
// window.
func projectWindowView(view string, scope Scope, since, until time.Time) (string, error) {
	if err := checkScope(scope); err != nil {
		return "", err
	}
	return view + "(project = " + quote(scope.Project) + ", since = " + quote(storeTime(since)) + ", until = " + quote(storeTime(until)) + ")", nil
}

// literalEscapes escapes a ClickHouse string literal's backslash and single quote.
var literalEscapes = strings.NewReplacer(`\`, `\\`, `'`, `\'`)

// quote is text as a ClickHouse string literal; every value a statement of the reader holds is one.
func quote(text string) string {
	return "'" + literalEscapes.Replace(text) + "'"
}

// storedTimeLayout is a DateTime64(3, 'UTC') as ClickHouse writes it in a JSON format and reads it
// as a parameter: UTC, to the millisecond.
const storedTimeLayout = "2006-01-02 15:04:05.000"

// storeTime is at as a DateTime64(3, 'UTC') parameter.
func storeTime(at time.Time) string { return at.UTC().Format(storedTimeLayout) }

// storedTime decodes a DateTime64(3, 'UTC') column as ClickHouse's JSON formats write it, NULL as
// nil.
type storedTime struct{ at *time.Time }

func (s *storedTime) UnmarshalJSONFrom(decoder *jsontext.Decoder) error {
	token, err := decoder.ReadToken()
	if err != nil {
		return err
	}
	if token.Kind() == 'n' {
		s.at = nil
		return nil
	}
	if token.Kind() != '"' {
		return errors.New("expected a ClickHouse timestamp string or null")
	}
	at, err := time.ParseInLocation("2006-01-02 15:04:05.999999999", token.String(), time.UTC)
	if err != nil {
		return err
	}
	s.at = &at
	return nil
}

// value is the time, or the zero time for NULL.
func (s storedTime) value() time.Time {
	if s.at == nil {
		return time.Time{}
	}
	return *s.at
}

// query runs statement as the reader's login in JSONEachRow and decodes each row as T.
func query[T any](ctx context.Context, r *Reader, view, statement string) ([]T, error) {
	return queryWith[T](ctx, r, view, statement, nil)
}

func queryWith[T any](ctx context.Context, r *Reader, view, statement string, params map[string]string) ([]T, error) {
	body, err := r.client.queryBody(ctx, statement+"\nFORMAT JSONEachRow", params)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", view, err)
	}
	defer func() { _ = body.Close() }()
	var rows []T
	decoder := jsontext.NewDecoder(body, json.DefaultOptionsV1())
	for {
		var row T
		err := jsonv2.UnmarshalDecode(decoder, &row)
		if errors.Is(err, io.EOF) {
			return rows, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read %s: decode a row: %w", view, err)
		}
		rows = append(rows, row)
	}
}
