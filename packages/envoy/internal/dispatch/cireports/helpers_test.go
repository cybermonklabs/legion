package cireports

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/citarget"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	widgets = "acme/widgets"
	project = "ACME"
)

// The commits of these tests, each as GitHub writes a sha.
var (
	baseCommit   = strings.Repeat("b", 40)
	headCommit   = strings.Repeat("c", 40)
	formerCommit = strings.Repeat("f", 40)
	otherCommit  = strings.Repeat("d", 40)
)

// targetReport is a verified run's complete report at commit of each of labels, each run once:
// PASSED, but for failing, which FAILED. The run is check run checkRun of the job checks, in its
// plain configuration, and invocation names its Bazel invocation.
func targetReport(repository, commit string, checkRun int64, invocation, failing string, labels ...string) citarget.Report {
	report := citarget.Report{Header: citarget.Header{
		Repository: repository, Commit: commit, Job: "checks", JobName: "checks", Unit: "checks",
		Invocation: invocation, RunID: 41, RunAttempt: 1, CheckRunID: checkRun,
	}}
	for _, label := range labels {
		status := "PASSED"
		if label == failing {
			status = "FAILED"
		}
		report.Records = append(report.Records, citarget.Record{
			ID:     citarget.ResultID{Label: label, Configuration: citarget.ConfigurationID{ID: "config"}, Run: 1, Shard: 1, Attempt: 1},
			Status: status, Execution: "executed", Tags: []string{}, Cases: []citarget.Case{},
		})
		report.Summaries = append(report.Summaries, citarget.Summary{Label: label, Configuration: "config", Status: status, Runs: 1, Shards: 1, Total: 1})
	}
	return report
}

// selectionHeader is the verified header of a selection report at commit, in configuration, from
// check run checkRun of the job targets.
func selectionHeader(repository, commit, configuration string, checkRun int64) citarget.Header {
	return citarget.Header{Repository: repository, Commit: commit, Job: "targets", JobName: "targets",
		Configuration: configuration, RunID: 41, RunAttempt: 1, CheckRunID: checkRun}
}

// notSelected is a selection that selects none of labels.
func notSelected(labels ...string) []citarget.SelectedTarget {
	targets := make([]citarget.SelectedTarget, 0, len(labels))
	for _, label := range labels {
		targets = append(targets, citarget.SelectedTarget{Label: label, Selected: false, Tags: []string{}})
	}
	return targets
}

// appended stores report and answers its id, failing t where AppendTarget refuses it.
func appended(t *testing.T, database *store.Store, report citarget.Report) string {
	t.Helper()
	id, err := AppendTarget(t.Context(), database.Pool, project, report)
	if err != nil {
		t.Fatalf("store the report of %s at %s, invocation %s: %v", report.Repository, report.Commit, report.Invocation, err)
	}
	if id == "" {
		t.Fatalf("the report of %s at %s, invocation %s, was stored under no id", report.Repository, report.Commit, report.Invocation)
	}
	return id
}

// selected stores a selection report and answers its id, failing t where AppendSelection refuses
// it.
func selected(t *testing.T, database *store.Store, header citarget.Header, base string, targets []citarget.SelectedTarget) string {
	t.Helper()
	id, err := AppendSelection(t.Context(), database.Pool, project, header, base, targets)
	if err != nil {
		t.Fatalf("store the selection of %s at %s, check run %d: %v", header.Repository, header.Commit, header.CheckRunID, err)
	}
	if id == "" {
		t.Fatalf("the selection of %s at %s, check run %d, was stored under no id", header.Repository, header.Commit, header.CheckRunID)
	}
	return id
}

// requireState requires StateAt's answer for sel at commit of repository to be want, its detail
// holding each of reasons, and answers it.
func requireState(t *testing.T, database *store.Store, repository, commit string, sel citarget.Selector, want string, reasons ...string) citarget.Answer {
	t.Helper()
	answer, err := StateAt(t.Context(), database.Pool, repository, commit, sel)
	if err != nil {
		t.Fatalf("read %q at %s of %s: %v", sel.Target, commit, repository, err)
	}
	if answer.State != want {
		t.Fatalf("%q at %s of %s: %+v, want %s", sel.Target, commit, repository, answer, want)
	}
	for _, reason := range reasons {
		if !strings.Contains(answer.Detail, reason) {
			t.Fatalf("%q at %s of %s: the detail %q omits %q", sel.Target, commit, repository, answer.Detail, reason)
		}
	}
	return answer
}

// requireBound requires err to be the refusal of a write past the stored bound of kind at commit,
// naming the targets it marked, and its words to name the bound and the commit.
func requireBound(t *testing.T, err error, kind string, bound int, commit string, targets []string) {
	t.Helper()
	var refused *BoundError
	if !errors.As(err, &refused) {
		t.Fatalf("want the refusal past the %s bound of %d at %s, got %v", kind, bound, commit, err)
	}
	if refused.Kind != kind || refused.Bound != bound || refused.Commit != commit || !slices.Equal(refused.Targets, targets) {
		t.Fatalf("refusal %+v, want kind %s, bound %d, commit %s and targets %q", refused, kind, bound, commit, targets)
	}
	if words := refused.Error(); !strings.Contains(words, fmt.Sprint(bound)) || !strings.Contains(words, commit) {
		t.Fatalf("the refusal's words %q omit its bound %d or its commit %s", words, bound, commit)
	}
}

// count is the one number query answers.
func count(t *testing.T, database *store.Store, query string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := database.Pool.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// overflowMarks is the target of each overflow mark of kind at commit stored under repository's
// exact spelling, in order: a mark keeps the spelling of the run its refused write carried.
func overflowMarks(t *testing.T, database *store.Store, kind, repository, commit string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select target from ci_report_overflow
		where kind = $1 and repository = $2 and commit_sha = $3 order by target`, kind, repository, commit)
	if err != nil {
		t.Fatalf("read the %s marks at %s: %v", kind, commit, err)
	}
	marks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the %s marks at %s: %v", kind, commit, err)
	}
	return marks
}

// recordedAt is when the store took the target report id.
func recordedAt(t *testing.T, database *store.Store, id string) time.Time {
	t.Helper()
	var at time.Time
	if err := database.Pool.QueryRow(t.Context(), `select recorded_at from ci_target_reports where id = $1::uuid`, id).Scan(&at); err != nil {
		t.Fatalf("read when report %s was stored: %v", id, err)
	}
	return at
}
