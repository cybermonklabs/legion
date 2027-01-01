package hostedci

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
)

const factsPoll = 200 * time.Millisecond

// Check refuses a request that breaks the facts route's contract with an *InputError.
func (r FactsRequest) Check() error {
	switch {
	case !repositoryForm.MatchString(r.Repository):
		return &InputError{Reason: "repository must be a lower-case owner/name"}
	case !workflowForm(r.Workflow):
		return &InputError{Reason: "workflow must be a file under .github/workflows/"}
	case !strings.HasPrefix(r.Ref, "refs/heads/") || r.Ref == "refs/heads/":
		return &InputError{Reason: "ref must be a branch ref such as refs/heads/main"}
	case r.RunID <= 0 || r.RunAttempt <= 0:
		return &InputError{Reason: "run_id and run_attempt must be positive"}
	case r.JobID != nil && *r.JobID <= 0:
		return &InputError{Reason: "job_id must be positive"}
	case r.WaitSeconds < 0 || r.WaitSeconds > MaxWaitSeconds:
		return &InputError{Reason: fmt.Sprintf("wait_seconds must be 0 to %d", MaxWaitSeconds)}
	}
	return nil
}

// ReadFacts answers the facts of request's run attempt, or of its job, from what the CI copy lane
// (the durable dispatch-ci on the CI copy stream, cievents' handlers) stored in ci_workflow_runs and
// ci_workflow_jobs, for a caller whose grant reads the repository (else ErrRepositoryRefused), of a
// repository that a stored run names in exactly the asked lower case, which the caller's token does
// not name in another case (else ErrNotServed). It reads again every 200 ms until the answer is
// terminal or request.WaitSeconds have passed, and answers what it then holds. Only a completed
// state for the exact key, inside the copy's coverage, with no conflict, no mismatch and no newer
// attempt, is terminal; an answer that the coverage cannot vouch for is unknown.
func ReadFacts(ctx context.Context, db DB, caller Caller, request FactsRequest, clk clock.Clock) (Facts, error) {
	if err := request.Check(); err != nil {
		return Facts{}, err
	}
	if !caller.Grant.ReadsRepository(request.Repository) {
		return Facts{}, ErrRepositoryRefused
	}
	if strings.EqualFold(caller.NamedRepository, request.Repository) && caller.NamedRepository != request.Repository {
		return Facts{}, ErrNotServed
	}
	deadline := clk.Now().Add(time.Duration(request.WaitSeconds) * time.Second)
	for {
		facts, err := readFactsOnce(ctx, db, request)
		if err != nil || facts.State == StateTerminal {
			return facts, err
		}
		left := deadline.Sub(clk.Now())
		if left <= 0 {
			return facts, nil
		}
		if clk.Sleep(ctx, min(factsPoll, left)) != nil {
			return facts, nil
		}
	}
}

type storedRun struct {
	RunFact
	began    *time.Time
	conflict bool
}

type storedJob struct {
	JobFact
	repo     string
	conflict bool
}

func readFactsOnce(ctx context.Context, db DB, request FactsRequest) (facts Facts, err error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return Facts{}, fmt.Errorf("hostedci: begin the facts read: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set transaction isolation level repeatable read, read only`); err != nil {
		return Facts{}, fmt.Errorf("hostedci: begin the facts read: %w", err)
	}
	var coveredSince, appliedThrough *time.Time
	var named bool
	err = tx.QueryRow(ctx, `select
			(select case when p.coverage_commit_at = p.last_commit_at then p.coverage_since end
				from ci_event_positions p where p.durable = $1 and p.worker = 0),
			(select p.last_applied_published_at from ci_event_positions p where p.durable = $1 and p.worker = 0),
			exists (select from ci_workflow_runs r where lower(r.repo) = $2 and r.repo = $2 and not r.stub)`,
		bus.DispatchCICopiesPosition, request.Repository).Scan(&coveredSince, &appliedThrough, &named)
	if err != nil {
		return Facts{}, fmt.Errorf("hostedci: read the coverage: %w", err)
	}
	if !named {
		return Facts{}, ErrNotServed
	}
	facts.Coverage = Coverage{Since: coveredSince, Through: appliedThrough}
	run, found, err := readStoredRun(ctx, tx, request)
	if err != nil {
		return Facts{}, err
	}
	if !found {
		return unknown(facts, ReasonNotSeen), nil
	}
	facts.Run = &run.RunFact
	outside, err := outsideCoverage(ctx, tx, request.Repository, coveredSince, run.began)
	if err != nil {
		return Facts{}, err
	}
	facts.Coverage.Complete = !outside
	switch {
	case run.WorkflowPath != request.Workflow || "refs/heads/"+run.HeadBranch != request.Ref:
		return unknown(facts, ReasonMismatch), nil
	case run.conflict:
		return unknown(facts, ReasonConflict), nil
	case run.NewestAttempt > run.Attempt:
		return unknown(facts, ReasonAttemptChanged), nil
	case outside:
		return unknown(facts, ReasonOutsideCoverage), nil
	}
	if request.JobID == nil {
		if run.Status == "completed" {
			facts.State = StateTerminal
		} else {
			facts.State = StatePending
		}
		return facts, nil
	}
	job, found, err := readStoredJob(ctx, tx, *request.JobID)
	if err != nil {
		return Facts{}, err
	}
	switch {
	case found && (job.repo != request.Repository || job.RunID != request.RunID || job.RunAttempt != request.RunAttempt):
		return unknown(facts, ReasonJobNotInRun), nil
	case !found && run.Status == "completed":
		return unknown(facts, ReasonNotSeen), nil
	case !found:
		facts.State = StatePending
		return facts, nil
	}
	facts.Job = &job.JobFact
	switch {
	case job.conflict:
		return unknown(facts, ReasonConflict), nil
	case job.Status == "completed":
		facts.State = StateTerminal
	default:
		facts.State = StatePending
	}
	return facts, nil
}

func unknown(facts Facts, reason string) Facts {
	facts.State, facts.Reason = StateUnknown, reason
	return facts
}

// readStoredRun reads the stored attempt of request's key. A stub (a read whose answer is not
// stored), a row of another repository and a row GitHub answered gone count as not stored. The
// attempt's start is its own start where the copy lane knows it (attempt_started_at), else
// run_started_at, which is the start of this attempt or of an earlier one.
func readStoredRun(ctx context.Context, tx pgx.Tx, request FactsRequest) (storedRun, bool, error) {
	var run storedRun
	err := tx.QueryRow(ctx, `select r.run_id, r.run_attempt, coalesce(r.path, ''), r.head_branch, r.head_sha,
			coalesce(r.event, ''), coalesce(r.status, ''), r.conclusion, r.delivery, r.updated_at, r.first_stored_at,
			coalesce(r.attempt_started_at, r.run_started_at), r.conflict,
			(select max(n.run_attempt) from ci_workflow_runs n where n.run_id = r.run_id and not n.stub)
		from ci_workflow_runs r
		where r.run_id = $2 and r.run_attempt = $3 and lower(r.repo) = $1 and not r.stub and not r.gone`,
		request.Repository, request.RunID, request.RunAttempt).
		Scan(&run.ID, &run.Attempt, &run.WorkflowPath, &run.HeadBranch, &run.HeadSHA, &run.Event, &run.Status, &run.Conclusion,
			&run.DeliveryID, &run.EventAt, &run.ReceivedAt, &run.began, &run.conflict, &run.NewestAttempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return storedRun{}, false, nil
	}
	if err != nil {
		return storedRun{}, false, fmt.Errorf("hostedci: read the run: %w", err)
	}
	return run, true, nil
}

// readStoredJob reads the stored job of id, whatever run it belongs to: ci_workflow_jobs keeps one
// row a job.
func readStoredJob(ctx context.Context, tx pgx.Tx, id int64) (storedJob, bool, error) {
	var job storedJob
	var startedAt, completedAt *time.Time
	err := tx.QueryRow(ctx, `select job_id, lower(repo), run_id, run_attempt, head_sha, status, conclusion, delivery,
			started_at, completed_at, first_stored_at, conflict
		from ci_workflow_jobs where job_id = $1`, id).
		Scan(&job.ID, &job.repo, &job.RunID, &job.RunAttempt, &job.HeadSHA, &job.Status, &job.Conclusion, &job.DeliveryID,
			&startedAt, &completedAt, &job.ReceivedAt, &job.conflict)
	if errors.Is(err, pgx.ErrNoRows) {
		return storedJob{}, false, nil
	}
	if err != nil {
		return storedJob{}, false, fmt.Errorf("hostedci: read the job: %w", err)
	}
	job.EventAt = startedAt
	if completedAt != nil {
		job.EventAt = completedAt
	}
	return job, true, nil
}

// outsideCoverage says whether the copy may lack a delivery of an attempt that began at began: the
// start is not known, the coverage is not started or started after it, or since it the stream lost
// a stretch (ci_event_gaps, closed or not: a closed gap is not a recovered one) or the lane parked
// a copy of a run or job. A parked copy counts for every repository, except a body the listener
// left out (reason body_omitted), which counts for the repository its marker names.
func outsideCoverage(ctx context.Context, tx pgx.Tx, repository string, coveredSince, began *time.Time) (bool, error) {
	if began == nil || coveredSince == nil || coveredSince.After(*began) {
		return true, nil
	}
	var holed bool
	if err := tx.QueryRow(ctx, `select exists (select from ci_event_gaps g where g.gap_to >= $1)
		or exists (select from ci_event_parked p
			where p.kind in ('workflow_run', 'workflow_job') and p.published_at >= $1 and starts_with(p.subject, $2)
				and case when p.reason = 'body_omitted'
					then lower((p.payload::jsonb ->> 'payload')::jsonb ->> 'repository') = $3
					else true end)`,
		*began, cievidence.CopiesSubjectPrefix, repository).Scan(&holed); err != nil {
		return false, fmt.Errorf("hostedci: read the holes: %w", err)
	}
	return holed, nil
}
