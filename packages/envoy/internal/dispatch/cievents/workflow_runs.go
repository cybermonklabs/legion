package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const workflowRunEffect = "ci_workflow_run"

const maxAttempts = 100

const maxPathBytes = 1000

func init() { Register(WorkflowRunHandler()) }

// WorkflowRunHandler is the handler of workflow_run messages, version 1, effect ci_workflow_run: a
// GitHub delivery of a workflow run, or a repair or backfill answer of one attempt
// (GET /repos/{o}/{r}/actions/runs/{id}, or …/attempts/{n}). It keeps one ci_workflow_runs row an
// attempt, keyed by (run id, run_attempt) (plan D3, D4):
//
//   - An attempt's state (its suite, check_suite_id; its workflow file, path, cut to 1,000 bytes on
//     a UTF-8 boundary; its event, head branch, status, conclusion and updated_at) moves only where
//     the incoming state is newer by updated_at, then status rank (compareUpdates). An attempt is
//     its own row, so a delivery of an older attempt changes no newer one.
//   - An attempt keeps the first run_started_at any message gave it.
//   - on_default_branch is whether workflow_run.head_branch equals the payload's
//     repository.default_branch; a message that lacks either member keeps the stored value.
//   - A run keeps its newest 100 attempts: storing a newer one deletes the oldest past 100, and an
//     attempt older than the 100 the record holds is not stored.
//   - A marker is acknowledged and stores nothing: a workflow_run marker is W1-D's alone, whose
//     repair reads the run (plan D7, need 5).
//   - Every message writes the attempt's facts by facts.go's rules (laneFacts, rowFacts), as every
//     kind's handler does.
func WorkflowRunHandler() Handler {
	return Handler{Kind: contracts.GithubWorkflowRun, Effect: workflowRunEffect, Version: 1, Apply: applyWorkflowRun, Lock: lockWorkflowRuns,
		Head: workflowRunHead}
}

func workflowRunHead(msg Message) (Target, bool) {
	in, err := incomingAttemptOf(msg)
	return Target{Repo: in.repo, RepoID: in.repoID, SHA: in.sha, Object: in.run}, err == nil
}

type attemptKey struct {
	run     int64
	attempt int32
}

func lockWorkflowRuns(ctx context.Context, tx pgx.Tx, msgs []Message) error {
	var runs, attempts []int64
	keys := make([]attemptKey, 0, len(msgs))
	for _, msg := range msgs {
		if in, err := incomingAttemptOf(msg); err == nil && in.attempt > 0 {
			keys = append(keys, attemptKey{in.run, in.attempt})
		}
		if r, ok := parkedRead(msg); ok && r.Kind == contracts.GithubWorkflowRun && r.Attempt >= 0 && r.Attempt <= math.MaxInt32 {
			keys = append(keys, attemptKey{r.ObjectID, int32(r.Attempt)})
		}
	}
	if len(keys) == 0 {
		return nil
	}
	slices.SortFunc(keys, func(a, b attemptKey) int {
		if a.run != b.run {
			return int(sign(a.run - b.run))
		}
		return int(a.attempt - b.attempt)
	})
	for _, key := range slices.Compact(keys) {
		runs, attempts = append(runs, key.run), append(attempts, int64(key.attempt))
	}
	if err := lockWorkflowRunRows(ctx, tx, runs, attempts); err != nil {
		return fmt.Errorf("cievents: lock %d workflow-run attempts: %w", len(keys), err)
	}
	return nil
}

func lockWorkflowRunRows(ctx context.Context, tx pgx.Tx, runs, attempts []int64) error {
	return store.ExecLockWait(ctx, tx, `select w.run_id from ci_workflow_runs w join unnest($1::bigint[], $2::bigint[]) k (run_id, run_attempt)
		on w.run_id = k.run_id and (k.run_attempt = 0 or w.run_attempt = k.run_attempt) order by w.run_id, w.run_attempt
		for update of w`, runs, attempts)
}

func sign(n int64) int64 {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}

func applyWorkflowRun(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
	in, err := incomingAttemptOf(msg)
	if err != nil {
		return Applied{}, fmt.Errorf("%w: %s %d: %w", ErrPoison, msg.Subject, msg.StreamSeq, err)
	}
	unchanged := Applied{Repo: strings.ToLower(in.repo), SHA: in.sha}
	if in.marker {
		return unchanged, nil
	}
	if in.attempt <= 0 {
		if err := tx.QueryRow(ctx, `select coalesce(max(run_attempt), 0) from ci_workflow_runs where run_id = $1 and not stub`,
			in.run).Scan(&in.attempt); err != nil {
			return Applied{}, fmt.Errorf("cievents: read the newest attempt of workflow run %d: %w", in.run, err)
		}
	}
	for range 2 {
		held, found, err := lockAttempt(ctx, tx, in.run, in.attempt)
		if err != nil {
			return Applied{}, err
		}
		if !found && in.fields != nil {
			kept, err := attemptKept(ctx, tx, in.run, in.attempt)
			if err != nil || !kept {
				return unchanged, err
			}
		}
		next := in.onto(held, found)
		applied := Applied{Repo: strings.ToLower(next.Repo), SHA: next.HeadSHA, Changed: !found || next.served() != held.served()}
		if found && attemptRowsEqual(*next, held) {
			return applied, nil
		}
		tag, err := tx.Exec(ctx, upsertAttempt, append(next.values(), found)...)
		if err != nil {
			return Applied{}, fmt.Errorf("cievents: store workflow run %d attempt %d: %w", in.run, in.attempt, err)
		}
		if tag.RowsAffected() != 1 {
			continue
		}
		applied.evidenceChanged = !applied.Changed
		if !found && !next.Stub {
			if _, err := tx.Exec(ctx, `delete from ci_workflow_runs where run_id = $1 and (run_attempt = 0 and stub or run_attempt < (
				select min(run_attempt) from (select run_attempt from ci_workflow_runs where run_id = $1 and not stub
					order by run_attempt desc limit $2) newest having count(*) >= $2))`, in.run, maxAttempts); err != nil {
				return Applied{}, fmt.Errorf("cievents: keep the newest %d attempts of workflow run %d: %w", maxAttempts, in.run, err)
			}
		}
		return applied, nil
	}
	return Applied{}, fmt.Errorf("cievents: workflow run %d attempt %d was inserted under its apply twice", in.run, in.attempt)
}

func attemptKept(ctx context.Context, tx pgx.Tx, run int64, attempt int32) (bool, error) {
	var held int
	var oldest *int32
	if err := tx.QueryRow(ctx, `select count(*), min(run_attempt) from (select run_attempt from ci_workflow_runs
		where run_id = $1 and not stub order by run_attempt desc limit $2) newest`, run, maxAttempts).Scan(&held, &oldest); err != nil {
		return false, fmt.Errorf("cievents: count the attempts of workflow run %d: %w", run, err)
	}
	return held < maxAttempts || oldest == nil || attempt > *oldest, nil
}

type attemptState struct {
	CheckSuiteID    int64
	Path            string
	Event           string
	HeadBranch      string
	OnDefaultBranch bool
	Status          string
	Conclusion      string
	RunStartedAt    *time.Time
	UpdatedAt       time.Time
}

type attemptRow struct {
	RunID         int64
	Attempt       int32
	Repo, HeadSHA string
	attemptState
	rowFacts
	Stub, Gone bool
}

const attemptColumns = `run_id, run_attempt, repo, head_sha, check_suite_id, path, event, head_branch, on_default_branch,
	status, conclusion, run_started_at, updated_at, first_stored_at, first_delivery_at, last_delivery_at, last_message_at,
	read_at, read_status, read_phase, stream_seq, stream_epoch, delivery, stub, gone, ok_read_at`

const attemptSelect = `run_id, run_attempt, repo, head_sha, coalesce(check_suite_id, 0), coalesce(path, ''),
	coalesce(event, ''), head_branch, on_default_branch, coalesce(status, ''), conclusion, run_started_at,
	coalesce(updated_at, 'epoch'), first_stored_at, first_delivery_at, last_delivery_at, last_message_at, read_at,
	read_status, read_phase, stream_seq, stream_epoch, delivery, stub, gone, ok_read_at`

const upsertAttempt = `insert into ci_workflow_runs (` + attemptColumns + `)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23,
		$24, $25, $26)
	on conflict (run_id, run_attempt) do update set repo = excluded.repo, head_sha = excluded.head_sha,
		check_suite_id = excluded.check_suite_id, path = excluded.path, event = excluded.event,
		head_branch = excluded.head_branch, on_default_branch = excluded.on_default_branch, status = excluded.status,
		conclusion = excluded.conclusion, run_started_at = excluded.run_started_at, updated_at = excluded.updated_at,
		first_stored_at = excluded.first_stored_at, first_delivery_at = excluded.first_delivery_at,
		last_delivery_at = excluded.last_delivery_at, last_message_at = excluded.last_message_at,
		read_at = excluded.read_at, read_status = excluded.read_status, read_phase = excluded.read_phase,
		stream_seq = excluded.stream_seq, stream_epoch = excluded.stream_epoch, delivery = excluded.delivery,
		stub = excluded.stub, gone = excluded.gone, ok_read_at = excluded.ok_read_at
	where $27::boolean`

func (r *attemptRow) scanTargets() []any {
	return []any{&r.RunID, &r.Attempt, &r.Repo, &r.HeadSHA, &r.CheckSuiteID, &r.Path, &r.Event, &r.HeadBranch,
		&r.OnDefaultBranch, &r.Status, &r.Conclusion, &r.RunStartedAt, &r.UpdatedAt, &r.FirstStoredAt,
		&r.FirstDeliveryAt, &r.LastDeliveryAt, &r.LastMessageAt, &r.ReadAt, &r.ReadStatus, &r.ReadPhase,
		&r.StreamSeq, &r.StreamEpoch, &r.Delivery, &r.Stub, &r.Gone, &r.OKReadAt}
}

func (r *attemptRow) values() []any {
	values := []any{r.RunID, r.Attempt, r.Repo, r.HeadSHA, r.CheckSuiteID, r.Path, r.Event, r.HeadBranch,
		r.OnDefaultBranch, r.Status, r.Conclusion, r.RunStartedAt, r.UpdatedAt, r.FirstStoredAt, r.FirstDeliveryAt,
		r.LastDeliveryAt, r.LastMessageAt, r.ReadAt, r.ReadStatus, r.ReadPhase, r.StreamSeq, r.StreamEpoch, r.Delivery,
		r.Stub, r.Gone, r.OKReadAt}
	if r.Stub {
		for _, i := range []int{4, 5, 6, 9, 12} {
			values[i] = nil
		}
	}
	return values
}

func lockAttempt(ctx context.Context, tx pgx.Tx, run int64, attempt int32) (attemptRow, bool, error) {
	var r attemptRow
	err := tx.QueryRow(ctx, `select `+attemptSelect+` from ci_workflow_runs where run_id = $1 and run_attempt = $2 for update`,
		run, attempt).Scan(r.scanTargets()...)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return attemptRow{}, false, nil
	case err != nil:
		return attemptRow{}, false, fmt.Errorf("cievents: read workflow run %d attempt %d for update: %w", run, attempt, err)
	}
	return r, true, nil
}

type attemptServed struct {
	suite                               int64
	path, event, branch, status, result string
	onDefault, gone                     bool
	started, updated                    int64
}

func (r *attemptRow) served() attemptServed {
	return attemptServed{suite: r.CheckSuiteID, path: r.Path, event: r.Event, branch: r.HeadBranch, status: r.Status,
		result: r.Conclusion, onDefault: r.OnDefaultBranch, gone: r.Gone, started: instant(r.RunStartedAt), updated: r.UpdatedAt.UnixMicro()}
}

func attemptRowsEqual(a, b attemptRow) bool {
	return a.served() == b.served() && a.Repo == b.Repo && a.HeadSHA == b.HeadSHA && factsEqual(a.rowFacts, b.rowFacts) &&
		a.Stub == b.Stub && a.Gone == b.Gone
}

type incomingAttempt struct {
	run     int64
	attempt int32
	repo    string
	repoID  int64
	sha     string
	marker  bool
	fields  object
	branch  *string
	laneFacts
}

func incomingAttemptOf(msg Message) (incomingAttempt, error) {
	in := incomingAttempt{laneFacts: laneFactsOf(msg)}
	if r := msg.Repair; r != nil {
		if !r.IsRead() {
			return incomingAttempt{}, errors.New("a replay reaches its handler as the delivery it stands for")
		}
		if r.Kind != contracts.GithubWorkflowRun || r.ObjectID <= 0 {
			return incomingAttempt{}, fmt.Errorf("the answer names %s %d, no workflow run", r.Kind, r.ObjectID)
		}
		in.run, in.attempt, in.repo, in.sha = r.ObjectID, int32(r.Attempt), clean(r.Repo), clean(r.HeadSHA)
		if r.Status != 200 || r.TooLarge || len(r.Body) == 0 {
			return in, nil
		}
		var body object
		if err := json.Unmarshal(r.Body, &body); err != nil {
			return incomingAttempt{}, fmt.Errorf("decode GitHub's answer: %w", err)
		}
		repository, _, _ := body.object("repository")
		return in.withRun(body, repository, r.ObjectID)
	}
	var top object
	if err := json.Unmarshal([]byte(msg.Envelope.Payload), &top); err != nil {
		return incomingAttempt{}, fmt.Errorf("decode the payload: %w", err)
	}
	if _, ok := top["body_omitted"]; ok {
		var marker contracts.GithubCIMarker
		if err := json.Unmarshal([]byte(msg.Envelope.Payload), &marker); err != nil {
			return incomingAttempt{}, fmt.Errorf("decode the marker: %w", err)
		}
		in.repo, in.sha, in.marker = clean(marker.Repository), clean(marker.HeadSHA), true
		in.repoID = markerRepositoryID(marker.RepositoryID)
		return in, nil
	}
	run, ok, err := top.object("workflow_run")
	if err != nil || !ok || run == nil {
		return incomingAttempt{}, fmt.Errorf("the payload holds no workflow_run object: %v", err)
	}
	repository, _, err := top.object("repository")
	if err != nil {
		return incomingAttempt{}, fmt.Errorf("the payload's repository: %w", err)
	}
	return in.withRun(run, repository, 0)
}

func (in incomingAttempt) withRun(run, repository object, want int64) (incomingAttempt, error) {
	if err := run.number("id", &in.run); err != nil {
		return incomingAttempt{}, err
	}
	if in.run <= 0 || want != 0 && in.run != want {
		return incomingAttempt{}, fmt.Errorf("the workflow run has the id %d, want %d", in.run, want)
	}
	attempt := int64(in.attempt)
	if err := run.number("run_attempt", &attempt); err != nil {
		return incomingAttempt{}, err
	}
	if attempt <= 0 {
		attempt = 1
	}
	in.attempt = int32(attempt)
	if err := run.text("head_sha", &in.sha); err != nil {
		return incomingAttempt{}, err
	}
	if repository != nil {
		if err := repository.text("full_name", &in.repo); err != nil {
			return incomingAttempt{}, err
		}
		_ = repository.number("id", &in.repoID)
		if raw, ok := repository["default_branch"]; ok && !isNull(raw) {
			var branch string
			if json.Unmarshal(raw, &branch) == nil {
				branch = clean(branch)
				in.branch = &branch
			}
		}
	}
	if in.repo == "" {
		return incomingAttempt{}, errors.New("the message names no repository")
	}
	in.fields = run
	return in, nil
}

func (in incomingAttempt) onto(held attemptRow, found bool) *attemptRow {
	next := held
	if !found {
		next = attemptRow{RunID: in.run, Attempt: in.attempt, Repo: in.repo, HeadSHA: in.sha, rowFacts: in.newRowFacts()}
		if in.fields == nil {
			next.Stub = true
			in.observe(&next.rowFacts, true)
		}
	}
	if next.HeadSHA == "" {
		next.HeadSHA = in.sha
	}
	if gone, keep := in.note(&next.rowFacts); !keep {
		next.Gone = gone
	}
	if in.fields == nil {
		return &next
	}
	next.Stub = false
	state := in.merge(held.attemptState)
	if next.RunStartedAt == nil {
		next.RunStartedAt = state.RunStartedAt
	}
	order := cievidence.Newer
	if found && held.Status != "" {
		order = compareUpdates(held.UpdatedAt, held.Status, state.UpdatedAt, state.Status)
	}
	switch order {
	case cievidence.Newer:
		started := next.RunStartedAt
		next.attemptState = state
		next.RunStartedAt = started
		in.observe(&next.rowFacts, true)
	case cievidence.Equal:
		if in.read == nil {
			in.observe(&next.rowFacts, false)
		}
	}
	return &next
}

func (in incomingAttempt) merge(held attemptState) attemptState {
	s := held
	run := in.fields
	_ = run.number("check_suite_id", &s.CheckSuiteID)
	if run.text("path", &s.Path) == nil {
		s.Path, _ = text.HeadBytes(s.Path, maxPathBytes)
	}
	_ = run.text("event", &s.Event)
	_ = run.text("status", &s.Status)
	_ = run.text("conclusion", &s.Conclusion)
	if raw, ok := run["head_branch"]; ok {
		_ = run.text("head_branch", &s.HeadBranch)
		switch {
		case isNull(raw):
			s.OnDefaultBranch = false
		case in.branch != nil:
			s.OnDefaultBranch = s.HeadBranch != "" && s.HeadBranch == *in.branch
		}
	}
	if held.RunStartedAt == nil {
		_ = run.time("run_started_at", &s.RunStartedAt)
	}
	updated := &s.UpdatedAt
	if run.time("updated_at", &updated) == nil {
		s.UpdatedAt = utc(updated)
	}
	return s
}
