package testreport

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Querier lets readers use the same transaction as the write or settlement they serve.
type Querier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

// Report holds the verified identity and digest of the whole payload, before binding refusals.
type Report struct {
	Project           string
	Repository        string
	RepositoryID      int64
	RepositoryOwnerID int64
	Commit            string
	RunID             int64
	RunAttempt        int
	RunKind           string
	DispatchMode      string
	Branch            string
	PayloadSHA256     string
	Receipt           []byte
}

// Binding records one accepted declaration on an applicable branch. A fork's branch is empty.
type Binding struct {
	Issue    string
	Block    string
	Revision int
	TestID   string
	Outcome  string
	Branch   string
}

const insertReport = `
with added as (
    insert into test_reports (project, repository, repository_id, repository_owner_id, commit_sha, run_id, run_attempt, run_kind, branch, payload_sha256, receipt, dispatch_mode)
    values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, coalesce($11::jsonb, '{}'::jsonb), nullif($12::text, ''))
    on conflict (project, lower(repository), repository_id, repository_owner_id, run_id, run_attempt, payload_sha256) do nothing
    returning id
), bindings as (
    insert into test_report_bindings (report_id, issue_key, block_id, revision, test_id, outcome, branch)
    select added.id, binding.*
    from added cross join unnest($13::text[], $14::text[], $15::integer[], $16::text[], $17::text[], $18::text[]) as binding
)
select id from added`

// Insert keeps a report and its bindings together. The caller includes its side effects in the same transaction.
func Insert(ctx context.Context, q Querier, report Report, bindings []Binding) (id int64, inserted bool, err error) {
	issues, blocks := make([]string, len(bindings)), make([]string, len(bindings))
	revisions := make([]int, len(bindings))
	tests, outcomes, branches := make([]string, len(bindings)), make([]string, len(bindings)), make([]string, len(bindings))
	for i, binding := range bindings {
		issues[i], blocks[i], revisions[i] = binding.Issue, binding.Block, binding.Revision
		tests[i], outcomes[i], branches[i] = binding.TestID, binding.Outcome, binding.Branch
	}
	err = q.QueryRow(ctx, insertReport, report.Project, report.Repository, report.RepositoryID, report.RepositoryOwnerID, report.Commit,
		report.RunID, report.RunAttempt, report.RunKind, report.Branch, report.PayloadSHA256, report.Receipt, report.DispatchMode,
		issues, blocks, revisions, tests, outcomes, branches).Scan(&id)
	if err == nil {
		return id, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, false, fmt.Errorf("insert test report: %w", err)
	}
	// A concurrent insert can win the unique key without being visible to the inserting statement.
	err = q.QueryRow(ctx, `select id`+replayMatch,
		report.Project, report.Repository, report.RepositoryID, report.RepositoryOwnerID, report.RunID, report.RunAttempt, report.PayloadSHA256).Scan(&id)
	if err != nil {
		return 0, false, fmt.Errorf("read replayed test report: %w", err)
	}
	return id, false, nil
}

const replayMatch = ` from test_reports
where project = $1 and lower(repository) = lower($2) and repository_id = $3 and repository_owner_id = $4
  and run_id = $5 and run_attempt = $6 and payload_sha256 = $7`

// ReplayReceipt returns the receipt taken with the original payload, or a zero ID if it is new.
func ReplayReceipt(ctx context.Context, q Querier, report Report) (id int64, receipt []byte, err error) {
	err = q.QueryRow(ctx, `select id, receipt`+replayMatch,
		report.Project, report.Repository, report.RepositoryID, report.RepositoryOwnerID, report.RunID, report.RunAttempt, report.PayloadSHA256).Scan(&id, &receipt)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, nil
	}
	if err != nil {
		return 0, nil, fmt.Errorf("read test report receipt: %w", err)
	}
	return id, receipt, nil
}
