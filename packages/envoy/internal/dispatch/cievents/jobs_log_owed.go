package cievents

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
)

const jobLogOwedEffect = "ci_job_log_owed"

// JobLogOwedChannel is the channel a commit notifies when it owes a job's log a read
// (ci_job_logs_owed): the job-log reader (joblogrefusals.Reader) wakes on it.
const JobLogOwedChannel = "dispatch_ci_job_log_owed"

// RefusalMarkStep is the name of the step a workflow runs after one of its scripts met a GitHub
// rate refusal and carried on, and in each job its own check finds taking a GitHub App token the
// infrastructure mints, whose refusals count in each job that spends it. A job that ran it is owed
// a read of its log as a failed job is, though it passed; the step prints only the marks, so such a
// job with no refusal counts none. A passing job whose mint that check cannot see, as in a script
// the job runs, runs no such step, and its log is not read.
const RefusalMarkStep = "github-rate-refusal"

func init() { Register(JobLogOwedHandler()) }

// JobLogOwedHandler is the handler of workflow_job messages, version 1, effect ci_job_log_owed. A job
// that completed with the conclusion failure or timed_out, or cancelled after one of its steps ran,
// or that ran the step RefusalMarkStep, is owed one read of its log: one ci_job_logs_owed row a job,
// written once whatever number of deliveries or repair answers name its completion, with a notice
// on JobLogOwedChannel. A job cancelled before any step ran has no log to read. It changes no fact
// of the record.
func JobLogOwedHandler() Handler {
	return Handler{Kind: contracts.GithubWorkflowJob, Effect: jobLogOwedEffect, Version: 1, Apply: applyJobLogOwed}
}

func applyJobLogOwed(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
	in, ok, err := jobMessageOf(msg)
	if err != nil {
		return Applied{}, fmt.Errorf("%w: %s %d: %w", ErrPoison, msg.Subject, msg.StreamSeq, err)
	}
	if !ok || in.state.status != "completed" || !owesLogRead(in.state.conclusion, in.steps) {
		return Applied{}, nil
	}
	if _, err := tx.Exec(ctx, `with owed as (
			insert into ci_job_logs_owed (job_id, repo, run_id, run_attempt) values ($1, $2, $3, $4)
			on conflict (job_id) do nothing returning job_id)
		select pg_notify($5, '') from owed`,
		in.id, in.repo, in.state.runID, in.state.attempt, JobLogOwedChannel); err != nil {
		return Applied{}, fmt.Errorf("cievents: owe workflow job %d's log a read: %w", in.id, err)
	}
	return Applied{}, nil
}

type stepRun struct {
	Name       string `json:"name"`
	Conclusion string `json:"conclusion"`
}

func owesLogRead(conclusion string, steps json.RawMessage) bool {
	switch conclusion {
	case "failure", "timed_out":
		return true
	case "cancelled":
		return ranStep(steps, func(stepRun) bool { return true })
	}
	return bytes.Contains(steps, []byte(RefusalMarkStep)) &&
		ranStep(steps, func(step stepRun) bool { return step.Name == RefusalMarkStep })
}

func ranStep(steps json.RawMessage, which func(stepRun) bool) bool {
	var ran []stepRun
	if json.Unmarshal(steps, &ran) != nil {
		return false
	}
	return slices.ContainsFunc(ran, func(step stepRun) bool {
		return which(step) && step.Conclusion != "" && step.Conclusion != "skipped"
	})
}
