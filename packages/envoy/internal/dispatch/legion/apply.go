package legion

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (in *Intake) callRead(project string, current cursor) {
	if !current.readFor("", in.clock.Now(), 0, false, nil).read {
		return
	}
	in.mu.Lock()
	calling := in.waiting.calling
	if calling[project] {
		in.mu.Unlock()
		return
	}
	calling[project] = true
	in.mu.Unlock()
	called := func() {
		in.mu.Lock()
		delete(calling, project)
		in.mu.Unlock()
	}
	if !in.durable.Queue(project, func(ctx context.Context) {
		defer called()
		in.startingPoint(ctx, project, false)
	}) {
		called()
		return
	}
	if in.callQueued != nil {
		in.callQueued(project)
	}
}

type messageAttempt struct {
	message   stateMessage
	bytes     int
	msg       *natsgo.Msg
	seq       int64
	delivered uint64
	pending   *wholeRead
	readMade  bool
	readGood  bool
	cursor    cursor
	reason    string
	back      time.Duration
	released  bool
	holds     int
	refusal   *pgconn.PgError
}

func (a *messageAttempt) answered(answer readAnswer) {
	a.back, a.released, a.holds = answer.back, answer.release, answer.holds
}

func deliveryOf(msg *natsgo.Msg) (seq int64, delivered uint64) {
	meta, err := msg.Metadata()
	if err != nil {
		return 0, 0
	}
	return int64(meta.Sequence.Stream), meta.NumDelivered
}

func (in *Intake) applyMessage(ctx context.Context, attempt *messageAttempt) (outcome, error) {
	if attempt.refusal != nil {
		return in.readRefused(ctx, attempt)
	}
	result, read, err := in.applyBatch(ctx, attempt)
	if refusal := refusedForGood(err); refusal != nil {
		attempt.refusal = refusal
		return in.readRefused(ctx, attempt)
	}
	if err != nil || read == nil {
		return result, err
	}
	if blocked, err := in.startBlocked(ctx, read.reason); err != nil || blocked {
		if blocked && attempt.cursor.heldBy(attempt.seq) {
			err = owe(ctx, in.pool, attempt.message.Project, readAnswer{release: true}, attempt.seq)
		}
		return outcomeEarlierBuild, err
	}
	return in.makeRead(ctx, attempt, *read)
}

func (in *Intake) readRefused(ctx context.Context, attempt *messageAttempt) (outcome, error) {
	setting, current, found, err := in.position(ctx, attempt.message.Project)
	finishes, dropped := current.finishesUnapplied(attempt.message, setting.StateURL, attempt.seq)
	if err != nil || !found || !current.follows(setting.StateURL) || finishes {
		if refusedForGood(err) != nil {
			err = nil
		}
		return outcomeDone, err
	}
	attempt.reason = ownRead(ReadReasonRefused, attempt.readMade)
	if dropped {
		attempt.reason = ""
	}
	answer, err := in.answerRead(ctx, in.pool, attempt, current, attempt.reason)
	if err != nil {
		if refusedForGood(err) != nil {
			err = nil
		}
		return outcomeDone, err
	}
	if !answer.read {
		attempt.answered(answer)
		return outcomeDone, nil
	}
	result, err := in.makeRead(ctx, attempt, answer.of(setting))
	if refusedForGood(err) != nil {
		return outcomeDone, nil
	}
	return result, err
}

func refusedForGood(err error) *pgconn.PgError {
	s := store.ReadSQLState(err)
	if s.DataException() || s.IntegrityConstraintViolation() {
		return s.PgError()
	}
	return nil
}

func (in *Intake) answerRead(ctx context.Context, db Execer, attempt *messageAttempt, current cursor, reason string) (readAnswer, error) {
	answer := current.readFor(reason, in.clock.Now(), attempt.seq, attempt.readMade, nil)
	if answer.read {
		if reason == ReadReasonStore {
			answer.store = attempt.message.StateID
		}
		return answer, nil
	}
	if err := owe(ctx, db, attempt.message.Project, answer, attempt.seq); err != nil {
		return readAnswer{}, err
	}
	return answer, nil
}

func judge(current cursor, held []part, stateURL string, message stateMessage, readMade, readGood bool) (outcome, string) {
	if current.drops(message, stateURL) {
		return outcomeForgotten, ""
	}
	if !current.follows(stateURL) {
		return outcomeNoStore, ReadReasonStart
	}
	result, reason := outcomeDone, ""
	switch {
	case current.stateID == nil:
		result = outcomeNoStore
	case *current.stateID != message.StateID:
		result, reason = outcomeOtherStore, ReadReasonStore
	case readGood:
		if current.lastSeq != nil && message.FirstSeq > *current.lastSeq+1 {
			result = outcomeBeyond
		}
	default:
		reason = message.unfollowed(current, held)
		switch {
		case reason != "":
			result = outcomeUnfollowed
		case message.movesSchema(current, held):
			reason = ReadReasonSchema
		}
	}
	return result, ownRead(reason, readMade)
}

func ownRead(reason string, readMade bool) string {
	if readMade {
		return ""
	}
	return reason
}

func (in *Intake) applyBatch(ctx context.Context, attempt *messageAttempt) (outcome, *owedRead, error) {
	message := attempt.message
	project := message.Project
	tx, err := in.pool.Begin(ctx)
	if err != nil {
		return outcomeDone, nil, fmt.Errorf("open the transaction of the Legion state events of %s: %w", project, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	stateURL, current, found, err := lockPosition(ctx, tx, project)
	if err != nil {
		return outcomeDone, nil, err
	}
	if !found {
		return outcomeDropped, nil, nil
	}
	if current.releases(attempt.seq) {
		attempt.cursor = current
		result, err := endHold(ctx, tx, project, current, attempt.seq, message.StateID)
		return result, nil, err
	}
	held, err := heldParts(ctx, tx, project)
	if err != nil {
		return outcomeDone, nil, err
	}
	result, reason := judge(current, held, stateURL, message, attempt.readMade, attempt.readGood)
	attempt.cursor, attempt.reason = current, reason
	if finishes, _ := current.finishesUnapplied(message, stateURL, attempt.seq); finishes {
		_ = tx.Rollback(ctx)
		in.callRead(project, current)
		return result, nil, nil
	}
	var refreshGenerations bool
	if !attempt.readMade && (result == outcomeDone || result == outcomeUnfollowed) &&
		(current.run == nil || *current.run != message.Run) && message.boots() {
		refreshGenerations, err = clearBootGenerations(ctx, tx, project, message.At)
		if err != nil {
			return outcomeDone, nil, err
		}
		if refreshGenerations && reason == "" {
			reason = ReadReasonBoot
			attempt.reason = reason
		}
	}
	answer, err := in.answerRead(ctx, tx, attempt, current, reason)
	if err != nil {
		return outcomeDone, nil, err
	}
	if answer.read {
		if refreshGenerations {
			if err := tx.Commit(ctx); err != nil {
				return outcomeDone, nil, fmt.Errorf("commit the generation reset of %s: %w", project, err)
			}
		}
		read := answer.of(Settings{Project: project, StateURL: stateURL})
		return outcomeDone, &read, nil
	}
	finish := func(result outcome) (outcome, *owedRead, error) {
		if err := tx.Commit(ctx); err != nil {
			return outcomeDone, nil, fmt.Errorf("commit the Legion state events of %s: %w", project, err)
		}
		attempt.answered(answer)
		return result, nil, nil
	}
	if result != outcomeDone {
		return finish(result)
	}
	if n := len(held); n > 0 && message.Seq <= held[n-1].lastSeq {
		return finish(outcomeDone)
	}
	var transaction []stateEvent
	bytes := attempt.bytes
	for _, one := range held {
		transaction = append(transaction, one.events...)
		bytes += one.bytes
	}
	transaction = append(transaction, message.Events...)
	events := eventsAfter(transaction, current.lastSeq)
	if len(events) == 0 {
		return finish(outcomeDone)
	}
	if message.More {
		if err := holdPart(ctx, tx, project, message, attempt.bytes); err != nil {
			return outcomeDone, nil, err
		}
		return finish(outcomeDone)
	}
	if _, err := recordEvents(ctx, tx, project, message.At, lastValues(events)); err != nil {
		return outcomeDone, nil, err
	}
	if _, err := tx.Exec(ctx, insertRead, project, message.At, true, nil, bytes, readKindEvents, nil); err != nil {
		return outcomeDone, nil, fmt.Errorf("store the Legion state events of %s: %w", project, err)
	}
	var run *string
	if message.Run != "" {
		run = &message.Run
	}
	var schemaVersion *int64
	for _, event := range events {
		if event.Kind == eventBoot {
			schemaVersion = &event.SchemaVersion
		}
	}
	if _, err := tx.Exec(ctx, `
		update legion_event_cursors
		set last_seq = $2, run = $3, schema_version = coalesce($4, schema_version)
		where project = $1
	`, project, message.Seq, run, schemaVersion); err != nil {
		return outcomeDone, nil, fmt.Errorf("move where the Legion events of %s stand: %w", project, err)
	}
	if len(held) > 0 {
		if _, err := tx.Exec(ctx, `delete from legion_event_parts where project = $1`, project); err != nil {
			return outcomeDone, nil, fmt.Errorf("delete the held state events of %s: %w", project, err)
		}
	}
	if err := NotifyRead(ctx, tx, project); err != nil {
		return outcomeDone, nil, err
	}
	return finish(outcomeDone)
}
