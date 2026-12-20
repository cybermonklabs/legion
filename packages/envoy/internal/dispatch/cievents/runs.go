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
)

// checkRunEffect is the check_run handler's claim of a message in applied_deliveries.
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
	return Handler{Kind: contracts.GithubCheckRun, Effect: checkRunEffect, Version: 2, Apply: applyCheckRun, Lock: lockCheckRuns}
}

// lockCheckRuns locks, for update, the held row of each check run msgs name, in check_run_id order
// (plan W2-E1 Step 3), so two batches that share runs the record holds take those locks in one
// order and do not deadlock on them; each message's apply then reads its row under the lock it
// holds. A run neither batch's record holds yet has no row to lock: two batches that insert it can
// still meet at its unique key, where Postgres ends one with a deadlock error the intake retries.
// A message the handler cannot read names no run here, and its apply parks it.
func lockCheckRuns(ctx context.Context, tx pgx.Tx, msgs []Message) error {
	ids := make([]int64, 0, len(msgs))
	for _, msg := range msgs {
		if in, err := incomingOf(msg); err == nil {
			ids = append(ids, in.id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	slices.Sort(ids)
	if _, err := tx.Exec(ctx, `select check_run_id from ci_check_runs where check_run_id = any($1)
		order by check_run_id for update`, slices.Compact(ids)); err != nil {
		return fmt.Errorf("cievents: lock %d check runs: %w", len(ids), err)
	}
	return nil
}

// applyCheckRun applies msg to the run it names in tx. A message it cannot read is ErrPoison.
func applyCheckRun(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
	in, err := incomingOf(msg)
	if err != nil {
		return Applied{}, fmt.Errorf("%w: %s %d: %w", ErrPoison, msg.Subject, msg.StreamSeq, err)
	}
	// A row inserted between the read for update and the write (no row held then) leaves the write
	// unapplied; the second pass reads that row and orders the message against it.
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
			return applied, nil
		}
	}
	return Applied{}, fmt.Errorf("cievents: check run %d was inserted under its apply twice", in.id)
}

// runState is GitHub's fields of a run, every one of which check_run owns (plan D4). OutputDigest
// is the hex digest of the whole output (contracts.CheckRunOutputDigest), "" where unknown, and
// ExternalID GitHub's external_id of the run.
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
	OutputDigest  string
	ExternalID    string
}

// runRow is a ci_check_runs row. A stub (Stub) holds no state of its run, only the read facts of
// a repair answer about a run the record lacked: its state's columns are null in the table and
// empty here.
type runRow struct {
	ID, RepositoryID int64
	Repo, HeadSHA    string
	runState
	Unresolved                      bool
	UnresolvedAt                    *time.Time
	BodyOmitted, Gone               bool
	FirstStoredAt                   time.Time
	FirstDeliveryAt, LastDeliveryAt *time.Time
	LastMessageAt                   time.Time
	ReadAt                          *time.Time
	ReadStatus                      *int32
	ReadPhase                       *string
	ReadBoundary, ReadBoundaryEpoch *int64
	ReadBoundaryAt                  *time.Time
	StreamSeq, StreamEpoch          int64
	Delivery                        string
	Stub                            bool
	ListedAttempt                   *int16
}

// runColumns are ci_check_runs's columns in runRow's order (values).
const runColumns = `check_run_id, repository_id, repo, head_sha, name, app_id, app_slug, check_suite_id, status,
	conclusion, started_at, completed_at, html_url, output_title, output_summary, output_digest, external_id,
	unresolved, unresolved_at, body_omitted, gone, first_stored_at, first_delivery_at, last_delivery_at,
	last_message_at, read_at, read_status, read_phase, read_boundary, read_boundary_epoch, read_boundary_at,
	stream_seq, stream_epoch, delivery, stub, listed_attempt`

// runSelect reads runColumns into runRow's order (scanTargets), a stub's null state as empty.
const runSelect = `check_run_id, coalesce(repository_id, 0), repo, head_sha, coalesce(name, ''), coalesce(app_id, 0),
	coalesce(app_slug, ''), coalesce(check_suite_id, 0), coalesce(status, ''), conclusion, started_at, completed_at,
	coalesce(html_url, ''), output_title, output_summary, output_digest, external_id, unresolved, unresolved_at,
	body_omitted, gone, first_stored_at, first_delivery_at, last_delivery_at, last_message_at, read_at, read_status,
	read_phase, read_boundary, read_boundary_epoch, read_boundary_at, stream_seq, stream_epoch, delivery, stub,
	listed_attempt`

// upsertRun writes a row whole. Its last argument says whether the apply read the row it computed
// from, for update: only then does a held row take the write, so a row another transaction inserted
// after the read is never overwritten by a state computed without it.
const upsertRun = `insert into ci_check_runs (` + runColumns + `)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21,
		$22, $23, $24, $25, $26, $27, $28, $29, $30, $31, $32, $33, $34, $35, $36)
	on conflict (check_run_id) do update set repository_id = excluded.repository_id, repo = excluded.repo,
		head_sha = excluded.head_sha, name = excluded.name, app_id = excluded.app_id, app_slug = excluded.app_slug,
		check_suite_id = excluded.check_suite_id, status = excluded.status, conclusion = excluded.conclusion,
		started_at = excluded.started_at, completed_at = excluded.completed_at, html_url = excluded.html_url,
		output_title = excluded.output_title, output_summary = excluded.output_summary,
		output_digest = excluded.output_digest, external_id = excluded.external_id,
		unresolved = excluded.unresolved, unresolved_at = excluded.unresolved_at,
		body_omitted = excluded.body_omitted, gone = excluded.gone, first_stored_at = excluded.first_stored_at,
		first_delivery_at = excluded.first_delivery_at, last_delivery_at = excluded.last_delivery_at,
		last_message_at = excluded.last_message_at, read_at = excluded.read_at, read_status = excluded.read_status,
		read_phase = excluded.read_phase, read_boundary = excluded.read_boundary,
		read_boundary_epoch = excluded.read_boundary_epoch, read_boundary_at = excluded.read_boundary_at,
		stream_seq = excluded.stream_seq, stream_epoch = excluded.stream_epoch, delivery = excluded.delivery,
		stub = excluded.stub, listed_attempt = excluded.listed_attempt
	where $37::boolean`

func (r *runRow) scanTargets() []any {
	return []any{&r.ID, &r.RepositoryID, &r.Repo, &r.HeadSHA, &r.Name, &r.AppID, &r.AppSlug, &r.CheckSuiteID,
		&r.Status, &r.Conclusion, &r.StartedAt, &r.CompletedAt, &r.HTMLURL, &r.OutputTitle, &r.OutputSummary,
		nullableText{&r.OutputDigest}, &r.ExternalID,
		&r.Unresolved, &r.UnresolvedAt, &r.BodyOmitted, &r.Gone, &r.FirstStoredAt, &r.FirstDeliveryAt,
		&r.LastDeliveryAt, &r.LastMessageAt, &r.ReadAt, &r.ReadStatus, &r.ReadPhase, &r.ReadBoundary,
		&r.ReadBoundaryEpoch, &r.ReadBoundaryAt, &r.StreamSeq, &r.StreamEpoch, &r.Delivery, &r.Stub, &r.ListedAttempt}
}

// values are the row's columns in runColumns' order; a stub's state columns are null.
func (r *runRow) values() []any {
	values := []any{r.ID, r.RepositoryID, r.Repo, r.HeadSHA, r.Name, r.AppID, r.AppSlug, r.CheckSuiteID,
		r.Status, r.Conclusion, r.StartedAt, r.CompletedAt, r.HTMLURL, r.OutputTitle, r.OutputSummary,
		nullText(r.OutputDigest), r.ExternalID,
		r.Unresolved, r.UnresolvedAt, r.BodyOmitted, r.Gone, r.FirstStoredAt, r.FirstDeliveryAt,
		r.LastDeliveryAt, r.LastMessageAt, r.ReadAt, r.ReadStatus, r.ReadPhase, r.ReadBoundary,
		r.ReadBoundaryEpoch, r.ReadBoundaryAt, r.StreamSeq, r.StreamEpoch, r.Delivery, r.Stub, r.ListedAttempt}
	if r.Stub {
		// repository_id, name, app_id, app_slug, check_suite_id, status and html_url.
		for _, i := range []int{1, 4, 5, 6, 7, 8, 12} {
			values[i] = nil
		}
	}
	return values
}

// nullableText scans a nullable text column into a string, "" for null.
type nullableText struct{ into *string }

func (n nullableText) Scan(src any) error {
	switch v := src.(type) {
	case nil:
		*n.into = ""
	case string:
		*n.into = v
	default:
		return fmt.Errorf("cievents: scan %T into a nullable text", src)
	}
	return nil
}

// lockRun reads run id's row for update, and whether the record holds one.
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

// checkRun is the row as cievidence orders it and the reader serves it.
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

// served is what a reader serves of the row, as a value two rows compare by: the run's state, its
// times as instants, and the record's marks of it.
type served struct {
	name, appSlug, status, conclusion, url, title, summary, outputDigest, externalID string
	appID, suiteID                                                                   int64
	startedAt, completedAt                                                           int64
	unresolved, bodyOmitted, gone                                                    bool
}

func (r *runRow) served() served {
	return served{
		name: r.Name, appSlug: r.AppSlug, status: r.Status, conclusion: r.Conclusion, url: r.HTMLURL,
		title: r.OutputTitle, summary: r.OutputSummary, outputDigest: r.OutputDigest, externalID: r.ExternalID,
		appID: r.AppID, suiteID: r.CheckSuiteID, startedAt: instant(r.StartedAt), completedAt: instant(r.CompletedAt),
		unresolved: r.Unresolved, bodyOmitted: r.BodyOmitted, gone: r.Gone,
	}
}

// incoming is one check_run message as the handler applies it.
type incoming struct {
	id     int64
	repo   string // owner/repo, as the message spells it
	repoID int64  // 0 where the message names none (a marker, a repair answer)
	sha    string

	marker   bool   // a marker of a delivery whose body the lane left out
	delivery bool   // a GitHub delivery (or its marker, or its replay)
	fields   object // the run's members, nil where the message carries no state of it
	// outputDigest is the digest of the run's whole output where fields carries an output: computed
	// from a delivery's payload, carried by a repair answer (whose output.text the publisher cut),
	// "" where unknown.
	outputDigest string

	read       *cievidence.ReadPoint // a repair answer's read, nil for a delivery
	readAt     time.Time
	readStatus int32
	readPhase  string
	listed     int16 // the attempt a suite's runs listing placed the run in, 0 for any other message

	epoch       int64
	seq         int64
	publishedAt time.Time
	claim       string
}

// incomingOf reads msg: a repair answer of one run, a marker, or a GitHub delivery.
func incomingOf(msg Message) (incoming, error) {
	in := incoming{epoch: msg.StreamEpoch, seq: int64(msg.StreamSeq), publishedAt: msg.PublishedAt.UTC(), claim: clean(msg.ID)}
	if r := msg.Repair; r != nil {
		return in.ofRepair(r)
	}
	in.delivery = true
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

// ofRepair reads a repair or backfill answer of one run.
func (in incoming) ofRepair(r *contracts.CIRepair) (incoming, error) {
	if !r.IsRead() {
		return incoming{}, errors.New("a replay reaches its handler as the delivery it stands for, never as a repair message")
	}
	if r.Kind != contracts.GithubCheckRun || r.ObjectID <= 0 {
		return incoming{}, fmt.Errorf("the answer names %s %d, no check run", r.Kind, r.ObjectID)
	}
	in.id, in.repo, in.sha = r.ObjectID, clean(r.Repo), clean(r.HeadSHA)
	in.read = &cievidence.ReadPoint{Boundary: r.Boundary, BoundaryEpoch: r.BoundaryEpoch, ReadAt: r.ReadAt.UTC()}
	in.readAt, in.readStatus, in.readPhase = r.ReadAt.UTC(), int32(r.Status), clean(r.Phase)
	if r.Status != 200 || r.TooLarge || len(r.Body) == 0 {
		return in, nil
	}
	var body object
	if err := json.Unmarshal(r.Body, &body); err != nil {
		return incoming{}, fmt.Errorf("decode GitHub's answer: %w", err)
	}
	if r.Attempt > 0 && r.Attempt <= math.MaxInt16 {
		// Of the run reads, only a suite's runs listing names an attempt: the newest it counted.
		in.listed = int16(r.Attempt)
	}
	in, err := in.withRun(body, r.ObjectID)
	// The publisher cut the answer's output.text; the digest it carries is of GitHub's whole output.
	in.outputDigest = r.OutputDigest
	return in, err
}

// ofMarker reads a marker envelope's payload (contracts.GithubCIMarker).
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
	return in, nil
}

// withRun takes the run's id and head from checkRun, a check run object as GitHub's delivery and
// REST answer carry it, and keeps its members as the message's state. A repair answer's object
// must be of the run the answer names (want, 0 for none).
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
	in.outputDigest = contracts.CheckRunOutputDigest(checkRun["output"])
	return in, nil
}

// onto is the row the message leaves of held (found false: no row), and whether a reader's view
// of the run changed. A read answer with no body about a run the record lacks leaves a stub, which
// holds its read facts alone; a delivery, a marker or an answer with a body replaces a stub whole.
func (in incoming) onto(held runRow, found bool) (*runRow, bool) {
	next := held
	if !found {
		next = runRow{ID: in.id, RepositoryID: in.repoID, Repo: in.repo, HeadSHA: in.sha, FirstStoredAt: in.publishedAt,
			LastMessageAt: in.publishedAt}
		if in.fields == nil && !in.marker {
			next.Stub = true
			in.observe(&next, true)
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
	next.LastMessageAt = latest(next.LastMessageAt, in.publishedAt)
	if in.listed > 0 && (next.ListedAttempt == nil || *next.ListedAttempt < in.listed) {
		next.ListedAttempt = new(in.listed)
	}
	if in.delivery {
		next.FirstDeliveryAt = earliestOf(next.FirstDeliveryAt, in.publishedAt)
		next.LastDeliveryAt = latestOf(next.LastDeliveryAt, in.publishedAt)
		next.Gone = false
	}
	if in.read != nil && (next.ReadAt == nil || !in.readAt.Before(*next.ReadAt)) {
		next.ReadAt, next.ReadStatus, next.ReadPhase = &in.readAt, &in.readStatus, nullText(in.readPhase)
		switch {
		case in.readStatus == 200:
			next.Gone = false
		case (in.readStatus == 404 || in.readStatus == 410) && in.readPhase != contracts.RepairPhaseToken:
			next.Gone = true
		}
	}
	if in.read != nil && in.fields != nil && next.BodyOmitted &&
		positionAtOrBefore(held.StreamEpoch, held.StreamSeq, in.read.BoundaryEpoch, int64(in.read.Boundary)) {
		next.BodyOmitted = false
	}

	switch {
	case in.marker:
		// The body was left out: the record no longer knows the run's whole output.
		next.BodyOmitted, next.OutputDigest = true, ""
		in.observe(&next, !found)
	case in.fields != nil:
		state := merge(held.runState, in.fields, in.outputDigest)
		if !found || held.Status == "" {
			// A row that knows no state of the run (a marker's) takes the message's whole.
			in.takeState(&next, state)
			break
		}
		incomingRun := (&runRow{ID: in.id, runState: state, StreamSeq: in.seq, StreamEpoch: in.epoch}).checkRun()
		incomingRun.Read = in.read
		order := cievidence.CompareRun(held.checkRun(), incomingRun)
		if order == cievidence.Newer && in.read != nil && held.ReadBoundary != nil && !held.Unresolved &&
			held.Status == string(cievidence.RunCompleted) && in.readBeganBefore(held) {
			// A read newer than the one the state was read by still settles nothing a delivery
			// published after it began holds (D19): it differs from that delivery.
			order = cievidence.Unresolved
		}
		switch order {
		case cievidence.Newer:
			in.takeState(&next, state)
		case cievidence.Equal:
			if in.read != nil {
				// A read answer of the same observation records its read (the facts above) and its
				// read point, and leaves the state, the position and the claim.
				in.notePoint(&next)
			} else {
				// A delivery of the same observation takes its position, not its state: a read
				// settles the run only once it began after the state was last observed.
				in.observe(&next, false)
			}
		case cievidence.Unresolved:
			next.Unresolved, next.UnresolvedAt = true, &in.publishedAt
			if in.read == nil {
				// A read settles the run only once it began after every differing completion.
				in.observe(&next, false)
			}
		}
	}
	changed := !found || next.served() != held.served()
	return &next, changed
}

// takeState gives next the message's state and, for a read answer, its read point; it observes the
// state at the message (observe), and a run whose state is taken is settled.
func (in incoming) takeState(next *runRow, state runState) {
	next.runState = state
	next.Unresolved, next.UnresolvedAt = false, nil
	next.ReadBoundary, next.ReadBoundaryEpoch, next.ReadBoundaryAt = nil, nil, nil
	if in.read != nil {
		in.setPoint(next)
	}
	// While the run is body_omitted, its position stays at or after the marker's.
	in.observe(next, !next.BodyOmitted)
}

// observed is the stream position at which the message observed the run: a delivery's own, or a
// read answer's boundary, the stream's position when the read began (D19).
func (in incoming) observed() (epoch, seq int64) {
	if in.read != nil {
		return in.read.BoundaryEpoch, int64(in.read.Boundary)
	}
	return in.epoch, in.seq
}

// observe moves next's stream position, and its claim with it, to where the message observed the
// run: always where back is true, else only where that is later than the position held.
func (in incoming) observe(next *runRow, back bool) {
	epoch, seq := in.observed()
	if back || positionAfter(epoch, seq, next.StreamEpoch, next.StreamSeq) {
		next.StreamEpoch, next.StreamSeq, next.Delivery = epoch, seq, in.claim
	}
}

// readBeganBefore reports whether the read answer's read began before held's state was last
// observed: its boundary before held's position.
func (in incoming) readBeganBefore(held runRow) bool {
	return positionAfter(held.StreamEpoch, held.StreamSeq, in.read.BoundaryEpoch, int64(in.read.Boundary))
}

// setPoint makes the read answer next's read point: its boundary pair and its read time.
func (in incoming) setPoint(next *runRow) {
	boundary, epoch, readAt := int64(in.read.Boundary), in.read.BoundaryEpoch, in.readAt
	next.ReadBoundary, next.ReadBoundaryEpoch, next.ReadBoundaryAt = &boundary, &epoch, &readAt
}

// notePoint makes the read answer next's read point where next holds none or one read earlier.
func (in incoming) notePoint(next *runRow) {
	if next.ReadBoundary == nil || next.ReadBoundaryAt == nil || in.readAt.After(*next.ReadBoundaryAt) {
		in.setPoint(next)
	}
}

// merge is held with the members fields carries: a member's value replaces it, an explicit null
// clears it, and a member fields does not carry leaves it (plan D4). The output's title and
// summary are cut together after the merge; outputDigest, the digest of the whole output the
// message carries, replaces the held one wherever fields carries an output.
func merge(held runState, fields object, outputDigest string) runState {
	s := held
	_ = fields.text("name", &s.Name)
	_ = fields.text("external_id", &s.ExternalID)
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
		s.OutputDigest = outputDigest
	}
	cut := cievidence.CutOutput(s.OutputTitle, s.OutputSummary)
	s.OutputTitle, s.OutputSummary = cut.Title, cut.Summary
	return s
}

// object is a JSON object's members, undecoded.
type object map[string]json.RawMessage

func isNull(raw json.RawMessage) bool { return string(raw) == "null" }

// text sets into to member key's string, cleaned (clean), or to "" where it is null; a member o
// does not carry, or one that is no string, leaves into.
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

// number sets into to member key's integer, or to 0 where it is null.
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

// time sets into to member key's time, or to nil where it is null.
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

// object is member key's object (nil where it is null), and whether o carries the member.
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

// positionAfter reports whether the stream position (aEpoch, aSeq) is after (bEpoch, bSeq),
// epoch first.
func positionAfter(aEpoch, aSeq, bEpoch, bSeq int64) bool {
	return aEpoch > bEpoch || aEpoch == bEpoch && aSeq > bSeq
}

// positionAtOrBefore reports whether (aEpoch, aSeq) is at or before (bEpoch, bSeq).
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

// utc is *t in UTC, the zero time for nil.
func utc(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.UTC()
}

// instant is *t in microseconds since the Unix epoch, the precision Postgres keeps, or
// math.MinInt64 for nil: two rows' times compare by it.
func instant(t *time.Time) int64 {
	if t == nil {
		return math.MinInt64
	}
	return t.UnixMicro()
}

// clean is s as Postgres text takes it (plan D6, "Text Postgres refuses"): with every U+0000
// removed, which text refuses (SQLSTATE 22021), so a body holding one is stored, never parked. A
// string decoded from JSON holds no byte that is not UTF-8 (Go's decoding writes such a byte as
// U+FFFD); a string that holds one anyway is cut to its valid prefix.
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

// nullText is s, or SQL null where it is empty.
func nullText(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
