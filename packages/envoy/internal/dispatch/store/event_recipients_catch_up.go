package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// CatchUp is what one pass of CatchUpRecipients came to: the published events its batches read,
// the rows it wrote, the bound it computed (zero where none) and whether a transaction start it
// cannot read kept it from computing one, which stops its cursor.
type CatchUp struct {
	Read, Written int64
	Bound         time.Time
	Hidden        bool
}

const recipientsCatchUpBatch = 500

// RecipientsCatchUpMargin is how far before the database's time a catch-up pass stops reading: as
// textVersionsReachMargin, it covers the moment between a transaction's start and its report of
// xact_start.
const RecipientsCatchUpMargin = time.Second

type recipientsCatchUp struct {
	mu      sync.Mutex
	readEnd *time.Time
}

type catchUpKey struct {
	at time.Time
	id int64
}

func (k catchUpKey) after(other catchUpKey) bool {
	return k.at.After(other.at) || k.at.Equal(other.at) && k.id > other.id
}

// CatchUpRecipients writes the event_recipients rows of what a build before the static recipients
// published: a 'published' row for each session subject of the published_destinations of each
// person's event of the types personWordsTypesSQL lists (model.PersonWordsEventTypesSQL, which
// store may not import), each read by SessionOfSubject. A row is not written at the commit, is of a
// person's words, takes its event's created_at and its subject's place among the event's sessions,
// and leaves a row that stands as it is. An owner, role or intent subject, a session past
// native.NativeSessionIDMaxBytes, which Envoy never holds, a null element and an event whose
// created_at is not finite give no row; such an event is logged once, by the batch that reads it,
// and passed. A session left out for its length is logged by the batch that moves the cursor past
// its event, once whatever number of passes and processes read the event.
//
// The pass first computes its bound, in READ COMMITTED statements of their own, as
// ComputeTextVersionsReach computes the keyword table's reach: T0, the database's time, and Tm, T0
// less the margin; then A, the oldest xact_start it can read of another backend that can update
// events, and whether such a backend is in a transaction whose start it cannot read
// (textVersionsOpenWritersQuery with UPDATE); the bound H is 1 µs less than the lesser of A and
// Tm, and none is computed while a start is hidden. A publish writes published_at = now(), its
// transaction's start, so every event published before H was committed before the batches begin.
//
// Each batch is a transaction that takes the pass's advisory lock, reads the cursor
// (event_recipients_catch_up) under it, and reads up to the batch size of published events below
// Tm in (published_at, id) order through event_delivery_published, after the later of the
// cursor and the pass's own position; with neither, from the first published event where the pass
// computed a bound, and otherwise above the end of the process's previous read, or from the first
// where it has none. It writes their rows, moves the cursor to the last event it read below H,
// where the pass computed one and that event is past the cursor, and commits. So one process's
// batch runs at a time, and the cursor passes only events every batch could see. The pass ends at a
// batch that reads fewer events than its size, which reached Tm; the end of the process's read is
// then 1 µs less than the lesser of A, among the starts it could read, and Tm, so a publish whose
// start the read saw stays above it. Last, one statement writes the rows of every unpublished
// person's event of those types whose published_destinations hold a session subject, as an older
// outbox records the destinations of an event it backs off, and moves no cursor.
//
// Each of the two reads goes from its own list, the published events in range or the outstanding
// ones, and looks each one's event up by its id in a lateral that ends in offset 0. Without that
// end the planner joins the two, takes the persons' events for few, and can start from every one
// there is, again for each batch.
func (s *Store) CatchUpRecipients(ctx context.Context, personWordsTypesSQL string) (CatchUp, error) {
	s.recipientsCatchUp.mu.Lock()
	defer s.recipientsCatchUp.mu.Unlock()
	var pass CatchUp
	var t0 time.Time
	if err := s.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&t0); err != nil {
		return pass, fmt.Errorf("catch up the recipients: read the database's time: %w", err)
	}
	tm := t0.Add(-RecipientsCatchUpMargin)
	var oldest *time.Time
	if err := s.Pool.QueryRow(ctx, textVersionsOpenWritersQuery, "UPDATE").Scan(&oldest, &pass.Hidden); err != nil {
		return pass, fmt.Errorf("catch up the recipients: read the open transactions: %w", err)
	}
	end := tm
	if oldest != nil && oldest.Before(end) {
		end = *oldest
	}
	end = end.Add(-time.Microsecond)
	if !pass.Hidden {
		pass.Bound = end
	}

	read := catchUpRead{
		types: personWordsTypesSQL, size: recipientsCatchUpBatch, tm: tm, bound: pass.Bound,
		hidden: pass.Hidden, readEnd: s.recipientsCatchUp.readEnd,
	}
	boot := read.readEnd == nil
	for {
		batch, err := s.catchUpBatch(ctx, &read)
		pass.Read += batch.read
		pass.Written += batch.written
		if err != nil {
			return pass, err
		}
		if boot {
			slog.Info("dispatch: the recipients' catch-up pass committed a batch", "events", batch.read, "rows", batch.written,
				"read", batch.readTook, "write", batch.writeTook, "cursor_waits", pass.Hidden)
		}
		if batch.read < int64(read.size) {
			break
		}
	}
	s.recipientsCatchUp.readEnd = &end

	written, err := s.catchUpUnpublished(ctx, personWordsTypesSQL)
	pass.Written += written
	return pass, err
}

type catchUpRead struct {
	types    string
	size     int
	tm       time.Time
	bound    time.Time
	hidden   bool
	readEnd  *time.Time
	position *catchUpKey
}

type catchUpBatchResult struct {
	read, written       int64
	readTook, writeTook time.Duration
}

func (s *Store) catchUpBatch(ctx context.Context, read *catchUpRead) (catchUpBatchResult, error) {
	var batch catchUpBatchResult
	tx, err := s.lockRecipientsCatchUp(ctx)
	if err != nil {
		return batch, fmt.Errorf("catch up the recipients: begin a batch under the pass's lock: %w", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	var cursor *catchUpKey
	var stored catchUpKey
	switch err := tx.QueryRow(ctx, `select published_at, event_id from event_recipients_catch_up`).Scan(&stored.at, &stored.id); {
	case err == nil:
		cursor = &stored
	case !errors.Is(err, pgx.ErrNoRows):
		return batch, fmt.Errorf("catch up the recipients: read the cursor: %w", err)
	}

	from := cursor
	if read.position != nil && (from == nil || read.position.after(*from)) {
		from = read.position
	}
	if from == nil && read.hidden && read.readEnd != nil {
		// Above the end itself: no id follows the largest.
		from = &catchUpKey{at: *read.readEnd, id: math.MaxInt64}
	}
	query := `
		select p.id, case when isfinite(p.created_at) then p.created_at end, p.published_at, e.published_destinations
		  from (select p.id, p.created_at, p.published_at from event_delivery_published p
		         where p.published_at is not null and p.published_at < $1`
	args := []any{read.tm, read.size}
	if from != nil {
		query += ` and (p.published_at, p.id) > ($3, $4)`
		args = append(args, from.at, from.id)
	}
	query += ` order by p.published_at, p.id limit $2) p
		  cross join lateral (select one.actor, one.type, one.published_destinations
		                        from event_delivery one where one.id = p.id offset 0) e
		 where e.actor->>'kind' = 'user' and e.type in ` + read.types + `
		 order by p.published_at, p.id`
	started := time.Now()
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return batch, fmt.Errorf("catch up the recipients: read the published events: %w", err)
	}
	var written catchUpRows
	var leftOut []leftOutSession
	var keys []catchUpKey
	for rows.Next() {
		var key catchUpKey
		var createdAt *time.Time
		var destinations []pgtype.Text
		if err := rows.Scan(&key.id, &createdAt, &key.at, &destinations); err != nil {
			rows.Close()
			return batch, fmt.Errorf("catch up the recipients: read a published event: %w", err)
		}
		keys = append(keys, key)
		if createdAt == nil {
			slog.Warn("dispatch: the recipients' catch-up pass writes no row for an event whose created_at is not finite", "event_id", key.id)
			continue
		}
		for _, bytes := range written.add(key.id, *createdAt, destinations) {
			leftOut = append(leftOut, leftOutSession{event: key, bytes: bytes})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return batch, fmt.Errorf("catch up the recipients: read the published events: %w", err)
	}
	batch.read = int64(len(keys))
	batch.readTook = time.Since(started)

	started = time.Now()
	if batch.written, err = written.insert(ctx, tx); err != nil {
		return batch, err
	}
	var moved *catchUpKey
	if !read.hidden {
		var move *catchUpKey
		for index := range keys {
			if keys[index].at.Before(read.bound) {
				move = &keys[index]
			}
		}
		if move != nil && (cursor == nil || move.after(*cursor)) {
			if _, err := tx.Exec(ctx, `
				insert into event_recipients_catch_up (published_at, event_id) values ($1, $2)
				on conflict (one) do update set published_at = excluded.published_at, event_id = excluded.event_id
			`, move.at, move.id); err != nil {
				return batch, fmt.Errorf("catch up the recipients: move the cursor: %w", err)
			}
			moved = move
		}
	}
	batch.writeTook = time.Since(started)
	if err := tx.Commit(ctx); err != nil {
		return batch, fmt.Errorf("catch up the recipients: commit a batch: %w", err)
	}
	for _, session := range leftOut {
		if moved != nil && !session.event.after(*moved) {
			slog.Warn("dispatch: a session id is past Envoy's bound, so the recipients' catch-up pass writes no row for the session its event reached",
				"event_id", session.event.id, "reason", "published", "bytes", session.bytes)
		}
	}
	if len(keys) > 0 {
		read.position = &keys[len(keys)-1]
	}
	return batch, nil
}

// lockRecipientsCatchUp begins a batch's transaction with the pass's lock held. While another
// process's batch holds the lock it tries again, with pollSessionKey's pauses, until it has the
// lock or ctx ends. Each try is a transaction of its own, since one left open through the wait
// would hold back the bound of every pass that starts meanwhile (textVersionsOpenWritersQuery).
func (s *Store) lockRecipientsCatchUp(ctx context.Context) (pgx.Tx, error) {
	for pause := NextKeyPollPause(0); ; pause = NextKeyPollPause(pause) {
		tx, err := s.Pool.Begin(ctx)
		if err != nil {
			return nil, err
		}
		var locked bool
		err = tx.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtext('dispatch-recipients-catch-up'), 0)`).Scan(&locked)
		if err == nil && locked {
			return tx, nil
		}
		if err := errors.Join(err, tx.Rollback(context.WithoutCancel(ctx))); err != nil {
			return nil, err
		}
		if err := s.clk().Sleep(ctx, pause); err != nil {
			return nil, err
		}
	}
}

func (s *Store) catchUpUnpublished(ctx context.Context, types string) (int64, error) {
	rows, err := s.Pool.Query(ctx, `
		select q.id, case when isfinite(e.created_at) then e.created_at end, e.published_destinations
		  from event_delivery_outstanding q
		  cross join lateral (select one.created_at, one.published_at, one.payload, one.actor, one.type, one.published_destinations
		                        from event_delivery one where one.id = q.id offset 0) e
		 where e.published_at is null and (e.payload ->> 'pending') is distinct from 'true'
		   and e.actor->>'kind' = 'user' and e.type in `+types+`
		   and exists (select from unnest(e.published_destinations) d, unnest($1::text[]) p where starts_with(d, p))
	`, append(contracts.PerSessionFormPrefixes(), contracts.AgentTopicPrefix))
	if err != nil {
		return 0, fmt.Errorf("catch up the recipients: read the unpublished events: %w", err)
	}
	var written catchUpRows
	for rows.Next() {
		var id int64
		var createdAt *time.Time
		var destinations []pgtype.Text
		if err := rows.Scan(&id, &createdAt, &destinations); err != nil {
			rows.Close()
			return 0, fmt.Errorf("catch up the recipients: read an unpublished event: %w", err)
		}
		if createdAt != nil {
			written.add(id, *createdAt, destinations)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("catch up the recipients: read the unpublished events: %w", err)
	}
	return written.insert(ctx, s.Pool)
}

type catchUpRows struct {
	eventIDs   []int64
	addressees []string
	places     []int64
	eventAts   []time.Time
}

// leftOutSession is a session of the event that gets no row for its id's length in bytes.
type leftOutSession struct {
	event catchUpKey
	bytes int
}

// add adds the rows of the event's sessions, and answers the length of each session id it leaves
// out as past native.NativeSessionIDMaxBytes.
func (r *catchUpRows) add(eventID int64, createdAt time.Time, destinations []pgtype.Text) (leftOut []int) {
	first := len(r.addressees)
	for _, subject := range destinations {
		if !subject.Valid {
			continue
		}
		session, ok := SessionOfSubject(subject.String)
		if !ok || slices.Contains(r.addressees[first:], session) {
			continue
		}
		if len(session) > native.NativeSessionIDMaxBytes {
			leftOut = append(leftOut, len(session))
			continue
		}
		r.eventIDs = append(r.eventIDs, eventID)
		r.addressees = append(r.addressees, session)
		r.places = append(r.places, int64(len(r.addressees)-first))
		r.eventAts = append(r.eventAts, createdAt)
	}
	return leftOut
}

// insert writes the rows in (event_id, addressee_kind, addressee) order, the order every writer of
// an event's rows keeps, so two writers of one event's rows cannot deadlock. It writes a row only for an event that still stands as the pass read it, by its id and
// its created_at: the pass reads and inserts in statements of their own, and a reset or a truncate
// between them would leave a row of no event, or hand it to a later event that reused the id.
func (r catchUpRows) insert(ctx context.Context, db interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}) (int64, error) {
	if len(r.eventIDs) == 0 {
		return 0, nil
	}
	tag, err := db.Exec(ctx, `
		insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
		select r.event_id, 'session', r.addressee, 'published', r.place, true, false, r.event_at
		  from unnest($1::bigint[], $2::text[], $3::bigint[], $4::timestamptz[]) as r(event_id, addressee, place, event_at)
		  join events e on e.id = r.event_id and e.created_at = r.event_at
		 order by r.event_id, r.addressee
		on conflict (event_id, addressee_kind, md5(addressee)) do nothing
	`, r.eventIDs, r.addressees, r.places, r.eventAts)
	if err != nil {
		return 0, fmt.Errorf("catch up the recipients: write the rows: %w", err)
	}
	return tag.RowsAffected(), nil
}

// SessionOfSubject is the session whose own subject the given subject is: its agent subject in
// either form (contracts.TopicForms) or one of its per-session forms (contracts.PerSessionFormOf).
// It is false for a wildcard, a dotted name, an empty session and a subject of another family.
func SessionOfSubject(subject string) (string, bool) {
	if form, ok := contracts.PerSessionFormOf(subject); ok {
		return form.Session, true
	}
	for _, form := range contracts.TopicForms(subject) {
		session, ok := strings.CutPrefix(form, contracts.AgentTopicPrefix)
		if ok && session != "" && session != "*" && session != ">" && !strings.Contains(session, ".") {
			return session, true
		}
	}
	return "", false
}
