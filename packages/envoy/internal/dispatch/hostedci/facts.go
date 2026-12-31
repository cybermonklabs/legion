package hostedci

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/topology"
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

// ReadFacts answers the facts of request's run attempt, or of its job, from what the worker stored,
// for a caller whose grant reads the repository (else ErrRepositoryRefused), of a repository the
// worker serves and has copied a delivery of under exactly the asked name, which the caller's token
// does not name in another case (else ErrNotServed). It reads again every
// 200 ms until the answer is terminal or request.WaitSeconds have passed, and answers what it then
// holds. Only a completed delivery for the exact key, with no conflict, no mismatch and no newer
// attempt, is terminal; an answer that the copy's coverage cannot vouch for is unknown.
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
	startedAt *time.Time
	conflict  bool
}

type storedJob struct {
	JobFact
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
	var served bool
	err = tx.QueryRow(ctx, `select greatest(c.covered_since, (select max(h.at) from hosted_ci_holes h where h.repo = $2 and h.reason = 'enrolled')),
		c.applied_through, $2 = any(c.served) and $2 = any(c.named) from hosted_ci_coverage c where c.durable = $1`, topology.HostedCIDurable, request.Repository).
		Scan(&coveredSince, &appliedThrough, &served)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Facts{}, fmt.Errorf("hostedci: read the coverage: %w", err)
	}
	if !served {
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
	outside, err := outsideCoverage(ctx, tx, request.Repository, coveredSince, run)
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
	}
	if request.JobID == nil {
		switch {
		case run.Status == "completed":
			facts.State = StateTerminal
		case outside:
			return unknown(facts, ReasonOutsideCoverage), nil
		default:
			facts.State = StatePending
		}
		return facts, nil
	}
	job, found, err := readStoredJob(ctx, tx, request)
	if err != nil {
		return Facts{}, err
	}
	if !found {
		var elsewhere bool
		if err := tx.QueryRow(ctx, `select exists (select from hosted_ci_jobs where repo = $1 and job_id = $2)`,
			request.Repository, *request.JobID).Scan(&elsewhere); err != nil {
			return Facts{}, fmt.Errorf("hostedci: read the job's run: %w", err)
		}
		switch {
		case elsewhere:
			return unknown(facts, ReasonJobNotInRun), nil
		case outside:
			return unknown(facts, ReasonOutsideCoverage), nil
		case run.Status == "completed":
			return unknown(facts, ReasonNotSeen), nil
		}
		facts.State = StatePending
		return facts, nil
	}
	facts.Job = &job.JobFact
	switch {
	case job.conflict:
		return unknown(facts, ReasonConflict), nil
	case job.Status == "completed":
		facts.State = StateTerminal
	case outside:
		return unknown(facts, ReasonOutsideCoverage), nil
	default:
		facts.State = StatePending
	}
	return facts, nil
}

func unknown(facts Facts, reason string) Facts {
	facts.State, facts.Reason = StateUnknown, reason
	return facts
}

func readStoredRun(ctx context.Context, tx pgx.Tx, request FactsRequest) (storedRun, bool, error) {
	var run storedRun
	err := tx.QueryRow(ctx, `select r.run_id, r.run_attempt, r.workflow_path, r.head_branch, r.head_sha, r.event, r.status, r.conclusion,
		r.delivery_id, r.github_updated_at, r.first_received_at, r.run_started_at, r.conflict,
		(select max(n.run_attempt) from hosted_ci_runs n where n.repo = r.repo and n.run_id = r.run_id)
		from hosted_ci_runs r where r.repo = $1 and r.run_id = $2 and r.run_attempt = $3`,
		request.Repository, request.RunID, request.RunAttempt).
		Scan(&run.ID, &run.Attempt, &run.WorkflowPath, &run.HeadBranch, &run.HeadSHA, &run.Event, &run.Status, &run.Conclusion,
			&run.DeliveryID, &run.EventAt, &run.ReceivedAt, &run.startedAt, &run.conflict, &run.NewestAttempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return storedRun{}, false, nil
	}
	if err != nil {
		return storedRun{}, false, fmt.Errorf("hostedci: read the run: %w", err)
	}
	return run, true, nil
}

func readStoredJob(ctx context.Context, tx pgx.Tx, request FactsRequest) (storedJob, bool, error) {
	var job storedJob
	var startedAt, completedAt *time.Time
	err := tx.QueryRow(ctx, `select job_id, run_id, run_attempt, name, head_sha, status, conclusion, delivery_id, started_at, completed_at,
		first_received_at, conflict from hosted_ci_jobs where repo = $1 and run_id = $2 and run_attempt = $3 and job_id = $4`,
		request.Repository, request.RunID, request.RunAttempt, *request.JobID).
		Scan(&job.ID, &job.RunID, &job.RunAttempt, &job.Name, &job.HeadSHA, &job.Status, &job.Conclusion, &job.DeliveryID,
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

func outsideCoverage(ctx context.Context, tx pgx.Tx, repository string, coveredSince *time.Time, run storedRun) (bool, error) {
	began := run.ReceivedAt
	if run.startedAt != nil {
		began = *run.startedAt
	}
	if coveredSince == nil || coveredSince.After(began) {
		return true, nil
	}
	var holed bool
	if err := tx.QueryRow(ctx, `select exists (select from hosted_ci_holes where repo = any(array[$1, '*']) and at >= $2)`,
		repository, began).Scan(&holed); err != nil {
		return false, fmt.Errorf("hostedci: read the holes: %w", err)
	}
	return holed, nil
}
