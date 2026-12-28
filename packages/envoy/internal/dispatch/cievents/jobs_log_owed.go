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
// call. A receipt step whose name GitHub did not expand, as a delivery of a job that never reached
// the step carries it, or that did not run, gave no receipt where one was expected
// (ReceiptMissing).
const RefusalReceiptStep = "github-rate-refusals"

// ReceiptMissing is the receipt a row carries for a job with a receipt step that gave no receipt
// (joblogrefusals.ReceiptMissing): the job's refusals are unknown, never clean.
const ReceiptMissing = "missing"

var receiptName = regexp.MustCompile(`^github-rate-refusals (?:(\d+) (whole|lost)|unknown)$`)

func init() { Register(JobLogOwedHandler()) }

// JobLogOwedHandler is the handler of workflow_job messages, version 1, effect ci_job_log_owed. It
// writes one ci_job_logs_owed row a job, with a notice on JobLogOwedChannel:
//   - a download (download true) for a job that completed failed or timed out, whatever its
//     receipt says, and for any job whose receipt (RefusalReceiptStep) counts a refusal, says lost
//     or says unknown;
//   - an unread line with no download (download false) for a job cancelled after a step ran that
//     carries no receipt, GitHub delivering a job past its timeout cancelled, and for a job that
//     did not fail whose receipt step gave none (ReceiptMissing).
//
// It owes nothing for a job that passed, or was cancelled, with a receipt of no refusal or with no
// receipt step and no step run, and for a job cancelled before any step ran, which has no log. A
// second delivery of a completion owes nothing more, except that a delivery with a usable receipt
// (one that ran and was expanded) turns a row owed no download into a download with that receipt,
// its claim and result cleared, with a notice: the receipt then decides the job's hours. Each row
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
	usable := receipt != "" && receipt != ReceiptMissing
	if !owed && !usable {
		return Applied{}, nil
	}
	var stored *string
	if receipt != "" {
		stored = &receipt
	}
	if !owed {
		// A later delivery's usable receipt turns the job's row owed no download, if any, into a
		// download.
		if _, err := tx.Exec(ctx, `with upgraded as (
				update ci_job_logs_owed set download = true, receipt = $2, claimed_at = null, result = null, done_at = null
				where job_id = $1 and not download returning job_id)
			select pg_notify($3, '') from upgraded`, in.id, receipt, JobLogOwedChannel); err != nil {
			return Applied{}, fmt.Errorf("cievents: owe workflow job %d's log a read by its receipt: %w", in.id, err)
		}
		return Applied{}, nil
	}
	if _, err := tx.Exec(ctx, `with owed as (
			insert into ci_job_logs_owed (job_id, repo, run_id, run_attempt, download, receipt, job_started_at, job_completed_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8)
			on conflict (job_id) do update set download = true, receipt = excluded.receipt, claimed_at = null, result = null, done_at = null
				where not ci_job_logs_owed.download and $10::boolean
			returning job_id)
		select pg_notify($9, '') from owed`,
		in.id, in.repo, in.state.runID, in.state.attempt, download, stored, in.state.startedAt, in.state.completedAt,
		JobLogOwedChannel, usable); err != nil {
		return Applied{}, fmt.Errorf("cievents: owe workflow job %d's log a read: %w", in.id, err)
	}
	return Applied{}, nil
}

type stepRun struct {
	Name       string `json:"name"`
	Conclusion string `json:"conclusion"`
}

// owesLog answers whether a job that completed with conclusion and steps is owed a row, whether that
// row downloads the log, and the receipt it carries ("<n> whole", "<n> lost", "unknown",
// ReceiptMissing, or "" for a job with no receipt step): the last receipt step that ran, or
// ReceiptMissing where the job ran a step and its receipt step gave no receipt.
func owesLog(conclusion string, steps json.RawMessage) (owed, download bool, receipt string) {
	var run []stepRun
	if json.Unmarshal(steps, &run) != nil {
		run = nil
	}
	ran := func(step stepRun) bool { return step.Conclusion != "" && step.Conclusion != "skipped" }
	refused, expected := false, false
	for _, step := range slices.Backward(run) {
		if !strings.HasPrefix(step.Name, RefusalReceiptStep+" ") {
			continue
		}
		expected = true
		m := receiptName.FindStringSubmatch(step.Name)
		if m == nil || !ran(step) {
			continue
		}
		receipt = strings.TrimPrefix(step.Name, RefusalReceiptStep+" ")
		count, _ := strconv.Atoi(m[1])
		refused = m[1] == "" || m[2] == "lost" || count > 0
		break
	}
	started := slices.ContainsFunc(run, ran)
	if receipt == "" && expected && started {
		receipt = ReceiptMissing
	}
	switch {
	case conclusion == "failure" || conclusion == "timed_out" || refused:
		return true, true, receipt
	case receipt == ReceiptMissing:
		return true, false, receipt
	case conclusion == "cancelled" && receipt == "" && started:
		return true, false, ""
	}
	return false, false, receipt
}
