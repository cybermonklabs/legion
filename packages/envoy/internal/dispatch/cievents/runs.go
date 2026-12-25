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
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const checkRunEffect = "ci_check_run"

func init() { Register(CheckRunHandler()) }

// CheckRunHandler is the handler of check_run messages, version 2, effect ci_check_run: a GitHub
// delivery of a check run, a marker standing for one whose body the lane left out, or a repair or
// backfill answer of one run. It keeps one ci_check_runs row a run, keyed by GitHub's check-run id
// (plan D3, D4, D6, D7, D8):
//
//   - The run's state (GitHub's fields of it) moves only where cievidence.CompareRun says the
//     incoming state is newer, computed in Go on the row read for update; a repair answer is
//     ordered as a read answer with its boundary, the stream's (epoch, sequence) when its read
//     began, and settles the run only where no delivery published after that boundary holds the
//     state it differs from (D19). Two completed deliveries that differ leave the run unresolved
//     from the second message's publish time; a read answer that settles it takes its state.
//   - A payload's explicit null clears a stored value; a member it does not carry keeps it. The
//     output's title and summary are cut together to 2,000 characters (cievidence.CutOutput),
//     and every string loses its U+0000 bytes before it is written. A byte that is not UTF-8
//     reaches the handler already written as U+FFFD by Go's JSON decoding, and is stored so.
//   - A marker stores the run body_omitted; a read answer begun after the marker clears it.
//   - Every message writes the run's facts: first_stored_at on insert, last_message_at, a GitHub
//     delivery's first and last delivery times, and a repair answer's read time, status and phase.
//     GitHub's 404 or 410 to the run's own read marks it gone; a delivery or a 200 answer clears it.
//   - A read answer with no body (a failed read, or one past the hub's payload) about a run the
//     record lacks leaves a stub row of its read facts, so the repair waits before it reads the run
//     again; a delivery, a marker or an answer with a body replaces a stub whole, with no order
//     against it. A suite's runs listing writes the attempt it listed (listed_attempt), which
//     places the run in that attempt for the suite's count.
//
// The row's stream position (stream_epoch, stream_seq) is where the run's state was last observed:
// the newest delivery that gave or confirmed it (a replay keeps the parked message's own position,
// Message.Replayed), or the boundary of the read answer it was taken from; while the run is
// body_omitted, never before the marker's. delivery is the claim of the message that set it. The
// read point (read_boundary, read_boundary_epoch, read_boundary_at) is the newest read answer that
// took the state or found it equal.
//
// Version 2 adds the stub rows and the listing's attempt, which it derives from no stored row: the
// repair reads the rows stored before it through ci_repair_needs as they stand.
func CheckRunHandler() Handler {
	return Handler{Kind: contracts.GithubCheckRun, Effect: checkRunEffect, Version: 2, Apply: applyCheckRun, Lock: lockCheckRuns,
		Head: checkRunHead}
}

func checkRunHead(msg Message) (Target, bool) {
	in, err := incomingOf(msg)
	return Target{Repo: in.repo, RepoID: in.repoID, SHA: in.sha, Object: in.id}, err == nil
}

func lockCheckRuns(ctx context.Context, tx pgx.Tx, msgs []Message) error {
	ids := make([]int64, 0, len(msgs))
	for _, msg := range msgs {
		if in, err := incomingOf(msg); err == nil {
			ids = append(ids, in.id)
		}
		if r, ok := parkedRead(msg); ok && r.Kind == contracts.GithubCheckRun {
			ids = append(ids, r.ObjectID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	slices.Sort(ids)
	if err := lockCheckRunRows(ctx, tx, slices.Compact(ids)); err != nil {
		return fmt.Errorf("cievents: lock %d check runs: %w", len(ids), err)
	}
	return nil
}

func lockCheckRunRows(ctx context.Context, tx pgx.Tx, ids []int64) error {
	return store.ExecLockWait(ctx, tx, `select check_run_id from ci_check_runs where check_run_id = any($1)
		order by check_run_id for update`, ids)
}

func applyCheckRun(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
	in, err := incomingOf(msg)
	if err != nil {
		return Applied{}, fmt.Errorf("%w: %s %d: %w", ErrPoison, msg.Subject, msg.StreamSeq, err)
	}
	for range 2 {
		held, found, err := lockRun(ctx, tx, in.id)
		if err != nil {
			return Applied{}, err
		}
		next, changed := in.onto(held, found)
		if next == nil {
			return Applied{Repo: strings.ToLower(in.repo), SHA: in.sha}, nil
		}
		applied := Applied{Repo: strings.ToLower(next.Repo), SHA: next.HeadSHA, Changed: changed}
		if found && *next == held {
			return applied, nil
		}
		tag, err := tx.Exec(ctx, upsertRun, append(next.values(), found)...)
		if err != nil {
			return Applied{}, fmt.Errorf("cievents: store check run %d: %w", in.id, err)
		}
		if tag.RowsAffected() == 1 {
			applied.evidenceChanged = !applied.Changed
			return applied, nil
		}
	}
	return Applied{}, fmt.Errorf("cievents: check run %d was inserted under its apply twice", in.id)
}

type runState struct {
	Name          string
	AppID         int64
	AppSlug       string
	CheckSuiteID  int64
	Status        string
	Conclusion    string
	StartedAt     *time.Time
	CompletedAt   *time.Time
	HTMLURL       string
	OutputTitle   string
	OutputSummary string
}

type runRow struct {
	ID, RepositoryID int64
	Repo, HeadSHA    string
	runState
	rowFacts
	Unresolved                      bool
	UnresolvedAt                    *time.Time
	BodyOmitted, Gone               bool
	ReadBoundary, ReadBoundaryEpoch *int64
	ReadBoundaryAt                  *time.Time
	Stub                            bool
	ListedAttempt                   *int16
	SuiteCreatedAt                  *time.Time
}

const runColumns = `check_run_id, repository_id, repo, head_sha, name, app_id, app_slug, check_suite_id, status,
	conclusion, started_at, completed_at, html_url, output_title, output_summary,
	unresolved, unresolved_at, body_omitted, gone, first_stored_at, first_delivery_at, last_delivery_at,
	last_message_at, read_at, read_status, read_phase, read_boundary, read_boundary_epoch, read_boundary_at,
	stream_seq, stream_epoch, delivery, stub, listed_attempt, check_suite_created_at`

const runSelect = `check_run_id, coalesce(repository_id, 0), repo, head_sha, coalesce(name, ''), coalesce(app_id, 0),
	coalesce(app_slug, ''), coalesce(check_suite_id, 0), coalesce(status, ''), conclusion, started_at, completed_at,
	coalesce(html_url, ''), output_title, output_summary, unresolved, unresolved_at,
	body_omitted, gone, first_stored_at, first_delivery_at, last_delivery_at, last_message_at, read_at, read_status,
	read_phase, read_boundary, read_boundary_epoch, read_boundary_at, stream_seq, stream_epoch, delivery, stub,
	listed_attempt, check_suite_created_at`

const upsertRun = `insert into ci_check_runs (` + runColumns + `)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21,
		$22, $23, $24, $25, $26, $27, $28, $29, $30, $31, $32, $33, $34, $35)
	on conflict (check_run_id) do update set repository_id = excluded.repository_id, repo = excluded.repo,
		head_sha = excluded.head_sha, name = excluded.name, app_id = excluded.app_id, app_slug = excluded.app_slug,
		check_suite_id = excluded.check_suite_id, status = excluded.status, conclusion = excluded.conclusion,
		started_at = excluded.started_at, completed_at = excluded.completed_at, html_url = excluded.html_url,
		output_title = excluded.output_title, output_summary = excluded.output_summary,
		unresolved = excluded.unresolved, unresolved_at = excluded.unresolved_at,
		body_omitted = excluded.body_omitted, gone = excluded.gone, first_stored_at = excluded.first_stored_at,
		first_delivery_at = excluded.first_delivery_at, last_delivery_at = excluded.last_delivery_at,
		last_message_at = excluded.last_message_at, read_at = excluded.read_at, read_status = excluded.read_status,
		read_phase = excluded.read_phase, read_boundary = excluded.read_boundary,
		read_boundary_epoch = excluded.read_boundary_epoch, read_boundary_at = excluded.read_boundary_at,
		stream_seq = excluded.stream_seq, stream_epoch = excluded.stream_epoch, delivery = excluded.delivery,
		stub = excluded.stub, listed_attempt = excluded.listed_attempt,
		check_suite_created_at = excluded.check_suite_created_at
	where $36::boolean`

func (r *runRow) scanTargets() []any {
	return []any{&r.ID, &r.RepositoryID, &r.Repo, &r.HeadSHA, &r.Name, &r.AppID, &r.AppSlug, &r.CheckSuiteID,
		&r.Status, &r.Conclusion, &r.StartedAt, &r.CompletedAt, &r.HTMLURL, &r.OutputTitle, &r.OutputSummary,
		&r.Unresolved, &r.UnresolvedAt, &r.BodyOmitted, &r.Gone, &r.FirstStoredAt, &r.FirstDeliveryAt,
		&r.LastDeliveryAt, &r.LastMessageAt, &r.ReadAt, &r.ReadStatus, &r.ReadPhase, &r.ReadBoundary,
		&r.ReadBoundaryEpoch, &r.ReadBoundaryAt, &r.StreamSeq, &r.StreamEpoch, &r.Delivery, &r.Stub, &r.ListedAttempt,
		&r.SuiteCreatedAt}
}

func (r *runRow) values() []any {
	values := []any{r.ID, r.RepositoryID, r.Repo, r.HeadSHA, r.Name, r.AppID, r.AppSlug, r.CheckSuiteID,
		r.Status, r.Conclusion, r.StartedAt, r.CompletedAt, r.HTMLURL, r.OutputTitle, r.OutputSummary,
		r.Unresolved, r.UnresolvedAt, r.BodyOmitted, r.Gone, r.FirstStoredAt, r.FirstDeliveryAt,
		r.LastDeliveryAt, r.LastMessageAt, r.ReadAt, r.ReadStatus, r.ReadPhase, r.ReadBoundary,
		r.ReadBoundaryEpoch, r.ReadBoundaryAt, r.StreamSeq, r.StreamEpoch, r.Delivery, r.Stub, r.ListedAttempt,
		r.SuiteCreatedAt}
	if r.Stub {
		for _, i := range []int{1, 4, 5, 6, 7, 8, 12} {
			values[i] = nil
		}
	}
	return values
}

func lockRun(ctx context.Context, tx pgx.Tx, id int64) (runRow, bool, error) {
	var r runRow
	err := tx.QueryRow(ctx, `select `+runSelect+` from ci_check_runs where check_run_id = $1 for update`, id).Scan(r.scanTargets()...)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return runRow{}, false, nil
	case err != nil:
		return runRow{}, false, fmt.Errorf("cievents: read check run %d for update: %w", id, err)
	}
	return r, true, nil
}

func (r *runRow) checkRun() cievidence.CheckRun {
	run := cievidence.CheckRun{
		ID: r.ID, AppID: r.AppID, AppSlug: r.AppSlug, Name: r.Name, Status: cievidence.RunStatus(r.Status),
		Conclusion: cievidence.Conclusion(r.Conclusion), StartedAt: utc(r.StartedAt), CompletedAt: utc(r.CompletedAt),
		URL: r.HTMLURL, CheckSuiteID: r.CheckSuiteID, Output: cievidence.Output{Title: r.OutputTitle, Summary: r.OutputSummary},
		Unresolved: r.Unresolved, Seq: uint64(r.StreamSeq), Epoch: r.StreamEpoch,
	}
	if r.ReadBoundary != nil {
		point := cievidence.ReadPoint{Boundary: uint64(*r.ReadBoundary), ReadAt: utc(r.ReadBoundaryAt)}
		if r.ReadBoundaryEpoch != nil {
			point.BoundaryEpoch = *r.ReadBoundaryEpoch
		}
		run.Read = &point
	}
	return run
}

type served struct {
	name, appSlug, status, conclusion, url, title, summary string
	appID, suiteID                                         int64
	startedAt, completedAt                                 int64
	unresolved, bodyOmitted, gone                          bool
	listed                                                 int16
}

func (r *runRow) served() served {
	return served{
		name: r.Name, appSlug: r.AppSlug, status: r.Status, conclusion: r.Conclusion, url: r.HTMLURL,
		title: r.OutputTitle, summary: r.OutputSummary,
		appID: r.AppID, suiteID: r.CheckSuiteID, startedAt: instant(r.StartedAt), completedAt: instant(r.CompletedAt),
		unresolved: r.Unresolved, bodyOmitted: r.BodyOmitted, gone: r.Gone, listed: listedOf(r.ListedAttempt),
	}
}

func listedOf(listed *int16) int16 {
	if listed == nil {
		return 0
	}
	return *listed
}

type incoming struct {
	laneFacts
	id     int64
	repo   string
	repoID int64
	sha    string

	marker bool
	fields object
	listed int16
}

func incomingOf(msg Message) (incoming, error) {
	in := incoming{laneFacts: laneFactsOf(msg)}
	if r := msg.Repair; r != nil {
		return in.ofRepair(r)
	}
	var top object
	if err := json.Unmarshal([]byte(msg.Envelope.Payload), &top); err != nil {
		return incoming{}, fmt.Errorf("decode the payload: %w", err)
	}
	if _, ok := top["body_omitted"]; ok {
		return in.ofMarker(msg.Envelope.Payload)
	}
	if _, ok := top["check_run"]; !ok {
		return incoming{}, errors.New("the payload holds no check_run")
	}
	checkRun, ok, err := top.object("check_run")
	if err != nil || !ok {
		return incoming{}, fmt.Errorf("the payload's check_run is no object: %w", err)
	}
	repository, _, err := top.object("repository")
	if err != nil {
		return incoming{}, fmt.Errorf("the payload's repository: %w", err)
	}
	if err := repository.number("id", &in.repoID); err != nil {
		return incoming{}, err
	}
	if err := repository.text("full_name", &in.repo); err != nil {
		return incoming{}, err
	}
	if in.repo == "" {
		return incoming{}, errors.New("the payload names no repository")
	}
	return in.withRun(checkRun, 0)
}

func (in incoming) ofRepair(r *contracts.CIRepair) (incoming, error) {
	if !r.IsRead() {
		return incoming{}, errors.New("a replay reaches its handler as the delivery it stands for, never as a repair message")
	}
	if r.Kind != contracts.GithubCheckRun || r.ObjectID <= 0 {
		return incoming{}, fmt.Errorf("the answer names %s %d, no check run", r.Kind, r.ObjectID)
	}
	in.id, in.repo, in.sha = r.ObjectID, clean(r.Repo), clean(r.HeadSHA)
	if r.Status != 200 || r.TooLarge || len(r.Body) == 0 {
		return in, nil
	}
	var body object
	if err := json.Unmarshal(r.Body, &body); err != nil {
		return incoming{}, fmt.Errorf("decode GitHub's answer: %w", err)
	}
	if r.Attempt > 0 && r.Attempt <= math.MaxInt16 {
		in.listed = int16(r.Attempt)
	}
	return in.withRun(body, r.ObjectID)
}

func (in incoming) ofMarker(payload string) (incoming, error) {
	var marker contracts.GithubCIMarker
	if err := json.Unmarshal([]byte(payload), &marker); err != nil {
		return incoming{}, fmt.Errorf("decode the marker: %w", err)
	}
	id, err := strconv.ParseInt(marker.ObjectID, 10, 64)
	if err != nil || id <= 0 || !strings.Contains(marker.Repository, "/") {
		return incoming{}, fmt.Errorf("the marker names check run %q of %q", marker.ObjectID, marker.Repository)
	}
	in.id, in.repo, in.sha, in.marker = id, clean(marker.Repository), clean(marker.HeadSHA), true
	in.repoID = markerRepositoryID(marker.RepositoryID)
	return in, nil
}

func markerRepositoryID(text string) int64 {
	id, err := strconv.ParseInt(text, 10, 64)
	if err != nil || id < 0 {
		return 0
	}
	return id
}

func (in incoming) withRun(checkRun object, want int64) (incoming, error) {
	if err := checkRun.number("id", &in.id); err != nil {
		return incoming{}, err
	}
	if in.id <= 0 || want != 0 && in.id != want {
		return incoming{}, fmt.Errorf("the check run has the id %d, want %d", in.id, want)
	}
	sha := in.sha
	if err := checkRun.text("head_sha", &sha); err != nil {
		return incoming{}, err
	}
	in.sha, in.fields = sha, checkRun
	return in, nil
}

func (in incoming) onto(held runRow, found bool) (*runRow, bool) {
	next := held
	if !found {
		next = runRow{ID: in.id, RepositoryID: in.repoID, Repo: in.repo, HeadSHA: in.sha, rowFacts: in.newRowFacts()}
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
	if in.listed > 0 && (next.ListedAttempt == nil || *next.ListedAttempt < in.listed) {
		next.ListedAttempt = new(in.listed)
	}
	if gone, keep := in.note(&next.rowFacts); !keep {
		next.Gone = gone
	}
	if in.fields != nil && next.BodyOmitted && in.readsAfterMarker(held.rowFacts) {
		next.BodyOmitted = false
	}

	switch {
	case in.marker:
		next.BodyOmitted = true
		in.observe(&next.rowFacts, !found)
	case in.fields != nil:
		state := merge(held.runState, in.fields)
		if !found || held.Status == "" {
			in.takeState(&next, state)
			break
		}
		incomingRun := (&runRow{ID: in.id, runState: state, rowFacts: rowFacts{StreamSeq: in.seq, StreamEpoch: in.epoch}}).checkRun()
		incomingRun.Read = in.read
		order := cievidence.CompareRun(held.checkRun(), incomingRun)
		if order == cievidence.Newer && in.read != nil && held.ReadBoundary != nil && !held.Unresolved &&
			held.Status == string(cievidence.RunCompleted) && in.readBeganBefore(held) {
			order = cievidence.Unresolved
		}
		switch order {
		case cievidence.Newer:
			in.takeState(&next, state)
		case cievidence.Equal:
			if in.read != nil {
				in.notePoint(&next)
			} else {
				in.observe(&next.rowFacts, false)
			}
		case cievidence.Unresolved:
			next.Unresolved, next.UnresolvedAt = true, &in.publishedAt
			if in.read == nil {
				in.observe(&next.rowFacts, false)
			}
		}
	}
	if created := suiteCreatedAt(in.fields); created != nil {
		next.SuiteCreatedAt = created
	}
	changed := !found || next.served() != held.served()
	return &next, changed
}

func (in incoming) takeState(next *runRow, state runState) {
	next.runState = state
	next.Unresolved, next.UnresolvedAt = false, nil
	next.ReadBoundary, next.ReadBoundaryEpoch, next.ReadBoundaryAt = nil, nil, nil
	if in.read != nil {
		in.setPoint(next)
	}
	in.observe(&next.rowFacts, !next.BodyOmitted)
}

func (in incoming) readBeganBefore(held runRow) bool {
	return positionAfter(held.StreamEpoch, held.StreamSeq, in.read.BoundaryEpoch, int64(in.read.Boundary))
}

func (in incoming) setPoint(next *runRow) {
	boundary, epoch, readAt := int64(in.read.Boundary), in.read.BoundaryEpoch, in.readAt
	next.ReadBoundary, next.ReadBoundaryEpoch, next.ReadBoundaryAt = &boundary, &epoch, &readAt
}

func (in incoming) notePoint(next *runRow) {
	if next.ReadBoundary == nil || next.ReadBoundaryAt == nil || in.readAt.After(*next.ReadBoundaryAt) {
		in.setPoint(next)
	}
}

func merge(held runState, fields object) runState {
	s := held
	_ = fields.text("name", &s.Name)
	_ = fields.text("status", &s.Status)
	_ = fields.text("conclusion", &s.Conclusion)
	_ = fields.time("started_at", &s.StartedAt)
	_ = fields.time("completed_at", &s.CompletedAt)
	_ = fields.text("html_url", &s.HTMLURL)
	if app, present, _ := fields.object("app"); present {
		if app == nil {
			s.AppID, s.AppSlug = 0, ""
		}
		_ = app.number("id", &s.AppID)
		_ = app.text("slug", &s.AppSlug)
	}
	if suite, present, _ := fields.object("check_suite"); present {
		if suite == nil {
			s.CheckSuiteID = 0
		}
		_ = suite.number("id", &s.CheckSuiteID)
	}
	if output, present, _ := fields.object("output"); present {
		if output == nil {
			s.OutputTitle, s.OutputSummary = "", ""
		}
		_ = output.text("title", &s.OutputTitle)
		_ = output.text("summary", &s.OutputSummary)
	}
	cut := cievidence.CutOutput(s.OutputTitle, s.OutputSummary)
	s.OutputTitle, s.OutputSummary = cut.Title, cut.Summary
	return s
}

func suiteCreatedAt(fields object) *time.Time {
	suite, present, _ := fields.object("check_suite")
	if !present || suite == nil {
		return nil
	}
	var created *time.Time
	_ = suite.time("created_at", &created)
	return created
}

type object map[string]json.RawMessage

func isNull(raw json.RawMessage) bool { return string(raw) == "null" }

func (o object) text(key string, into *string) error {
	raw, ok := o[key]
	if !ok {
		return nil
	}
	if isNull(raw) {
		*into = ""
		return nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return fmt.Errorf("member %s: %w", key, err)
	}
	*into = clean(s)
	return nil
}

func (o object) number(key string, into *int64) error {
	raw, ok := o[key]
	if !ok {
		return nil
	}
	if isNull(raw) {
		*into = 0
		return nil
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err != nil {
		return fmt.Errorf("member %s: %w", key, err)
	}
	*into = n
	return nil
}

func (o object) time(key string, into **time.Time) error {
	raw, ok := o[key]
	if !ok {
		return nil
	}
	if isNull(raw) {
		*into = nil
		return nil
	}
	var t time.Time
	if err := json.Unmarshal(raw, &t); err != nil {
		return fmt.Errorf("member %s: %w", key, err)
	}
	t = t.UTC()
	*into = &t
	return nil
}

func (o object) object(key string) (object, bool, error) {
	raw, ok := o[key]
	if !ok {
		return nil, false, nil
	}
	if isNull(raw) {
		return nil, true, nil
	}
	var member object
	if err := json.Unmarshal(raw, &member); err != nil {
		return nil, true, fmt.Errorf("member %s: %w", key, err)
	}
	return member, true, nil
}

func positionAfter(aEpoch, aSeq, bEpoch, bSeq int64) bool {
	return aEpoch > bEpoch || aEpoch == bEpoch && aSeq > bSeq
}

func positionAtOrBefore(aEpoch, aSeq, bEpoch, bSeq int64) bool {
	return !positionAfter(aEpoch, aSeq, bEpoch, bSeq)
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func earliestOf(held *time.Time, t time.Time) *time.Time {
	if held != nil && !t.Before(*held) {
		return held
	}
	return &t
}

func latestOf(held *time.Time, t time.Time) *time.Time {
	if held != nil && !t.After(*held) {
		return held
	}
	return &t
}

func utc(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.UTC()
}

func instant(t *time.Time) int64 {
	if t == nil {
		return math.MinInt64
	}
	return t.UnixMicro()
}

func clean(s string) string {
	if !utf8.ValidString(s) {
		for i, r := range s {
			if r == utf8.RuneError {
				if _, size := utf8.DecodeRuneInString(s[i:]); size <= 1 {
					s = s[:i]
					break
				}
			}
		}
	}
	return strings.ReplaceAll(s, "\x00", "")
}

func nullText(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
