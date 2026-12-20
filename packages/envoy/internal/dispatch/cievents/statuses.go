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

// statusEffect is the status handler's claim of a message in applied_deliveries.
const statusEffect = "ci_status"

func init() { Register(StatusHandler()) }

// StatusHandler is the handler of status messages, version 1, effect ci_status: a GitHub delivery of
// a commit status (the listener copies one only from its App's webhook, plan D17), a marker standing
// for one whose body the lane left out, or a repair or backfill answer of one context, whose body is
// statuses of it from its commit's status list (contracts.StatusListAnswer). It keeps one
// ci_commit_statuses row a context at a commit, keyed by (lower(repo), head_sha, context), and one
// ci_commit_status_by_creator row for each known creator of that context (plan D5, D17):
//
//   - Every state is kept, pending included. A newer status by cievidence.CompareStatus (created_at,
//     then GitHub's status id) replaces the row whole, its creator included: no earlier creator
//     carries over. An answer carries the list's ids, so it is ordered as a delivery is.
//   - The creator is a delivery's sender or the status list's creator; GitHub's ghost placeholder,
//     or none, is an unknown creator, both columns null, and writes no by-creator row.
//   - A marker stores the context body_omitted: a context with no status held yet gets a row with no
//     status; a held one keeps its status. A later delivery of the context, or an answer that holds
//     a status of it from a read begun at or after the marker, clears the mark; a failed read, or an
//     answer with no status of the context, leaves it.
//   - A status list read that its 10-page bound or a failed later page cut proves no absence: each
//     held creator it did not see is unknown, its status kept as history and not served as current,
//     until a newer status of it or a later list read that sees it or reaches the list's end
//     (markCreators; INFRA-6722's architect's condition 1).
//   - Every message of the context writes its facts: first_stored_at on insert, last_message_at
//     (which D5's rule for a status older than a lane gap reads), a delivery's last delivery time,
//     and an answer's read time, status and phase.
func StatusHandler() Handler {
	return Handler{Kind: contracts.GithubStatusKind, Effect: statusEffect, Version: 1, Apply: applyStatus, Lock: lockStatuses}
}

// statusKey is one context at a commit.
type statusKey struct{ repo, sha, context string }

// lockStatuses locks, for update, the held row of each context msgs name, in key order (plan D6).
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
	if _, err := tx.Exec(ctx, `select s.context from ci_commit_statuses s
		join unnest($1::text[], $2::text[], $3::text[]) k (repo, sha, context)
			on lower(s.repo) = k.repo and s.head_sha = k.sha and s.context = k.context
		order by lower(s.repo), s.head_sha, s.context for update of s`, repos, shas, contexts); err != nil {
		return fmt.Errorf("cievents: lock %d status contexts: %w", len(keys), err)
	}
	return nil
}

// applyStatus applies msg to the context it names in tx. A message it cannot read is ErrPoison.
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
		applied := Applied{Repo: strings.ToLower(next.Repo), SHA: next.HeadSHA, Changed: !found || next.served() != held.served()}
		if !found || !statusRowsEqual(*next, held) {
			tag, err := tx.Exec(ctx, upsertStatus, append(next.values(), found)...)
			if err != nil {
				return Applied{}, fmt.Errorf("cievents: store status %q of %s@%s: %w", in.context, in.repo, in.sha, err)
			}
			if tag.RowsAffected() != 1 {
				continue
			}
		}
		for _, state := range in.states {
			if err := in.byCreator(ctx, tx, state, next.RepositoryID); err != nil {
				return Applied{}, err
			}
		}
		marked, err := in.markCreators(ctx, tx)
		if err != nil {
			return Applied{}, err
		}
		applied.Changed = applied.Changed || marked
		return applied, nil
	}
	return Applied{}, fmt.Errorf("cievents: status %q of %s@%s was inserted under its apply twice", in.context, in.repo, in.sha)
}

// statusState is one status of a context: its id (null where the message gave none), its state and
// created_at (both null on a marker row of a context with no status held), and its creator (null
// where unknown).
type statusState struct {
	StatusID     *int64
	State        *string
	CreatedAt    *time.Time
	TargetURL    string
	Description  string
	CreatorLogin *string
	CreatorID    *int64
}

// statusRow is a ci_commit_statuses row.
type statusRow struct {
	Repo         string
	RepositoryID int64
	HeadSHA      string
	Context      string
	statusState
	BodyOmitted bool
	rowFacts
}

// statusColumns are ci_commit_statuses's columns in statusRow's order (scan, values).
const statusColumns = `repo, repository_id, head_sha, context, status_id, state, created_at, target_url, description,
	creator_login, creator_id, body_omitted, read_at, read_status, read_phase, first_stored_at, last_delivery_at,
	last_message_at, stream_seq, stream_epoch, delivery`

// upsertStatus writes a row whole; its last argument says whether the apply read the row for update
// (upsertRun says why).
const upsertStatus = `insert into ci_commit_statuses (` + statusColumns + `)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21)
	on conflict (lower(repo), head_sha, context) do update set repo = excluded.repo, repository_id = excluded.repository_id,
		status_id = excluded.status_id, state = excluded.state, created_at = excluded.created_at,
		target_url = excluded.target_url, description = excluded.description, creator_login = excluded.creator_login,
		creator_id = excluded.creator_id, body_omitted = excluded.body_omitted, read_at = excluded.read_at,
		read_status = excluded.read_status, read_phase = excluded.read_phase, first_stored_at = excluded.first_stored_at,
		last_delivery_at = excluded.last_delivery_at, last_message_at = excluded.last_message_at,
		stream_seq = excluded.stream_seq, stream_epoch = excluded.stream_epoch, delivery = excluded.delivery
	where $22::boolean`

func (r *statusRow) scanTargets() []any {
	return []any{&r.Repo, &r.RepositoryID, &r.HeadSHA, &r.Context, &r.StatusID, &r.State, &r.CreatedAt, &r.TargetURL,
		&r.Description, &r.CreatorLogin, &r.CreatorID, &r.BodyOmitted, &r.ReadAt, &r.ReadStatus, &r.ReadPhase,
		&r.FirstStoredAt, &r.LastDeliveryAt, &r.LastMessageAt, &r.StreamSeq, &r.StreamEpoch, &r.Delivery}
}

func (r *statusRow) values() []any {
	return []any{r.Repo, r.RepositoryID, r.HeadSHA, r.Context, r.StatusID, r.State, r.CreatedAt, r.TargetURL,
		r.Description, r.CreatorLogin, r.CreatorID, r.BodyOmitted, r.ReadAt, r.ReadStatus, r.ReadPhase,
		r.FirstStoredAt, r.LastDeliveryAt, r.LastMessageAt, r.StreamSeq, r.StreamEpoch, r.Delivery}
}

// lockStatus reads the context's row for update, and whether the record holds one.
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

// statusServed is what a reader serves of a status row, as a value two rows compare by.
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

// statusRowsEqual reports whether two rows hold the same values, times compared as instants.
func statusRowsEqual(a, b statusRow) bool {
	return a.served() == b.served() && a.Repo == b.Repo && a.RepositoryID == b.RepositoryID && factsEqual(a.rowFacts, b.rowFacts)
}

// status is the state as cievidence orders it and the reader serves it; a null id is 0, an unknown
// creator empty, and a marker row's missing status the zero state at the zero time.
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
	if s.CreatorLogin != nil {
		status.CreatorLogin = *s.CreatorLogin
	}
	if s.CreatorID != nil {
		status.CreatorID = *s.CreatorID
	}
	return status
}

// incomingStatus is one status message as the handler applies it.
type incomingStatus struct {
	repo    string // owner/repo, as the message spells it
	repoID  int64  // 0 where the message names none
	sha     string
	context string
	marker  bool          // a marker of a delivery whose body the lane left out
	states  []statusState // the context's statuses the message carries, newest first; none for a marker or a failed read
	// listRead is an answer of a status list GitHub answered 200 with a body, and listComplete
	// whether that read reached the list's end (contracts.StatusListAnswer.Complete).
	listRead, listComplete bool
	laneFacts
}

// newest is the newest status the message carries, by cievidence.CompareStatus; false for none.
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

// incomingStatusOf reads msg: a repair or backfill answer of one context, a marker, or a GitHub
// delivery.
func incomingStatusOf(msg Message) (incomingStatus, error) {
	in := incomingStatus{laneFacts: laneFactsOf(msg)}
	if r := msg.Repair; r != nil {
		return in.ofAnswer(r)
	}
	var top map[string]any
	if err := json.Unmarshal([]byte(msg.Envelope.Payload), &top); err != nil {
		return incomingStatus{}, fmt.Errorf("decode the payload: %w", err)
	}
	if _, ok := top["body_omitted"]; ok {
		var marker struct {
			Repository string `json:"repository"`
			ObjectName string `json:"object_name"`
			HeadSHA    string `json:"head_sha"`
		}
		if err := json.Unmarshal([]byte(msg.Envelope.Payload), &marker); err != nil {
			return incomingStatus{}, fmt.Errorf("decode the marker: %w", err)
		}
		if marker.ObjectName == "" || marker.HeadSHA == "" || !strings.Contains(marker.Repository, "/") {
			return incomingStatus{}, fmt.Errorf("the marker names context %q at %q of %q", marker.ObjectName, marker.HeadSHA, marker.Repository)
		}
		in.repo, in.sha, in.context, in.marker = clean(marker.Repository), clean(marker.HeadSHA), clean(marker.ObjectName), true
		return in, nil
	}
	observation, ok := contracts.GithubStatusEventObservation(top)
	if !ok {
		return incomingStatus{}, errors.New("the delivery names no context or no commit")
	}
	if repository, ok := top["repository"].(map[string]any); ok {
		if id, ok := repository["id"].(float64); ok {
			in.repoID = int64(id)
		}
	}
	in.repo, in.sha, in.context = clean(observation.Owner+"/"+observation.Repo), clean(observation.SHA), clean(observation.Context)
	state, err := statusStateOf(observation)
	if err != nil {
		return incomingStatus{}, err
	}
	in.states = []statusState{state}
	return in, nil
}

// ofAnswer reads a repair or backfill answer of one context: the context's statuses its body
// (contracts.StatusListAnswer) holds, and whether the list was read to its end; none where the read
// failed or the list holds no status of the context. Statuses of other contexts in the body are not
// this context's, and are left out.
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
	in.listRead, in.listComplete = true, answer.Complete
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

// statusStateOf is observation's status as the record stores it: its id and creator id as numbers,
// an unknown creator as nulls.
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
	if observation.CreatorLogin != "" && observation.CreatorID != "" {
		id, err := strconv.ParseInt(observation.CreatorID, 10, 64)
		if err != nil {
			return statusState{}, fmt.Errorf("the creator id %q: %w", observation.CreatorID, err)
		}
		login := clean(observation.CreatorLogin)
		s.CreatorLogin, s.CreatorID = &login, &id
	}
	return s, nil
}

// onto is the row the message leaves of held (found false: no row); nil where the message has
// nothing to store on a context the record lacks (an answer with no status of it).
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
	if carries && next.BodyOmitted && in.clearsMarker(held.rowFacts) {
		next.BodyOmitted = false
	}
	switch {
	case in.marker:
		next.BodyOmitted = true
		in.observe(&next.rowFacts, !found)
	case !carries:
	case next.State == nil:
		next.statusState = newest
		in.observe(&next.rowFacts, true)
	default:
		switch cievidence.CompareStatus(held.status(in.context), newest.status(in.context)) {
		case cievidence.Newer:
			next.statusState = newest
			in.observe(&next.rowFacts, !next.BodyOmitted)
		case cievidence.Equal:
			if in.read == nil {
				in.observe(&next.rowFacts, false)
			}
		}
	}
	return &next
}

// clearsMarker reports whether a message carrying the context's status clears a marker held at
// facts's position: a delivery later on the lane, or an answer whose read began at or after it.
func (in incomingStatus) clearsMarker(facts rowFacts) bool {
	if in.read != nil {
		return in.readsAfterMarker(facts)
	}
	return positionAfter(in.epoch, in.seq, facts.StreamEpoch, facts.StreamSeq)
}

// byCreatorColumns are ci_commit_status_by_creator's columns, in byCreator's order.
const byCreatorColumns = `repo, repository_id, head_sha, context, creator_id, creator_login, status_id, state, created_at,
	target_url, description, first_stored_at, last_message_at, stream_seq, stream_epoch`

// byCreator writes state, a status of the message's context, as its creator's newest status of
// that context in ci_commit_status_by_creator where it is newer than the held one, by
// cievidence.CompareStatus as the context's row; an unknown creator writes nothing (plan D17,
// INFRA-4843 R29). Every write keeps the row's first_stored_at, moves its last_message_at and
// stream position to the message's, and clears its unknown mark: a newer status of the creator is
// its current one (markCreators).
func (in incomingStatus) byCreator(ctx context.Context, tx pgx.Tx, state statusState, repositoryID int64) error {
	if state.CreatorID == nil || state.CreatorLogin == nil {
		return nil
	}
	var held statusState
	err := tx.QueryRow(ctx, `select status_id, state, created_at, target_url, description, creator_login, creator_id
		from ci_commit_status_by_creator where lower(repo) = lower($1) and head_sha = $2 and context = $3 and creator_id = $4
		for update`, in.repo, in.sha, in.context, *state.CreatorID).
		Scan(&held.StatusID, &held.State, &held.CreatedAt, &held.TargetURL, &held.Description, &held.CreatorLogin, &held.CreatorID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return fmt.Errorf("cievents: read creator %d's status %q at %s: %w", *state.CreatorID, in.context, in.sha, err)
	case cievidence.CompareStatus(held.status(in.context), state.status(in.context)) != cievidence.Newer:
		return nil
	}
	epoch, seq := in.observed()
	if _, err := tx.Exec(ctx, `insert into ci_commit_status_by_creator (`+byCreatorColumns+`)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $12, $13, $14)
		on conflict (lower(repo), head_sha, context, creator_id) do update set repo = excluded.repo,
			repository_id = excluded.repository_id, creator_login = excluded.creator_login, status_id = excluded.status_id,
			state = excluded.state, created_at = excluded.created_at, target_url = excluded.target_url,
			description = excluded.description, last_message_at = excluded.last_message_at,
			stream_seq = excluded.stream_seq, stream_epoch = excluded.stream_epoch, unknown_since = null`,
		in.repo, repositoryID, in.sha, in.context, *state.CreatorID, *state.CreatorLogin, state.StatusID, *state.State,
		*state.CreatedAt, state.TargetURL, state.Description, in.publishedAt, seq, epoch); err != nil {
		return fmt.Errorf("cievents: store creator %d's status %q at %s: %w", *state.CreatorID, in.context, in.sha, err)
	}
	return nil
}

// markCreators keeps what a status list read proves of the context's known creators, and nothing
// more (INFRA-6722's architect's condition 1,
// dispatch://INFRA-7179/comment/f2cce799-4bb1-488c-8d80-d2cf6c6a55e6). A read lists every
// creator's newest status before any older one, so a creator it saw is current, and a read to the
// list's end saw every creator. A read its 10-page bound or a failed later page cut proves no
// absence: each held creator it did not see, last written before the read began, is marked unknown
// (unknown_since, the read's time), its status kept as history. A mark is cleared only by a read
// begun at or after it, or by a newer status of the creator (byCreator). A message that is no list
// read changes no mark. It answers whether a mark changed.
func (in incomingStatus) markCreators(ctx context.Context, tx pgx.Tx) (bool, error) {
	if !in.listRead {
		return false, nil
	}
	seen := []int64{}
	for _, state := range in.states {
		if state.CreatorID != nil {
			seen = append(seen, *state.CreatorID)
		}
	}
	const key = `lower(repo) = lower($1) and head_sha = $2 and context = $3`
	cleared, err := tx.Exec(ctx, `update ci_commit_status_by_creator set unknown_since = null
		where `+key+` and unknown_since <= $4::timestamptz and ($5::boolean or creator_id = any($6::bigint[]))`,
		in.repo, in.sha, in.context, in.readAt, in.listComplete, seen)
	if err != nil {
		return false, fmt.Errorf("cievents: clear the unknown creators of status %q at %s: %w", in.context, in.sha, err)
	}
	if in.listComplete {
		return cleared.RowsAffected() > 0, nil
	}
	marked, err := tx.Exec(ctx, `update ci_commit_status_by_creator set unknown_since = $4::timestamptz
		where `+key+` and unknown_since is null and last_message_at <= $4::timestamptz and creator_id <> all($5::bigint[])`,
		in.repo, in.sha, in.context, in.readAt, seen)
	if err != nil {
		return false, fmt.Errorf("cievents: mark the creators status %q's cut read at %s did not see: %w", in.context, in.sha, err)
	}
	return cleared.RowsAffected() > 0 || marked.RowsAffected() > 0, nil
}
