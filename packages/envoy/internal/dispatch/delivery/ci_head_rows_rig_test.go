package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ciHeadRows is how many rows each table of the copy holds of one head.
type ciHeadRows struct {
	heads, checks, statuses, suites int
}

// ciRowsOfARevision is what writeCIHeadRevision leaves of a head: its row, two check runs, two
// commit statuses and one check suite.
var ciRowsOfARevision = ciHeadRows{heads: 1, checks: 2, statuses: 2, suites: 1}

// newerCIObservation is the decision the retention tests apply revisions by: each of their heads
// takes one revision whose observations name each key once, so no two observations are compared.
func newerCIObservation[T any](_, incoming T) (T, bool) { return incoming, true }

// writeCIHeadRevision applies revision 1 of head at revisionAt through ApplyCIHeadRevision, in a
// transaction of its own, with two check runs, two commit statuses and their check suite, so the
// head holds rows in each table of the copy.
func writeCIHeadRevision(t *testing.T, ctx context.Context, pool *store.Pool, head CIHead, revisionAt time.Time) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the revision of %s@%s: %v", head.Repo, head.HeadSHA, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	rev := CIHeadRevision{
		Head: head, Revision: 1, Settled: true, Complete: true, RevisionAt: revisionAt,
		Checks: []CopiedCheck{
			{CheckRun: cievidence.CheckRun{AppID: 15368, ID: 1, AppSlug: "github-actions", CheckSuiteID: 11, WorkflowEvent: "pull_request",
				Name: "go-checks", Status: "completed", Conclusion: "success", StartedAt: revisionAt.Add(-time.Minute),
				CompletedAt: revisionAt, URL: "https://github.com/" + head.Repo + "/runs/1"}},
			{CheckRun: cievidence.CheckRun{AppID: 15368, ID: 2, AppSlug: "github-actions", CheckSuiteID: 11, WorkflowEvent: "pull_request",
				Name: "lint", Status: "completed", Conclusion: "failure", StartedAt: revisionAt.Add(-time.Minute),
				CompletedAt: revisionAt, URL: "https://github.com/" + head.Repo + "/runs/2", Output: cievidence.Output{Title: "lint failed"}}},
		},
		Statuses: []CopiedStatus{
			{Status: cievidence.Status{Context: "deploy/preview", State: "success", CreatedAt: revisionAt, ID: 21, CreatorLogin: "octocat", CreatorID: 583231}},
			{Status: cievidence.Status{Context: "docs/build", State: "pending", CreatedAt: revisionAt, ID: 22}},
		},
		CheckSuites: []cievidence.CheckSuite{
			{ID: 11, WorkflowPath: ".github/workflows/ci.yaml", WorkflowRunID: 101,
				Attempts: []cievidence.WorkflowAttempt{{Number: 1, StartedAt: revisionAt.Add(-time.Minute)}}},
		},
	}
	applied, err := ApplyCIHeadRevision(ctx, tx, rev, newerCIObservation[CopiedCheck], newerCIObservation[CopiedStatus])
	if err != nil || !applied.Applied {
		t.Fatalf("apply revision 1 of %s@%s = %+v, %v; want it applied", head.Repo, head.HeadSHA, applied, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the revision of %s@%s: %v", head.Repo, head.HeadSHA, err)
	}
}

func readCIHeadRows(t *testing.T, ctx context.Context, pool *store.Pool, head CIHead) ciHeadRows {
	t.Helper()
	var rows ciHeadRows
	if err := pool.QueryRow(ctx, `
		select (select count(*) from ci_heads where repo = $1 and head_sha = $2),
			(select count(*) from ci_head_checks where repo = $1 and head_sha = $2),
			(select count(*) from ci_head_statuses where repo = $1 and head_sha = $2),
			(select count(*) from ci_head_suites where repo = $1 and head_sha = $2)`,
		head.Repo, head.HeadSHA).Scan(&rows.heads, &rows.checks, &rows.statuses, &rows.suites); err != nil {
		t.Fatalf("count the rows of %s@%s: %v", head.Repo, head.HeadSHA, err)
	}
	return rows
}

// wantCIHeadRows fails the test for each table of the copy that holds another number of rows of
// head than want says, naming the table, so a retention that deletes a head from one table and
// leaves it in another fails on the table it left.
func wantCIHeadRows(t *testing.T, ctx context.Context, pool *store.Pool, head CIHead, want ciHeadRows, why string) {
	t.Helper()
	got := readCIHeadRows(t, ctx, pool, head)
	for _, table := range []struct {
		name      string
		got, want int
	}{
		{"ci_heads", got.heads, want.heads},
		{"ci_head_checks", got.checks, want.checks},
		{"ci_head_statuses", got.statuses, want.statuses},
		{"ci_head_suites", got.suites, want.suites},
	} {
		if table.got != table.want {
			t.Errorf("%s holds %d rows of %s@%s after the retention, want %d: %s", table.name, table.got, head.Repo, head.HeadSHA, table.want, why)
		}
	}
}
