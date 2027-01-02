//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7347
package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/roleresolution"
)

func recordKeptGivenUp(ctx context.Context, deps Deps, instance uuid.UUID, stored keptNotice) error {
	ctx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	var notice bus.KeptLaneGivenUp
	refusal := json.Unmarshal(stored.data, &notice)
	var liveStream string
	if refusal == nil {
		id, _, _, _, err := deps.KeptLanes.StreamEnd(ctx)
		if err != nil {
			return fmt.Errorf("read the stream's identity: %w", err)
		}
		liveStream = id
	}
	switch {
	case refusal != nil:
	case len(notice.Role) > maxNoticedRoleBytes:
		refusal = fmt.Errorf("its role's name is %d bytes long, past the %d a notice's rows hold", len(notice.Role), maxNoticedRoleBytes)
	case !roleresolution.Valid(notice.Role):
		refusal = fmt.Errorf("its role %q is no role name", notice.Role)
	case stored.subject != bus.KeptNoticeGivenUpSubject(notice.Role):
		refusal = fmt.Errorf("it was stored on %s, not on role %s's given-up subject", stored.subject, notice.Role)
	case notice.Stream == "":
		refusal = fmt.Errorf("it names no stream")
	case notice.Reason != bus.KeptGivenUpBelowFloor && notice.Reason != bus.KeptGivenUpBelowBase && notice.Reason != bus.KeptGivenUpMissing:
		refusal = fmt.Errorf("its reason %q is none a drain gives a stretch up for", notice.Reason)
	case notice.From == 0 || notice.From > notice.Through:
		refusal = fmt.Errorf("its stretch %d-%d is no stretch", notice.From, notice.Through)
	case notice.Reason == bus.KeptGivenUpBelowFloor && notice.Through >= notice.Floor:
		refusal = fmt.Errorf("its stretch %d-%d, given up below the read floor, is no stretch below its floor %d", notice.From, notice.Through, notice.Floor)
	case notice.KeepFor != "":
		if _, ok := bus.ParseKeepFor(notice.KeepFor); !ok {
			refusal = fmt.Errorf("its keep time %q is none a lane is kept for", notice.KeepFor)
		}
	}
	replaced := refusal == nil && notice.Stream != liveStream
	var fromAt, throughAt *time.Time
	if refusal == nil && !replaced {
		var err error
		if fromAt, err = storedTimeAt(ctx, deps.KeptLanes, notice.From); err != nil {
			return err
		}
		if throughAt, err = storedTimeAt(ctx, deps.KeptLanes, notice.Through); err != nil {
			return err
		}
	}
	return inHolderTransaction(ctx, deps, instance, fmt.Sprintf("given-up notice %d", stored.sequence), func(ctx context.Context, tx pgx.Tx) (holderWrite, error) {
		if refusal != nil {
			slog.Error("dispatch outbox: a given-up notice names no stretch of a role's kept lane; it is passed over",
				"sequence", stored.sequence, "subject", shortName(stored.subject), "role", shortName(notice.Role), "error", refusal)
			return holderWrite{}, nil
		}
		return holderWrite{}, noteGivenUp(ctx, tx, givenUpNote{
			stream: notice.Stream, role: notice.Role, keepFor: notice.KeepFor, reason: notice.Reason,
			from: notice.From, through: notice.Through, fromAt: fromAt, throughAt: throughAt,
			forwardUnconfirmed: notice.ForwardUnconfirmed != 0, replaced: replaced,
		})
	})
}

func storedTimeAt(ctx context.Context, reader KeptLaneReader, seq uint64) (*time.Time, error) {
	stored, err := reader.ReadStoredMessageAt(ctx, seq)
	if errors.Is(err, natsgo.ErrMsgNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the message at %d for its store time: %w", seq, err)
	}
	return &stored.Time, nil
}

type givenUpNote struct {
	id                 int64
	stream             string
	role, keepFor      string
	reason             string
	from, through      uint64
	fromAt, throughAt  *time.Time
	forwardUnconfirmed bool
	replaced           bool
	attempts           int
}

func noteGivenUp(ctx context.Context, tx pgx.Tx, note givenUpNote) error {
	_, err := tx.Exec(ctx, `
		insert into outbox_role_given_up_notes
			(stream_id, role, keep_for, reason, from_sequence, through_sequence, from_at, through_at, forward_unconfirmed, replaced_stream)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		on conflict (stream_id, role, keep_for, from_sequence, through_sequence) do nothing
	`, note.stream, note.role, note.keepFor, note.reason, int64(note.from), int64(note.through), note.fromAt, note.throughAt, note.forwardUnconfirmed, note.replaced)
	if err != nil {
		return fmt.Errorf("note role %s's given-up stretch %d-%d: %w", note.role, note.from, note.through, err)
	}
	return nil
}

const givenUpMessageStretches = 50

const (
	givenUpHolderWait    = keptExpiryReadEvery
	givenUpHolderWaitMax = 10 * time.Minute
	// GivenUpNoteLife is how long a note of a given-up stretch waits for the role's live holder
	// before the outbox drops it, counted and logged: the kept-notices stream's age, past which
	// the listener that wrote the notice no longer holds it either.
	GivenUpNoteLife = 72 * time.Hour
)

func givenUpHolderBackoff(attempts int) time.Duration {
	if attempts >= 5 {
		return givenUpHolderWaitMax
	}
	return min(givenUpHolderWait<<attempts, givenUpHolderWaitMax)
}

const givenUpNotesQuery = `
	with hold as (
		select exists (select 1 from duty_holds where name = $2 and holder = $3 and expires_at > now()) as mine
	), due as (
		select role
		from outbox_role_given_up_notes
		where posted_at is null and (next_attempt_at is null or next_attempt_at <= now())
		  and noted_at > now() - $4::interval
		  and (select mine from hold)
		group by role
		order by min(noted_at), role
		limit $1
	)
	select n.id, n.stream_id, n.role, n.keep_for, n.reason, n.from_sequence, n.through_sequence,
	       n.from_at, n.through_at, n.forward_unconfirmed, n.replaced_stream, n.attempt_count
	from due d
	join outbox_role_given_up_notes n on n.role = d.role
	where n.posted_at is null and n.noted_at > now() - $4::interval
	order by n.role, n.noted_at, n.id
`

var givenUpMessageNamespace = uuid.MustParse("3b1f7c2e-5d4a-5e6f-9a8b-7c6d5e4f3a2b")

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
		attempts := 0
		for _, note := range notes {
			attempts = max(attempts, note.attempts)
		}
		resolution, err := resolveRole(ctx, deps, role)
		if err != nil || resolution.State != roleresolution.Live {
			if err != nil && !lostToContextEnd(ctx, err) {
				slog.Warn("dispatch outbox: read role's holder to tell it of its given-up stretches", "role", role, "error", err)
			}
			if err := delayGivenUpNotes(ctx, deps, instance, notes, givenUpHolderBackoff(attempts)); err != nil && !lostToContextEnd(ctx, err) {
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
			if err := delayGivenUpNotes(ctx, deps, instance, notes, retry.Delay(attempts+1)); err != nil {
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
	rows, err := deps.Store.Pool.Query(ctx, givenUpNotesQuery, batchSize, publisherHold, instance, GivenUpNoteLife)
	if err != nil {
		return nil, err
	}
	var byRole [][]givenUpNote
	var note givenUpNote
	var from, through int64
	var fromAt, throughAt *time.Time
	if _, err := pgx.ForEachRow(rows, []any{&note.id, &note.stream, &note.role, &note.keepFor, &note.reason,
		&from, &through, &fromAt, &throughAt, &note.forwardUnconfirmed, &note.replaced, &note.attempts}, func() error {
		read := note
		read.from, read.through = uint64(from), uint64(through)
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

func (o *Outbox) pruneGivenUpNotes(ctx context.Context, hold fence) (failed bool) {
	if ctx.Err() != nil || o.pastDeadline(hold) {
		return false
	}
	if !o.givenUpNotesPrunedAt.IsZero() && time.Since(o.givenUpNotesPrunedAt) < keptExpiryReadEvery {
		return false
	}
	prune, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	rows, err := o.deps.Store.Pool.Query(prune, `
		delete from outbox_role_given_up_notes
		where posted_at is null and noted_at <= now() - $1::interval
		  and exists (select 1 from duty_holds where name = $2 and holder = $3 and expires_at > now())
		returning role
	`, GivenUpNoteLife, publisherHold, o.instance)
	if err != nil {
		if !lostToContextEnd(ctx, err) {
			slog.Error("dispatch outbox: drop the given-up stretches past their life", "error", err)
		}
		return true
	}
	dropped, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		if !lostToContextEnd(ctx, err) {
			slog.Error("dispatch outbox: drop the given-up stretches past their life", "error", err)
		}
		return true
	}
	o.givenUpNotesPrunedAt = time.Now()
	byRole := map[string]int{}
	for _, role := range dropped {
		byRole[role]++
	}
	for _, role := range slices.Sorted(maps.Keys(byRole)) {
		o.deps.GivenUpNotesExpired.Add(int64(byRole[role]))
		slog.Warn("dispatch outbox: dropped given-up stretches no live holder of the role took within their life; the role's holder was never told of them",
			"role", role, "stretches", byRole[role], "life", GivenUpNoteLife)
	}
	return false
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

func delayGivenUpNotes(ctx context.Context, deps Deps, instance uuid.UUID, notes []givenUpNote, wait time.Duration) error {
	_, err := deps.Store.Pool.Exec(ctx, `
		update outbox_role_given_up_notes
		set attempt_count = attempt_count + 1, next_attempt_at = now() + $2::interval
		where id = any($1) and posted_at is null
		  and exists (select 1 from duty_holds where name = $4 and holder = $3 and expires_at > now())
	`, givenUpNoteIDs(notes), wait, instance, publisherHold)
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
	lane := "default lane"
	if note.keepFor != "" {
		lane = "lane kept for " + note.keepFor
	}
	line := fmt.Sprintf("- Envoy gave up the copies on the role's %s stored %s unread: they lay too far back in the stream to read without stalling it.", lane, span)
	switch {
	case note.replaced:
		line = fmt.Sprintf("- Envoy gave up the copies on the role's %s at %s of `%s`, the stream that held them before this one: that stream was replaced, and its copies went with it when it was replaced, so none of them was delivered.", lane, span, note.stream)
	case note.reason != bus.KeptGivenUpBelowFloor:
		line = fmt.Sprintf("- Envoy gave up the role's %s stored %s unread: it cannot tell whether the lane held copies there, so it may have held some that were never delivered, or none.", lane, span)
	}
	if note.forwardUnconfirmed {
		line += " A forward of one of them to the role's holder had begun, so that one may have arrived."
	}
	return line + "\n"
}

func stamp(at time.Time) string {
	return at.UTC().Format(time.RFC3339)
}
