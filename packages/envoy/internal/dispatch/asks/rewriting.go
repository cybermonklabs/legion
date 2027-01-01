package asks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/rows"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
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
// the ask goes on. The run's start and first heartbeat are the time of this statement, not of its
// transaction's start: the transaction may have waited for the row's lock (LockRewrite), and a
// heartbeat dated back past that wait could lapse before the run's first write (rows.LiveRewrite).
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
		insert into ask_rewrites (ask_id, run, state, asked_by, original, instructions, question_message, started_at, heartbeat_at)
		values ($1, $2, 'rewriting', $3, $4, nullif($5::text, ''), $6, statement_timestamp(), statement_timestamp())
		on conflict (ask_id) do update
		set run = excluded.run, state = 'rewriting', asked_by = excluded.asked_by, original = excluded.original,
			instructions = excluded.instructions,
			question_message = excluded.question_message, reason = null, calls = '[]', started_at = excluded.started_at, finished_at = null,
			first_text_at = null, refined_at = null, draft = null, heartbeat_at = excluded.heartbeat_at
		where ask_rewrites.state <> 'rewriting' or `+rows.StoppedRewrite("ask_rewrites", rows.Interval(start.Bound))+`
		returning started_at`,
		r.AskID, r.Run, askedBy, original, start.Instructions, start.Question).Scan(&startedAt)
	return startedAt, err
}

// LockRewrite takes the lock of the row of the ask's newest run, where the ask has one, until tx
// ends. A run names its side question on that row in the transaction that stores the question
// (QueueQuestion), so a look for a waiting question after the lock (Reads.WaitingQuestionUnchecked)
// reads the question once that transaction has committed, and not the row as it was before: a run
// that then takes the row over from a run whose heartbeat lapsed joins that question and asks none
// of its own.
func LockRewrite(ctx context.Context, tx pgx.Tx, askID string) error {
	return store.ExecLockWait(ctx, tx, `select 1 from ask_rewrites where ask_id = $1 for update`, askID)
}

// State returns the state of the run, or "" where a newer run took its place. A run whose heartbeat
// lapsed (rows.LiveRewrite) is failed, as a read of the ask gives it ("the rewrite did not
// finish"), though its row still says rewriting: no write of its outcome follows that read.
func (r Rewriting) State(ctx context.Context, q store.Queryer) (string, error) {
	var run, state string
	if err := q.QueryRow(ctx, `
		select run::text, case when state = 'rewriting' and not `+rows.LiveRewrite("ask_rewrites")+` then 'failed' else state end
		from ask_rewrites where ask_id = $1`, r.AskID).Scan(&run, &state); err != nil {
		return "", err
	}
	if run != r.Run {
		return "", nil
	}
	return state, nil
}

// StartedAt names the accepted start of this exact run for its document write.
func (r Rewriting) StartedAt(ctx context.Context, q store.Queryer) (time.Time, error) {
	var at time.Time
	err := q.QueryRow(ctx, `select started_at from ask_rewrites where ask_id = $1 and run = $2`, r.AskID, r.Run).Scan(&at)
	return at, err
}

// Beat says that the run still goes on. It renews no heartbeat that lapsed (rows.LiveRewrite): a
// read may have given the run as stopped, and the run stays stopped.
func (r Rewriting) Beat(ctx context.Context, pool *store.Pool) error {
	_, err := pool.Exec(ctx, `
		update ask_rewrites set heartbeat_at = now()
		where ask_id = $1 and run = $2 and finished_at is null and `+rows.LiveRewrite("ask_rewrites"), r.AskID, r.Run)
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

// ErrRunEnded is the failure of a write that a run makes only while it holds its ask's row
// rewriting, where it no longer does: it wrote its own outcome, a newer run took its place, or its
// heartbeat lapsed (rows.LiveRewrite), so a read gives it as stopped.
var ErrRunEnded = errors.New("the rewrite run no longer holds its ask's row rewriting")

// QueueQuestion stores the message in which the run asks the ask's author something. It fails the
// batch with ErrRunEnded where the run no longer holds the ask's row rewriting, so the message's
// transaction rolls back: the session gets no question for a run that has written its outcome,
// that a newer run replaced, whose own press may have asked one, or that a read gave as stopped.
func (r Rewriting) QueueQuestion(b *store.WriteBatch, messageID string) {
	b.Queue("", `update ask_rewrites set question_message = $3
		where ask_id = $1 and run = $2 and state = 'rewriting' and `+rows.LiveRewrite("ask_rewrites"),
		r.AskID, r.Run, messageID).Exec(ranWhileRewriting)
}

// QueueRewritten ends the run whose words the ask took over at a time. It fails the batch with
// ErrRunEnded where the run no longer holds the ask's row rewriting, so the ask keeps its words.
func (r Rewriting) QueueRewritten(b *store.WriteBatch, at time.Time) {
	b.Queue("", `update ask_rewrites set state = 'rewritten', finished_at = $3, first_text_at = coalesce(first_text_at, $3),
			draft = null where ask_id = $1 and run = $2 and state = 'rewriting' and `+rows.LiveRewrite("ask_rewrites"),
		r.AskID, r.Run, at).Exec(ranWhileRewriting)
}

func ranWhileRewriting(tag pgconn.CommandTag) error {
	if tag.RowsAffected() == 0 {
		return ErrRunEnded
	}
	return nil
}

// QueueRefined says when the ask took over the words that followed its author's answer.
func (r Rewriting) QueueRefined(b *store.WriteBatch, at time.Time) {
	b.Queue("", `update ask_rewrites set refined_at = $3 where ask_id = $1 and run = $2`, r.AskID, r.Run, at)
}

// Fail ends the run with a reason and returns the wording that it started from. It returns
// pgx.ErrNoRows for a run that ended before, that a newer one replaced, or whose heartbeat lapsed
// (rows.LiveRewrite): a read gave that run as stopped, and its reason stays the one that read gave.
func (r Rewriting) Fail(ctx context.Context, tx pgx.Tx, reason string) (model.TextWording, time.Time, error) {
	var stored []byte
	var finishedAt time.Time
	if err := tx.QueryRow(ctx, `
		update ask_rewrites set state = 'failed', reason = $3, finished_at = now(), draft = null
		where ask_id = $1 and run = $2 and state = 'rewriting' and `+rows.LiveRewrite("ask_rewrites")+`
		returning original, finished_at`, r.AskID, r.Run, reason).Scan(&stored, &finishedAt); err != nil {
		return model.TextWording{}, time.Time{}, err
	}
	var original model.TextWording
	if err := json.Unmarshal(stored, &original); err != nil {
		return model.TextWording{}, time.Time{}, fmt.Errorf("read the original of ask %s's rewrite: %w", r.AskID, err)
	}
	return original, finishedAt, nil
}

// RunningUnchecked is the run of the ask that goes on, as the page shows it.
func RunningUnchecked(ctx context.Context, q store.Queryer, askID string) (model.TextRewrite, error) {
	var original []byte
	var startedAt time.Time
	rewrite := model.TextRewrite{State: model.RewriteRewriting, By: model.RewriteByPerson}
	if err := q.QueryRow(ctx, `select original, started_at, coalesce(instructions, '') from ask_rewrites where ask_id = $1`, askID).Scan(
		&original, &startedAt, &rewrite.Instructions); err != nil {
		return model.TextRewrite{}, err
	}
	rewrite.At = startedAt.UTC()
	if err := json.Unmarshal(original, &rewrite.Original); err != nil {
		return model.TextRewrite{}, fmt.Errorf("read the original of ask %s's rewrite: %w", askID, err)
	}
	return rewrite, nil
}

// SideQuestion is what a run asked the ask's author.
type SideQuestion struct {
	Message, Question string
	// Until is when the run stops waiting for the answer, by the clock of the server.
	Until time.Time
}

// WaitingQuestionUnchecked is the question of the ask's newest run that its author can still answer,
// or nil.
func (r *Reads) WaitingQuestionUnchecked(ctx context.Context, askID string) (*SideQuestion, error) {
	var asked SideQuestion
	var left float64
	wait := rows.Interval(r.QuestionWait)
	err := r.db.QueryRow(ctx, `
		select m.id::text, m.body, extract(epoch from m.created_at + `+wait+` - now())::float8
		from ask_rewrites r join messages m on m.id = r.question_message
		where r.ask_id = $1 and m.created_at > now() - `+wait+`
			and not exists (select 1 from messages reply where reply.in_reply_to = m.id and reply.author->>'kind' = 'session')
			and not coalesce((select bool_and(state = 'failed') from message_deliveries where message_id = m.id), false)`,
		askID).Scan(&asked.Message, &asked.Question, &left)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	asked.Until = r.Now().Add(time.Duration(left * float64(time.Second)))
	return &asked, nil
}

// DraftFor is the text of the ask's newest run, for the person who asked for it, and whether the
// run still goes on. When started is given, the run must have started at that time.
func (r *Reads) DraftFor(ctx context.Context, askID, login string, started *time.Time) (draft *string, running bool, err error) {
	err = r.db.QueryRow(ctx, `
		select case when running and r.asked_by->>'kind' = 'user' and r.asked_by->>'id' = $2 then r.draft end, running
		from ask_rewrites r, lateral (select r.state = 'rewriting' and not `+rows.StoppedRewrite("r", rows.Interval(r.RewriteBound))+` as running) l
		where r.ask_id = $1 and ($3::timestamptz is null or r.started_at = $3)`, askID, login, started).Scan(&draft, &running)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	return draft, running, err
}
