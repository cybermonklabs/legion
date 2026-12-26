package workflowstore

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type ReportRun struct {
	Issue, ID, Task, Kind, Role, Writer, Result string
	Place                                       int
	Generation                                  int64
	Started, Ended                              bool
}

func ReadReportRun(ctx context.Context, q store.Queryer, issue, run string) (ReportRun, error) {
	step := ReportRun{Issue: issue, ID: run}
	err := q.QueryRow(ctx, `
		select attributes->>'task', attributes->>'kind', attributes->>'role', made_by->>'id',
		       coalesce(attributes->>'result', ''), (attributes->>'step')::integer,
		       (attributes->>'generation')::bigint, attributes ? 'started_at', attributes ? 'ended_at'
		from workflow_nodes
		where kind = 'step' and id = $2 and attributes->>'issue' = $1 and made_by->>'kind' = 'session'
	`, issue, run).Scan(&step.Task, &step.Kind, &step.Role, &step.Writer, &step.Result,
		&step.Place, &step.Generation, &step.Started, &step.Ended)
	return step, err
}

// NewerGeneration uses the plan and step projections that take the issue's owner lock.
func (run ReportRun) NewerGeneration(ctx context.Context, q store.Queryer) (bool, error) {
	var newer bool
	err := q.QueryRow(ctx, `
		select exists (
			select 1 from workflow_tuples t join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
			where t.to_kind = 'issue' and t.to_id = $1 and t.kind = 'part_of' and t.asserted
			  and t.from_kind in ('step', 'plan') and (n.attributes->>'generation')::bigint > $2
			  and n.made_by->>'kind' = 'session' and n.made_by->>'id' = $3
		)
	`, run.Issue, run.Generation, run.Writer).Scan(&newer)
	return newer, err
}

type RunLaunch struct {
	Run, Session, BindingID string
	Number, Start           int64
	Retired                 bool
	AgentKey                string
	Placement               *report.Placement
}

const launchColumns = `run_id::text, session, binding_id::text, launch, start_no, retired`

func scanRunLaunch(row pgx.Row) (RunLaunch, error) {
	var launch RunLaunch
	err := row.Scan(&launch.Run, &launch.Session, &launch.BindingID, &launch.Number, &launch.Start, &launch.Retired, &launch.Placement)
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
	_, err := tx.Exec(ctx, `
		insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9)
	`, run.Issue, run.ID, launch.Number, run.Task, run.Kind, run.Place, launch.Start, launch.Session, launch.BindingID)
	return err
}

func RetireRunLaunch(ctx context.Context, tx pgx.Tx, issue, run string, launch int64) error {
	_, err := tx.Exec(ctx, `
		update workflow_run_launches set retired = true
		where issue_key = $1 and run_id = $2 and launch = $3 and not retired
	`, issue, run, launch)
	return err
}

const runReportRows = `
	select r.id::text, r.issue_key, r.run_id::text, r.launch, l.session, r.summary, r.verdict,
	       r.commit_id, coalesce(h.body, r.historical_body, ''), r.return_to, r.failed_tasks,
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
		&receipt.Verdict, &receipt.Commit, &receipt.Body, &receipt.ReturnTo, &receipt.FailedTasks,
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

func HistoricalRunReport(ctx context.Context, q store.Queryer, issue, run string, launch int64) (report.Receipt, error) {
	return scanRunReport(q.QueryRow(ctx, runReportRows+` and r.launch = $3 and r.state = 'historical'`, issue, run, launch))
}

func InsertHistoricalRunReport(ctx context.Context, tx pgx.Tx, r report.Receipt) (string, error) {
	var id string
	err := tx.QueryRow(ctx, `
		insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, state, historical_body, result_pull_request)
		values ($1, $2, $3, $4, $5, $6, coalesce($7::text[], '{}'), 'historical', $8, $9) returning id::text
	`, r.Issue, r.Run, int64(r.Launch), r.Summary, r.Verdict, r.Commit, r.FailedTasks, r.Body, r.PullRequest).Scan(&id)
	return id, err
}

func MatchingStandingRunReport(ctx context.Context, q store.Queryer, issue, run string, launch int64, facts report.Facts) (report.Receipt, error) {
	return scanRunReport(q.QueryRow(ctx, standingRunReportRows+`
		and r.launch = $3 and r.summary = $4 and r.verdict = $5 and r.commit_id = $6
		and r.return_to is not distinct from $7 and r.failed_tasks = coalesce($8::text[], '{}')
		and coalesce(h.body, '') = $9 and r.result_pull_request is not distinct from $10::jsonb
	`, issue, run, launch, facts.Summary, facts.Verdict, facts.Commit, facts.ReturnTo, facts.FailedTasks, facts.Body, facts.PullRequest))
}

func InsertRunReport(ctx context.Context, tx pgx.Tx, receipt report.Receipt) (string, error) {
	var id string
	err := tx.QueryRow(ctx, `
		insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, return_to, failed_tasks, handoff_id,
			result_pull_request, pull_repository_id, pull_request_id, pull_identity_checked)
		select $1, $2, $3, $4, $5, $6, $7, coalesce($8::text[], '{}'), nullif($9::text, '')::uuid, $10,
		       pull.repository_id, pull.request_id, true
		from workflow_run_launches launch
		left join lateral (
			select min(p.pull_repository_id) as repository_id, min(p.pull_request_id) as request_id
			from pull_request_heads p
			where p.issue_key = launch.issue_key and p.attribution_complete
			  and lower(p.repo) = lower(coalesce($10::jsonb->>'repository', launch.placement->>'repository'))
			  and p.number = coalesce(($10::jsonb->>'number')::int, (launch.placement->>'pull_request')::int)
			having count(*) = 1 and min(p.pull_repository_id) > 0 and min(p.pull_request_id) > 0
		) pull on true
		where launch.issue_key = $1 and launch.run_id = $2 and launch.launch = $3
		returning id::text
	`, receipt.Issue, receipt.Run, int64(receipt.Launch), receipt.Summary, receipt.Verdict, receipt.Commit,
		receipt.ReturnTo, receipt.FailedTasks, receipt.HandoffID, receipt.PullRequest).Scan(&id)
	return id, err
}

func SetRunReportDisposition(ctx context.Context, tx pgx.Tx, receipt report.Receipt, state, reason string) error {
	_, err := tx.Exec(ctx, `update workflow_run_reports set state = $2, reason = $3 where id = $1`, receipt.ID, state, reason)
	return err
}
