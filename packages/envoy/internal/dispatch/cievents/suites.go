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
	"github.com/sjawhar/envoy/internal/contracts"
)

// checkSuiteEffect is the check_suite handler's claim of a message in applied_deliveries.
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
//   - completed_attempt is the newest workflow-run attempt of the suite (ci_workflow_runs whose
//     check_suite_id is the suite's) that the record held when the intake stored the suite's
//     completed state, or saw it again; null while the suite is not stored completed. At an equal
//     second or a null start, it is how lane order decides whether a completion is current (D5).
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

// lockCheckSuites locks, for update, the held row of each check suite msgs name, in id order, so
// two batches that share suites take their locks in one order (plan D6).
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
	if _, err := tx.Exec(ctx, `select check_suite_id from ci_check_suites where check_suite_id = any($1)
		order by check_suite_id for update`, slices.Compact(ids)); err != nil {
		return fmt.Errorf("cievents: lock %d check suites: %w", len(ids), err)
	}
	return nil
}

// applyCheckSuite applies msg to the suite it names in tx. A message it cannot read is ErrPoison.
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
		next, completed := in.onto(held, found)
		if completed {
			newest, err := newestAttempt(ctx, tx, in.id)
			if err != nil {
				return Applied{}, err
			}
			if next.CompletedAttempt == nil || *next.CompletedAttempt < newest {
				next.CompletedAttempt = &newest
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

// newestAttempt is the newest workflow-run attempt the record holds whose own check_suite_id is
// suiteID, 1 where it holds none (plan D5).
func newestAttempt(ctx context.Context, tx pgx.Tx, suiteID int64) (int16, error) {
	var newest int16
	if err := tx.QueryRow(ctx, `select coalesce(max(run_attempt), 1)::smallint from ci_workflow_runs where check_suite_id = $1`,
		suiteID).Scan(&newest); err != nil {
		return 0, fmt.Errorf("cievents: read the newest attempt of check suite %d: %w", suiteID, err)
	}
	return newest, nil
}

// suiteState is GitHub's fields of a suite, every one of which check_suite owns (plan D4).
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

// suiteRow is a ci_check_suites row. A stub (Stub) holds no state of its suite, only the read facts
// of a repair answer about a suite the record lacked: its state's columns are null in the table and
// empty here.
type suiteRow struct {
	ID, RepositoryID int64
	Repo, HeadSHA    string
	suiteState
	CompletedAttempt  *int16
	BodyOmitted, Gone bool
	rowFacts
	Stub bool
	// CreatedAt is GitHub's created_at of the suite: the source time the lane's activation rule
	// reads for it (INFRA-7179 spec v26). A message that does not carry it keeps the held one.
	CreatedAt *time.Time
}

// suiteColumns are ci_check_suites's columns in suiteRow's order (values).
const suiteColumns = `check_suite_id, repository_id, repo, head_sha, app_id, app_slug, status, conclusion, head_branch,
	latest_check_runs_count, lists_pull_request, updated_at, completed_attempt, body_omitted, gone, first_stored_at,
	first_delivery_at, last_delivery_at, last_message_at, read_at, read_status, read_phase, stream_seq, stream_epoch, delivery,
	stub, ok_read_at, created_at`

// suiteSelect reads suiteColumns into suiteRow's order (scanTargets), a stub's null state as empty.
const suiteSelect = `check_suite_id, coalesce(repository_id, 0), repo, head_sha, coalesce(app_id, 0), coalesce(app_slug, ''),
	coalesce(status, ''), conclusion, head_branch, latest_check_runs_count, coalesce(lists_pull_request, false),
	coalesce(updated_at, 'epoch'), completed_attempt, body_omitted, gone, first_stored_at, first_delivery_at,
	last_delivery_at, last_message_at, read_at, read_status, read_phase, stream_seq, stream_epoch, delivery, stub, ok_read_at,
	created_at`

// upsertSuite writes a row whole; its last argument says whether the apply read the row for update
// (upsertRun says why).
const upsertSuite = `insert into ci_check_suites (` + suiteColumns + `)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21,
		$22, $23, $24, $25, $26, $27, $28)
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
		created_at = excluded.created_at
	where $29::boolean`

func (r *suiteRow) scanTargets() []any {
	return []any{&r.ID, &r.RepositoryID, &r.Repo, &r.HeadSHA, &r.AppID, &r.AppSlug, &r.Status, &r.Conclusion,
		&r.HeadBranch, &r.LatestRuns, &r.ListsPullRequest, &r.UpdatedAt, &r.CompletedAttempt, &r.BodyOmitted, &r.Gone,
		&r.FirstStoredAt, &r.FirstDeliveryAt, &r.LastDeliveryAt, &r.LastMessageAt, &r.ReadAt, &r.ReadStatus,
		&r.ReadPhase, &r.StreamSeq, &r.StreamEpoch, &r.Delivery, &r.Stub, &r.OKReadAt, &r.CreatedAt}
}

// values are the row's columns in suiteColumns' order; a stub's state columns are null.
func (r *suiteRow) values() []any {
	values := []any{r.ID, r.RepositoryID, r.Repo, r.HeadSHA, r.AppID, r.AppSlug, r.Status, r.Conclusion, r.HeadBranch,
		r.LatestRuns, r.ListsPullRequest, r.UpdatedAt, r.CompletedAttempt, r.BodyOmitted, r.Gone, r.FirstStoredAt,
		r.FirstDeliveryAt, r.LastDeliveryAt, r.LastMessageAt, r.ReadAt, r.ReadStatus, r.ReadPhase, r.StreamSeq,
		r.StreamEpoch, r.Delivery, r.Stub, r.OKReadAt, r.CreatedAt}
	if r.Stub {
		// repository_id, app_id, app_slug, status, lists_pull_request and updated_at.
		for _, i := range []int{1, 4, 5, 6, 10, 11} {
			values[i] = nil
		}
	}
	return values
}

// lockSuite reads suite id's row for update, and whether the record holds one.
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

// suiteServed is what a reader serves of a suite row, as a value two rows compare by.
type suiteServed struct {
	state             suiteState
	updatedAt         int64
	completedAttempt  int16
	bodyOmitted, gone bool
}

func (r *suiteRow) served() suiteServed {
	s := suiteServed{state: r.suiteState, updatedAt: r.UpdatedAt.UnixMicro(), bodyOmitted: r.BodyOmitted, gone: r.Gone}
	s.state.UpdatedAt = time.Time{}
	if r.CompletedAttempt != nil {
		s.completedAttempt = *r.CompletedAttempt
	}
	return s
}

// suiteRowsEqual reports whether two rows hold the same values, times compared as instants.
func suiteRowsEqual(a, b suiteRow) bool {
	return a.served() == b.served() && a.RepositoryID == b.RepositoryID && a.Repo == b.Repo && a.HeadSHA == b.HeadSHA &&
		factsEqual(a.rowFacts, b.rowFacts)
}

// factsEqual reports whether two rows' facts are the same, times compared as instants.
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

// incomingSuite is one check_suite message as the handler applies it.
type incomingSuite struct {
	id     int64
	repo   string // owner/repo, as the message spells it
	repoID int64  // 0 where the message names none
	sha    string
	marker bool   // a marker of a delivery whose body the lane left out
	fields object // the suite's members, nil where the message carries no state of it
	laneFacts
}

// incomingSuiteOf reads msg: a repair answer of one suite, a marker, or a GitHub delivery.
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
		if r.Status != 200 || r.TooLarge || len(r.Body) == 0 {
			return in, nil
		}
		var body object
		if err := json.Unmarshal(r.Body, &body); err != nil {
			return incomingSuite{}, fmt.Errorf("decode GitHub's answer: %w", err)
		}
		if repository, _, err := body.object("repository"); err == nil && repository != nil {
			_ = repository.number("id", &in.repoID)
		}
		return in.withSuite(body, r.ObjectID)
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

// withSuite takes the suite's id and head from suite, a check suite object as GitHub's delivery and
// REST answer carry it, and keeps its members as the message's state. A repair answer's object must
// be of the suite the answer names (want, 0 for none).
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

// onto is the row the message leaves of held (found false: no row), and whether the row then holds
// a completed state the message stored or observed again, whose completed_attempt the apply sets. A
// read answer with no body about a suite the record lacks leaves a stub of its read facts; a
// delivery, a marker or an answer with a body replaces a stub whole.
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
	}
	switch order {
	case cievidence.Newer:
		next.suiteState = state
		next.CompletedAttempt = nil
		// While the suite is body_omitted, its position stays at or after the marker's.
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

// mergeSuite is held with the members suite carries (plan D4): a member's value replaces it, an
// explicit null clears it, and a member suite does not carry leaves it.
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
