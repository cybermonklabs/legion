//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7347
//envoyboundary:allow import github.com/sjawhar/envoy/internal/roles dispatch://INFRA-7347
package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/roles"
)

// The kinds of a stretch a role's holder is told of (outbox_role_given_up_notes.kind).
const (
	// kindGivenUp is a stretch of the role's kept lane a listener's drain gave up unread
	// (bus.KeptLaneGivenUp).
	kindGivenUp = "given_up"
	// kindExpiryUnread and kindGivenUpUnread are stretches of the stream the outbox passed unread
	// for the expiry or given-up notices, because they lie below the read floor.
	kindExpiryUnread  = "expiry_unread"
	kindGivenUpUnread = "given_up_unread"
)

var RoleGivenUpNoteKinds = []string{kindGivenUp, kindExpiryUnread, kindGivenUpUnread}

// recordKeptGivenUp records the given-up notice stored as stored, of the stream streamID, as one
// note for the role's holder, with the store times of the stretch's first and last messages read
// at their sequences, and moves the given-up notices' cursor past it (advance) in the same holder
// transaction. A notice that names no role, was stored on another role's subject, names another
// stream or no stretch stored before it is passed over with an Error line.
func recordKeptGivenUp(ctx context.Context, deps Deps, instance uuid.UUID, stored bus.StoredMessage, streamID string, advance func(context.Context, pgx.Tx) error) error {
	ctx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	var notice bus.KeptLaneGivenUp
	refusal := json.Unmarshal(stored.Data, &notice)
	switch {
	case refusal != nil:
	case !roles.Valid(notice.Role):
		refusal = fmt.Errorf("its role %q is no role name", notice.Role)
	case stored.Subject != bus.KeptGivenUpSubject(notice.Role):
		refusal = fmt.Errorf("it was stored on %s, not on role %s's given-up subject", stored.Subject, notice.Role)
	case notice.Stream != streamID:
		refusal = fmt.Errorf("it names stream %q, not %q, which stores it", notice.Stream, streamID)
	case notice.From == 0 || notice.From > notice.Through || notice.Through >= stored.Sequence:
		refusal = fmt.Errorf("its stretch %d-%d is no stretch stored before it", notice.From, notice.Through)
	case notice.KeepFor != "":
		if _, ok := bus.ParseKeepFor(notice.KeepFor); !ok {
			refusal = fmt.Errorf("its keep time %q is none a lane is kept for", notice.KeepFor)
		}
	}
	var fromAt, throughAt *time.Time
	if refusal == nil {
		var err error
		if fromAt, err = storedTimeAt(ctx, deps.KeptLanes, notice.From); err != nil {
			return err
		}
		if throughAt, err = storedTimeAt(ctx, deps.KeptLanes, notice.Through); err != nil {
			return err
		}
	}
	return inHolderTransaction(ctx, deps, instance, func(tx pgx.Tx) ([]model.Event, error) {
		if refusal != nil {
			slog.Error("dispatch outbox: a given-up notice names no stretch of a role's kept lane; it is passed over",
				"sequence", stored.Sequence, "subject", stored.Subject, "role", notice.Role, "error", refusal)
		} else if err := noteGivenUp(ctx, tx, givenUpNote{
			stream: streamID, kind: kindGivenUp, notice: stored.Sequence, role: notice.Role, keepFor: notice.KeepFor,
			from: notice.From, through: notice.Through, fromAt: fromAt, throughAt: throughAt,
			forwardUnconfirmed: notice.ForwardUnconfirmed != 0,
		}); err != nil {
			return nil, err
		}
		return nil, advance(ctx, tx)
	})
}

// storedTimeAt is the store time of the message the stream holds at seq, nil when it holds none
// there.
func storedTimeAt(ctx context.Context, reader KeptLaneReader, seq uint64) (*time.Time, error) {
	stored, err := reader.StoredMessageAt(ctx, seq)
	if errors.Is(err, natsgo.ErrMsgNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the message at %d for its store time: %w", seq, err)
	}
	return &stored.Time, nil
}

// givenUpNote is one stretch a role's holder is told of (outbox_role_given_up_notes).
type givenUpNote struct {
	id                 int64
	stream, kind       string
	notice             uint64
	role, keepFor      string
	from, through      uint64
	fromAt, throughAt  *time.Time
	forwardUnconfirmed bool
	failures           int
}

func noteGivenUp(ctx context.Context, tx pgx.Tx, note givenUpNote) error {
	_, err := tx.Exec(ctx, `
		insert into outbox_role_given_up_notes
			(stream_id, kind, notice_sequence, role, keep_for, from_sequence, through_sequence, from_at, through_at, forward_unconfirmed)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		on conflict (stream_id, kind, notice_sequence, role) do nothing
	`, note.stream, note.kind, int64(note.notice), note.role, note.keepFor, int64(note.from), int64(note.through),
		note.fromAt, note.throughAt, note.forwardUnconfirmed)
	if err != nil {
		return fmt.Errorf("note role %s's %s stretch %d-%d: %w", note.role, note.kind, note.from, note.through, err)
	}
	return nil
}

// givenUpMessageStretches is the most stretches one message names; a role's later stretches wait
// for the next pass's message.
const givenUpMessageStretches = 50

// givenUpHolderWait is how long a role's notes wait for the role to have a live holder before the
// pass resolves its holder again.
const givenUpHolderWait = keptExpiryReadEvery

const givenUpNotesQuery = `
	with hold as (
		select exists (select 1 from duty_holds where name = $2 and holder = $3 and expires_at > now()) as mine
	), due as (
		select role
		from outbox_role_given_up_notes
		where posted_at is null and (next_attempt_at is null or next_attempt_at <= now())
		  and (select mine from hold)
		group by role
		order by min(noted_at), role
		limit $1
	)
	select n.id, n.stream_id, n.kind, n.notice_sequence, n.role, n.keep_for, n.from_sequence, n.through_sequence,
	       n.from_at, n.through_at, n.forward_unconfirmed, n.attempt_count
	from due d
	join outbox_role_given_up_notes n on n.role = d.role
	where n.posted_at is null
	order by n.role, n.noted_at, n.id
`

var givenUpMessageNamespace = uuid.MustParse("3b1f7c2e-5d4a-5e6f-9a8b-7c6d5e4f3a2b")

// postGivenUpNotes tells each role whose notes are due the stretches they name: to the role's live
// holder, one direct message under an id derived from the role and the notes it names, so a post
// made again after a crash between the post and its mark writes no second message. A role with no
// live holder, or whose holder cannot be read, waits givenUpHolderWait; a post that fails backs off.
func (o *Outbox) postGivenUpNotes(ctx context.Context, hold fence) (full, failed bool) {
	deps, instance := o.deps, o.instance
	if deps.PostSystemMessage == nil || ctx.Err() != nil || o.pastDeadline(hold) {
		return false, false
	}
	byRole, err := givenUpNotesDue(ctx, deps, instance)
	if err != nil {
		if !lostToContextEnd(ctx, err) {
			slog.Error("dispatch outbox: read the given-up stretches due a message", "error", err)
		}
		return false, true
	}
	for _, notes := range byRole {
		if ctx.Err() != nil || o.pastDeadline(hold) {
			return false, false
		}
		role := notes[0].role
		resolution, err := resolveRole(ctx, deps, role)
		if err != nil || resolution.State != roles.Live {
			if err != nil && !lostToContextEnd(ctx, err) {
				slog.Warn("dispatch outbox: read role's holder to tell it of its given-up stretches", "role", role, "error", err)
			}
			if err := delayGivenUpNotes(ctx, deps, instance, notes, givenUpHolderWait, false); err != nil && !lostToContextEnd(ctx, err) {
				slog.Error("dispatch outbox: hold a role's given-up stretches for its holder", "role", role, "error", err)
			}
			continue
		}
		if len(notes) > givenUpMessageStretches {
			notes = notes[:givenUpMessageStretches]
		}
		target := "session:" + resolution.Holder
		messageID, err := deps.PostSystemMessage(ctx, graphWriter, model.SystemMessage{
			ID: givenUpMessageID(role, notes), Target: target, Body: givenUpMessage(role, notes),
		})
		if err != nil {
			if lostToContextEnd(ctx, err) {
				return false, false
			}
			slog.Error("dispatch outbox: tell a role's holder of its given-up stretches",
				"role", role, "holder", resolution.Holder, "stretches", len(notes), "error", err)
			failures := 0
			for _, note := range notes {
				failures = max(failures, note.failures)
			}
			if err := delayGivenUpNotes(ctx, deps, instance, notes, retry.Delay(failures+1), true); err != nil {
				slog.Error("dispatch outbox: back off the message of a role's given-up stretches", "role", role, "error", err)
			}
			continue
		}
		mark, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
		err = markGivenUpNotesPosted(mark, deps, instance, notes, resolution.Holder, messageID)
		cancel()
		if err != nil {
			slog.Error("dispatch outbox: mark a role's given-up stretches told",
				"role", role, "holder", resolution.Holder, "message_id", messageID, "error", err)
			continue
		}
		slog.Info("dispatch outbox: told a role's holder of its given-up stretches",
			"role", role, "holder", resolution.Holder, "stretches", len(notes), "message_id", messageID)
	}
	return len(byRole) == batchSize, false
}

func givenUpNotesDue(ctx context.Context, deps Deps, instance uuid.UUID) ([][]givenUpNote, error) {
	rows, err := deps.Store.Pool.Query(ctx, givenUpNotesQuery, batchSize, publisherHold, instance)
	if err != nil {
		return nil, err
	}
	var byRole [][]givenUpNote
	var note givenUpNote
	var notice, from, through int64
	var fromAt, throughAt *time.Time
	if _, err := pgx.ForEachRow(rows, []any{&note.id, &note.stream, &note.kind, &notice, &note.role, &note.keepFor,
		&from, &through, &fromAt, &throughAt, &note.forwardUnconfirmed, &note.failures}, func() error {
		read := note
		read.notice, read.from, read.through = uint64(notice), uint64(from), uint64(through)
		read.fromAt, read.throughAt = copiedTime(fromAt), copiedTime(throughAt)
		if last := len(byRole) - 1; last < 0 || byRole[last][0].role != read.role {
			byRole = append(byRole, nil)
		}
		byRole[len(byRole)-1] = append(byRole[len(byRole)-1], read)
		return nil
	}); err != nil {
		return nil, err
	}
	return byRole, nil
}

func copiedTime(at *time.Time) *time.Time {
	if at == nil {
		return nil
	}
	copied := *at
	return &copied
}

func givenUpNoteIDs(notes []givenUpNote) []int64 {
	ids := make([]int64, 0, len(notes))
	for _, note := range notes {
		ids = append(ids, note.id)
	}
	return ids
}

func delayGivenUpNotes(ctx context.Context, deps Deps, instance uuid.UUID, notes []givenUpNote, wait time.Duration, failed bool) error {
	_, err := deps.Store.Pool.Exec(ctx, `
		update outbox_role_given_up_notes
		set attempt_count = attempt_count + case when $3 then 1 else 0 end, next_attempt_at = now() + $2::interval
		where id = any($1) and posted_at is null
		  and exists (select 1 from duty_holds where name = $5 and holder = $4 and expires_at > now())
	`, givenUpNoteIDs(notes), wait, failed, instance, publisherHold)
	return err
}

func markGivenUpNotesPosted(ctx context.Context, deps Deps, instance uuid.UUID, notes []givenUpNote, holder, messageID string) error {
	_, err := deps.Store.Pool.Exec(ctx, `
		update outbox_role_given_up_notes set posted_at = now(), message_id = $3::uuid, holder = $2, next_attempt_at = null
		where id = any($1) and posted_at is null
		  and exists (select 1 from duty_holds where name = $5 and holder = $4 and expires_at > now())
	`, givenUpNoteIDs(notes), holder, messageID, instance, publisherHold)
	return err
}

func givenUpMessageID(role string, notes []givenUpNote) string {
	key := []byte(role)
	for _, note := range notes {
		key = strconv.AppendInt(append(key, 0), note.id, 10)
	}
	return uuid.NewSHA1(givenUpMessageNamespace, key).String()
}

func givenUpMessage(role string, notes []givenUpNote) string {
	var body strings.Builder
	fmt.Fprintf(&body, "Envoy may not have delivered some events it kept for role `%s`, and nothing else will report them:\n\n", role)
	for _, note := range notes {
		body.WriteString(givenUpNoteLine(note))
	}
	fmt.Fprintf(&body, "\nRead the events routed to role `%s` in each time range from the event store, not from GitHub: `tq sql` reads its public views, "+
		"`events.github_deliveries_public` (GitHub's deliveries, by `received_at`), `events.ci_runs_public` and `events.ci_jobs_public`.", role)
	return body.String()
}

func givenUpNoteLine(note givenUpNote) string {
	span := fmt.Sprintf("stream sequences %d to %d", note.from, note.through)
	switch {
	case note.fromAt != nil && note.throughAt != nil:
		span = fmt.Sprintf("from %s to %s (%s)", stamp(*note.fromAt), stamp(*note.throughAt), span)
	case note.throughAt != nil:
		span = fmt.Sprintf("up to %s (%s)", stamp(*note.throughAt), span)
	case note.fromAt != nil:
		span = fmt.Sprintf("from %s (%s)", stamp(*note.fromAt), span)
	}
	switch note.kind {
	case kindExpiryUnread:
		return fmt.Sprintf("- Dispatch did not read Envoy's expiry notices stored %s: a copy kept for the role whose keep ended then may have ended with no record.\n", span)
	case kindGivenUpUnread:
		return fmt.Sprintf("- Dispatch did not read Envoy's given-up notices stored %s: stretches of the role's kept lanes given up then are not listed here.\n", span)
	}
	lane := "default lane"
	if note.keepFor != "" {
		lane = "lane kept for " + note.keepFor
	}
	line := fmt.Sprintf("- Envoy gave up the copies on the role's %s stored %s unread: they lay too far back in the stream to read without stalling it.", lane, span)
	if note.forwardUnconfirmed {
		line += " A forward of one of them to the role's holder had begun, so that one may have arrived."
	}
	return line + "\n"
}

func stamp(at time.Time) string {
	return at.UTC().Format(time.RFC3339)
}
