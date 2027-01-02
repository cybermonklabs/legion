package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/githubbody"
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
//   - An attempt keeps the first run_started_at any message gave it, and, in attempt_started_at, the
//     earliest one that is the attempt's own start: a first attempt's, else one later than the
//     previous attempt's start, which a rerun's first messages can still carry.
//   - Two completed states of an attempt with different conclusions mark its conflict, which stays.
//   - on_default_branch is whether workflow_run.head_branch equals the payload's
//     repository.default_branch; a message that lacks either member keeps the stored value.
//   - A run keeps its newest 100 attempts: storing a newer one deletes the oldest past 100, and an
//     attempt older than the 100 the record holds is not stored.
//   - A marker is acknowledged and stores no attempt: a workflow_run marker is W1-D's alone, whose
//     repair reads the run (plan D7, need 5). A marker on the CI copy stream leaves its body_omitted
//     record (bodyOmitted), a hole in the hosted CI facts' coverage of its repository.
//   - Every message writes the attempt's facts by facts.go's rules (laneFacts, rowFacts), as every
//     kind's handler does.
func WorkflowRunHandler() Handler {
	return Handler{Kind: contracts.GithubWorkflowRun, Effect: workflowRunEffect, Version: 1, Plan: planWorkflowRun,
		Apply: applyWorkflowRun, Lock: lockWorkflowRuns}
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
		on w.run_id = k.run_id and w.run_attempt = k.run_attempt order by w.run_id, w.run_attempt for update of w`, runs, attempts)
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

type attemptStep struct {
	in     incomingAttempt
	held   attemptRow
	found  bool
	kept   int
	oldest *int32
	// previous is the start the record holds of the attempt before in's, a non-stub row's
	// attempt_started_at, else its run_started_at; nil for a first attempt, a message with no run
	// body, or an attempt whose predecessor the record lacks.
	previous *time.Time
	// omitted is a marker's write of its body_omitted record (bodyOmitted); nil for any other message.
	omitted []write
}

var errNoAttempt = errors.New("the answer names no attempt of its workflow run")

func planWorkflowRun(msg Message) (step, error) {
	in, err := incomingAttemptOf(msg)
	if err != nil {
		return nil, unreadable(msg, err)
	}
	if !in.marker && in.attempt <= 0 {
		return nil, errNoAttempt
	}
	s, err := attemptStepOf(msg, in)
	if err != nil {
		return nil, err
	}
	return s, nil
}

func applyWorkflowRun(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
	in, err := incomingAttemptOf(msg)
	if err != nil {
		return Applied{}, unreadable(msg, err)
	}
	if !in.marker && in.attempt <= 0 {
		if err := tx.QueryRow(ctx, `select coalesce(max(run_attempt), 0) from ci_workflow_runs where run_id = $1 and not stub`,
			in.run).Scan(&in.attempt); err != nil {
			return Applied{}, fmt.Errorf("cievents: read the newest attempt of workflow run %d: %w", in.run, err)
		}
	}
	s, err := attemptStepOf(msg, in)
	if err != nil {
		return Applied{}, err
	}
	return applyStep(ctx, tx, s)
}

// attemptStepOf is the step of in, msg's attempt; a marker's step carries the write of its
// body_omitted record (bodyOmitted).
func attemptStepOf(msg Message, in incomingAttempt) (*attemptStep, error) {
	s := &attemptStep{in: in}
	if in.marker {
		var err error
		if s.omitted, err = bodyOmitted(msg); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *attemptStep) name() string {
	return fmt.Sprintf("workflow run %d attempt %d", s.in.run, s.in.attempt)
}

func (s *attemptStep) keys() []string {
	keys := []string{fmt.Sprintf("workflow run:%d", s.in.run)}
	if s.in.fields == nil {
		return keys
	}
	var suite int64
	if err := readNumber("check_suite_id", s.in.fields.CheckSuiteID, &suite); err == nil && suite != 0 {
		keys = append(keys, suiteKey(suite))
	}
	return keys
}

func (s *attemptStep) queueReads(b *pgx.Batch) {
	if s.in.marker {
		return
	}
	s.held, s.previous = attemptRow{}, nil
	queueHeld(b, &s.found, "read "+s.name()+" for update", s.held.scanTargets(),
		`select `+attemptSelect+` from ci_workflow_runs where run_id = $1 and run_attempt = $2 for update`, s.in.run, s.in.attempt)
	if s.in.fields == nil {
		return
	}
	var counted bool
	queueHeld(b, &counted, fmt.Sprintf("count the attempts of workflow run %d", s.in.run), []any{&s.kept, &s.oldest},
		`select count(*), min(run_attempt) from (select run_attempt from ci_workflow_runs
			where run_id = $1 and not stub order by run_attempt desc limit $2) newest`, s.in.run, maxAttempts)
	if s.in.attempt <= 1 {
		return
	}
	var prior bool
	queueHeld(b, &prior, fmt.Sprintf("read the start of workflow run %d attempt %d", s.in.run, s.in.attempt-1), []any{&s.previous},
		`select coalesce(attempt_started_at, run_started_at) from ci_workflow_runs
			where run_id = $1 and run_attempt = $2 and not stub`, s.in.run, s.in.attempt-1)
}

func (s *attemptStep) decide() decided {
	tooOld := s.kept >= maxAttempts && s.oldest != nil && s.in.attempt <= *s.oldest
	if s.in.marker || !s.found && s.in.fields != nil && tooOld {
		return decided{applied: Applied{Repo: strings.ToLower(s.in.repo), SHA: s.in.sha}, writes: s.omitted}
	}
	next := s.in.onto(s.held, s.found, s.previous)
	applied := Applied{Repo: strings.ToLower(next.Repo), SHA: next.HeadSHA, Changed: !s.found || next.served() != s.held.served()}
	if s.found && attemptRowsEqual(*next, s.held) {
		return decided{applied: applied}
	}
	applied.evidenceChanged = !applied.Changed
	writes := []write{{what: "store " + s.name(), sql: upsertAttempt, args: append(next.values(), s.found), stores: true}}
	if !s.found && !next.Stub {
		writes = append(writes, write{what: fmt.Sprintf("keep the newest %d attempts of workflow run %d", maxAttempts, s.in.run),
			sql: `delete from ci_workflow_runs where run_id = $1 and (run_attempt = 0 and stub or run_attempt < (
				select min(run_attempt) from (select run_attempt from ci_workflow_runs where run_id = $1 and not stub
					order by run_attempt desc limit $2) newest having count(*) >= $2))`, args: []any{s.in.run, maxAttempts}})
	}
	return decided{applied: applied, writes: writes}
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
	// AttemptStartedAt is the earliest run_started_at a message gave that is this attempt's own
	// start: any of a first attempt, else one later than the previous attempt's start. GitHub can
	// send a rerun's first messages with the previous attempt's start, which this never takes.
	AttemptStartedAt *time.Time
	// Conflict is whether two completed states of the attempt gave different conclusions. It stays.
	Conflict bool
}

const attemptColumns = `run_id, run_attempt, repo, head_sha, check_suite_id, path, event, head_branch, on_default_branch,
	status, conclusion, run_started_at, updated_at, first_stored_at, first_delivery_at, last_delivery_at, last_message_at,
	read_at, read_status, read_phase, stream_seq, stream_epoch, delivery, stub, gone, ok_read_at, attempt_started_at, conflict`

const attemptSelect = `run_id, run_attempt, repo, head_sha, coalesce(check_suite_id, 0), coalesce(path, ''),
	coalesce(event, ''), head_branch, on_default_branch, coalesce(status, ''), conclusion, run_started_at,
	coalesce(updated_at, 'epoch'), first_stored_at, first_delivery_at, last_delivery_at, last_message_at, read_at,
	read_status, read_phase, stream_seq, stream_epoch, delivery, stub, gone, ok_read_at, attempt_started_at, conflict`

const upsertAttempt = `insert into ci_workflow_runs (` + attemptColumns + `)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23,
		$24, $25, $26, $27, $28)
	on conflict (run_id, run_attempt) do update set repo = excluded.repo, head_sha = excluded.head_sha,
		check_suite_id = excluded.check_suite_id, path = excluded.path, event = excluded.event,
		head_branch = excluded.head_branch, on_default_branch = excluded.on_default_branch, status = excluded.status,
		conclusion = excluded.conclusion, run_started_at = excluded.run_started_at, updated_at = excluded.updated_at,
		first_stored_at = excluded.first_stored_at, first_delivery_at = excluded.first_delivery_at,
		last_delivery_at = excluded.last_delivery_at, last_message_at = excluded.last_message_at,
		read_at = excluded.read_at, read_status = excluded.read_status, read_phase = excluded.read_phase,
		stream_seq = excluded.stream_seq, stream_epoch = excluded.stream_epoch, delivery = excluded.delivery,
		stub = excluded.stub, gone = excluded.gone, ok_read_at = excluded.ok_read_at,
		attempt_started_at = excluded.attempt_started_at, conflict = excluded.conflict
	where $29::boolean`

func (r *attemptRow) scanTargets() []any {
	return []any{&r.RunID, &r.Attempt, &r.Repo, &r.HeadSHA, &r.CheckSuiteID, &r.Path, &r.Event, &r.HeadBranch,
		&r.OnDefaultBranch, &r.Status, &r.Conclusion, &r.RunStartedAt, &r.UpdatedAt, &r.FirstStoredAt,
		&r.FirstDeliveryAt, &r.LastDeliveryAt, &r.LastMessageAt, &r.ReadAt, &r.ReadStatus, &r.ReadPhase,
		&r.StreamSeq, &r.StreamEpoch, &r.Delivery, &r.Stub, &r.Gone, &r.OKReadAt, &r.AttemptStartedAt, &r.Conflict}
}

func (r *attemptRow) values() []any {
	values := []any{r.RunID, r.Attempt, r.Repo, r.HeadSHA, r.CheckSuiteID, r.Path, r.Event, r.HeadBranch,
		r.OnDefaultBranch, r.Status, r.Conclusion, r.RunStartedAt, r.UpdatedAt, r.FirstStoredAt, r.FirstDeliveryAt,
		r.LastDeliveryAt, r.LastMessageAt, r.ReadAt, r.ReadStatus, r.ReadPhase, r.StreamSeq, r.StreamEpoch, r.Delivery,
		r.Stub, r.Gone, r.OKReadAt, r.AttemptStartedAt, r.Conflict}
	if r.Stub {
		for _, i := range []int{4, 5, 6, 9, 12} {
			values[i] = nil
		}
	}
	return values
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
		a.Stub == b.Stub && a.Gone == b.Gone && instant(a.AttemptStartedAt) == instant(b.AttemptStartedAt) && a.Conflict == b.Conflict
}

type incomingAttempt struct {
	run     int64
	attempt int32
	repo    string
	sha     string
	marker  bool
	fields  *githubbody.WorkflowRun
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
		var body struct {
			githubbody.WorkflowRun
			Repository githubbody.Member[githubbody.RunRepository] `json:"repository"`
		}
		if err := githubbody.UnmarshalCI(r.Body, &body); err != nil {
			return incomingAttempt{}, fmt.Errorf("decode GitHub's answer: %w", err)
		}
		return in.withRun(body.WorkflowRun, valueOf(body.Repository), r.ObjectID)
	}
	var event githubbody.WorkflowRunEvent
	marker, err := decodeCopy(msg.Envelope.Payload, &event)
	if err != nil {
		return incomingAttempt{}, err
	}
	if marker {
		var marker contracts.GithubCIMarker
		if err := json.Unmarshal([]byte(msg.Envelope.Payload), &marker); err != nil {
			return incomingAttempt{}, fmt.Errorf("decode the marker: %w", err)
		}
		in.repo, in.sha, in.marker = clean(marker.Repository), clean(marker.HeadSHA), true
		in.run, _ = strconv.ParseInt(marker.ObjectID, 10, 64)
		return in, nil
	}
	run := valueOf(event.WorkflowRun)
	if run == nil {
		var cause error
		if event.WorkflowRun.Err != nil {
			cause = memberError("workflow_run", event.WorkflowRun.Err)
		}
		return incomingAttempt{}, fmt.Errorf("the payload holds no workflow_run object: %v", cause)
	}
	if event.Repository.Err != nil {
		return incomingAttempt{}, fmt.Errorf("the payload's repository: %w", memberError("repository", event.Repository.Err))
	}
	return in.withRun(*run, valueOf(event.Repository), 0)
}

func (in incomingAttempt) withRun(run githubbody.WorkflowRun, repository *githubbody.RunRepository, want int64) (incomingAttempt, error) {
	if err := readNumber("id", run.ID, &in.run); err != nil {
		return incomingAttempt{}, err
	}
	if in.run <= 0 || want != 0 && in.run != want {
		return incomingAttempt{}, fmt.Errorf("the workflow run has the id %d, want %d", in.run, want)
	}
	attempt := int64(in.attempt)
	if err := readNumber("run_attempt", run.RunAttempt, &attempt); err != nil {
		return incomingAttempt{}, err
	}
	if attempt <= 0 {
		attempt = 1
	}
	in.attempt = int32(attempt)
	if err := readText("head_sha", run.HeadSHA, &in.sha); err != nil {
		return incomingAttempt{}, err
	}
	if repository != nil {
		if err := readText("full_name", repository.FullName, &in.repo); err != nil {
			return incomingAttempt{}, err
		}
		if branch := valueOf(repository.DefaultBranch); branch != nil {
			cleaned := clean(*branch)
			in.branch = &cleaned
		}
	}
	if in.repo == "" {
		return incomingAttempt{}, errors.New("the message names no repository")
	}
	in.fields = &run
	return in, nil
}

func (in incomingAttempt) onto(held attemptRow, found bool, previous *time.Time) *attemptRow {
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
	if started := in.started(); started != nil && (in.attempt == 1 || previous != nil && previous.Before(*started)) &&
		(next.AttemptStartedAt == nil || started.Before(*next.AttemptStartedAt)) {
		next.AttemptStartedAt = started
	}
	if found && held.Status == "completed" && state.Status == "completed" && held.Conclusion != "" && state.Conclusion != "" &&
		held.Conclusion != state.Conclusion {
		next.Conflict = true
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

// started is the run_started_at the message's run body gives, nil where it gives none.
func (in incomingAttempt) started() *time.Time {
	var started *time.Time
	if in.fields == nil || readTime("run_started_at", in.fields.RunStartedAt, &started) != nil || started == nil {
		return nil
	}
	t := started.UTC()
	return &t
}

func (in incomingAttempt) merge(held attemptState) attemptState {
	s := held
	run := in.fields
	_ = readNumber("check_suite_id", run.CheckSuiteID, &s.CheckSuiteID)
	if readText("path", run.Path, &s.Path) == nil {
		s.Path, _ = text.HeadBytes(s.Path, maxPathBytes)
	}
	_ = readText("event", run.Event, &s.Event)
	_ = readText("status", run.Status, &s.Status)
	_ = readText("conclusion", run.Conclusion, &s.Conclusion)
	if branch := run.HeadBranch; branch.Set {
		_ = readText("head_branch", branch, &s.HeadBranch)
		switch {
		case branch.Null:
			s.OnDefaultBranch = false
		case in.branch != nil:
			s.OnDefaultBranch = s.HeadBranch != "" && s.HeadBranch == *in.branch
		}
	}
	if held.RunStartedAt == nil {
		_ = readTime("run_started_at", run.RunStartedAt, &s.RunStartedAt)
	}
	updated := &s.UpdatedAt
	if readTime("updated_at", run.UpdatedAt, &updated) == nil {
		s.UpdatedAt = utc(updated)
	}
	return s
}
