package workflowstore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type ReportRun struct {
	Step
	Writer string
	Ended  bool
}

func ReadReportRun(ctx context.Context, q store.Queryer, issue, run string) (ReportRun, error) {
	var attributes, madeBy []byte
	var madeAt time.Time
	err := q.QueryRow(ctx, `
		select attributes, made_by, made_at
		from workflow_nodes
		where kind = 'step' and id = $2 and attributes->>'issue' = $1 and made_by->>'kind' = 'session'
	`, issue, run).Scan(&attributes, &madeBy, &madeAt)
	if err != nil {
		return ReportRun{}, err
	}
	step, err := stepFrom(run, attributes, madeBy, madeAt)
	if err != nil {
		return ReportRun{}, err
	}
	return ReportRun{Step: step, Writer: step.MadeBy.ID, Ended: step.EndedAt != nil}, nil
}

// SupersededOrUnresolved refuses new bindings and reports when the issue has moved
// to a later generation or start, or when a competing start is missing or reuses the ordinal.
func (run ReportRun) SupersededOrUnresolved(ctx context.Context, q store.Queryer, startOrdinal int64) (bool, error) {
	var blocked bool
	err := q.QueryRow(ctx, `
		select exists (
			select from workflow_tuples t
			join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
			where t.to_kind = 'issue' and t.to_id = $1 and t.kind = 'part_of' and t.asserted
			  and t.from_kind in ('step', 'plan')
			  and n.made_by->>'kind' = 'session' and n.made_by->>'id' = $3
			  and (
				(n.attributes->>'generation')::bigint > $2
				or (t.from_kind = 'step' and (n.attributes->>'generation')::bigint = $2
				    and n.attributes->>'task' = $4 and n.attributes->>'kind' = $5
				    and (n.attributes->>'step')::integer = $6 and n.id <> $7
				    and n.attributes->>'started_at' is not null
				    and (n.attributes->>'start_ordinal' is null
				         or (n.attributes->>'start_ordinal')::bigint >= $8))
			  )
		)
	`, run.Issue, run.Generation, run.Writer, run.Task, run.Kind, run.Place, run.ID, startOrdinal).Scan(&blocked)
	return blocked, err
}

type RunLaunch struct {
	Run, Session, BindingID string
	Number, Start           int64
	Retired                 bool
	AgentKey                string
	Placement               *report.Placement
	EndResult               string
	ReadinessRevision       int64
}

const launchColumns = `run_id::text, session, binding_id::text, launch, start_no, retired, coalesce(end_result, ''), coalesce(readiness_revision, 0)`

func scanRunLaunch(row pgx.Row) (RunLaunch, error) {
	var launch RunLaunch
	err := row.Scan(&launch.Run, &launch.Session, &launch.BindingID, &launch.Number, &launch.Start, &launch.Retired, &launch.EndResult, &launch.ReadinessRevision, &launch.Placement)
	return launch, err
}

func ReadRunLaunch(ctx context.Context, q store.Queryer, issue, run string, number int64) (RunLaunch, error) {
	return scanRunLaunch(q.QueryRow(ctx, `
		select `+launchColumns+`, placement from workflow_run_launches where issue_key = $1 and run_id = $2 and launch = $3
	`, issue, run, number))
}

func (run ReportRun) LatestLaunch(ctx context.Context, q store.Queryer) (RunLaunch, error) {
	return scanRunLaunch(q.QueryRow(ctx, `
		select `+launchColumns+`, placement from workflow_run_launches
		where issue_key = $1 and task = $2 and kind = $3 and place = $4
		order by start_no desc, launch desc limit 1
	`, run.Issue, run.Task, run.Kind, run.Place))
}

func (run ReportRun) BindLaunch(ctx context.Context, tx pgx.Tx, launch RunLaunch) error {
	if run.StartOrdinal == nil {
		write := StepWrite{ID: run.ID, Issue: run.Issue, StartOrdinal: &launch.Start}
		if _, _, err := PutStep(ctx, tx, write, run.MadeBy, time.Now().UTC()); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `
		insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9)
	`, run.Issue, run.ID, launch.Number, run.Task, run.Kind, run.Place, launch.Start, launch.Session, launch.BindingID)
	return err
}

func RetireRunLaunch(ctx context.Context, tx pgx.Tx, issue, run string, launch int64, result string) error {
	_, err := tx.Exec(ctx, `
		update workflow_run_launches set retired = true, end_result = nullif($4::text, '')
		where issue_key = $1 and run_id = $2 and launch = $3 and not retired
	`, issue, run, launch, result)
	return err
}

func SealRunLaunch(ctx context.Context, tx pgx.Tx, issue, run string, launch int64) error {
	_, err := tx.Exec(ctx, `
		insert into workflow_run_launch_seals (issue_key, run_id, launch)
		values ($1, $2, $3) on conflict do nothing
	`, issue, run, launch)
	return err
}

func RunLaunchSealed(ctx context.Context, q store.Queryer, issue, run string, launch int64) (bool, error) {
	var sealed bool
	err := q.QueryRow(ctx, `select exists (
		select 1 from workflow_run_launch_seals where issue_key = $1 and run_id = $2 and launch = $3
	)`, issue, run, launch).Scan(&sealed)
	return sealed, err
}

const runReportRows = `
	select r.id::text, r.issue_key, r.run_id::text, r.launch, l.session, r.summary, r.verdict,
	       r.commit_id, coalesce(h.body, r.historical_body, ''), r.return_to, r.failed_tasks, r.rating, r.rating_reason,
	       coalesce(h.id::text, ''), coalesce(h.version, 0), r.state, r.reason, r.result_pull_request
	from workflow_run_reports r
	join workflow_run_launches l using (issue_key, run_id, launch)
	left join handoffs h on h.id = r.handoff_id
	where r.issue_key = $1 and r.run_id = $2
`

const standingRunReportRows = runReportRows + ` and r.state in ('accepted', 'applied')`

func scanRunReport(row pgx.Row) (report.Receipt, error) {
	var receipt report.Receipt
	var launch int64
	err := row.Scan(&receipt.ID, &receipt.Issue, &receipt.Run, &launch, &receipt.Session, &receipt.Summary,
		&receipt.Verdict, &receipt.Commit, &receipt.Body, &receipt.ReturnTo, &receipt.FailedTasks, &receipt.Rating, &receipt.RatingReason,
		&receipt.HandoffID, &receipt.HandoffVersion, &receipt.Status, &receipt.Reason, &receipt.PullRequest)
	receipt.Launch = uint64(launch)
	return receipt, err
}

func ReadRunReport(ctx context.Context, q store.Queryer, issue, run, receipt string) (report.Receipt, error) {
	return scanRunReport(q.QueryRow(ctx, runReportRows+` and r.id = $3`, issue, run, receipt))
}

func LatestRunReport(ctx context.Context, q store.Queryer, issue, run string) (report.Receipt, error) {
	return scanRunReport(q.QueryRow(ctx, runReportRows+` order by (r.state = 'historical'), r.seq desc limit 1`, issue, run))
}

func StandingRunReport(ctx context.Context, q store.Queryer, issue, run string) (report.Receipt, error) {
	return scanRunReport(q.QueryRow(ctx, standingRunReportRows, issue, run))
}

func StandingRunReportState(ctx context.Context, q store.Queryer, issue, run string) (string, error) {
	var state string
	err := q.QueryRow(ctx, `select state from workflow_run_reports
		where issue_key = $1 and run_id = $2 and state in ('accepted', 'applied')`, issue, run).Scan(&state)
	return state, err
}

func ReportBySubmission(ctx context.Context, q store.Queryer, issue, run string, launch int64, afterReceipt string) (report.Receipt, error) {
	return scanRunReport(q.QueryRow(ctx, runReportRows+`
		and r.launch = $3 and r.after_receipt is not distinct from nullif($4::text, '')::uuid
	`, issue, run, launch, afterReceipt))
}

func InsertHistoricalRunReport(ctx context.Context, tx pgx.Tx, r report.Receipt, afterReceipt string) (string, error) {
	var id string
	err := tx.QueryRow(ctx, `
		insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, state, historical_body, result_pull_request, after_receipt, rating, rating_reason)
		values ($1, $2, $3, $4, $5, $6, coalesce($7::text[], '{}'), 'historical', $8, $9, nullif($10::text, '')::uuid, $11, $12) returning id::text
	`, r.Issue, r.Run, int64(r.Launch), r.Summary, r.Verdict, r.Commit, r.FailedTasks, r.Body, r.PullRequest, afterReceipt, r.Rating, r.RatingReason).Scan(&id)
	return id, err
}

type ReportPullIdentity struct {
	RepositoryID int64
	PullID       int64
	Attributed   bool
}

func (id ReportPullIdentity) Known() bool { return id.RepositoryID > 0 && id.PullID > 0 }

// ErrReportPullObservationsDisagree means Dispatch holds observations of one pull request, under its
// spellings or under a name a rename read it through, that carry different IDs.
var ErrReportPullObservationsDisagree = errors.New("Dispatch's observations of the pull request carry different IDs")

// ReadReportPullIdentity reads the IDs Dispatch holds for repo#number. GitHub treats a repository name
// without regard to case, and a row a rename moved keeps the old name in read_via, so every such row
// counts; the rows that hold both IDs must agree.
func ReadReportPullIdentity(ctx context.Context, q store.Queryer, issue, repo string, number int) (ReportPullIdentity, error) {
	var id ReportPullIdentity
	var pairs int
	err := q.QueryRow(ctx, `
		select count(distinct (pull_repository_id, pull_request_id)) filter (where pull_repository_id > 0 and pull_request_id > 0),
		       coalesce(min(pull_repository_id) filter (where pull_repository_id > 0 and pull_request_id > 0), 0),
		       coalesce(min(pull_request_id) filter (where pull_repository_id > 0 and pull_request_id > 0), 0),
		       coalesce(bool_and(issue_key = $1 and attribution_complete), false)
		from pull_request_heads
		where (lower(repo) = lower($2) or lower(read_via) = lower($2)) and number = $3
	`, issue, repo, number).Scan(&pairs, &id.RepositoryID, &id.PullID, &id.Attributed)
	switch {
	case err != nil:
		return ReportPullIdentity{}, err
	case pairs == 0:
		return ReportPullIdentity{}, nil
	case pairs > 1:
		return ReportPullIdentity{}, ErrReportPullObservationsDisagree
	}
	return id, nil
}

// HeldRepositoryIDs lists the GitHub repository IDs Dispatch already holds for repo in the scope of
// one task attempt: the IDs its earlier receipts recorded, then those of the issue's own attributed
// pull requests of repo, under any spelling or a name a rename read them through.
func HeldRepositoryIDs(ctx context.Context, q store.Queryer, issue, run, repo string) ([]int64, error) {
	rows, err := q.Query(ctx, `
		select pull_repository_id from workflow_run_reports
		where issue_key = $1 and run_id = $2 and pull_repository_id > 0
		union
		select pull_repository_id from pull_request_heads
		where issue_key = $1 and attribution_complete and pull_repository_id > 0
		  and (lower(repo) = lower($3) or lower(read_via) = lower($3))
		order by 1
	`, issue, run, repo)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

func InsertRunReport(ctx context.Context, tx pgx.Tx, receipt report.Receipt, afterReceipt string, identity ReportPullIdentity) (string, error) {
	// Both IDs must come from one observation. With IDs but without attribution, the receipt
	// waits for those IDs to be attributed to its issue.
	checked := !identity.Known() || identity.Attributed
	if !identity.Known() {
		identity = ReportPullIdentity{}
	}
	var id string
	err := tx.QueryRow(ctx, `
		insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, return_to, failed_tasks, handoff_id,
			result_pull_request, after_receipt, rating, rating_reason, pull_repository_id, pull_request_id, pull_identity_checked)
		values ($1, $2, $3, $4, $5, $6, $7, coalesce($8::text[], '{}'), nullif($9::text, '')::uuid, $10,
		        nullif($11::text, '')::uuid, $12, $13, nullif($14::bigint, 0), nullif($15::bigint, 0), $16)
		returning id::text
	`, receipt.Issue, receipt.Run, int64(receipt.Launch), receipt.Summary, receipt.Verdict, receipt.Commit,
		receipt.ReturnTo, receipt.FailedTasks, receipt.HandoffID, receipt.PullRequest, afterReceipt, receipt.Rating, receipt.RatingReason,
		identity.RepositoryID, identity.PullID, checked).Scan(&id)
	return id, err
}

func SetRunReportDisposition(ctx context.Context, tx pgx.Tx, receipt report.Receipt, state, reason string) error {
	_, err := tx.Exec(ctx, `update workflow_run_reports set state = $2, reason = $3 where id = $1`, receipt.ID, state, reason)
	return err
}
