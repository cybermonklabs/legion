package workflowstore

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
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
	DurableReports          bool
	AgentKey                string
	Placement               *report.Placement
	EndResult               string
	ReadinessRevision       int64
}

const launchColumns = `run_id::text, session, binding_id::text, launch, start_no, retired, coalesce(end_result, ''), coalesce(readiness_revision, 0), durable_reports`

func scanRunLaunch(row pgx.Row) (RunLaunch, error) {
	var launch RunLaunch
	err := row.Scan(&launch.Run, &launch.Session, &launch.BindingID, &launch.Number, &launch.Start, &launch.Retired,
		&launch.EndResult, &launch.ReadinessRevision, &launch.DurableReports, &launch.Placement)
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
		insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, durable_reports)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
	`, run.Issue, run.ID, launch.Number, run.Task, run.Kind, run.Place, launch.Start, launch.Session, launch.BindingID, launch.DurableReports)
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

// TaskReport is a submission against one exact saved launch. The issue lock
// must stay held from classification through recording the receipt.
type TaskReport struct {
	workflow   *TaskWorkflow
	attempt    *TaskAttempt
	launch     RunLaunch
	historical bool
}

// ErrTaskReportInput describes an invalid submission on a proven task launch.
var ErrTaskReportInput = errors.New("invalid task report")

// ErrTaskReportHeld means the launch already holds an accepted or applied report.
var ErrTaskReportHeld = errors.New("the run already holds a report that has not been returned")

// ReportTarget distinguishes a current result from late evidence. The caller
// still proves the bound session and any required current architect authority.
func (w *TaskWorkflow) ReportTarget(launch RunLaunch) (TaskReport, error) {
	a := w.Attempt(launch.Run)
	if a == nil || launch.Session == "" || launch.Placement == nil {
		return TaskReport{}, ErrTaskStale
	}
	slot := w.Slot(a.TaskKey)
	historical := launch.Retired || !w.Open || slot != nil && (slot.ClosedAt != nil || slot.Cancelled)
	if !historical && (!a.Current || a.LatestLaunch() == nil || a.LatestLaunch().Number != launch.Number) {
		return TaskReport{}, ErrTaskStale
	}
	return TaskReport{workflow: w, attempt: a, launch: launch, historical: historical}, nil
}

// Historical reports never enter the selected attempt's standing result.
func (target TaskReport) Historical() bool { return target.historical }

// Definition is the task definition fixed at take, not the newest plan text.
func (target TaskReport) Definition() *report.AttemptPlanTask { return &target.attempt.Definition }

// Slug identifies the task in a report event, even after the attempt stopped.
func (target TaskReport) Slug() string { return target.attempt.Task }

type taskOutcome struct {
	decision report.TaskDecision
	serial   int64
	failed   []string
}

// TaskReportOutcome holds a validated result for the same launch and receipt.
type TaskReportOutcome struct {
	target  TaskReport
	outcome taskOutcome
}

// Historical reports cannot change the attempt's standing result.
func (d TaskReportOutcome) Historical() bool { return d.target.Historical() }

// Role is the saved report author's task role.
func (d TaskReportOutcome) Role() string { return d.target.Definition().Role }

// Slug names the task for a report wake.
func (d TaskReportOutcome) Slug() string { return d.target.Slug() }

// ProducesWork reports whether the report's task produces work that a pull request delivers.
func (d TaskReportOutcome) ProducesWork() bool {
	return (*PlanTask)(d.target.Definition()).ProducesWork()
}

// ValidTaskReportCommit lets a producer served by a named merger declare no change at a
// recorded checkout. An unbound report or a report for an assigned pull still needs a commit.
func (w *TaskWorkflow) ValidTaskReportCommit(task PlanTask, placement *report.Placement, facts report.Facts) bool {
	if facts.Commit != "" {
		return commitid.Valid(facts.Commit)
	}
	if !task.ProducesWork() {
		return true
	}
	return facts.PullRequest == nil && task.PullRequest == 0 && placement.PullRequest == 0 &&
		placement.Repository != "" && commitid.Valid(placement.Revision) && !commitid.Zero(placement.Revision) &&
		w.Plan != nil && w.Plan.MergeMode == ExplicitMerges && w.Plan.mergeOf(task) != nil
}

// Decide validates the bound report and determines its task outcome. A late
// wrong-commit submission is stale; a current non-testing checker can correct
// bad input without replacing an existing receipt.
func (target TaskReport) Decide(facts report.Facts) (TaskReportOutcome, error) {
	w, a, task := target.workflow, target.attempt, (*PlanTask)(target.Definition())
	placement := target.launch.Placement
	if refused := report.ValidateRating(task.Role == "retro", facts); refused != nil {
		return TaskReportOutcome{}, refusal(ErrTaskReportInput, "%s", refused.Message)
	}
	if strings.TrimSpace(facts.Summary) == "" {
		return TaskReportOutcome{}, refusal(ErrTaskReportInput, "summary is required")
	}
	if (facts.Body != "") != (report.HandoffPhase(task.Role) != "") {
		return TaskReportOutcome{}, refusal(ErrTaskReportInput, "the task report's handoff body does not match its role")
	}
	if facts.Body != "" {
		if refused := report.ValidateBody(facts.Body); refused != nil {
			return TaskReportOutcome{}, refusal(ErrTaskReportInput, "%s", refused.Message)
		}
	}
	if facts.ReturnTo != nil || facts.Verdict != "" && facts.Verdict != "pass" && facts.Verdict != "fail" {
		return TaskReportOutcome{}, refusal(ErrTaskReportInput, "a task report has a pass or fail verdict and no positional return")
	}
	if !w.ValidTaskReportCommit(*task, placement, facts) {
		return TaskReportOutcome{}, refusal(ErrTaskReportInput, "the task requires an exact commit")
	}
	if task.Checking() && !task.ProducesWork() && placement.Revision != "" && facts.Commit != "" && facts.Commit != placement.Revision {
		if !target.historical && !task.Testing() && a.Report == nil && w.InputsCurrent(a) {
			return TaskReportOutcome{}, refusal(ErrTaskReportInput, "the check report must name the commit bound to this launch")
		}
		return TaskReportOutcome{}, ErrTaskStale
	}
	if task.Checking() && !task.Testing() && facts.Verdict == "" {
		return TaskReportOutcome{}, refusal(ErrTaskReportInput, "a review or acceptance task requires its verdict")
	}
	decision, serial := report.TaskPass, int64(0)
	if task.Testing() {
		decision, serial = w.TestingDecision(a, placement, facts.Commit, target.historical)
	} else if facts.Verdict == "fail" {
		decision = report.TaskFail
	}
	outcome, err := w.taskOutcome(a, facts, decision, serial)
	return TaskReportOutcome{target: target, outcome: outcome}, err
}

func (w *TaskWorkflow) taskOutcome(a *TaskAttempt, facts report.Facts, decision report.TaskDecision, serial int64) (taskOutcome, error) {
	outcome := taskOutcome{decision: decision, serial: serial}
	switch decision {
	case report.TaskPass:
		if !w.InputsCurrent(a) && !slices.ContainsFunc(w.FailureRounds, func(r TaskFailureRound) bool {
			return slices.Contains(r.Members, a.ID)
		}) {
			outcome.decision = report.TaskStale
		}
	case report.TaskFail:
		var valid bool
		outcome.failed, valid = TaskFailureTargets(w, a, facts.FailedTasks)
		if !valid {
			return taskOutcome{}, refusal(ErrTaskReportInput, "the failing task must name the attested tasks it failed")
		}
	}
	return outcome, nil
}

// RecordCurrent updates standing, opens any owed failure round, and settles
// applicable producer CI for the accepted receipt already written in this transaction.
func (d TaskReportOutcome) RecordCurrent(ctx context.Context, tx pgx.Tx, receipt report.Receipt) error {
	if d.Historical() {
		return ErrTaskStale
	}
	w, a := d.target.workflow, d.target.attempt
	if err := w.RecordTaskDecision(ctx, tx, a, receipt, d.outcome.decision, d.outcome.serial, d.outcome.failed); err != nil {
		return err
	}
	return w.SettleProducerCI(ctx, tx, a)
}

// RecordHistory keeps authored evidence without changing the workflow's decisions.
func (d TaskReportOutcome) RecordHistory(ctx context.Context, tx pgx.Tx, r report.Receipt, afterReceipt string) (report.Receipt, error) {
	if !d.Historical() {
		return report.Receipt{}, ErrTaskStale
	}
	if existing := d.target.attempt.Report; existing != nil && existing.Launch == r.Launch {
		return report.Receipt{}, ErrTaskReportHeld
	}
	r.Status = report.Historical
	id, err := InsertHistoricalRunReport(ctx, tx, r, afterReceipt)
	if err != nil {
		return report.Receipt{}, err
	}
	r.ID = id
	return r, nil
}

// InsertHistoricalRunReport only inserts a report as historical evidence. It
// records no task decision and no delivered defect (R34).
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

// ErrReportPullObservationsDisagree means complete observations assign different IDs
// to the same pull number in one repository or the same pull ID to different repositories.
var ErrReportPullObservationsDisagree = errors.New("Dispatch's observations of the pull request carry different IDs")

// ReadReportPullIdentityInRepository returns complete identity evidence and whether the
// requested name and number also hold an observation from another repository. A row whose IDs
// only a result's commit read gave (pull_request_commit_read_heads) gives no identity, but its IDs
// still count when the observations disagree.
func ReadReportPullIdentityInRepository(ctx context.Context, q store.Queryer, issue, repo string, number int, repositoryID int64, allowOtherNames bool) (ReportPullIdentity, bool, error) {
	var id ReportPullIdentity
	var otherRepositoryAtName bool
	var pulls int
	err := q.QueryRow(ctx, `
		select count(distinct pull_request_id),
		       coalesce(min(pull_repository_id) filter (where not seen.marked), 0),
		       coalesce(min(pull_request_id) filter (where not seen.marked), 0),
		       coalesce(bool_and(issue_key is not distinct from $1 and attribution_complete) filter (where not seen.marked), false),
		       exists (select from pull_request_heads named
		               where lower(named.repo) = lower($2) and named.number = $3
		                 and $4::bigint > 0 and named.pull_repository_id > 0 and named.pull_repository_id <> $4)
		from pull_request_heads h
		cross join lateral (select `+commitReadMarked("h")+` as marked) seen
		where number = $3 and pull_repository_id > 0 and pull_request_id > 0
		  and ($4 = 0 or pull_repository_id = $4)
		  and ($5::boolean and $4 > 0 or lower(repo) = lower($2))
	`, issue, repo, number, repositoryID, allowOtherNames).Scan(&pulls, &id.RepositoryID, &id.PullID, &id.Attributed, &otherRepositoryAtName)
	if err != nil {
		return ReportPullIdentity{}, false, err
	}
	if pulls > 1 {
		return ReportPullIdentity{}, otherRepositoryAtName, ErrReportPullObservationsDisagree
	}
	return id, otherRepositoryAtName, nil
}

func ReadProjectRepositoryID(ctx context.Context, q store.Queryer, project, repo string) (int64, error) {
	var id int64
	err := q.QueryRow(ctx, `select coalesce((select repository_id from project_repository_ids
		where project = $1 and repo = lower($2)), 0)`, project, repo).Scan(&id)
	return id, err
}

// ReadNamedPullIdentity uses the named pull only if later complete observations
// do not put the name in another repository. A conflicting observation with no
// timestamp cannot establish which repository came first.
func ReadNamedPullIdentity(ctx context.Context, q store.Queryer, issue, repo string, number int) (ReportPullIdentity, error) {
	var id ReportPullIdentity
	err := q.QueryRow(ctx, `
		select named.pull_repository_id, named.pull_request_id,
		       named.issue_key is not distinct from $1 and named.attribution_complete
		from pull_request_heads named
		where lower(named.repo) = lower($2) and named.number = $3
		  and named.pull_repository_id > 0 and named.pull_request_id > 0
		  and not `+commitReadMarked("named")+`
		  and not exists (
		    select from pull_request_heads newer
		    where lower(newer.repo) = lower($2)
		      and newer.pull_repository_id > 0 and newer.pull_request_id > 0
		      and newer.pull_repository_id <> named.pull_repository_id
		      and (coalesce(newer.event_at, newer.checked_at) > coalesce(named.event_at, named.checked_at)
		           or coalesce(newer.event_at, newer.checked_at) is null
		           or coalesce(named.event_at, named.checked_at) is null)
		  )
	`, issue, repo, number).Scan(&id.RepositoryID, &id.PullID, &id.Attributed)
	if errors.Is(err, pgx.ErrNoRows) {
		return ReportPullIdentity{}, nil
	}
	return id, err
}

func ReadRepositoryIDByPullID(ctx context.Context, q store.Queryer, number int, pullID int64) (int64, error) {
	var id int64
	var repositories int
	err := q.QueryRow(ctx, `
		select count(distinct pull_repository_id), coalesce(min(pull_repository_id) filter (where not seen.marked), 0)
		from pull_request_heads h cross join lateral (select `+commitReadMarked("h")+` as marked) seen
		where number = $1 and pull_request_id = $2 and pull_repository_id > 0
	`, number, pullID).Scan(&repositories, &id)
	if err != nil {
		return 0, err
	}
	if repositories > 1 {
		return 0, ErrReportPullObservationsDisagree
	}
	return id, nil
}

func commitReadMarked(row string) string {
	return `exists (select from pull_request_commit_read_heads mark
		where mark.repo = lower(` + row + `.repo) and mark.number = ` + row + `.number)`
}

// HeldRepositoryIDs returns IDs from the attempt's earlier receipts and from pull
// requests attributed to the issue under the given repository name.
func HeldRepositoryIDs(ctx context.Context, q store.Queryer, issue, run, repo string) ([]int64, error) {
	rows, err := q.Query(ctx, `
		select pull_repository_id from workflow_run_reports
		where issue_key = $1 and run_id = $2 and pull_repository_id > 0
		union
		select h.pull_repository_id from pull_request_heads h
		where h.issue_key = $1 and h.attribution_complete and h.pull_repository_id > 0
		  and lower(h.repo) = lower($3) and not `+commitReadMarked("h")+`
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

// SetRunReportDisposition changes an accepted receipt after the caller checks
// its authority. A task receipt may be applied, but never returned as a step.
func SetRunReportDisposition(ctx context.Context, tx pgx.Tx, receipt report.Receipt, launch RunLaunch, state, reason string) error {
	if launch.Placement != nil && (state != report.Applied || launch.Retired) {
		return ErrTaskStale
	}
	_, err := tx.Exec(ctx, `update workflow_run_reports set state = $2, reason = $3 where id = $1`, receipt.ID, state, reason)
	return err
}

// RecordTaskCarry checks the standing receipt again under the issue lock, then
// records proof for the exact attributed pull request, protected base and head.
// A close stops new work without discarding a pass whose inputs still stand.
// Only a newly recorded carry for an already merged head wakes its dependents.
func (w *TaskWorkflow) RecordTaskCarry(ctx context.Context, tx pgx.Tx, receipt, repository string, number int, base, head string) (string, error) {
	var slot *TaskSlot
	for i := range w.Attempts {
		a := &w.Attempts[i]
		if a.PassStands && a.Report.ID == receipt {
			pull := ResultPullRequest(a)
			if pull != nil && pull.Number == number && strings.EqualFold(pull.Repository, repository) {
				slot = w.Slot(a.TaskKey)
			}
			break
		}
	}
	if slot == nil {
		return "", nil
	}
	var merged bool
	err := tx.QueryRow(ctx, `
		with eligible as (
			select p.issue_key, lower(p.repo) as repository, p.number, p.base_ref, p.head_sha, p.state
			from pull_request_heads p
			join merge_window_repositories b on b.repo = lower(p.repo) and b.default_branch = p.base_ref
			where p.issue_key = $1 and lower(p.repo) = lower($3) and p.number = $4
			  and p.attribution_complete and p.head_sha = $6 and p.state in ('open', 'merged')
		), recorded as (
			insert into workflow_task_carried_heads (issue_key, receipt_id, repository, pull_request, base_ref, base_sha, head_sha)
			select e.issue_key, $2, e.repository, e.number, e.base_ref, $5, e.head_sha from eligible e
			on conflict do nothing
			returning pull_request
		)
		select e.state = 'merged' from eligible e join recorded r on r.pull_request = e.number`,
		w.Issue, receipt, repository, number, base, head).Scan(&merged)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !merged {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return slot.ID, TaskReadinessChanged(ctx, tx, w.Plan, []string{slot.ID})
}
