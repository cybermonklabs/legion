package cievents

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
)

const jobLogOwedEffect = "ci_job_log_owed"

// JobLogOwedChannel is the channel a commit notifies when it owes a job's log a read or an unread
// line (ci_job_logs_owed): the job-log reader (joblogrefusals.Reader) wakes on it.
const JobLogOwedChannel = "dispatch_ci_job_log_owed"

// RefusalReceiptStep is the start of the name of a job's refusal receipt: an `if: always()` step,
// last in a job that runs .github/scripts/gh-read.sh, whose name GitHub expands just before the step
// runs (it runs on a cancellation too) from the output of the step that counted the refusals that
// job's scripts marked: "github-rate-refusals <n> whole", "github-rate-refusals <n> lost" where a
// mark could not be kept, or "github-rate-refusals unknown" where the count was not taken. The
// delivery of the job's completion carries the expanded name, so the receipt is read with no GitHub
// call. A name GitHub did not expand, as a delivery of a job that never reached the step carries it,
// is no receipt.
const RefusalReceiptStep = "github-rate-refusals"

var receiptName = regexp.MustCompile(`^github-rate-refusals (?:(\d+) (whole|lost)|unknown)$`)

func init() { Register(JobLogOwedHandler()) }

// JobLogOwedHandler is the handler of workflow_job messages, version 1, effect ci_job_log_owed. It
// writes one ci_job_logs_owed row a job, once whatever number of deliveries or repair answers name
// its completion, with a notice on JobLogOwedChannel:
//   - a download (download true) for a job that completed failed or timed out, whatever its
//     receipt says, and for any job whose receipt (RefusalReceiptStep) counts a refusal, says lost
//     or says unknown;
//   - an unread line with no download (download false) for a job cancelled after a step ran that
//     carries no receipt; GitHub delivers a job past its timeout cancelled.
//
// It owes nothing for a job that passed, or was cancelled, with a receipt of no refusal or with no
// receipt and no step run, and for a job cancelled before any step ran, which has no log. Each row
// carries the receipt and the job's start and end, the hours a census reads as unknown while the
// row has no result. It changes no fact of the record.
func JobLogOwedHandler() Handler {
	return Handler{Kind: contracts.GithubWorkflowJob, Effect: jobLogOwedEffect, Version: 1, Apply: applyJobLogOwed}
}

func applyJobLogOwed(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
	in, ok, err := jobMessageOf(msg)
	if err != nil {
		return Applied{}, fmt.Errorf("%w: %s %d: %w", ErrPoison, msg.Subject, msg.StreamSeq, err)
	}
	if !ok || in.state.status != "completed" {
		return Applied{}, nil
	}
	owed, download, receipt := owesLog(in.state.conclusion, in.steps)
	if !owed {
		return Applied{}, nil
	}
	var stored *string
	if receipt != "" {
		stored = &receipt
	}
	if _, err := tx.Exec(ctx, `with owed as (
			insert into ci_job_logs_owed (job_id, repo, run_id, run_attempt, download, receipt, job_started_at, job_completed_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8)
			on conflict (job_id) do nothing returning job_id)
		select pg_notify($9, '') from owed`,
		in.id, in.repo, in.state.runID, in.state.attempt, download, stored, in.state.startedAt, in.state.completedAt,
		JobLogOwedChannel); err != nil {
		return Applied{}, fmt.Errorf("cievents: owe workflow job %d's log a read: %w", in.id, err)
	}
	return Applied{}, nil
}

type stepRun struct {
	Name       string `json:"name"`
	Conclusion string `json:"conclusion"`
}

// owesLog answers whether a job that completed with conclusion and steps is owed a row, whether that
// row downloads the log, and the receipt it carries ("<n> whole", "<n> lost", "unknown", or "" for
// none): the last receipt step that ran.
func owesLog(conclusion string, steps json.RawMessage) (owed, download bool, receipt string) {
	var run []stepRun
	if json.Unmarshal(steps, &run) != nil {
		run = nil
	}
	ran := func(step stepRun) bool { return step.Conclusion != "" && step.Conclusion != "skipped" }
	refused := false
	for _, step := range slices.Backward(run) {
		m := receiptName.FindStringSubmatch(step.Name)
		if m == nil || !ran(step) {
			continue
		}
		receipt = strings.TrimPrefix(step.Name, RefusalReceiptStep+" ")
		count, _ := strconv.Atoi(m[1])
		refused = m[1] == "" || m[2] == "lost" || count > 0
		break
	}
	switch {
	case conclusion == "failure" || conclusion == "timed_out" || refused:
		return true, true, receipt
	case conclusion == "cancelled" && receipt == "" && slices.ContainsFunc(run, ran):
		return true, false, ""
	}
	return false, false, ""
}
