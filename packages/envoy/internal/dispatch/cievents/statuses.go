package cievents

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const statusEffect = "ci_status"

func init() { Register(StatusHandler()) }

// StatusHandler is the handler of status messages, version 1, effect ci_status: a GitHub delivery of
// a commit status (the listener copies one only from its App's webhook, plan D17), a marker standing
// for one whose body the lane left out, or a repair or backfill answer of one context, whose body is
// statuses of it from its commit's status list (contracts.StatusListAnswer). It keeps one
// ci_commit_statuses row a context at a commit, keyed by (lower(repo), head_sha, context), the
// context's newest status (plan D5, D17):
//
//   - Every state is kept, pending included. A newer status by cievidence.CompareStatus (created_at,
//     then GitHub's status id) replaces the row whole. The backfill's answer carries the REST list's
//     ids, so it is ordered as a delivery is. The repair's answer is GitHub's GraphQL read, which
//     gives no id. Where it began less than sameSecondWait after the held status's created_at, it
//     replaces nothing at that created_at, whatever position its read began at, and it confirms the
//     held status only from a read begun at or after the held position that repeats its state, target
//     and description. Where it began later, it holds the last status of that second
//     (lastOfItsSecond): it replaces a held one that differs, whatever id that one has, and no
//     delivery of the second replaces what it stored or confirmed. A read that names ids still can.
//   - The record keeps no creator: neither a delivery's sender nor the status list's creator.
//   - A marker stores the context body_omitted: a context with no status held yet gets a row with no
//     status; a held one keeps its status. A later delivery of the context, or an answer that holds
//     a status of it from a read begun at or after the marker, clears the mark, unless its status is
//     older than the held one or it is an id-less answer of the held second whose read began less
//     than sameSecondWait after the marker was stored; a failed read, or an answer with no status of
//     the context, leaves it.
//   - Every message of the context writes its facts: first_stored_at on insert, last_message_at,
//     a delivery's last delivery time, and an answer's read time, status and phase. An answer that
//     holds no status of the context leaves last_message_at: the release before takes that time as
//     proof of the status against a gap.
//   - Three times say what proves the held status against a gap of the lane (ci_status_gap_proved_at).
//     newer_at moves only with a status newer than the held one, or with the first (a marker's row
//     holds none): to the delivery's publish time, or to the time the answer's read began. A status
//     with an id moves nothing over one with none and the same created_at, because it can be the
//     status that the GraphQL read stored. status_read_at is the time the read of an answer that holds
//     a status of the context began. known_at is the latest of GitHub's created_at of the held status
//     and the start of a read that confirmed it, never a message's arrival; it starts again with each
//     status that replaces the held one, and known_status_created_at and known_status_id name the
//     status it is of, so that a row whose status an earlier release replaced holds none. A failed
//     answer, one with no status of the context, a marker, and a delivery of the same status or an
//     older one move none of them.
func StatusHandler() Handler {
	return Handler{Kind: contracts.GithubStatusKind, Effect: statusEffect, Version: 1, Apply: applyStatus, Lock: lockStatuses}
}

type statusKey struct{ repo, sha, context string }

func lockStatuses(ctx context.Context, tx pgx.Tx, msgs []Message) error {
	keys := make([]statusKey, 0, len(msgs))
	for _, msg := range msgs {
		if in, err := incomingStatusOf(msg); err == nil {
			keys = append(keys, statusKey{strings.ToLower(in.repo), in.sha, in.context})
		}
	}
	if len(keys) == 0 {
		return nil
	}
	slices.SortFunc(keys, func(a, b statusKey) int {
		return strings.Compare(a.repo+"\x00"+a.sha+"\x00"+a.context, b.repo+"\x00"+b.sha+"\x00"+b.context)
	})
	keys = slices.Compact(keys)
	repos, shas, contexts := make([]string, len(keys)), make([]string, len(keys)), make([]string, len(keys))
	for i, key := range keys {
		repos[i], shas[i], contexts[i] = key.repo, key.sha, key.context
	}
	if err := lockStatusRows(ctx, tx, repos, shas, contexts); err != nil {
		return fmt.Errorf("cievents: lock %d status contexts: %w", len(keys), err)
	}
	return nil
}

func lockStatusRows(ctx context.Context, tx pgx.Tx, repos, shas, contexts []string) error {
	return store.ExecLockWait(ctx, tx, `select s.context from ci_commit_statuses s
		join unnest($1::text[], $2::text[], $3::text[]) k (repo, sha, context)
			on lower(s.repo) = k.repo and s.head_sha = k.sha and s.context = k.context
		order by lower(s.repo), s.head_sha, s.context for update of s`, repos, shas, contexts)
}

func applyStatus(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
	in, err := incomingStatusOf(msg)
	if err != nil {
		return Applied{}, fmt.Errorf("%w: %s %d: %w", ErrPoison, msg.Subject, msg.StreamSeq, err)
	}
	unchanged := Applied{Repo: strings.ToLower(in.repo), SHA: in.sha}
	for range 2 {
		held, found, err := lockStatus(ctx, tx, in.repo, in.sha, in.context)
		if err != nil {
			return Applied{}, err
		}
		next := in.onto(held, found)
		if next == nil {
			return unchanged, nil
		}
		applied := Applied{Repo: strings.ToLower(next.Repo), SHA: next.HeadSHA,
			Changed: !found || next.served() != held.served() || !sameInstant(next.KnownAt, held.KnownAt)}
		if found && held.State != nil && !sameInstant(held.CreatedAt, next.CreatedAt) {
			if err := holdReplacedHead(ctx, tx, in.repo, in.sha, held.CreatedAt, msg); err != nil {
				return Applied{}, fmt.Errorf("cievents: hold %s@%s after its status %q was replaced: %w", in.repo, in.sha, in.context, err)
			}
		}
		if !found || !statusRowsEqual(*next, held) {
			tag, err := tx.Exec(ctx, upsertStatus, append(next.values(), found)...)
			if err != nil {
				return Applied{}, fmt.Errorf("cievents: store status %q of %s@%s: %w", in.context, in.repo, in.sha, err)
			}
			if tag.RowsAffected() != 1 {
				continue
			}
			applied.evidenceChanged = !applied.Changed
		}
		return applied, nil
	}
	return Applied{}, fmt.Errorf("cievents: status %q of %s@%s was inserted under its apply twice", in.context, in.repo, in.sha)
}

type statusState struct {
	StatusID    *int64
	State       *string
	CreatedAt   *time.Time
	TargetURL   string
	Description string
}

type statusRow struct {
	Repo         string
	RepositoryID int64
	HeadSHA      string
	Context      string
	statusState
	BodyOmitted          bool
	KnownAt              *time.Time
	KnownStatusCreatedAt *time.Time
	KnownStatusID        *int64
	rowFacts
	NewerAt, StatusReadAt *time.Time
}

const statusColumns = `repo, repository_id, head_sha, context, status_id, state, created_at, target_url, description,
	body_omitted, read_at, read_status, read_phase, first_stored_at, last_delivery_at, last_message_at, stream_seq,
	stream_epoch, delivery, newer_at, status_read_at, known_at, known_status_created_at, known_status_id`

const upsertStatus = `insert into ci_commit_statuses (` + statusColumns + `)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24)
	on conflict (lower(repo), head_sha, context) do update set repo = excluded.repo, repository_id = excluded.repository_id,
		status_id = excluded.status_id, state = excluded.state, created_at = excluded.created_at,
		target_url = excluded.target_url, description = excluded.description, body_omitted = excluded.body_omitted,
		read_at = excluded.read_at,
		read_status = excluded.read_status, read_phase = excluded.read_phase, first_stored_at = excluded.first_stored_at,
		last_delivery_at = excluded.last_delivery_at, last_message_at = excluded.last_message_at,
		stream_seq = excluded.stream_seq, stream_epoch = excluded.stream_epoch, delivery = excluded.delivery,
		newer_at = excluded.newer_at, status_read_at = excluded.status_read_at, known_at = excluded.known_at,
		known_status_created_at = excluded.known_status_created_at, known_status_id = excluded.known_status_id
	where $25::boolean`

func (r *statusRow) scanTargets() []any {
	return []any{&r.Repo, &r.RepositoryID, &r.HeadSHA, &r.Context, &r.StatusID, &r.State, &r.CreatedAt, &r.TargetURL,
		&r.Description, &r.BodyOmitted, &r.ReadAt, &r.ReadStatus, &r.ReadPhase,
		&r.FirstStoredAt, &r.LastDeliveryAt, &r.LastMessageAt, &r.StreamSeq, &r.StreamEpoch, &r.Delivery, &r.NewerAt, &r.StatusReadAt,
		&r.KnownAt, &r.KnownStatusCreatedAt, &r.KnownStatusID}
}

func (r *statusRow) values() []any {
	return []any{r.Repo, r.RepositoryID, r.HeadSHA, r.Context, r.StatusID, r.State, r.CreatedAt, r.TargetURL,
		r.Description, r.BodyOmitted, r.ReadAt, r.ReadStatus, r.ReadPhase,
		r.FirstStoredAt, r.LastDeliveryAt, r.LastMessageAt, r.StreamSeq, r.StreamEpoch, r.Delivery, r.NewerAt, r.StatusReadAt,
		r.KnownAt, r.KnownStatusCreatedAt, r.KnownStatusID}
}

func lockStatus(ctx context.Context, tx pgx.Tx, repo, sha, statusContext string) (statusRow, bool, error) {
	var r statusRow
	err := tx.QueryRow(ctx, `select `+statusColumns+` from ci_commit_statuses
		where lower(repo) = lower($1) and head_sha = $2 and context = $3 for update`, repo, sha, statusContext).Scan(r.scanTargets()...)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return statusRow{}, false, nil
	case err != nil:
		return statusRow{}, false, fmt.Errorf("cievents: read status %q of %s@%s for update: %w", statusContext, repo, sha, err)
	}
	return r, true, nil
}

type statusServed struct {
	status      cievidence.Status
	created     int64
	bodyOmitted bool
}

func (r *statusRow) served() statusServed {
	status := r.status(r.Context)
	created := status.CreatedAt.UnixMicro()
	status.CreatedAt = time.Time{}
	return statusServed{status: status, created: created, bodyOmitted: r.BodyOmitted}
}

func statusRowsEqual(a, b statusRow) bool {
	return a.served() == b.served() && a.Repo == b.Repo && a.RepositoryID == b.RepositoryID && factsEqual(a.rowFacts, b.rowFacts) &&
		instant(a.NewerAt) == instant(b.NewerAt) && instant(a.StatusReadAt) == instant(b.StatusReadAt) &&
		sameInstant(a.KnownAt, b.KnownAt) && sameInstant(a.KnownStatusCreatedAt, b.KnownStatusCreatedAt) &&
		sameStatusID(a.KnownStatusID, b.KnownStatusID)
}

func (s statusState) status(statusContext string) cievidence.Status {
	status := cievidence.Status{Context: statusContext, TargetURL: s.TargetURL, Description: s.Description}
	if s.StatusID != nil {
		status.ID = *s.StatusID
	}
	if s.State != nil {
		status.State = cievidence.StatusState(*s.State)
	}
	if s.CreatedAt != nil {
		status.CreatedAt = s.CreatedAt.UTC()
	}
	return status
}

type incomingStatus struct {
	repo    string
	repoID  int64
	sha     string
	context string
	marker  bool
	states  []statusState
	laneFacts
}

func (in incomingStatus) newest() (statusState, bool) {
	if len(in.states) == 0 {
		return statusState{}, false
	}
	newest := in.states[0]
	for _, state := range in.states[1:] {
		if cievidence.CompareStatus(newest.status(in.context), state.status(in.context)) == cievidence.Newer {
			newest = state
		}
	}
	return newest, true
}

func incomingStatusOf(msg Message) (incomingStatus, error) {
	in := incomingStatus{laneFacts: laneFactsOf(msg)}
	if r := msg.Repair; r != nil {
		return in.ofAnswer(r)
	}
	event, err := contracts.DecodeGithubStatusEvent([]byte(msg.Envelope.Payload))
	if err != nil {
		return incomingStatus{}, err
	}
	if marker := event.Marker; marker != nil {
		in.repo, in.sha, in.context, in.marker = clean(marker.Repository), clean(marker.HeadSHA), clean(marker.ObjectName), true
		return in, nil
	}
	observation := event.Observation
	in.repoID = event.RepositoryID
	in.repo, in.sha, in.context = clean(observation.Owner+"/"+observation.Repo), clean(observation.SHA), clean(observation.Context)
	state, err := statusStateOf(observation)
	if err != nil {
		return incomingStatus{}, err
	}
	in.states = []statusState{state}
	return in, nil
}

func (in incomingStatus) ofAnswer(r *contracts.CIRepair) (incomingStatus, error) {
	if !r.IsRead() {
		return incomingStatus{}, errors.New("a replay reaches its handler as the delivery it stands for")
	}
	if r.Kind != contracts.GithubStatusKind || r.ObjectName == "" || r.HeadSHA == "" {
		return incomingStatus{}, fmt.Errorf("the answer names %s %q at %q, no status context", r.Kind, r.ObjectName, r.HeadSHA)
	}
	in.repo, in.sha, in.context = clean(r.Repo), clean(r.HeadSHA), clean(r.ObjectName)
	if r.Status != 200 || r.TooLarge || len(r.Body) == 0 {
		return in, nil
	}
	answer, err := contracts.DecodeStatusListAnswer(r.Body)
	if err != nil {
		return incomingStatus{}, err
	}
	for _, observation := range answer.Statuses {
		if observation.Context != in.context {
			continue
		}
		state, err := statusStateOf(observation)
		if err != nil {
			return incomingStatus{}, err
		}
		in.states = append(in.states, state)
	}
	return in, nil
}

func statusStateOf(observation contracts.StatusObservation) (statusState, error) {
	var s statusState
	if observation.ID != "" {
		id, err := strconv.ParseInt(observation.ID, 10, 64)
		if err != nil {
			return statusState{}, fmt.Errorf("the status id %q: %w", observation.ID, err)
		}
		s.StatusID = &id
	}
	created, err := time.Parse(time.RFC3339, observation.CreatedAt)
	if err != nil {
		return statusState{}, fmt.Errorf("the status's created_at %q: %w", observation.CreatedAt, err)
	}
	state, at := clean(observation.State), created.UTC()
	s.State, s.CreatedAt = &state, &at
	s.TargetURL, s.Description = clean(observation.URL), clean(observation.Description)
	return s, nil
}

func (in incomingStatus) onto(held statusRow, found bool) *statusRow {
	newest, carries := in.newest()
	if !found && !carries && !in.marker {
		return nil
	}
	next := held
	if !found {
		next = statusRow{Repo: in.repo, RepositoryID: in.repoID, HeadSHA: in.sha, Context: in.context, rowFacts: in.newRowFacts()}
	}
	if next.RepositoryID == 0 {
		next.RepositoryID = in.repoID
	}
	in.note(&next.rowFacts)
	if in.read != nil && !carries {
		next.LastMessageAt = held.LastMessageAt
	}
	if carries && in.read != nil {
		next.StatusReadAt = latestOf(next.StatusReadAt, in.readAt)
	}
	order := cievidence.Newer
	if carries && found && held.State != nil {
		order = in.order(held, newest)
	}
	if carries && next.BodyOmitted && in.clearsMarker(held.rowFacts) && order != cievidence.Older &&
		(!in.idlessAtHeldSecond(held, newest) || lastOfItsSecond(*held.LastDeliveryAt, in.readAt)) {
		next.BodyOmitted = false
	}
	confirms, replaced := carries, false
	switch {
	case in.marker:
		next.BodyOmitted = true
		in.observe(&next.rowFacts, !found)
	case !carries:
	case next.State == nil:
		next.statusState, next.NewerAt = newest, latestOf(next.NewerAt, in.observedAt())
		in.observe(&next.rowFacts, true)
		replaced = true
	default:
		ordered := !newest.CreatedAt.Equal(*held.CreatedAt) || newest.StatusID == nil || held.StatusID != nil
		if order == cievidence.Newer && ordered {
			next.NewerAt = latestOf(next.NewerAt, in.observedAt())
		}
		switch order {
		case cievidence.Newer:
			next.statusState = newest
			in.observe(&next.rowFacts, !next.BodyOmitted)
			replaced = held.CreatedAt == nil || newest.CreatedAt == nil || !newest.CreatedAt.Equal(*held.CreatedAt) ||
				!sameStatusID(held.StatusID, newest.StatusID)
		case cievidence.Equal:
			if in.read == nil {
				in.observe(&next.rowFacts, false)
			}
		default:
			confirms = false
		}
	}
	if next.KnownAt != nil && !(sameInstant(next.KnownStatusCreatedAt, next.CreatedAt) && sameStatusID(next.KnownStatusID, next.StatusID)) {
		next.KnownAt, next.KnownStatusCreatedAt, next.KnownStatusID = nil, nil, nil
	}
	if confirms {
		known := newest.CreatedAt
		if in.read != nil && (known == nil || in.readAt.After(*known)) {
			known = &in.readAt
		}
		if known != nil && (replaced || next.KnownAt == nil || known.After(*next.KnownAt)) {
			at := known.UTC()
			next.KnownAt, next.KnownStatusCreatedAt, next.KnownStatusID = &at, next.CreatedAt, next.StatusID
		}
	}
	return &next
}

func (in incomingStatus) order(held statusRow, newest statusState) cievidence.Order {
	idless := in.idlessAtHeldSecond(held, newest)
	settled := in.read == nil && held.settledItsSecond() && newest.CreatedAt != nil && newest.CreatedAt.Equal(*held.CreatedAt)
	if !idless && !settled {
		return cievidence.CompareStatus(held.status(in.context), newest.status(in.context))
	}
	last := idless && lastOfItsSecond(*held.CreatedAt, in.readAt)
	repeats := newest.State != nil && *newest.State == *held.State &&
		newest.TargetURL == held.TargetURL && newest.Description == held.Description
	switch {
	case repeats && (settled || last || in.readsAfterMarker(held.rowFacts)):
		return cievidence.Equal
	case last:
		return cievidence.Newer
	}
	return cievidence.Older
}

const sameSecondWait = 30 * time.Minute

func lastOfItsSecond(created, readAt time.Time) bool {
	return !readAt.Before(created.Add(sameSecondWait))
}

func (r *statusRow) settledItsSecond() bool {
	return r.CreatedAt != nil && r.KnownAt != nil && sameInstant(r.KnownStatusCreatedAt, r.CreatedAt) &&
		sameStatusID(r.KnownStatusID, r.StatusID) && lastOfItsSecond(*r.CreatedAt, *r.KnownAt)
}

func sameStatusID(held, newest *int64) bool {
	if held == nil || newest == nil {
		return held == nil && newest == nil
	}
	return *held == *newest
}

// idlessAtHeldSecond reports an answer that names no status id at the held status's created_at.
// A body-omitted marker dropped its status's created_at and id, so its status can be a newer one that
// GitHub's answer does not show yet. The marker was stored after that status was created, so such an
// answer clears it only from a read begun sameSecondWait after the storing, whatever the age of the
// held second.
func (in incomingStatus) idlessAtHeldSecond(held statusRow, newest statusState) bool {
	return in.read != nil && newest.StatusID == nil && held.CreatedAt != nil && newest.CreatedAt != nil &&
		newest.CreatedAt.Equal(*held.CreatedAt)
}

func (in incomingStatus) clearsMarker(facts rowFacts) bool {
	if in.read != nil {
		return in.readsAfterMarker(facts)
	}
	return positionAfter(in.epoch, in.seq, facts.StreamEpoch, facts.StreamSeq)
}
