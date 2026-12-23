package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
)

// workflowJobEffect is the workflow_job handler's claim of a message in applied_deliveries.
const workflowJobEffect = "ci_workflow_job"

func init() { Register(WorkflowJobHandler()) }

// WorkflowJobHandler is the handler of workflow_job messages, version 1, effect ci_workflow_job: a
// GitHub delivery of a job, or a repair answer whose body is the job. It keeps each job's latest
// state in ci_workflow_jobs, one row a job keyed by its id (the id of its check run), and never
// deletes one: the repair reads a completed job whose check run the record lacks (plan D7, need 6),
// and a suite's count places a run in the attempt its job names (D5).
//
// A job's state (its run, attempt, status, conclusion and times) moves where the message's attempt
// is newer than the held one, or its status ranks higher in the same attempt (queued or waiting,
// then in_progress, then completed); any other message records its facts alone. A marker, whose
// body the lane left out, is W1-D's to repair and writes nothing here, and so does a read answer
// with no body.
func WorkflowJobHandler() Handler {
	return Handler{Kind: contracts.GithubWorkflowJob, Effect: workflowJobEffect, Version: 1, Apply: applyWorkflowJob,
		Lock: lockWorkflowJobs}
}

// jobRow is a ci_workflow_jobs row.
type jobRow struct {
	ID                              int64
	Repo, HeadSHA                   string
	RunID                           int64
	RunAttempt                      int32
	Status, Conclusion              string
	StartedAt, CompletedAt          *time.Time
	FirstStoredAt                   time.Time
	FirstDeliveryAt, LastDeliveryAt *time.Time
	LastMessageAt                   time.Time
	StreamSeq, StreamEpoch          int64
	Delivery                        string
}

// jobColumns are ci_workflow_jobs's columns in jobRow's order.
const jobColumns = `job_id, repo, head_sha, run_id, run_attempt, status, conclusion, started_at, completed_at,
	first_stored_at, first_delivery_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery`

// upsertJob writes a row whole; its last argument says whether the apply read the row for update,
// as upsertRun's does.
const upsertJob = `insert into ci_workflow_jobs (` + jobColumns + `)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
	on conflict (job_id) do update set repo = excluded.repo, head_sha = excluded.head_sha, run_id = excluded.run_id,
		run_attempt = excluded.run_attempt, status = excluded.status, conclusion = excluded.conclusion,
		started_at = excluded.started_at, completed_at = excluded.completed_at, first_stored_at = excluded.first_stored_at,
		first_delivery_at = excluded.first_delivery_at, last_delivery_at = excluded.last_delivery_at,
		last_message_at = excluded.last_message_at, stream_seq = excluded.stream_seq,
		stream_epoch = excluded.stream_epoch, delivery = excluded.delivery
	where $17::boolean`

func (r *jobRow) scanTargets() []any {
	return []any{&r.ID, &r.Repo, &r.HeadSHA, &r.RunID, &r.RunAttempt, &r.Status, &r.Conclusion, &r.StartedAt,
		&r.CompletedAt, &r.FirstStoredAt, &r.FirstDeliveryAt, &r.LastDeliveryAt, &r.LastMessageAt, &r.StreamSeq,
		&r.StreamEpoch, &r.Delivery}
}

func (r *jobRow) values() []any {
	return []any{r.ID, r.Repo, r.HeadSHA, r.RunID, r.RunAttempt, r.Status, r.Conclusion, r.StartedAt, r.CompletedAt,
		r.FirstStoredAt, r.FirstDeliveryAt, r.LastDeliveryAt, r.LastMessageAt, r.StreamSeq, r.StreamEpoch, r.Delivery}
}

// jobState is the state a message carries of a job.
type jobState struct {
	runID       int64
	attempt     int32
	status      string
	conclusion  string
	startedAt   *time.Time
	completedAt *time.Time
}

// jobMessage is one workflow_job message as the handler applies it; nil state where it carries none.
type jobMessage struct {
	id          int64
	repo, sha   string
	state       *jobState
	delivery    bool
	epoch, seq  int64
	publishedAt time.Time
	claim       string
}

// jobMessageOf reads msg: a delivery ({"workflow_job": …, "repository": …}), a marker, or a repair
// answer whose body is the job. ok is false for a message that carries no job state.
func jobMessageOf(msg Message) (jobMessage, bool, error) {
	in := jobMessage{epoch: msg.StreamEpoch, seq: int64(msg.StreamSeq), publishedAt: msg.PublishedAt.UTC(), claim: clean(msg.ID)}
	var job object
	if r := msg.Repair; r != nil {
		if !r.IsRead() || r.Status != 200 || r.TooLarge || len(r.Body) == 0 {
			return jobMessage{}, false, nil
		}
		if err := json.Unmarshal(r.Body, &job); err != nil {
			return jobMessage{}, false, fmt.Errorf("decode GitHub's answer: %w", err)
		}
		in.repo = clean(r.Repo)
	} else {
		var top object
		if err := json.Unmarshal([]byte(msg.Envelope.Payload), &top); err != nil {
			return jobMessage{}, false, fmt.Errorf("decode the payload: %w", err)
		}
		if _, ok := top["body_omitted"]; ok {
			return jobMessage{}, false, nil
		}
		member, ok, err := top.object("workflow_job")
		if err != nil || !ok || member == nil {
			return jobMessage{}, false, fmt.Errorf("the payload holds no workflow_job object: %w", err)
		}
		repository, _, err := top.object("repository")
		if err != nil {
			return jobMessage{}, false, fmt.Errorf("the payload's repository: %w", err)
		}
		if err := repository.text("full_name", &in.repo); err != nil {
			return jobMessage{}, false, err
		}
		job, in.delivery = member, true
	}
	state := jobState{}
	var attempt int64
	for _, err := range []error{job.number("id", &in.id), job.number("run_id", &state.runID),
		job.number("run_attempt", &attempt), job.text("head_sha", &in.sha), job.text("status", &state.status),
		job.text("conclusion", &state.conclusion), job.time("started_at", &state.startedAt),
		job.time("completed_at", &state.completedAt)} {
		if err != nil {
			return jobMessage{}, false, err
		}
	}
	if in.id <= 0 || state.runID <= 0 || attempt <= 0 || attempt > 1<<31-1 || in.sha == "" || state.status == "" ||
		!strings.Contains(in.repo, "/") {
		return jobMessage{}, false, fmt.Errorf("the job names job %d, run %d, attempt %d, head %q, status %q of %q",
			in.id, state.runID, attempt, in.sha, state.status, in.repo)
	}
	state.attempt = int32(attempt)
	in.state = &state
	return in, true, nil
}

// jobRank orders a job's statuses within one attempt: queued, waiting and any other before
// in_progress, and completed last.
func jobRank(status string) int {
	switch status {
	case "in_progress":
		return 1
	case "completed":
		return 2
	}
	return 0
}

// lockWorkflowJobs locks the held row of each job msgs name in job_id order, as lockCheckRuns locks
// runs, so two batches that share jobs take their locks in one order.
func lockWorkflowJobs(ctx context.Context, tx pgx.Tx, msgs []Message) error {
	ids := make([]int64, 0, len(msgs))
	for _, msg := range msgs {
		if in, ok, err := jobMessageOf(msg); err == nil && ok {
			ids = append(ids, in.id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	slices.Sort(ids)
	if _, err := tx.Exec(ctx, `select job_id from ci_workflow_jobs where job_id = any($1) order by job_id for update`,
		slices.Compact(ids)); err != nil {
		return fmt.Errorf("cievents: lock %d workflow jobs: %w", len(ids), err)
	}
	return nil
}

// applyWorkflowJob applies msg to the job it names in tx. A message it cannot read is ErrPoison.
func applyWorkflowJob(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
	in, ok, err := jobMessageOf(msg)
	if err != nil {
		return Applied{}, fmt.Errorf("%w: %s %d: %w", ErrPoison, msg.Subject, msg.StreamSeq, err)
	}
	if !ok {
		return Applied{}, nil
	}
	for range 2 {
		var held jobRow
		err := tx.QueryRow(ctx, `select `+jobColumns+` from ci_workflow_jobs where job_id = $1 for update`, in.id).
			Scan(held.scanTargets()...)
		found := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return Applied{}, fmt.Errorf("cievents: read workflow job %d for update: %w", in.id, err)
		}
		next, changed := in.onto(held, found)
		applied := Applied{Repo: strings.ToLower(next.Repo), SHA: next.HeadSHA, Changed: changed}
		if found && next == held {
			return applied, nil
		}
		tag, err := tx.Exec(ctx, upsertJob, append(next.values(), found)...)
		if err != nil {
			return Applied{}, fmt.Errorf("cievents: store workflow job %d: %w", in.id, err)
		}
		if tag.RowsAffected() == 1 {
			applied.evidenceChanged = !applied.Changed
			return applied, nil
		}
	}
	return Applied{}, fmt.Errorf("cievents: workflow job %d was inserted under its apply twice", in.id)
}

// onto is the row the message leaves of held (found false: no row), and whether the job's state
// changed.
func (in jobMessage) onto(held jobRow, found bool) (jobRow, bool) {
	next := held
	if !found {
		next = jobRow{ID: in.id, Repo: in.repo, HeadSHA: in.sha, FirstStoredAt: in.publishedAt, LastMessageAt: in.publishedAt}
	}
	next.LastMessageAt = latest(next.LastMessageAt, in.publishedAt)
	if in.delivery {
		next.FirstDeliveryAt = earliestOf(next.FirstDeliveryAt, in.publishedAt)
		next.LastDeliveryAt = latestOf(next.LastDeliveryAt, in.publishedAt)
	}
	state := in.state
	newer := !found || state.attempt > held.RunAttempt ||
		state.attempt == held.RunAttempt && jobRank(state.status) > jobRank(held.Status)
	if !newer {
		return next, false
	}
	next.RunID, next.RunAttempt, next.Status, next.Conclusion = state.runID, state.attempt, state.status, state.conclusion
	next.StartedAt, next.CompletedAt = state.startedAt, state.completedAt
	next.StreamEpoch, next.StreamSeq, next.Delivery = in.epoch, in.seq, in.claim
	return next, true
}
