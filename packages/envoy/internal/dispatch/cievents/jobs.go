package cievents

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubbody"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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
// then in_progress, then completed); any other message records its facts alone. A completed state
// of the held attempt whose conclusion differs from the held completed one marks the job's conflict,
// which stays until a newer attempt moves the job. A marker, whose body the lane left out, is W1-D's
// to repair and writes nothing here but its body_omitted record (recordBodyOmitted), and a read
// answer with no body writes nothing.
func WorkflowJobHandler() Handler {
	return Handler{Kind: contracts.GithubWorkflowJob, Effect: workflowJobEffect, Version: 1, Apply: applyWorkflowJob,
		Lock: lockWorkflowJobs}
}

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
	Conflict                        bool
}

const jobColumns = `job_id, repo, head_sha, run_id, run_attempt, status, conclusion, started_at, completed_at,
	first_stored_at, first_delivery_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery, conflict`

const upsertJob = `insert into ci_workflow_jobs (` + jobColumns + `)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)
	on conflict (job_id) do update set repo = excluded.repo, head_sha = excluded.head_sha, run_id = excluded.run_id,
		run_attempt = excluded.run_attempt, status = excluded.status, conclusion = excluded.conclusion,
		started_at = excluded.started_at, completed_at = excluded.completed_at, first_stored_at = excluded.first_stored_at,
		first_delivery_at = excluded.first_delivery_at, last_delivery_at = excluded.last_delivery_at,
		last_message_at = excluded.last_message_at, stream_seq = excluded.stream_seq,
		stream_epoch = excluded.stream_epoch, delivery = excluded.delivery, conflict = excluded.conflict
	where $18::boolean`

func (r *jobRow) scanTargets() []any {
	return []any{&r.ID, &r.Repo, &r.HeadSHA, &r.RunID, &r.RunAttempt, &r.Status, &r.Conclusion, &r.StartedAt,
		&r.CompletedAt, &r.FirstStoredAt, &r.FirstDeliveryAt, &r.LastDeliveryAt, &r.LastMessageAt, &r.StreamSeq,
		&r.StreamEpoch, &r.Delivery, &r.Conflict}
}

func (r *jobRow) values() []any {
	return []any{r.ID, r.Repo, r.HeadSHA, r.RunID, r.RunAttempt, r.Status, r.Conclusion, r.StartedAt, r.CompletedAt,
		r.FirstStoredAt, r.FirstDeliveryAt, r.LastDeliveryAt, r.LastMessageAt, r.StreamSeq, r.StreamEpoch, r.Delivery, r.Conflict}
}

type jobState struct {
	runID       int64
	attempt     int32
	status      string
	conclusion  string
	startedAt   *time.Time
	completedAt *time.Time
}

type jobMessage struct {
	id          int64
	repo, sha   string
	state       *jobState
	delivery    bool
	epoch, seq  int64
	publishedAt time.Time
	claim       string
	marker      bool
}

// jobMessageOf reads msg's job. It returns false, with no error, for a message that carries no job:
// a read answer with no body, or a marker whose body the lane left out (marker true).
func jobMessageOf(msg Message) (jobMessage, bool, error) {
	in := jobMessage{epoch: msg.StreamEpoch, seq: int64(msg.StreamSeq), publishedAt: msg.PublishedAt.UTC(), claim: clean(msg.ID)}
	var job githubbody.WorkflowJob
	if r := msg.Repair; r != nil {
		if !r.IsRead() || r.Status != 200 || r.TooLarge || len(r.Body) == 0 {
			return jobMessage{}, false, nil
		}
		if err := githubbody.UnmarshalCI(r.Body, &job); err != nil {
			return jobMessage{}, false, fmt.Errorf("decode GitHub's answer: %w", err)
		}
		in.repo = clean(r.Repo)
	} else {
		var event githubbody.WorkflowJobEvent
		marker, err := decodeCopy(msg.Envelope.Payload, &event)
		if err != nil {
			return jobMessage{}, false, err
		}
		if marker {
			return jobMessage{marker: true}, false, nil
		}
		member := valueOf(event.WorkflowJob)
		if member == nil {
			var cause error
			if event.WorkflowJob.Err != nil {
				cause = memberError("workflow_job", event.WorkflowJob.Err)
			}
			return jobMessage{}, false, fmt.Errorf("the payload holds no workflow_job object: %w", cause)
		}
		if event.Repository.Err != nil {
			return jobMessage{}, false, fmt.Errorf("the payload's repository: %w", memberError("repository", event.Repository.Err))
		}
		if err := readText("full_name", event.Repository.Value.FullName, &in.repo); err != nil {
			return jobMessage{}, false, err
		}
		job, in.delivery = *member, true
	}
	state := jobState{}
	var attempt int64
	for _, err := range []error{readNumber("id", job.ID, &in.id), readNumber("run_id", job.RunID, &state.runID),
		readNumber("run_attempt", job.RunAttempt, &attempt), readText("head_sha", job.HeadSHA, &in.sha),
		readText("status", job.Status, &state.status), readText("conclusion", job.Conclusion, &state.conclusion),
		readTime("started_at", job.StartedAt, &state.startedAt), readTime("completed_at", job.CompletedAt, &state.completedAt)} {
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

func jobRank(status string) int {
	switch status {
	case "in_progress":
		return 1
	case "completed":
		return 2
	}
	return 0
}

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
	if err := lockWorkflowJobRows(ctx, tx, slices.Compact(ids)); err != nil {
		return fmt.Errorf("cievents: lock %d workflow jobs: %w", len(ids), err)
	}
	return nil
}

func lockWorkflowJobRows(ctx context.Context, tx pgx.Tx, ids []int64) error {
	return store.ExecLockWait(ctx, tx, `select job_id from ci_workflow_jobs where job_id = any($1) order by job_id for update`, ids)
}

func applyWorkflowJob(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
	in, ok, err := jobMessageOf(msg)
	if err != nil {
		return Applied{}, fmt.Errorf("%w: %s %d: %w", ErrPoison, msg.Subject, msg.StreamSeq, err)
	}
	if !ok {
		if in.marker {
			return Applied{}, recordBodyOmitted(ctx, tx, msg)
		}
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
		if state.attempt == held.RunAttempt && held.Status == "completed" && state.status == "completed" &&
			held.Conclusion != "" && state.conclusion != "" && held.Conclusion != state.conclusion {
			next.Conflict = true
		}
		return next, false
	}
	if found && state.attempt > held.RunAttempt {
		next.Conflict = false
	}
	next.RunID, next.RunAttempt, next.Status, next.Conclusion = state.runID, state.attempt, state.status, state.conclusion
	next.StartedAt, next.CompletedAt = state.startedAt, state.completedAt
	next.StreamEpoch, next.StreamSeq, next.Delivery = in.epoch, in.seq, in.claim
	return next, true
}
