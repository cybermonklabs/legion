package asks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Rewriting is a run in which a model rewords an ask. An ask keeps its newest run alone, so a
// write of a run that a newer one replaced changes nothing. Such a write takes no owner's lock:
// each piece of a draft would wait for a settlement of the document.
type Rewriting struct{ AskID, Run string }

// NewRewriting is what a run starts with.
type NewRewriting struct {
	AskedBy      model.Actor
	Original     model.TextWording
	Instructions string
	// Question is the message that already asks the ask's author something, or nil.
	Question *string
	// Bound is how long a run that sends no heartbeat can go on.
	Bound time.Duration
}

// Start stores the run and returns when it started. It returns pgx.ErrNoRows while another run of
// the ask goes on.
func (r Rewriting) Start(ctx context.Context, tx pgx.Tx, start NewRewriting) (time.Time, error) {
	askedBy, err := json.Marshal(start.AskedBy)
	if err != nil {
		return time.Time{}, fmt.Errorf("encode who asked for the rewrite of ask %s: %w", r.AskID, err)
	}
	original, err := json.Marshal(start.Original)
	if err != nil {
		return time.Time{}, fmt.Errorf("encode the original of ask %s's rewrite: %w", r.AskID, err)
	}
	var startedAt time.Time
	err = tx.QueryRow(ctx, `
		insert into ask_rewrites (ask_id, run, state, asked_by, original, instructions, question_message, heartbeat_at)
		values ($1, $2, 'rewriting', $3, $4, nullif($5::text, ''), $6, now())
		on conflict (ask_id) do update
		set run = excluded.run, state = 'rewriting', asked_by = excluded.asked_by, original = excluded.original,
			instructions = excluded.instructions,
			question_message = excluded.question_message, reason = null, calls = '[]', started_at = now(), finished_at = null,
			first_text_at = null, refined_at = null, draft = null, heartbeat_at = now()
		where ask_rewrites.state <> 'rewriting' or `+rows.StoppedRewrite("ask_rewrites", rows.Interval(start.Bound))+`
		returning started_at`,
		r.AskID, r.Run, askedBy, original, start.Instructions, start.Question).Scan(&startedAt)
	return startedAt, err
}

// State returns the state of the run, or "" where a newer run took its place.
func (r Rewriting) State(ctx context.Context, q store.Queryer) (string, error) {
	var run, state string
	if err := q.QueryRow(ctx, `select run::text, state from ask_rewrites where ask_id = $1`, r.AskID).Scan(&run, &state); err != nil {
		return "", err
	}
	if run != r.Run {
		return "", nil
	}
	return state, nil
}

// Beat says that the run still goes on.
func (r Rewriting) Beat(ctx context.Context, pool *store.Pool) error {
	_, err := pool.Exec(ctx, `
		update ask_rewrites set heartbeat_at = now() where ask_id = $1 and run = $2 and finished_at is null`, r.AskID, r.Run)
	return err
}

// Draft stores the text that the model wrote so far, or nil, and returns when its first text came.
// first says that body is that first text.
func (r Rewriting) Draft(ctx context.Context, pool *store.Pool, body *string, first bool) (*time.Time, error) {
	var firstText *time.Time
	err := pool.QueryRow(ctx, `
		update ask_rewrites set draft = $3,
			first_text_at = case when $4 then coalesce(first_text_at, now()) else first_text_at end
		where ask_id = $1 and run = $2 and state = 'rewriting'
		returning first_text_at`, r.AskID, r.Run, body, first).Scan(&firstText)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return firstText, err
}

// RecordCalls stores the run's calls of the model, as JSON.
func (r Rewriting) RecordCalls(ctx context.Context, pool *store.Pool, calls []byte) error {
	_, err := pool.Exec(ctx, `update ask_rewrites set calls = $3 where ask_id = $1 and run = $2`, r.AskID, r.Run, calls)
	return err
}

// QueueQuestion stores the message in which the run asks the ask's author something.
func (r Rewriting) QueueQuestion(b *store.WriteBatch, messageID string) {
	b.Queue("", `update ask_rewrites set question_message = $3 where ask_id = $1 and run = $2`, r.AskID, r.Run, messageID)
}

// QueueRewritten ends the run whose words the ask took over at a time.
func (r Rewriting) QueueRewritten(b *store.WriteBatch, at time.Time) {
	b.Queue("", `update ask_rewrites set state = 'rewritten', finished_at = $3, first_text_at = coalesce(first_text_at, $3),
			draft = null where ask_id = $1 and run = $2`, r.AskID, r.Run, at)
}

// QueueRefined says when the ask took over the words that followed its author's answer.
func (r Rewriting) QueueRefined(b *store.WriteBatch, at time.Time) {
	b.Queue("", `update ask_rewrites set refined_at = $3 where ask_id = $1 and run = $2`, r.AskID, r.Run, at)
}

// Fail ends the run with a reason and returns the wording that it started from. It returns
// pgx.ErrNoRows for a run that ended before or that a newer one replaced.
func (r Rewriting) Fail(ctx context.Context, tx pgx.Tx, reason string) (model.TextWording, time.Time, error) {
	var stored []byte
	var finishedAt time.Time
	if err := tx.QueryRow(ctx, `
		update ask_rewrites set state = 'failed', reason = $3, finished_at = now(), draft = null
		where ask_id = $1 and run = $2 and state = 'rewriting'
		returning original, finished_at`, r.AskID, r.Run, reason).Scan(&stored, &finishedAt); err != nil {
		return model.TextWording{}, time.Time{}, err
	}
	var original model.TextWording
	if err := json.Unmarshal(stored, &original); err != nil {
		return model.TextWording{}, time.Time{}, fmt.Errorf("read the original of ask %s's rewrite: %w", r.AskID, err)
	}
	return original, finishedAt, nil
}
