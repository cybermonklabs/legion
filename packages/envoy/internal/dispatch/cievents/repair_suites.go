package cievents

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	suiteRepairEffect      = "ci_read_check_suite"
	suiteReadPublished     = "ci_check_suite_read_published"
	suiteReadTimeout       = 30 * time.Second
	workflowCompletionNeed = "2"
	missingCheckSuiteNeed  = "9"
)

var errUnprovedSuiteCompletion = errors.New("GitHub's suite answer does not establish this attempt's completion")

// SuiteRepairHandlers adds the effects that owe a suite read to the live copy intake.
func (s *RepairStep) SuiteRepairHandlers() []Handler {
	if s == nil {
		return nil
	}
	return []Handler{
		{Kind: contracts.GithubCheckRun, Effect: suiteRepairEffect, Version: 1, Apply: s.oweSuiteRead},
		{Kind: contracts.GithubWorkflowRun, Effect: suiteRepairEffect, Version: 1, Apply: s.oweSuiteRead},
	}
}

type suiteRepairTrigger struct {
	object          lanerepair.Object
	runID           int64
	appID           int64
	workflowAttempt int32
	updated         *time.Time
	epoch           int64
	seq             uint64
}

func suiteRepairOf(msg Message) (suiteRepairTrigger, bool) {
	if msg.Repair != nil || msg.Replayed || msg.Envelope.Source != "github" || !strings.HasSuffix(msg.Subject, ".completed") {
		return suiteRepairTrigger{}, false
	}
	trigger := suiteRepairTrigger{object: lanerepair.Object{Kind: contracts.GithubCheckSuite}, epoch: msg.StreamEpoch, seq: msg.StreamSeq}
	switch msg.Kind {
	case contracts.GithubCheckRun:
		in, err := incomingOf(msg)
		if err != nil || in.marker {
			return suiteRepairTrigger{}, false
		}
		state := merge(runState{}, in.fields)
		if state.Status != statusCompleted || (state.AppID != 0 && !isActionsApp(state.AppID)) {
			return suiteRepairTrigger{}, false
		}
		trigger.runID, trigger.updated = in.id, state.CompletedAt
		trigger.appID = state.AppID
		trigger.object.ID, trigger.object.Repo, trigger.object.HeadSHA = state.CheckSuiteID, strings.ToLower(in.repo), in.sha
	case contracts.GithubWorkflowRun:
		in, err := incomingAttemptOf(msg)
		if err != nil || in.marker {
			return suiteRepairTrigger{}, false
		}
		state := in.merge(attemptState{})
		if state.Status != statusCompleted || in.attempt <= 0 || state.UpdatedAt.IsZero() {
			return suiteRepairTrigger{}, false
		}
		trigger.runID, trigger.workflowAttempt, trigger.updated = in.run, in.attempt, &state.UpdatedAt
		trigger.object.ID, trigger.object.Repo, trigger.object.HeadSHA = state.CheckSuiteID, strings.ToLower(in.repo), in.sha
	}
	return trigger, trigger.object.ID > 0 && trigger.object.HeadSHA != ""
}

func isActionsApp(id int64) bool { return strconv.FormatInt(id, 10) == contracts.GithubActionsAppID }

func (t suiteRepairTrigger) need() string {
	if t.workflowAttempt > 0 {
		return workflowCompletionNeed
	}
	return missingCheckSuiteNeed
}

func (t suiteRepairTrigger) suiteKey() string {
	return fmt.Sprintf("check-suite:%s:%s:%d", t.object.Repo, t.object.HeadSHA, t.object.ID)
}

func (t suiteRepairTrigger) readKey(need string) string {
	return fmt.Sprintf("%s:%s:%d", t.suiteKey(), need, t.object.Attempt)
}

func (s *RepairStep) oweSuiteRead(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
	trigger, ok := suiteRepairOf(msg)
	if !ok || msg.AfterCommit == nil {
		return Applied{}, nil
	}
	target, err := trigger.pending(ctx, tx, false)
	if err != nil || target.attempt == 0 {
		return Applied{}, err
	}
	if !msg.CanHold() {
		return Applied{}, RetryLater
	}
	trigger.object.Attempt = target.attempt
	trigger.appID = target.appID
	msg.AfterCommit(func(held HeldMessage) { s.finishSuiteRead(ctx, trigger, held) })
	return Applied{}, Held
}

type suiteRepairTarget struct {
	attempt           int
	appID             int64
	need              string
	started           *time.Time
	completionBound   *time.Time
	completedWorkflow bool
}

const pendingSuiteRepair = `with newest as (
	select run_id, run_attempt, run_started_at,
		case when status = 'completed' and not gone then updated_at end as completed_at
	from ci_workflow_runs
	where check_suite_id = $1 and lower(repo) = $2 and head_sha = $3 and not stub
	order by run_attempt desc, (run_id = $4 and $5::integer > 0) desc, run_id limit 1
), candidate as (
	select greatest(coalesce((select run_attempt from newest), 0), 1) as attempt
)
select c.attempt, n.run_started_at,
	case when $5::integer > 0 or n.completed_at is not null then $7::text::bigint
		else coalesce(nullif(r.app_id, 0), nullif(s.app_id, 0), $8::bigint) end,
	n.completed_at is not null,
	case when $9::boolean then greatest(
		n.completed_at,
		(select max(greatest(case when placed.status = 'completed' then placed.completed_at end,
				case when job.status = 'completed' then job.completed_at end))
			from ci_check_runs placed
			left join ci_workflow_jobs job on job.job_id = placed.check_run_id
				and lower(job.repo) = $2 and job.head_sha = $3
			where placed.check_suite_id = $1 and lower(placed.repo) = $2 and placed.head_sha = $3
				and not placed.stub and not placed.gone
				and coalesce(job.run_attempt, placed.listed_attempt, 1) = c.attempt
				and (job.run_id is null or n.run_id is null or job.run_id = n.run_id)),
		(select max(job.completed_at) from ci_workflow_jobs job
			where job.run_id = n.run_id and job.run_attempt = c.attempt
				and lower(job.repo) = $2 and job.head_sha = $3 and job.status = 'completed'))
	end
from candidate c left join newest n on true left join ci_check_suites s on s.check_suite_id = $1
left join ci_check_runs r on $5::integer = 0 and r.check_run_id = $4
left join ci_workflow_jobs j on j.job_id = r.check_run_id and lower(j.repo) = $2 and j.head_sha = $3
where (select serving from ci_lane_serving)
	and (s.check_suite_id is null or (lower(s.repo) = $2 and s.head_sha = $3 and coalesce(s.app_id, 0) in (0, $7::text::bigint)))
	and (s.check_suite_id is null or s.stub or s.body_omitted or
		(($5::integer > 0 or n.completed_at is not null) and (s.gone or s.status <> 'completed'
			or not ci_suite_current(s.check_suite_id, s.updated_at, s.completed_attempt))))
	and case when $5::integer = 0 then
		lower(r.repo) = $2 and r.head_sha = $3 and r.check_suite_id = $1
		and coalesce(r.app_id, 0) in (0, $7::text::bigint)
		and r.status = 'completed' and not r.stub and not r.gone and not r.body_omitted
		and r.completed_at is not distinct from $6::timestamptz
		and coalesce(j.run_attempt, r.listed_attempt, 1) = c.attempt
	else
		$5 = c.attempt and exists (
			select 1 from ci_workflow_runs w where w.run_id = $4 and w.run_attempt = $5
				and w.check_suite_id = $1 and lower(w.repo) = $2 and w.head_sha = $3
				and w.status = 'completed' and w.updated_at = $6 and not w.stub and not w.gone)
		and exists (select 1 from ci_check_runs r where r.check_suite_id = $1
			and lower(r.repo) = $2 and r.head_sha = $3 and coalesce(r.app_id, 0) in (0, $7::text::bigint) and not r.stub)
	end`

func (t suiteRepairTrigger) pending(ctx context.Context, q store.Queryer, afterRead bool) (suiteRepairTarget, error) {
	var target suiteRepairTarget
	err := q.QueryRow(ctx, pendingSuiteRepair,
		t.object.ID, t.object.Repo, t.object.HeadSHA, t.runID, t.workflowAttempt, t.updated, contracts.GithubActionsAppID, t.appID, afterRead).
		Scan(&target.attempt, &target.started, &target.appID, &target.completedWorkflow, &target.completionBound)
	if errors.Is(err, pgx.ErrNoRows) {
		return suiteRepairTarget{}, nil
	}
	if err != nil {
		return suiteRepairTarget{}, err
	}
	t.object.Attempt = target.attempt
	target.need = t.need()
	if target.completedWorkflow {
		target.need = workflowCompletionNeed
	}
	var published bool
	if err := q.QueryRow(ctx, `select exists (select 1 from applied_deliveries where delivery_id = $1 and effect = $2)`,
		t.readKey(target.need), suiteReadPublished).Scan(&published); err != nil || published {
		return suiteRepairTarget{}, err
	}
	return target, nil
}

type suiteRepairFlight struct {
	key  string
	done chan struct{}
	err  error
}

func (s *RepairStep) finishSuiteRead(ctx context.Context, trigger suiteRepairTrigger, held HeldMessage) {
	ctx, cancel := context.WithTimeout(ctx, suiteReadTimeout)
	defer cancel()
	settle := held.Ack
	if err := s.shareSuiteRead(ctx, trigger); err != nil {
		s.log().Warn("dispatch ci suite repair: read remains due", "repo", trigger.object.Repo,
			"sha", trigger.object.HeadSHA, "suite", trigger.object.ID, "attempt", trigger.object.Attempt, "error", err)
		settle = held.HandBack
	}
	if err := settle(); err != nil {
		s.log().Warn("dispatch ci suite repair: settle the copy", "stream_seq", held.StreamSeq, "error", err)
	}
}

func (s *RepairStep) shareSuiteRead(ctx context.Context, trigger suiteRepairTrigger) error {
	key := trigger.suiteKey()
	flight := &suiteRepairFlight{key: trigger.readKey(trigger.need()), done: make(chan struct{})}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		value, exists := s.suiteReads.LoadOrStore(key, flight)
		if !exists {
			flight.err = s.readOwedSuite(ctx, trigger)
			s.suiteReads.Delete(key)
			close(flight.done)
			return flight.err
		}
		other := value.(*suiteRepairFlight)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-other.done:
			if other.key == flight.key && other.err != nil {
				return other.err
			}
		}
	}
}

func (s *RepairStep) readOwedSuite(ctx context.Context, trigger suiteRepairTrigger) error {
	target, err := trigger.pending(ctx, s.Pool, false)
	if err != nil || target.attempt != trigger.object.Attempt {
		return err
	}
	trigger.appID = target.appID
	need := target.need
	read, _, err := s.Publisher.ReadInEpoch(githubreads.WithBudget(ctx, s.readsPerPass()), trigger.object, RepairCaller, trigger.epoch, nil)
	if err != nil {
		return err
	}
	if read.Boundary < trigger.seq || len(read.Answers) != 1 {
		return errors.New("the read does not cover the triggering CI copy")
	}
	answer := read.Answers[0]
	switch {
	case answer.Status >= http.StatusInternalServerError, answer.Status == http.StatusTooManyRequests,
		answer.Status == http.StatusForbidden, answer.Status == http.StatusRequestTimeout:
		return fmt.Errorf("GitHub returned HTTP %d during %s", answer.Status, answer.Phase)
	}
	hasBody := answer.Status == http.StatusOK && !answer.TooLarge
	target, err = trigger.pending(ctx, s.Pool, hasBody)
	if err != nil || target.attempt != trigger.object.Attempt {
		return err
	}
	var state suiteState
	if hasBody {
		state, err = validateSuiteAnswer(trigger.object, target, answer)
		if errors.Is(err, errUnprovedSuiteCompletion) {
			s.log().Debug("dispatch ci suite repair: discard an unproved completion", "repo", trigger.object.Repo,
				"sha", trigger.object.HeadSHA, "suite", trigger.object.ID, "attempt", trigger.object.Attempt, "error", err)
			return nil
		}
		if err != nil {
			return err
		}
	}
	bodyStored, err := s.Publisher.PublishObjectRead(ctx, read, lanerepair.Fields{Reason: contracts.RepairOverdue, Need: need})
	if err != nil {
		return err
	}
	keys := []string{trigger.readKey(need)}
	if bodyStored && (need == workflowCompletionNeed || state.Status == statusCompleted || !isActionsApp(state.AppID)) {
		keys = []string{trigger.readKey(missingCheckSuiteNeed), trigger.readKey(workflowCompletionNeed)}
	}
	_, err = s.Pool.Exec(ctx, `insert into applied_deliveries (delivery_id, effect)
		select unnest($1::text[]), $2 on conflict do nothing`, keys, suiteReadPublished)
	return err
}

func validateSuiteAnswer(want lanerepair.Object, target suiteRepairTarget, answer lanerepair.Answer) (suiteState, error) {
	if answer.Kind != contracts.GithubCheckSuite {
		return suiteState{}, fmt.Errorf("GitHub's answer is %s, want a check suite", answer.Kind)
	}
	in, err := (incomingSuite{}).withReadBody(answer.Body, want.ID)
	if err != nil {
		return suiteState{}, err
	}
	state := mergeSuite(suiteState{}, in.fields)
	if in.sha != want.HeadSHA || state.AppID <= 0 || (target.appID > 0 && state.AppID != target.appID) || state.Status == "" {
		return suiteState{}, fmt.Errorf("GitHub returned suite %d at %q under App %d with status %q, want suite %d at %q under App %d (0 means unknown)",
			in.id, in.sha, state.AppID, state.Status, want.ID, want.HeadSHA, target.appID)
	}
	if isActionsApp(state.AppID) && state.Status == statusCompleted {
		if (target.started != nil && state.UpdatedAt.Before(*target.started)) ||
			(target.completionBound != nil && state.UpdatedAt.Before(*target.completionBound)) {
			return suiteState{}, fmt.Errorf("%w: suite predates stored evidence", errUnprovedSuiteCompletion)
		}
		if target.attempt > 1 && !target.completedWorkflow {
			return suiteState{}, fmt.Errorf("%w: the rerun has no stored workflow completion", errUnprovedSuiteCompletion)
		}
	}
	return state, nil
}
