package store

import (
	"cmp"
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
)

// CatchUp is what one pass of CatchUpRecipients came to: the published events its batches read,
// the rows it wrote, the bound it computed (zero where none) and whether a transaction start it
// cannot read kept it from computing one, which stops its cursor.
type CatchUp struct {
	Read, Written int64
	Bound         time.Time
	Hidden        bool
}

const (
	// recipientsCatchUpBatch is how many published events a batch reads where the store names no
	// size (Store.RecipientsCatchUpBatch).
	recipientsCatchUpBatch = 500
	// recipientsCatchUpMargin is how far before the database's time a pass stops reading where
	// the store names no margin (Store.RecipientsCatchUpMargin): as textVersionsReachMargin, it
	// covers the moment between a transaction's start and its report of xact_start.
	recipientsCatchUpMargin = time.Second
)

// recipientsCatchUp is what a process's passes share: mu, which a pass holds for its whole run,
// so a process runs one at a time, and readEnd, the end of the process's previous read, nil until
// a pass first reaches the margin. A pass that computes no bound while no cursor exists reads only
// above readEnd.
type recipientsCatchUp struct {
	mu      sync.Mutex
	readEnd *time.Time
}

// catchUpKey is a published event's place in the pass's order: its published_at, then its id.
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
// store may not import), read through contracts.TopicForms, the session being the form that is
// contracts.AgentTopicPrefix and one literal token. A row is not written at the commit, is of a
// person's words, takes its event's created_at and its subject's place among the event's
// sessions, and leaves a row that stands as it is. An owner, role or intent subject, a null
// element and an event whose created_at is not finite give no row; such an event is logged once,
// by the batch that reads it, and passed.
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
// Tm in (published_at, id) order through events_person_words_published, after the later of the
// cursor and the pass's own position; with neither, from the first published event where the pass
// computed a bound, and otherwise above the end of the process's previous read, or from the first
// where it has none. It writes their rows, moves the cursor to the last event it read below H,
// where the pass computed one and that event is past the cursor, and commits. So two processes'
// batches take turns, and the cursor passes only events every batch could see. The pass ends at a
// batch that reads fewer events than its size, which reached Tm; the end of the process's read is
// then 1 µs less than the lesser of A, among the starts it could read, and Tm, so a publish whose
// start the read saw stays above it. Last, one statement writes the rows of every unpublished
// person's event of those types whose published_destinations hold a session subject, as an older
// outbox records the destinations of an event it backs off, and moves no cursor.
//
// The pass with no previous read in its process, the boot's, logs each batch: its events, its
// rows, its statements' times and whether a hidden start kept the cursor waiting.
// Store.RecipientsCatchUpAfterPass, where a test set it, is called with what the pass came to.
func (s *Store) CatchUpRecipients(ctx context.Context, personWordsTypesSQL string) (CatchUp, error) {
	pass, err := s.catchUpRecipients(ctx, personWordsTypesSQL)
	if s.RecipientsCatchUpAfterPass != nil {
		s.RecipientsCatchUpAfterPass(pass)
	}
	return pass, err
}

func (s *Store) catchUpRecipients(ctx context.Context, types string) (CatchUp, error) {
	s.recipientsCatchUp.mu.Lock()
	defer s.recipientsCatchUp.mu.Unlock()
	var pass CatchUp
	var t0 time.Time
	if err := s.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&t0); err != nil {
		return pass, fmt.Errorf("catch up the recipients: read the database's time: %w", err)
	}
	tm := t0.Add(-cmp.Or(s.RecipientsCatchUpMargin, recipientsCatchUpMargin))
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
		types: types, size: cmp.Or(s.RecipientsCatchUpBatch, recipientsCatchUpBatch), tm: tm, bound: pass.Bound,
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

	written, err := s.catchUpUnpublished(ctx, types)
	pass.Written += written
	return pass, err
}

// catchUpRead is what each batch of one pass reads by: the types, the batch size, Tm, the bound
// H (zero where hidden says none was computed), the end of the process's previous read, and the
// pass's position, the last event its batches read.
type catchUpRead struct {
	types    string
	size     int
	tm       time.Time
	bound    time.Time
	hidden   bool
	readEnd  *time.Time
	position *catchUpKey
}

// catchUpBatchResult is what one batch read and wrote, and its statements' times.
type catchUpBatchResult struct {
	read, written       int64
	readTook, writeTook time.Duration
}

// catchUpBatch is one batch of the pass (CatchUpRecipients), which moves read's position to the
// last event it read.
func (s *Store) catchUpBatch(ctx context.Context, read *catchUpRead) (catchUpBatchResult, error) {
	var batch catchUpBatchResult
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return batch, fmt.Errorf("catch up the recipients: begin a batch: %w", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('dispatch-recipients-catch-up'), 0)`); err != nil {
		return batch, fmt.Errorf("catch up the recipients: take the pass's lock: %w", err)
	}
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
		select id, case when isfinite(created_at) then created_at end, published_at, published_destinations
		  from events
		 where actor->>'kind' = 'user' and type in ` + read.types + ` and published_at is not null
		   and published_at < $1`
	args := []any{read.tm, read.size}
	if from != nil {
		query += ` and (published_at, id) > ($3, $4)`
		args = append(args, from.at, from.id)
	}
	query += ` order by published_at, id limit $2`
	started := time.Now()
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return batch, fmt.Errorf("catch up the recipients: read the published events: %w", err)
	}
	var written catchUpRows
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
		written.add(key.id, *createdAt, destinations)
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
		}
	}
	batch.writeTook = time.Since(started)
	if s.RecipientsCatchUpAfterBatch != nil {
		s.RecipientsCatchUpAfterBatch()
	}
	if err := tx.Commit(ctx); err != nil {
		return batch, fmt.Errorf("catch up the recipients: commit a batch: %w", err)
	}
	if len(keys) > 0 {
		read.position = &keys[len(keys)-1]
	}
	return batch, nil
}

// catchUpUnpublished writes the rows of every unpublished person's event of types whose
// published_destinations hold a session subject. Its predicate spells events_outbox_owner's, so
// that index serves it; only a pending subscription command carries pending, and it is no event
// of those types. An event whose created_at is not finite is the outbox's to back off and log, and
// gives no row.
func (s *Store) catchUpUnpublished(ctx context.Context, types string) (int64, error) {
	rows, err := s.Pool.Query(ctx, `
		select id, case when isfinite(created_at) then created_at end, published_destinations
		  from events
		 where published_at is null and (payload ->> 'pending') is distinct from 'true'
		   and actor->>'kind' = 'user' and type in `+types+`
		   and exists (select from unnest(published_destinations) d where d like $1)
	`, contracts.AgentTopicPrefix+"%")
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

// catchUpRows are the 'published' rows a statement of the pass inserts, as its columns.
type catchUpRows struct {
	eventIDs   []int64
	addressees []string
	places     []int64
	eventAts   []time.Time
}

// add adds a row for each session subject of destinations, each session once, in its subjects'
// order.
func (r *catchUpRows) add(eventID int64, createdAt time.Time, destinations []pgtype.Text) {
	first := len(r.addressees)
	for _, subject := range destinations {
		if !subject.Valid {
			continue
		}
		session, ok := subjectSession(subject.String)
		if !ok || slices.Contains(r.addressees[first:], session) {
			continue
		}
		r.eventIDs = append(r.eventIDs, eventID)
		r.addressees = append(r.addressees, session)
		r.places = append(r.places, int64(len(r.addressees)-first))
		r.eventAts = append(r.eventAts, createdAt)
	}
}

// insert writes the rows in (event_id, addressee_kind, addressee) order, the order of the
// outbox's record of an event's rows (recordBatch), so two writers of one event's rows cannot
// deadlock, and leaves a row that stands, and answers how many it wrote. It writes the reason and
// the kind as SQL literals, which store's TestEveryEnumerationCheckMatchesItsGoSet holds to the
// model's sets through the table's checks.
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
		 order by r.event_id, r.addressee
		on conflict (event_id, addressee_kind, addressee) do nothing
	`, r.eventIDs, r.addressees, r.places, r.eventAts)
	if err != nil {
		return 0, fmt.Errorf("catch up the recipients: write the rows: %w", err)
	}
	return tag.RowsAffected(), nil
}

// subjectSession is the session whose own subject subject is, in either of its forms
// (contracts.TopicForms): the form that is contracts.AgentTopicPrefix followed by one literal
// token. An owner, role or intent subject names none.
func subjectSession(subject string) (string, bool) {
	for _, form := range contracts.TopicForms(subject) {
		session, ok := strings.CutPrefix(form, contracts.AgentTopicPrefix)
		if ok && session != "" && session != "*" && session != ">" && !strings.Contains(session, ".") {
			return session, true
		}
	}
	return "", false
}
