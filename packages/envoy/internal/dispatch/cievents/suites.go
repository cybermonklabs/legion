package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const checkSuiteEffect = "ci_check_suite"

func init() { Register(CheckSuiteHandler()) }

// CheckSuiteHandler is the handler of check_suite messages, version 2, effect ci_check_suite: a
// GitHub delivery of a check suite, a marker standing for one whose body the lane left out, or a
// repair or backfill answer of one suite (GET /repos/{o}/{r}/check-suites/{id}). It keeps one
// ci_check_suites row a suite, keyed by GitHub's check-suite id (plan D3, D4, D5, D7):
//
//   - The suite's state (the fields check_suite owns: its App, status, conclusion, head branch,
//     latest_check_runs_count, whether it lists a pull request, and updated_at) moves only where
//     the incoming state is newer by GitHub's updated_at, then status rank (compareUpdates), a
//     repair answer included; arrival orders nothing.
//   - A payload's explicit null clears a stored value; a member it does not carry keeps it.
//   - An answer of a targeted read keeps the attempt the read can prove. For deliveries and legacy
//     answers, completed_attempt records the newest workflow-run attempt known when the intake
//     stored or confirmed the completion. At an equal second or with no start time, it orders the
//     completion against that attempt (D5).
//   - A marker stores the suite body_omitted; a read answer with a body begun after the marker
//     clears it. GitHub's 404 or 410 to the suite's own read marks it gone; a delivery or a 200
//     answer clears it.
//   - Every message writes the suite's facts by facts.go's rules (laneFacts, rowFacts), as every
//     kind's handler does.
//   - A read answer with no body about a suite the record lacks leaves a stub row of its read
//     facts, so the repair waits before it reads the suite again; a delivery, a marker or an answer
//     with a body replaces a stub whole, with no order against it.
//
// Version 2 adds the stub rows, which it derives from no stored row.
func CheckSuiteHandler() Handler {
	return Handler{Kind: contracts.GithubCheckSuite, Effect: checkSuiteEffect, Version: 2, Apply: applyCheckSuite, Lock: lockCheckSuites}
}

func lockCheckSuites(ctx context.Context, tx pgx.Tx, msgs []Message) error {
	ids := make([]int64, 0, len(msgs))
	for _, msg := range msgs {
		if in, err := incomingSuiteOf(msg); err == nil {
			ids = append(ids, in.id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	slices.Sort(ids)
	if err := lockCheckSuiteRows(ctx, tx, slices.Compact(ids)); err != nil {
		return fmt.Errorf("cievents: lock %d check suites: %w", len(ids), err)
	}
	return nil
}

func lockCheckSuiteRows(ctx context.Context, tx pgx.Tx, ids []int64) error {
	return store.ExecLockWait(ctx, tx, `select check_suite_id from ci_check_suites where check_suite_id = any($1)
		order by check_suite_id for update`, ids)
}

func applyCheckSuite(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
	in, err := incomingSuiteOf(msg)
	if err != nil {
		return Applied{}, fmt.Errorf("%w: %s %d: %w", ErrPoison, msg.Subject, msg.StreamSeq, err)
	}
	for range 2 {
		held, found, err := lockSuite(ctx, tx, in.id)
		if err != nil {
			return Applied{}, err
		}
		if in.repairAttempt > 0 && found && (!strings.EqualFold(held.Repo, in.repo) || held.HeadSHA != in.sha ||
			(held.AppID > 0 && in.repairAppID > 0 && held.AppID != in.repairAppID)) {
			return Applied{}, nil
		}
		next, completed := in.onto(held, found)
		if completed || in.repairAttempt > 0 {
			newest, err := newestAttempt(ctx, tx, in.id)
			if err != nil {
				return Applied{}, err
			}
			if in.repairAttempt > 0 && in.repairAttempt < newest {
				return Applied{}, nil
			}
			if completed {
				switch {
				case in.repairAttempt > 0:
					next.CompletedAttempt, next.RepairAttempt = &in.repairAttempt, &in.repairAttempt
				case next.RepairAttempt == nil && (next.CompletedAttempt == nil || *next.CompletedAttempt < newest):
					next.CompletedAttempt = &newest
				}
			}
		}
		applied := Applied{Repo: strings.ToLower(next.Repo), SHA: next.HeadSHA, Changed: !found || next.served() != held.served()}
		if found && suiteRowsEqual(*next, held) {
			return applied, nil
		}
		tag, err := tx.Exec(ctx, upsertSuite, append(next.values(), found)...)
		if err != nil {
			return Applied{}, fmt.Errorf("cievents: store check suite %d: %w", in.id, err)
		}
		if tag.RowsAffected() == 1 {
			applied.evidenceChanged = !applied.Changed
			return applied, nil
		}
	}
	return Applied{}, fmt.Errorf("cievents: check suite %d was inserted under its apply twice", in.id)
}

func newestAttempt(ctx context.Context, tx pgx.Tx, suiteID int64) (int16, error) {
	var newest int16
	if err := tx.QueryRow(ctx, `select coalesce(max(run_attempt), 1)::smallint from ci_workflow_runs where check_suite_id = $1`,
		suiteID).Scan(&newest); err != nil {
		return 0, fmt.Errorf("cievents: read the newest attempt of check suite %d: %w", suiteID, err)
	}
	return newest, nil
}

type suiteState struct {
	AppID            int64
	AppSlug          string
	Status           string
	Conclusion       string
	HeadBranch       string
	LatestRuns       int32
	ListsPullRequest bool
	UpdatedAt        time.Time
}

type suiteRow struct {
	ID, RepositoryID int64
	Repo, HeadSHA    string
	suiteState
	CompletedAttempt  *int16
	BodyOmitted, Gone bool
	rowFacts
	Stub          bool
	CreatedAt     *time.Time
	RepairAttempt *int16
}

const suiteColumns = `check_suite_id, repository_id, repo, head_sha, app_id, app_slug, status, conclusion, head_branch,
	latest_check_runs_count, lists_pull_request, updated_at, completed_attempt, body_omitted, gone, first_stored_at,
	first_delivery_at, last_delivery_at, last_message_at, read_at, read_status, read_phase, stream_seq, stream_epoch, delivery,
	stub, ok_read_at, created_at, repair_attempt`

const suiteSelect = `check_suite_id, coalesce(repository_id, 0), repo, head_sha, coalesce(app_id, 0), coalesce(app_slug, ''),
	coalesce(status, ''), conclusion, head_branch, latest_check_runs_count, coalesce(lists_pull_request, false),
	coalesce(updated_at, 'epoch'), completed_attempt, body_omitted, gone, first_stored_at, first_delivery_at,
	last_delivery_at, last_message_at, read_at, read_status, read_phase, stream_seq, stream_epoch, delivery, stub, ok_read_at,
	created_at, repair_attempt`

const upsertSuite = `insert into ci_check_suites (` + suiteColumns + `)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21,
		$22, $23, $24, $25, $26, $27, $28, $29)
	on conflict (check_suite_id) do update set repository_id = excluded.repository_id, repo = excluded.repo,
		head_sha = excluded.head_sha, app_id = excluded.app_id, app_slug = excluded.app_slug,
		status = excluded.status, conclusion = excluded.conclusion, head_branch = excluded.head_branch,
		latest_check_runs_count = excluded.latest_check_runs_count, lists_pull_request = excluded.lists_pull_request,
		updated_at = excluded.updated_at, completed_attempt = excluded.completed_attempt,
		body_omitted = excluded.body_omitted, gone = excluded.gone, first_stored_at = excluded.first_stored_at,
		first_delivery_at = excluded.first_delivery_at, last_delivery_at = excluded.last_delivery_at,
		last_message_at = excluded.last_message_at, read_at = excluded.read_at, read_status = excluded.read_status,
		read_phase = excluded.read_phase, stream_seq = excluded.stream_seq, stream_epoch = excluded.stream_epoch,
		delivery = excluded.delivery, stub = excluded.stub, ok_read_at = excluded.ok_read_at,
		created_at = excluded.created_at, repair_attempt = excluded.repair_attempt
	where $30::boolean`

func (r *suiteRow) scanTargets() []any {
	return []any{&r.ID, &r.RepositoryID, &r.Repo, &r.HeadSHA, &r.AppID, &r.AppSlug, &r.Status, &r.Conclusion,
		&r.HeadBranch, &r.LatestRuns, &r.ListsPullRequest, &r.UpdatedAt, &r.CompletedAttempt, &r.BodyOmitted, &r.Gone,
		&r.FirstStoredAt, &r.FirstDeliveryAt, &r.LastDeliveryAt, &r.LastMessageAt, &r.ReadAt, &r.ReadStatus,
		&r.ReadPhase, &r.StreamSeq, &r.StreamEpoch, &r.Delivery, &r.Stub, &r.OKReadAt, &r.CreatedAt, &r.RepairAttempt}
}

func (r *suiteRow) values() []any {
	values := []any{r.ID, r.RepositoryID, r.Repo, r.HeadSHA, r.AppID, r.AppSlug, r.Status, r.Conclusion, r.HeadBranch,
		r.LatestRuns, r.ListsPullRequest, r.UpdatedAt, r.CompletedAttempt, r.BodyOmitted, r.Gone, r.FirstStoredAt,
		r.FirstDeliveryAt, r.LastDeliveryAt, r.LastMessageAt, r.ReadAt, r.ReadStatus, r.ReadPhase, r.StreamSeq,
		r.StreamEpoch, r.Delivery, r.Stub, r.OKReadAt, r.CreatedAt, r.RepairAttempt}
	if r.Stub {
		for _, i := range []int{1, 4, 5, 6, 10, 11} {
			values[i] = nil
		}
	}
	return values
}

func lockSuite(ctx context.Context, tx pgx.Tx, id int64) (suiteRow, bool, error) {
	var r suiteRow
	err := tx.QueryRow(ctx, `select `+suiteSelect+` from ci_check_suites where check_suite_id = $1 for update`, id).Scan(r.scanTargets()...)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return suiteRow{}, false, nil
	case err != nil:
		return suiteRow{}, false, fmt.Errorf("cievents: read check suite %d for update: %w", id, err)
	}
	return r, true, nil
}

type suiteServed struct {
	state             suiteState
	updatedAt         int64
	completedAttempt  int16
	repairAttempt     int16
	bodyOmitted, gone bool
}

func (r *suiteRow) served() suiteServed {
	s := suiteServed{state: r.suiteState, updatedAt: r.UpdatedAt.UnixMicro(), bodyOmitted: r.BodyOmitted, gone: r.Gone}
	s.state.UpdatedAt = time.Time{}
	if r.CompletedAttempt != nil {
		s.completedAttempt = *r.CompletedAttempt
	}
	if r.RepairAttempt != nil {
		s.repairAttempt = *r.RepairAttempt
	}
	return s
}

func suiteRowsEqual(a, b suiteRow) bool {
	return a.served() == b.served() && a.RepositoryID == b.RepositoryID && a.Repo == b.Repo && a.HeadSHA == b.HeadSHA &&
		factsEqual(a.rowFacts, b.rowFacts)
}

func factsEqual(a, b rowFacts) bool {
	return a.FirstStoredAt.Equal(b.FirstStoredAt) && instant(a.FirstDeliveryAt) == instant(b.FirstDeliveryAt) &&
		instant(a.LastDeliveryAt) == instant(b.LastDeliveryAt) && a.LastMessageAt.Equal(b.LastMessageAt) &&
		instant(a.ReadAt) == instant(b.ReadAt) && deref32(a.ReadStatus) == deref32(b.ReadStatus) &&
		derefText(a.ReadPhase) == derefText(b.ReadPhase) && instant(a.OKReadAt) == instant(b.OKReadAt) &&
		a.StreamSeq == b.StreamSeq && a.StreamEpoch == b.StreamEpoch && a.Delivery == b.Delivery
}

func deref32(p *int32) int64 {
	if p == nil {
		return -1
	}
	return int64(*p)
}

func derefText(p *string) string {
	if p == nil {
		return "\x00null"
	}
	return *p
}

type incomingSuite struct {
	id            int64
	repo          string
	repoID        int64
	sha           string
	marker        bool
	fields        object
	repairAttempt int16
	repairAppID   int64
	laneFacts
}

func incomingSuiteOf(msg Message) (incomingSuite, error) {
	in := incomingSuite{laneFacts: laneFactsOf(msg)}
	if r := msg.Repair; r != nil {
		if !r.IsRead() {
			return incomingSuite{}, errors.New("a replay reaches its handler as the delivery it stands for")
		}
		if r.Kind != contracts.GithubCheckSuite || r.ObjectID <= 0 {
			return incomingSuite{}, fmt.Errorf("the answer names %s %d, no check suite", r.Kind, r.ObjectID)
		}
		in.id, in.repo, in.sha = r.ObjectID, clean(r.Repo), clean(r.HeadSHA)
		if r.Attempt > 0 && (r.Need == workflowCompletionNeed || r.Need == missingCheckSuiteNeed) {
			if r.Attempt > math.MaxInt16 {
				return incomingSuite{}, fmt.Errorf("the suite answer names attempt %d, which exceeds %d", r.Attempt, math.MaxInt16)
			}
			in.repairAttempt = int16(r.Attempt)
		}
		if r.Status != 200 || r.TooLarge || len(r.Body) == 0 {
			return in, nil
		}
		if in.repairAttempt > 0 {
			in.id, in.sha = 0, ""
		}
		in, err := in.withReadBody(r.Body, r.ObjectID)
		if err != nil || in.repairAttempt == 0 {
			return in, err
		}
		in.repairAppID = mergeSuite(suiteState{}, in.fields).AppID
		if in.sha == "" || in.sha != r.HeadSHA || in.repairAppID <= 0 ||
			(r.Need == workflowCompletionNeed && !isActionsApp(in.repairAppID)) {
			return incomingSuite{}, errors.New("the targeted suite answer does not match its requested identity")
		}
		return in, nil
	}
	var top object
	if err := json.Unmarshal([]byte(msg.Envelope.Payload), &top); err != nil {
		return incomingSuite{}, fmt.Errorf("decode the payload: %w", err)
	}
	if _, ok := top["body_omitted"]; ok {
		var marker contracts.GithubCIMarker
		if err := json.Unmarshal([]byte(msg.Envelope.Payload), &marker); err != nil {
			return incomingSuite{}, fmt.Errorf("decode the marker: %w", err)
		}
		id, err := strconv.ParseInt(marker.ObjectID, 10, 64)
		if err != nil || id <= 0 || !strings.Contains(marker.Repository, "/") {
			return incomingSuite{}, fmt.Errorf("the marker names check suite %q of %q", marker.ObjectID, marker.Repository)
		}
		in.id, in.repo, in.sha, in.marker = id, clean(marker.Repository), clean(marker.HeadSHA), true
		return in, nil
	}
	suite, ok, err := top.object("check_suite")
	if err != nil || !ok || suite == nil {
		return incomingSuite{}, fmt.Errorf("the payload holds no check_suite object: %v", err)
	}
	repository, _, err := top.object("repository")
	if err != nil {
		return incomingSuite{}, fmt.Errorf("the payload's repository: %w", err)
	}
	if err := repository.number("id", &in.repoID); err != nil {
		return incomingSuite{}, err
	}
	if err := repository.text("full_name", &in.repo); err != nil {
		return incomingSuite{}, err
	}
	if in.repo == "" {
		return incomingSuite{}, errors.New("the payload names no repository")
	}
	return in.withSuite(suite, 0)
}

func (in incomingSuite) withReadBody(raw json.RawMessage, want int64) (incomingSuite, error) {
	var body object
	if err := json.Unmarshal(raw, &body); err != nil {
		return incomingSuite{}, fmt.Errorf("decode GitHub's answer: %w", err)
	}
	if repository, _, err := body.object("repository"); err == nil && repository != nil {
		_ = repository.number("id", &in.repoID)
	}
	return in.withSuite(body, want)
}

func (in incomingSuite) withSuite(suite object, want int64) (incomingSuite, error) {
	if err := suite.number("id", &in.id); err != nil {
		return incomingSuite{}, err
	}
	if in.id <= 0 || want != 0 && in.id != want {
		return incomingSuite{}, fmt.Errorf("the check suite has the id %d, want %d", in.id, want)
	}
	if err := suite.text("head_sha", &in.sha); err != nil {
		return incomingSuite{}, err
	}
	in.fields = suite
	return in, nil
}

func (in incomingSuite) onto(held suiteRow, found bool) (*suiteRow, bool) {
	next := held
	if !found {
		next = suiteRow{ID: in.id, RepositoryID: in.repoID, Repo: in.repo, HeadSHA: in.sha, rowFacts: in.newRowFacts()}
		if in.fields == nil && !in.marker {
			next.Stub = true
			in.observe(&next.rowFacts, true)
		}
	}
	if in.fields != nil || in.marker {
		next.Stub = false
	}
	if next.RepositoryID == 0 {
		next.RepositoryID = in.repoID
	}
	if next.HeadSHA == "" {
		next.HeadSHA = in.sha
	}
	if gone, keep := in.note(&next.rowFacts); !keep {
		next.Gone = gone
	}
	if in.fields != nil && next.BodyOmitted && in.readsAfterMarker(held.rowFacts) {
		next.BodyOmitted = false
	}
	if in.fields != nil {
		var created *time.Time
		if in.fields.time("created_at", &created) == nil && created != nil {
			next.CreatedAt = created
		}
	}
	switch {
	case in.marker:
		next.BodyOmitted = true
		in.observe(&next.rowFacts, !found)
		return &next, false
	case in.fields == nil:
		return &next, false
	}
	state := mergeSuite(held.suiteState, in.fields)
	order := cievidence.Newer
	if found && held.Status != "" {
		order = compareUpdates(held.UpdatedAt, held.Status, state.UpdatedAt, state.Status)
		if order == cievidence.Equal && held.RepairAttempt != nil && in.repairAttempt > *held.RepairAttempt {
			order = cievidence.Newer
		}
	}
	switch order {
	case cievidence.Newer:
		next.suiteState = state
		next.CompletedAttempt, next.RepairAttempt = nil, nil
		in.observe(&next.rowFacts, !next.BodyOmitted)
		return &next, state.Status == statusCompleted
	case cievidence.Equal:
		if in.read == nil {
			in.observe(&next.rowFacts, false)
		}
		return &next, held.Status == statusCompleted
	default:
		return &next, false
	}
}

func mergeSuite(held suiteState, suite object) suiteState {
	s := held
	_ = suite.text("status", &s.Status)
	_ = suite.text("conclusion", &s.Conclusion)
	_ = suite.text("head_branch", &s.HeadBranch)
	count := int64(s.LatestRuns)
	if suite.number("latest_check_runs_count", &count) == nil {
		s.LatestRuns = int32(count)
	}
	if app, present, _ := suite.object("app"); present {
		if app == nil {
			s.AppID, s.AppSlug = 0, ""
		}
		_ = app.number("id", &s.AppID)
		_ = app.text("slug", &s.AppSlug)
	}
	if raw, ok := suite["pull_requests"]; ok {
		var listed []json.RawMessage
		_ = json.Unmarshal(raw, &listed)
		s.ListsPullRequest = len(listed) > 0
	}
	updated := &s.UpdatedAt
	if suite.time("updated_at", &updated) == nil {
		s.UpdatedAt = utc(updated)
	}
	return s
}
