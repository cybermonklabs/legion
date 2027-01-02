package store

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testwait"
)

const oneRowPerson = `{"kind":"user","id":"alice"}`

const oneRowAttempt = `comment_id = $1 and target = $2 and attempt = 1`

const oneRowQueued = `post_id = $1 and target = $2 and attempt = 1`

const oneRowLock = `select 1 from comment_deliveries where ` + oneRowAttempt + ` for update`

const olderEndsSending = `update delivery_intents set state = $3, last_error = $4, settled_at = now(), next_attempt_at = null
	where ` + oneRowQueued + ` and state = 'pending'`

const newerEndsSending = `update comment_deliveries set send_outcome = $3, send_last_error = $4, send_ended_at = now(), send_next_try_at = null
	where ` + oneRowAttempt + ` and send_key is not null and send_ended_at is null`

const olderClaimsBoth = `with att as (
		update comment_deliveries set claimed_at = now() where ` + oneRowAttempt + ` and state = 'pending' returning claimed_at
	)
	update delivery_intents set claimed_at = (select claimed_at from att)
	where ` + oneRowQueued + ` and state = 'pending' and exists (select from att)`

type oneRowWriter interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

type oneRowWorld struct{ database *Store }

func (w oneRowWorld) begin(t *testing.T) (pgx.Tx, uint32) {
	t.Helper()
	tx, err := w.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	var pid uint32
	if err := tx.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return tx, pid
}

func oneRowExec(t *testing.T, q oneRowWriter, what, statement string, args ...any) int64 {
	t.Helper()
	tag, err := q.Exec(t.Context(), statement, args...)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return tag.RowsAffected()
}

func oneRowCommit(t *testing.T, tx pgx.Tx) {
	t.Helper()
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func attemptWithoutKey(t *testing.T, q Queryer, target string) string {
	t.Helper()
	var comment string
	if err := q.QueryRow(t.Context(), `insert into comments (issue_key, author, body) values ('ROW-1', $1, 'For one agent.') returning id::text`,
		oneRowPerson).Scan(&comment); err != nil {
		t.Fatalf("write the comment: %v", err)
	}
	if err := q.QueryRow(t.Context(), `insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at)
		values ($1, $2, 1, 'aside', 'pending', now()) returning comment_id::text`, comment, target).Scan(&comment); err != nil {
		t.Fatalf("write the attempt: %v", err)
	}
	return comment
}

func olderQueues(t *testing.T, q oneRowWriter, kind, comment, target, key string) {
	t.Helper()
	oneRowExec(t, q, "queue the post as the build before does", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee, reason, delivery,
			connected_only, dedupe_id, claimed_at)
		values ($1, $2, $3, 1, 41, 'issue:ROW-1', 7, substring($3 from position(':' in $3) + 1), 'mention', 'aside', false, $4, now())`,
		kind, comment, target, key)
}

func newerQueues(t *testing.T, q oneRowWriter, comment, target, key string) {
	t.Helper()
	newerQueuesUnder(t, q, comment, target, 1, key, 41)
}

func newerQueuesUnder(t *testing.T, q oneRowWriter, comment, target string, attempt int, key string, event int64) {
	t.Helper()
	oneRowExec(t, q, "queue the post as the new build does", `
		update comment_deliveries set send_key = $4, send_event_id = $5, send_event_owner = 'issue:ROW-1', send_event_seq = 7,
			send_queued_at = now(), send_tries = 0
		where comment_id = $1 and target = $2 and attempt = $3`, comment, target, attempt, key, event)
}

type sendingOfAttempt struct {
	State, Key, Outcome string
	Ended, Tried        bool
}

func readSendings(t *testing.T, q Queryer, comment string) []sendingOfAttempt {
	t.Helper()
	rows, err := q.Query(t.Context(), `
		select state, coalesce(send_key, ''), coalesce(send_outcome, ''), send_ended_at is not null, send_first_tried_at is not null
		from comment_deliveries where comment_id = $1 order by target, attempt`, comment)
	if err != nil {
		t.Fatal(err)
	}
	sendings, err := pgx.CollectRows(rows, pgx.RowToStructByPos[sendingOfAttempt])
	if err != nil {
		t.Fatalf("read the sending on the attempt: %v", err)
	}
	return sendings
}

type queueRow struct {
	Kind, Key, State string
	Tried, Marked    bool
}

func readQueue(t *testing.T, q Queryer, comment string) []queueRow {
	t.Helper()
	rows, err := q.Query(t.Context(), `
		select post_kind, dedupe_id, state, first_tried_at is not null, comment_relay_first_tried_at is not null
		from delivery_intents where post_id = $1 order by created_at, dedupe_id`, comment)
	if err != nil {
		t.Fatal(err)
	}
	queued, err := pgx.CollectRows(rows, pgx.RowToStructByPos[queueRow])
	if err != nil {
		t.Fatalf("read the queue: %v", err)
	}
	return queued
}

func requireSendings(t *testing.T, q Queryer, when, comment string, want ...sendingOfAttempt) {
	t.Helper()
	if got := readSendings(t, q, comment); !slices.Equal(got, want) {
		t.Errorf("%s: the attempt holds %+v, want %+v", when, got, want)
	}
}

func requireQueue(t *testing.T, q Queryer, when, comment string, want ...queueRow) {
	t.Helper()
	if got := readQueue(t, q, comment); !slices.Equal(got, want) {
		t.Errorf("%s: the queue holds %+v, want %+v", when, got, want)
	}
}

func requireBothSidesAgree(t *testing.T, q Queryer, when, comment string) {
	t.Helper()
	var attempt, queued string
	if err := q.QueryRow(t.Context(), `
		select row(d.send_event_id, d.send_event_owner, d.send_event_seq, d.send_key, d.send_queued_at, d.send_tries, d.send_first_tried_at,
				d.send_next_try_at, d.send_last_error, d.send_holder, d.send_holder_epoch, d.send_ended_at, coalesce(d.send_outcome, 'pending'),
				d.send_receipt_event_id)::text,
			row(i.event_id, i.event_owner, i.event_seq, i.dedupe_id, i.created_at, i.attempt_count, i.first_tried_at, i.next_attempt_at,
				i.last_error, i.holder_at_send, i.holder_epoch_at_send, i.settled_at, i.state, i.receipt_event_id)::text
		from comment_deliveries d join delivery_intents i
			on i.post_id = d.comment_id and i.target = d.target and i.attempt = d.attempt and i.dedupe_id = d.send_key
		where d.comment_id = $1`, comment).Scan(&attempt, &queued); err != nil {
		t.Fatalf("%s: read the attempt beside its row of the queue: %v", when, err)
	}
	if attempt != queued {
		t.Errorf("%s: the attempt holds %s and the queue %s", when, attempt, queued)
	}
}

type keptEnd struct {
	Kind, Envelope string
	Unconfirmed    bool
}

func readKeptEnds(t *testing.T, q Queryer, comment string) []keptEnd {
	t.Helper()
	rows, err := q.Query(t.Context(), `select post_kind, envelope_id, forward_unconfirmed from kept_delivery_expiries
		where post_id = $1 order by envelope_id, post_kind`, comment)
	if err != nil {
		t.Fatal(err)
	}
	ends, err := pgx.CollectRows(rows, pgx.RowToStructByPos[keptEnd])
	if err != nil {
		t.Fatal(err)
	}
	return ends
}

func requireEndedCopies(t *testing.T, q Queryer, when, comment, onAttempt string, notices ...keptEnd) {
	t.Helper()
	var held string
	var same bool
	if err := q.QueryRow(t.Context(), `select coalesce(send_ended_envelopes::text, 'none'), send_ended_envelopes is not distinct from $2::jsonb
		from comment_deliveries where comment_id = $1`, comment, onAttempt).Scan(&held, &same); err != nil {
		t.Fatalf("%s: read the ended copies on the attempt: %v", when, err)
	}
	if !same {
		t.Errorf("%s: the attempt holds the ended copies %s, want %s", when, held, onAttempt)
	}
	if got := readKeptEnds(t, q, comment); !slices.Equal(got, notices) {
		t.Errorf("%s: the notices are %+v, want %+v", when, got, notices)
	}
}

func TestAttemptInOneRow(t *testing.T) {
	t.Parallel()
	w := oneRowWorld{openTestStore(t)}
	pool := w.database.Pool
	oneRowExec(t, pool, "write the project", `insert into projects (key, name, default_assignee) values ('ROW', 'One row', $1)`, oneRowPerson)
	oneRowExec(t, pool, "write the issue", `insert into issues (key, project_key, number, title, created_by, rank)
		values ('ROW-1', 'ROW', 1, 'One row', $1, 'U0001')`, oneRowPerson)
	const session, role = "session:one", "role:crew"

	t.Run("a comment of the build before still mentions somebody", func(t *testing.T) {
		tx, _ := w.begin(t)
		comment := attemptWithoutKey(t, tx, session)
		requireQueue(t, tx, "before the build before queues its post", comment)
		olderQueues(t, tx, "comment", comment, session, "first")
		oneRowCommit(t, tx)
		requireSendings(t, pool, "after the commit", comment, sendingOfAttempt{State: "pending", Key: "first"})
		requireQueue(t, pool, "after the commit", comment, queueRow{Kind: "comment", Key: "first", State: "pending"})
		requireBothSidesAgree(t, pool, "after the commit", comment)

		oneRowExec(t, pool, "claim both rows", olderClaimsBoth, comment, session)
		oneRowExec(t, pool, "mark the try", `update delivery_intents set first_tried_at = now(), comment_relay_first_tried_at = now(),
			holder_at_send = 'holder', holder_epoch_at_send = 3 where `+oneRowQueued, comment, session)
		oneRowExec(t, pool, "count a try", `update delivery_intents set attempt_count = attempt_count + 1, last_error = 'no answer',
			next_attempt_at = now() + interval '1 minute' where `+oneRowQueued, comment, session)
		requireBothSidesAgree(t, pool, "after a try of the build before", comment)
		oneRowExec(t, pool, "end the sending", olderEndsSending, comment, session, "sent", nil)
		requireSendings(t, pool, "after the end", comment, sendingOfAttempt{State: "pending", Key: "first", Outcome: "sent", Ended: true, Tried: true})
		requireBothSidesAgree(t, pool, "after the end", comment)
	})

	t.Run("a statement of the build before that writes both rows keeps what it wrote", func(t *testing.T) {
		tx, _ := w.begin(t)
		comment := attemptWithoutKey(t, tx, session)
		olderQueues(t, tx, "comment", comment, session, "both")
		oneRowCommit(t, tx)
		oneRowExec(t, pool, "move both rows and the first try", `
			with attempt as (update comment_deliveries set claimed_at = null where `+oneRowAttempt+`)
			update delivery_intents set created_at = created_at - interval '1 day', first_tried_at = now() where `+oneRowQueued, comment, session)
		requireQueue(t, pool, "after the move", comment, queueRow{Kind: "comment", Key: "both", State: "pending", Tried: true})
		requireBothSidesAgree(t, pool, "after the move", comment)
		oneRowExec(t, pool, "end both rows", `
			with attempt as (update comment_deliveries set state = 'failed', error = 'nobody', claimed_at = null where `+oneRowAttempt+`)
			update delivery_intents set state = 'failed', last_error = 'nobody', settled_at = now() where `+oneRowQueued, comment, session)
		requireSendings(t, pool, "after the end", comment, sendingOfAttempt{State: "failed", Key: "both", Outcome: "failed", Ended: true, Tried: true})
		requireBothSidesAgree(t, pool, "after the end", comment)
	})

	t.Run("an old attempt without a key gets no row", func(t *testing.T) {
		comment := attemptWithoutKey(t, pool, session)
		oneRowExec(t, pool, "give the claim back", `update comment_deliveries set claimed_at = null where `+oneRowAttempt, comment, session)
		oneRowExec(t, pool, "claim the attempt", `update comment_deliveries set claimed_at = now() where `+oneRowAttempt, comment, session)
		oneRowExec(t, pool, "end the attempt", `update comment_deliveries set state = 'failed', error = 'nobody', claimed_at = null where `+oneRowAttempt, comment, session)
		requireQueue(t, pool, "after the attempt ended", comment)
		requireSendings(t, pool, "after the attempt ended", comment, sendingOfAttempt{State: "failed"})
	})

	t.Run("a post of the new build reaches the queue in the same commit", func(t *testing.T) {
		tx, _ := w.begin(t)
		comment := attemptWithoutKey(t, tx, role)
		newerQueues(t, tx, comment, role, "k")
		requireQueue(t, pool, "before the commit, to another session", comment)
		oneRowCommit(t, tx)
		requireQueue(t, pool, "after the commit", comment, queueRow{Kind: "comment", Key: "k", State: "pending"})
		requireBothSidesAgree(t, pool, "after the commit", comment)
		var addressee, reason, delivery string
		var claimed bool
		if err := pool.QueryRow(t.Context(), `select i.addressee, i.reason, i.delivery, i.claimed_at = d.claimed_at
			from delivery_intents i join comment_deliveries d on d.comment_id = i.post_id where i.post_id = $1`, comment).
			Scan(&addressee, &reason, &delivery, &claimed); err != nil {
			t.Fatal(err)
		}
		if addressee != "crew" || reason != "mention" || delivery != "aside" || !claimed {
			t.Errorf("the queue's row goes to %q as a %q in the mode %q with the attempt's claim %t, want crew, mention, aside and true",
				addressee, reason, delivery, claimed)
		}
	})

	t.Run("the time that Go writes is the time of the row", func(t *testing.T) {
		comment := attemptWithoutKey(t, pool, session)
		queuedAt := time.Date(2027, 1, 2, 3, 4, 5, 123456789, time.UTC)
		oneRowExec(t, pool, "queue the post at a time with nanoseconds", `update comment_deliveries
			set send_key = 'nano', send_queued_at = $3, send_tries = 0 where `+oneRowAttempt, comment, session, queuedAt)
		oneRowExec(t, pool, "count a try behind the same time", `update comment_deliveries set send_tries = send_tries + 1
			where `+oneRowAttempt+` and send_queued_at = $3`, comment, session, queuedAt)
		requireQueue(t, pool, "after the try", comment, queueRow{Kind: "comment", Key: "nano", State: "pending"})
		requireBothSidesAgree(t, pool, "after the try", comment)
	})

	t.Run("the first row of a pair wins", func(t *testing.T) {
		tx, _ := w.begin(t)
		comment := attemptWithoutKey(t, tx, session)
		olderQueues(t, tx, "message", comment, session, "a-first")
		olderQueues(t, tx, "comment", comment, session, "b-second")
		oneRowCommit(t, tx)
		oneRowExec(t, pool, "count a try of the second row", `update delivery_intents set attempt_count = 5 where post_id = $1 and dedupe_id = 'b-second'`, comment)
		requireSendings(t, pool, "after both rows", comment, sendingOfAttempt{State: "pending", Key: "a-first"})
		requireBothSidesAgree(t, pool, "after both rows", comment)
		oneRowExec(t, pool, "end the sending", newerEndsSending, comment, session, "sent", nil)
		requireQueue(t, pool, "after the end", comment,
			queueRow{Kind: "message", Key: "a-first", State: "sent"}, queueRow{Kind: "comment", Key: "b-second", State: "pending"})
		oneRowExec(t, pool, "end the second row", olderEndsSending+` and dedupe_id = 'b-second'`, comment, session, "refused", "replaced")
		requireSendings(t, pool, "after the second row ended", comment, sendingOfAttempt{State: "pending", Key: "a-first", Outcome: "sent", Ended: true})
	})

	for _, order := range []struct {
		name, first, second string
	}{
		{"two ends of one sending leave the first, the new build's", newerEndsSending, olderEndsSending},
		{"two ends of one sending leave the first, the build before's", olderEndsSending, newerEndsSending},
	} {
		t.Run(order.name, func(t *testing.T) {
			tx, _ := w.begin(t)
			comment := attemptWithoutKey(t, tx, session)
			olderQueues(t, tx, "comment", comment, session, "ends")
			oneRowCommit(t, tx)

			first, firstPID := w.begin(t)
			second, secondPID := w.begin(t)
			oneRowExec(t, first, "lock the attempt", oneRowLock, comment, session)
			oneRowExec(t, first, "end the sending", order.first, comment, session, "sent", nil)
			type ended struct {
				rows int64
				err  error
			}
			answered := make(chan ended, 1)
			go func() {
				if _, err := second.Exec(t.Context(), oneRowLock, comment, session); err != nil {
					answered <- ended{err: err}
					return
				}
				tag, err := second.Exec(t.Context(), order.second, comment, session, "failed", "late")
				answered <- ended{tag.RowsAffected(), err}
			}()
			if answer, early := awaitBlockedBy(t, w.database, firstPID, secondPID, answered); early {
				t.Fatalf("the second end did not wait for the first one: it ended %d rows and answered %v", answer.rows, answer.err)
			}
			oneRowCommit(t, first)
			if answer := testwait.Receive(t, "the second end", answered); answer.err != nil || answer.rows != 0 {
				t.Errorf("the second end changed %d rows and answered %v, want none and no error", answer.rows, answer.err)
			}
			oneRowCommit(t, second)
			requireSendings(t, pool, "after both ends", comment, sendingOfAttempt{State: "pending", Key: "ends", Outcome: "sent", Ended: true})
			requireQueue(t, pool, "after both ends", comment, queueRow{Kind: "comment", Key: "ends", State: "sent"})
			requireBothSidesAgree(t, pool, "after both ends", comment)
		})
	}

	t.Run("the first try fills the mark of the build before", func(t *testing.T) {
		tx, _ := w.begin(t)
		comment := attemptWithoutKey(t, tx, session)
		olderQueues(t, tx, "message", comment, session, "old-message")
		oneRowCommit(t, tx)
		oneRowExec(t, pool, "claim the attempt", `update comment_deliveries set claimed_at = now() where `+oneRowAttempt, comment, session)
		requireQueue(t, pool, "before the first try", comment, queueRow{Kind: "message", Key: "old-message", State: "pending"})
		oneRowExec(t, pool, "try the post", `update comment_deliveries set send_first_tried_at = now(), send_holder = 'holder', send_holder_epoch = 2
			where `+oneRowAttempt, comment, session)
		requireQueue(t, pool, "after the first try", comment, queueRow{Kind: "message", Key: "old-message", State: "pending", Tried: true, Marked: true})
		requireBothSidesAgree(t, pool, "after the first try", comment)
		oneRowExec(t, pool, "say that the try sent nothing", `update comment_deliveries set send_first_tried_at = null, send_holder = null, send_holder_epoch = null
			where `+oneRowAttempt, comment, session)
		requireQueue(t, pool, "after the try that sent nothing", comment, queueRow{Kind: "message", Key: "old-message", State: "pending"})
	})

	t.Run("a copy of the values alone leaves the mark of the build before empty", func(t *testing.T) {
		tx, _ := w.begin(t)
		comment := attemptWithoutKey(t, tx, session)
		oneRowExec(t, tx, "leave the triggers out", `select set_config('dispatch.attempt_followed', 'on', true)`)
		olderQueues(t, tx, "message", comment, session, "tried-before")
		oneRowExec(t, tx, "try the post as an older build did", `update delivery_intents set first_tried_at = now() where `+oneRowQueued, comment, session)
		oneRowCommit(t, tx)
		requireSendings(t, pool, "before the copy", comment, sendingOfAttempt{State: "pending"})
		oneRowExec(t, pool, "copy the row to the attempt", `update comment_deliveries d set send_key = i.dedupe_id, send_event_id = i.event_id,
			send_event_owner = i.event_owner, send_event_seq = i.event_seq, send_queued_at = i.created_at, send_tries = i.attempt_count,
			send_first_tried_at = i.first_tried_at from delivery_intents i where i.post_id = d.comment_id and d.comment_id = $1`, comment)
		requireQueue(t, pool, "after the copy", comment, queueRow{Kind: "message", Key: "tried-before", State: "pending", Tried: true})
		requireBothSidesAgree(t, pool, "after the copy", comment)
	})

	for _, direction := range []struct {
		name, record string
	}{
		{"an ended copy is on both sides, from the build before", `insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id, forward_unconfirmed)
			values ('env', substring($2 from 6), 'comment', $1, $3)
			on conflict (envelope_id, role, post_kind, post_id) do update
			set forward_unconfirmed = kept_delivery_expiries.forward_unconfirmed or excluded.forward_unconfirmed`},
		{"an ended copy is on both sides, from the new build", `update comment_deliveries
			set send_ended_envelopes = coalesce(send_ended_envelopes, '{}') || jsonb_build_object('env', jsonb_build_object('forward_unconfirmed', $3::boolean))
			where ` + oneRowAttempt},
	} {
		for _, stored := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, with the envelope stored before it %t", direction.name, stored), func(t *testing.T) {
				tx, _ := w.begin(t)
				comment := attemptWithoutKey(t, tx, role)
				olderQueues(t, tx, "comment", comment, role, "kept")
				oneRowCommit(t, tx)
				store := func() {
					oneRowExec(t, pool, "store the envelope", `update comment_deliveries set envelope_id = 'env', state = 'queued' where `+oneRowAttempt, comment, role)
				}
				if stored {
					store()
				}
				oneRowExec(t, pool, "record the end", direction.record, comment, role, false)
				requireEndedCopies(t, pool, "after the end", comment, `{"env": {"forward_unconfirmed": false}}`, keptEnd{"comment", "env", false})
				oneRowExec(t, pool, "record the end again", direction.record, comment, role, true)
				if !stored {
					store()
				}
				requireEndedCopies(t, pool, "after the unconfirmed end", comment, `{"env": {"forward_unconfirmed": true}}`, keptEnd{"comment", "env", true})
			})
		}
	}

	t.Run("an answer before the settle leaves the sending open", func(t *testing.T) {
		for _, end := range []struct{ who, statement string }{{"the build before", olderEndsSending}, {"the new build", newerEndsSending}} {
			tx, _ := w.begin(t)
			comment := attemptWithoutKey(t, tx, session)
			olderQueues(t, tx, "comment", comment, session, "answered")
			oneRowCommit(t, tx)
			var claimed time.Time
			if err := pool.QueryRow(t.Context(), `select claimed_at from delivery_intents where post_id = $1`, comment).Scan(&claimed); err != nil {
				t.Fatal(err)
			}
			oneRowExec(t, pool, "answer the post", `with reply as (
					insert into comments (issue_key, author, body, reply_to) values ('ROW-1', '{"kind":"session","id":"one"}', 'Done.', $1) returning id)
				update comment_deliveries set reply_id = (select id from reply), state = 'sent', session_id = 'one', claimed_at = null where `+oneRowAttempt, comment, session)
			requireSendings(t, pool, "after the answer", comment, sendingOfAttempt{State: "sent", Key: "answered"})
			requireQueue(t, pool, "after the answer", comment, queueRow{Kind: "comment", Key: "answered", State: "pending"})
			var kept bool
			if err := pool.QueryRow(t.Context(), `select claimed_at = $2 from delivery_intents where post_id = $1`, comment, claimed).Scan(&kept); err != nil || !kept {
				t.Errorf("after the answer the queue's row keeps its claim: %t (%v), want true, or the relay that holds it misses its row", kept, err)
			}
			if ended := oneRowExec(t, pool, "end the sending", end.statement, comment, session, "sent", nil); ended != 1 {
				t.Errorf("the next claim of %s ends %d sendings, want 1", end.who, ended)
			}
			requireSendings(t, pool, "after the end by "+end.who, comment, sendingOfAttempt{State: "sent", Key: "answered", Outcome: "sent", Ended: true})
			requireBothSidesAgree(t, pool, "after the end by "+end.who, comment)
		}
	})

	t.Run("a queue row whose time or key changes takes its attempt along", func(t *testing.T) {
		tx, _ := w.begin(t)
		comment := attemptWithoutKey(t, tx, session)
		olderQueues(t, tx, "comment", comment, session, "before")
		oneRowCommit(t, tx)
		oneRowExec(t, pool, "age the row", `update delivery_intents set created_at = created_at - interval '1 day' where `+oneRowQueued, comment, session)
		requireBothSidesAgree(t, pool, "after the time changed", comment)
		oneRowExec(t, pool, "change the key", `update delivery_intents set dedupe_id = 'after' where `+oneRowQueued, comment, session)
		requireSendings(t, pool, "after the key changed", comment, sendingOfAttempt{State: "pending", Key: "after"})
		oneRowExec(t, pool, "end the sending", newerEndsSending, comment, session, "failed", "nobody")
		requireQueue(t, pool, "after the attempt's next write", comment, queueRow{Kind: "comment", Key: "after", State: "failed"})
		requireBothSidesAgree(t, pool, "after the attempt's next write", comment)
	})

	t.Run("a queue row that goes takes its attempt out of the queue", func(t *testing.T) {
		tx, _ := w.begin(t)
		comment := attemptWithoutKey(t, tx, session)
		olderQueues(t, tx, "message", comment, session, "a-gone")
		olderQueues(t, tx, "comment", comment, session, "b-stays")
		oneRowCommit(t, tx)
		oneRowExec(t, pool, "delete the second row", `delete from delivery_intents where post_id = $1 and dedupe_id = 'b-stays'`, comment)
		requireSendings(t, pool, "after the row of another key went", comment, sendingOfAttempt{State: "pending", Key: "a-gone"})
		oneRowExec(t, pool, "delete the row", `delete from delivery_intents where post_id = $1`, comment)
		requireSendings(t, pool, "after its row went", comment, sendingOfAttempt{State: "pending"})
		oneRowExec(t, pool, "claim the attempt", `update comment_deliveries set claimed_at = now() where `+oneRowAttempt, comment, session)
		requireQueue(t, pool, "after the claim", comment)
	})

	t.Run("a copy forwarded to a session arrived", func(t *testing.T) {
		tx, _ := w.begin(t)
		comment := attemptWithoutKey(t, tx, role)
		olderQueues(t, tx, "comment", comment, role, "forwarded")
		oneRowCommit(t, tx)
		oneRowExec(t, pool, "record the forward", `update comment_deliveries set envelope_id = 'env',
			send_ended_envelopes = '{"env": {"session_id": "one"}}' where `+oneRowAttempt, comment, role)
		requireEndedCopies(t, pool, "after the forward", comment, `{"env": {"session_id": "one"}}`)
		oneRowExec(t, pool, "record the end of the same copy, late, as the build before does", `insert into kept_delivery_expiries
			(envelope_id, role, post_kind, post_id) values ('env', 'crew', 'comment', $1)`, comment)
		requireEndedCopies(t, pool, "after a late notice", comment, `{"env": {"session_id": "one", "forward_unconfirmed": false}}`, keptEnd{"comment", "env", false})
	})

	t.Run("a refused write inside a savepoint leaves the triggers at work", func(t *testing.T) {
		tx, _ := w.begin(t)
		comment := attemptWithoutKey(t, tx, session)
		olderQueues(t, tx, "comment", comment, session, "one")
		oneRowExec(t, tx, "take the row's attempt away from it", `select set_config('dispatch.attempt_followed', 'on', true)`)
		oneRowExec(t, tx, "give the attempt another key", `update comment_deliveries set send_key = 'two' where `+oneRowAttempt, comment, session)
		oneRowExec(t, tx, "let the triggers work", `select set_config('dispatch.attempt_followed', '', true)`)
		refused := pgx.BeginFunc(t.Context(), tx, func(inner pgx.Tx) error {
			_, err := inner.Exec(t.Context(), `update comment_deliveries set send_tries = 1 where `+oneRowAttempt, comment, session)
			return err
		})
		if !ReadSQLState(refused).Is(pgerrcode.UniqueViolation) {
			t.Fatalf("premise: a second row of the queue for one attempt answers %v, want a unique violation", refused)
		}
		next := attemptWithoutKey(t, tx, session)
		newerQueues(t, tx, next, session, "next")
		requireQueue(t, tx, "after a write that was refused", next, queueRow{Kind: "comment", Key: "next", State: "pending"})
	})

	t.Run("a sending wakes the sender, and its end whoever waits for it", func(t *testing.T) {
		listener, err := pool.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Release()
		for _, channel := range []string{"dispatch_delivery_intents", "dispatch_delivery_settled"} {
			if _, err := listener.Exec(t.Context(), "listen "+channel); err != nil {
				t.Fatal(err)
			}
		}
		heard := func(what string) []string {
			t.Helper()
			mark := uuid.NewString()
			if _, err := pool.Exec(t.Context(), `select pg_notify('dispatch_delivery_settled', $1)`, mark); err != nil {
				t.Fatal(err)
			}
			var notes []string
			for {
				note, err := listener.Conn().WaitForNotification(t.Context())
				if err != nil {
					t.Fatalf("%s: %v", what, err)
				}
				if note.Payload == mark {
					return notes
				}
				notes = append(notes, note.Channel+" "+note.Payload)
			}
		}
		requireHeard := func(what string, want ...string) {
			t.Helper()
			if got := heard(what); !slices.Equal(got, want) {
				t.Errorf("%s: the channels carry %q, want %q", what, got, want)
			}
		}
		comment := attemptWithoutKey(t, pool, session)
		requireHeard("an attempt without a key")
		newerQueues(t, pool, comment, session, "wakes")
		requireHeard("an attempt that gets its key", "dispatch_delivery_intents ")
		oneRowExec(t, pool, "count a try of the build before", `update delivery_intents set attempt_count = 1 where `+oneRowQueued, comment, session)
		oneRowExec(t, pool, "count a try of the new build", `update comment_deliveries set send_tries = 2 where `+oneRowAttempt, comment, session)
		requireHeard("a try")
		var id, wait string
		if err := pool.QueryRow(t.Context(), `select i.id::text, d.comment_id::text || ':1:' || md5(d.target)
			from delivery_intents i join comment_deliveries d on d.comment_id = i.post_id where i.post_id = $1`, comment).Scan(&id, &wait); err != nil {
			t.Fatal(err)
		}
		oneRowExec(t, pool, "end the sending", newerEndsSending, comment, session, "sent", nil)
		requireHeard("the new build's end, for who waits in the build before", "dispatch_delivery_settled "+id)

		tx, _ := w.begin(t)
		comment = attemptWithoutKey(t, tx, session)
		olderQueues(t, tx, "comment", comment, session, "wakes-too")
		oneRowCommit(t, tx)
		requireHeard("a post of the build before", "dispatch_delivery_intents ")
		oneRowExec(t, pool, "end the sending", olderEndsSending, comment, session, "sent", nil)
		requireHeard("the end of the build before, for who waits in the new build",
			"dispatch_delivery_settled "+comment+wait[len(comment):])
	})

	t.Run("an attempt under an event of its own commit wakes nobody, since the event does", func(t *testing.T) {
		listener, err := pool.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Release()
		oneRowExec(t, pool, "leave out what the old queue announces of its copy", `alter table delivery_intents disable trigger delivery_intents_notify`)
		defer oneRowExec(t, pool, "let the old queue announce again", `alter table delivery_intents enable trigger delivery_intents_notify`)
		oneRowExec(t, listener, "listen", "listen dispatch_delivery_intents")
		requireWakes := func(what string, want int) {
			t.Helper()
			mark := uuid.NewString()
			oneRowExec(t, pool, "mark the end of what is heard", `select pg_notify('dispatch_delivery_intents', $1)`, mark)
			for got := 0; ; got++ {
				note, err := listener.Conn().WaitForNotification(t.Context())
				if err != nil {
					t.Fatalf("%s: %v", what, err)
				}
				if note.Payload == mark {
					if got != want {
						t.Errorf("%s woke the sender %d times, want %d", what, got, want)
					}
					return
				}
			}
		}
		created := func(q Queryer, comment string) (event int64) {
			t.Helper()
			if err := q.QueryRow(t.Context(), `
				with next as (update issues set last_seq = last_seq + 1 where key = 'ROW-1' returning last_seq)
				insert into events (issue_key, seq, type, actor, payload, notify)
				select 'ROW-1', last_seq, 'comment.created', $1, jsonb_build_object('id', $2::text), false from next returning id`,
				oneRowPerson, comment).Scan(&event); err != nil {
				t.Fatalf("write the event of comment %s: %v", comment, err)
			}
			return event
		}
		own, _ := w.begin(t)
		comment := attemptWithoutKey(t, own, session)
		event := created(own, comment)
		newerQueuesUnder(t, own, comment, session, 1, "own", event)
		oneRowCommit(t, own)
		requireWakes("a post's first attempt, under the post's event", 0)

		oneRowExec(t, pool, "open a second attempt", `insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at)
			values ($1, $2, 2, 'aside', 'pending', now())`, comment, session)
		newerQueuesUnder(t, pool, comment, session, 2, "retry", event)
		requireWakes("a Retry, under the event of the post", 1)

		answer := attemptWithoutKey(t, pool, session)
		event = created(pool, answer)
		newerQueuesUnder(t, pool, answer, session, 1, "late", event)
		requireWakes("the first attempt of an answer that was there before, under its event", 1)

		own, _ = w.begin(t)
		event = created(own, answer)
		again := attemptWithoutKey(t, own, session)
		oneRowExec(t, own, "open a second attempt", `insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at)
			values ($1, $2, 2, 'aside', 'pending', now())`, again, session)
		newerQueuesUnder(t, own, again, session, 2, "both-new", event)
		oneRowCommit(t, own)
		requireWakes("a second attempt under an event of its own commit, which that event's batch leaves to the pass", 1)
	})

	t.Run("a write of the sending alone leaves the list of comments as it was", func(t *testing.T) {
		mark := func() (seq int64) {
			t.Helper()
			if err := pool.QueryRow(t.Context(), `select seq from comment_watermarks where issue_key = 'ROW-1'`).Scan(&seq); err != nil {
				t.Fatal(err)
			}
			return seq
		}
		comment := attemptWithoutKey(t, pool, session)
		before := mark()
		newerQueues(t, pool, comment, session, "quiet")
		oneRowExec(t, pool, "count a try", `update delivery_intents set attempt_count = 1 where `+oneRowQueued, comment, session)
		if got := mark(); got != before {
			t.Errorf("the sending moved the mark of the list from %d to %d, want it to stay", before, got)
		}
		oneRowExec(t, pool, "end the attempt", `update comment_deliveries set state = 'sent' where `+oneRowAttempt, comment, session)
		if got := mark(); got == before {
			t.Error("control: the attempt's state left the mark of the list as it was")
		}
	})
}
