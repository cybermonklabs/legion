package store

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

const rowsThatDifferSQL = `
select found.difference, i.state = 'pending' as waits, count(*) as rows, min(i.post_id::text) as one_post
from public.delivery_intents i
left join public.comment_deliveries d on d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt
cross join lateral (select to_jsonb(i) as held, to_jsonb(d) as holds offset 0) stored
cross join lateral (
  select 'the attempt is gone' as difference where d.comment_id is null
  union all
  select 'another addressee' where d.comment_id is not null and i.addressee <> substring(i.target from position(':' in i.target) + 1)
  union all
  select 'another mode' where i.delivery <> d.delivery
  union all
  select 'another connected_only' where i.attempt = 1 and holds ? 'connected_only' and i.connected_only <> (holds ->> 'connected_only' is not null)
  union all
  select 'no key on the attempt' where holds ? 'send_key' and holds ->> 'send_key' is null
  union all
  select 'an end without a time' where i.state <> 'pending' and i.settled_at is null
  union all
  select 'another ' || value.name
  from (values
    ('send_key', held -> 'dedupe_id'), ('send_queued_at', held -> 'created_at'), ('send_event_id', held -> 'event_id'),
    ('send_event_owner', held -> 'event_owner'), ('send_event_seq', held -> 'event_seq'), ('send_tries', held -> 'attempt_count'),
    ('send_first_tried_at', held -> 'first_tried_at'), ('send_next_try_at', held -> 'next_attempt_at'),
    ('send_last_error', held -> 'last_error'), ('send_holder', held -> 'holder_at_send'),
    ('send_holder_epoch', held -> 'holder_epoch_at_send'), ('send_receipt_event_id', held -> 'receipt_event_id'),
    ('send_outcome', case when i.state = 'pending' then 'null' else held -> 'state' end),
    ('send_ended_at', case when i.state = 'pending' then 'null' when i.settled_at is null then holds -> 'send_ended_at'
      else held -> 'settled_at' end)
  ) value(name, old)
  where holds ->> 'send_key' is not null and holds -> value.name is distinct from value.old
) found
where not exists (select from public.delivery_intents earlier
  where earlier.post_id = i.post_id and earlier.target = i.target and earlier.attempt = i.attempt
    and (earlier.created_at, earlier.id) < (i.created_at, i.id))
group by found.difference, waits
order by found.difference, waits`

const pairsSQL = `
select count(*) as pairs, count(*) filter (where later_waits) as pairs_that_wait, min(post_id::text) as one_post
from (
  select post_id, target, attempt, bool_or(state = 'pending' and place > 1) as later_waits
  from (
    select i.post_id, i.target, i.attempt, i.state,
      row_number() over (partition by i.post_id, i.target, i.attempt order by i.created_at, i.id) as place
    from public.delivery_intents i
    join public.comment_deliveries d on d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt
  ) queued
  group by post_id, target, attempt
  having count(*) > 1
) pair`

const noticesWithoutAttemptSQL = `
select count(*) filter (where attempts = 0) as without_an_attempt,
  count(*) filter (where attempts > 0 and named = 0 and ended = 0) as of_another_envelope,
  count(*) filter (where named = 0 and ended > 0) as of_an_ended_attempt,
  count(*) as notices, min(post_id::text) filter (where attempts = 0) as one_post
from public.kept_delivery_expiries k
cross join lateral (
  select count(*) as attempts, count(*) filter (where d.envelope_id = k.envelope_id) as named,
    count(*) filter (where d.state in ('sent', 'failed')) as ended
  from public.comment_deliveries d
  where d.comment_id = k.post_id and d.target = 'role:' || k.role
) held`

const triedMessagesSQL = `
select count(*) as tried_and_not_marked, min(i.post_id::text) as one_post
from public.delivery_intents i
where i.post_kind in ('message', 'broadcast') and i.state = 'pending' and i.first_tried_at is not null
  and to_jsonb(i) ->> 'comment_relay_first_tried_at' is null
  and exists (select from public.comment_deliveries d where d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt)`

func answersOf(t *testing.T, pool *Pool, statement string) []string {
	t.Helper()
	tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	rows, err := tx.Query(t.Context(), `select answer::text from (`+statement+`) answer`)
	if err != nil {
		t.Fatal(err)
	}
	answers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return answers
}

func requireAnswers(t *testing.T, pool *Pool, when, statement string, want ...string) {
	t.Helper()
	if got := answersOf(t, pool, statement); !slices.Equal(got, want) {
		t.Errorf("%s: the statement answers %q, want %q", when, got, want)
	}
}

func openOneRow(t *testing.T) oneRowWorld {
	t.Helper()
	w := oneRowWorld{openTestStore(t)}
	oneRowExec(t, w.database.Pool, "write the project", `insert into projects (key, name, default_assignee) values ('ROW', 'One row', $1)`, oneRowPerson)
	oneRowExec(t, w.database.Pool, "write the issue", `insert into issues (key, project_key, number, title, created_by, rank)
		values ('ROW-1', 'ROW', 1, 'One row', $1, 'U0001')`, oneRowPerson)
	return w
}

func (w oneRowWorld) beforeTheColumns(t *testing.T, write func(tx pgx.Tx)) {
	t.Helper()
	tx, _ := w.begin(t)
	for _, act := range []string{"disable", "enable"} {
		oneRowExec(t, tx, act+" the trigger of the queue", `alter table delivery_intents `+act+` trigger delivery_intents_to_attempt`)
		oneRowExec(t, tx, act+" the trigger of the notices", `alter table kept_delivery_expiries `+act+` trigger kept_delivery_expiry_to_attempts`)
		if act == "disable" {
			write(tx)
		}
	}
	oneRowCommit(t, tx)
}

func (w oneRowWorld) queuedBefore(t *testing.T, rows int) (posts []string) {
	t.Helper()
	w.beforeTheColumns(t, func(tx pgx.Tx) {
		tables := []string{"comments", "comment_deliveries", "delivery_intents"}
		for _, table := range tables {
			oneRowExec(t, tx, "disable the triggers of "+table, `alter table `+table+` disable trigger user`)
		}
		oneRowExec(t, tx, "write the comments", `insert into comments (issue_key, author, body, project_key)
			select 'ROW-1', $1, 'For one agent.', 'ROW' from generate_series(1, $2)`, oneRowPerson, rows)
		oneRowExec(t, tx, "write the attempts", `insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at, created_at,
				project_key, target_project_keys)
			select id, 'session:' || n % 40, 1, 'aside', case when n % 3 = 0 then 'pending' else 'sent' end, now(), now() - n * interval '1 second', 'ROW', '{}'
			from (select id, row_number() over () as n from comments) post`)
		oneRowExec(t, tx, "write their rows of the queue", `insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq,
				addressee, reason, delivery, dedupe_id, state, attempt_count, created_at, settled_at, claimed_at, project_key, target_project_keys)
			select 'comment', comment_id, target, attempt, 41, 'issue:ROW-1', 7, substring(target from 9), 'mention', delivery, comment_id || ':' || target,
				state, 1, created_at, case when state = 'sent' then created_at + interval '1 second' end, claimed_at, 'ROW', '{}'
			from comment_deliveries`)
		for _, table := range tables {
			oneRowExec(t, tx, "enable the triggers of "+table, `alter table `+table+` enable trigger user`)
		}
		listed, err := tx.Query(t.Context(), `select comment_id::text from comment_deliveries order by comment_id`)
		if err != nil {
			t.Fatal(err)
		}
		if posts, err = pgx.CollectRows(listed, pgx.RowTo[string]); err != nil {
			t.Fatal(err)
		}
	})
	oneRowExec(t, w.database.Pool, "count the rows for the planner", `analyze comments, comment_deliveries, delivery_intents`)
	return posts
}

func attemptsWithKey(t *testing.T, pool *Pool) (attempts int) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `select count(send_key) from comment_deliveries`).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	return attempts
}

func requireCopied(t *testing.T, when string, got AttemptSends, err error, want AttemptSends) {
	t.Helper()
	if err != nil || got != want {
		t.Fatalf("%s: the copy wrote %+v and answered %v, want %+v and no error", when, got, err, want)
	}
}

func TestAttemptSendsCopy(t *testing.T) {
	t.Parallel()
	w := openOneRow(t)
	pool := w.database.Pool
	const session, role = "session:one", "role:crew"
	outcomes := []string{"sent", "queued", "kept", "failed", "refused"}
	ended := map[string]string{}
	var waits, noTime, pair, sameTime, unqueued, twice, later, already, elsewhere string
	gone := uuid.NewString()
	w.beforeTheColumns(t, func(tx pgx.Tx) {
		change := func(statement string, args ...any) {
			t.Helper()
			oneRowExec(t, tx, "stage the stored row", statement, args...)
		}
		notice := func(comment, envelope, kind, to string, unconfirmed bool) {
			t.Helper()
			change(`insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id, forward_unconfirmed) values ($1, $2, $3, $4, $5)`,
				envelope, to, kind, comment, unconfirmed)
		}
		waits = attemptWithoutKey(t, tx, session)
		olderQueues(t, tx, "comment", waits, session, "waits")
		change(`update delivery_intents set created_at = now() - interval '1 hour', attempt_count = 3, next_attempt_at = now() + interval '1 minute',
			first_tried_at = now() - interval '50 minutes', last_error = 'no answer', holder_at_send = 'holder', holder_epoch_at_send = 3 where post_id = $1`, waits)
		for _, outcome := range outcomes {
			ended[outcome] = attemptWithoutKey(t, tx, session)
			olderQueues(t, tx, "message", ended[outcome], session, outcome)
			change(`update delivery_intents set state = $2, settled_at = now() - interval '1 minute', receipt_event_id = 43 where post_id = $1`, ended[outcome], outcome)
		}
		noTime = attemptWithoutKey(t, tx, session)
		olderQueues(t, tx, "comment", noTime, session, "no-time")
		change(`update delivery_intents set state = 'failed' where post_id = $1`, noTime)

		pair = attemptWithoutKey(t, tx, session)
		olderQueues(t, tx, "comment", pair, session, "a-second")
		olderQueues(t, tx, "message", pair, session, "b-first")
		change(`update delivery_intents set created_at = created_at - interval '1 minute' where dedupe_id = 'b-first'`)
		sameTime = attemptWithoutKey(t, tx, session)
		olderQueues(t, tx, "comment", sameTime, session, "a-higher")
		olderQueues(t, tx, "message", sameTime, session, "b-lower")
		change(`update delivery_intents set id = case dedupe_id when 'b-lower' then '00000000-0000-4000-8000-000000000001' else '00000000-0000-4000-8000-000000000002' end::uuid
			where post_id = $1`, sameTime)

		olderQueues(t, tx, "comment", gone, session, "gone")
		unqueued = attemptWithoutKey(t, tx, session)

		twice = attemptWithoutKey(t, tx, role)
		change(`insert into comment_deliveries (comment_id, target, attempt, delivery, state) values ($1, $2, 2, 'aside', 'queued')`, twice, role)
		notice(twice, "env-1", "comment", "crew", false)
		notice(twice, "env-1", "message", "crew", true)
		notice(twice, "env-2", "comment", "crew", false)
		later = attemptWithoutKey(t, tx, role)
		notice(later, "env-1", "comment", "crew", false)
		already = attemptWithoutKey(t, tx, role)
		change(`update comment_deliveries set send_ended_envelopes = '{"env-1": {"forward_unconfirmed": false}}' where comment_id = $1`, already)
		notice(already, "env-1", "message", "crew", true)
		elsewhere = attemptWithoutKey(t, tx, role)
		notice(elsewhere, "env-1", "comment", "deck", true)
		notice(gone, "env-1", "comment", "crew", true)
	})
	followed := attemptWithoutKey(t, pool, session)
	olderQueues(t, pool, "comment", followed, session, "followed")
	oneRowExec(t, pool, "record the end of a later copy", `insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id, forward_unconfirmed)
		values ('env-2', 'crew', 'comment', $1, true)`, later)

	olderRows := func() []string {
		t.Helper()
		return answersOf(t, pool, `select i.ctid, i.xmin, i::text from delivery_intents i union all select k.ctid, k.xmin, k::text from kept_delivery_expiries k
			union all select m.ctid, m.xmin, m::text from comment_watermarks m order by 3`)
	}
	attemptRows := func() []string {
		t.Helper()
		return answersOf(t, pool, `select d.ctid, d.xmin, d::text from comment_deliveries d order by 3`)
	}
	older := olderRows()
	copied, err := CopyAttemptSends(t.Context(), pool)
	requireCopied(t, "the first run", copied, err, AttemptSends{Queued: int64(len(outcomes) + 4), Ended: 4})
	var counted bool
	if err := pool.QueryRow(t.Context(), `select exists (select from pg_stats
		where schemaname = 'public' and tablename = 'comment_deliveries' and attname = 'send_key' and null_frac < 1)`).Scan(&counted); err != nil || !counted {
		t.Errorf("the statistics of the table know the keys of the copied attempts: %v (%v), want true", counted, err)
	}
	if got := olderRows(); !slices.Equal(got, older) {
		t.Errorf("the copy wrote the old rows or the mark of a list:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(older, "\n"))
	}

	requireSendings(t, pool, "a row that waits", waits, sendingOfAttempt{State: "pending", Key: "waits", Tried: true})
	requireBothSidesAgree(t, pool, "a row that waits", waits)
	for _, outcome := range outcomes {
		requireSendings(t, pool, "a row that ended as "+outcome, ended[outcome], sendingOfAttempt{State: "pending", Key: outcome, Outcome: outcome, Ended: true})
		requireBothSidesAgree(t, pool, "a row that ended as "+outcome, ended[outcome])
	}
	requireSendings(t, pool, "a row that ended at no time", noTime, sendingOfAttempt{State: "pending", Key: "no-time", Outcome: "failed", Ended: true})
	requireSendings(t, pool, "the first of a pair", pair, sendingOfAttempt{State: "pending", Key: "b-first"})
	requireSendings(t, pool, "the first of a pair of one time", sameTime, sendingOfAttempt{State: "pending", Key: "b-lower"})
	requireSendings(t, pool, "an attempt that was never in the queue", unqueued, sendingOfAttempt{State: "pending"})
	requireSendings(t, pool, "an attempt that a trigger carried", followed, sendingOfAttempt{State: "pending", Key: "followed"})
	for _, kept := range []struct{ when, comment, want string }{
		{"two notices of two kinds and a second copy, on each attempt", twice,
			`{"env-1": {"forward_unconfirmed": true}, "env-2": {"forward_unconfirmed": false}} {"env-1": {"forward_unconfirmed": true}, "env-2": {"forward_unconfirmed": false}}`},
		{"a notice beside one that a trigger carried", later, `{"env-1": {"forward_unconfirmed": false}, "env-2": {"forward_unconfirmed": true}}`},
		{"a notice that says more than the attempt", already, `{"env-1": {"forward_unconfirmed": true}}`},
		{"a notice of another role", elsewhere, ``},
	} {
		var held string
		if err := pool.QueryRow(t.Context(), `select coalesce(string_agg(send_ended_envelopes::text, ' ' order by attempt), '') from comment_deliveries
			where comment_id = $1`, kept.comment).Scan(&held); err != nil {
			t.Fatal(err)
		}
		if held != kept.want {
			t.Errorf("%s: the attempts hold %s, want %s", kept.when, held, kept.want)
		}
	}

	before := attemptRows()
	copied, err = CopyAttemptSends(t.Context(), pool)
	requireCopied(t, "a second run", copied, err, AttemptSends{})
	if !slices.Equal(attemptRows(), before) {
		t.Error("a second run wrote attempts again")
	}
}

func TestAttemptSendsCopyGoesOnAfterAStop(t *testing.T) {
	t.Parallel()
	const stored = 2*attemptSendsBatch + 100
	w := openOneRow(t)
	pool := w.database.Pool
	posts := w.queuedBefore(t, stored)
	oneRowExec(t, pool, "make the function that stops the copy", `create function stop_the_copy() returns trigger language plpgsql as $$
		begin raise exception 'the server stops here'; end $$`)
	oneRowExec(t, pool, "stop the copy in its second batch", fmt.Sprintf(`create trigger stop_the_copy before update on comment_deliveries
		for each row when (new.comment_id = '%s') execute function stop_the_copy()`, posts[attemptSendsBatch+10]))
	if copied, err := CopyAttemptSends(t.Context(), pool); err == nil || copied.Queued != attemptSendsBatch {
		t.Fatalf("the run that is stopped wrote %+v and answered %v, want its first batch and an error", copied, err)
	}
	if got := attemptsWithKey(t, pool); got != attemptSendsBatch {
		t.Errorf("after the stop %d attempts hold their key, want the %d of the first batch", got, attemptSendsBatch)
	}
	oneRowExec(t, pool, "let the copy go on", `drop trigger stop_the_copy on comment_deliveries`)
	copied, err := CopyAttemptSends(t.Context(), pool)
	requireCopied(t, "the next start", copied, err, AttemptSends{Queued: stored - attemptSendsBatch})
	requireAnswers(t, pool, "after the next start", rowsThatDifferSQL)
}

type copyAnswer struct {
	copied AttemptSends
	err    error
}

func startCopy(t *testing.T, pool *Pool) <-chan copyAnswer {
	answered := make(chan copyAnswer, 1)
	go func() {
		copied, err := CopyAttemptSends(t.Context(), pool)
		answered <- copyAnswer{copied, err}
	}()
	return answered
}

func (w oneRowWorld) holdCopyAt(t *testing.T, post string) (gate pgx.Tx, pid uint32) {
	t.Helper()
	oneRowExec(t, w.database.Pool, "make the gate", `create function wait_at_the_gate() returns trigger language plpgsql as $$
		begin perform pg_advisory_xact_lock_shared(10517); return new; end $$`)
	oneRowExec(t, w.database.Pool, "put the gate before one attempt", fmt.Sprintf(`create trigger wait_at_the_gate before update on comment_deliveries
		for each row when (new.comment_id = '%s') execute function wait_at_the_gate()`, post))
	gate, pid = w.begin(t)
	oneRowExec(t, gate, "close the gate", `select pg_advisory_xact_lock(10517)`)
	return gate, pid
}

func (w oneRowWorld) behind(t *testing.T, what string, holder uint32, answered <-chan copyAnswer) uint32 {
	t.Helper()
	return testwait.UntilBeforeAnswer(t, what+" to wait", "the copy", answered, func() (pid uint32, waits bool) {
		if err := w.database.Pool.QueryRow(t.Context(), `select coalesce(min(pid), 0) from pg_stat_activity
			where datname = current_database() and $1::int = any(pg_blocking_pids(pid))`, holder).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return pid, pid != 0
	})
}

func (w oneRowWorld) awaitKeys(t *testing.T, want int, answered <-chan copyAnswer) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, fmt.Sprintf("%d attempts to hold their key", want), "the copy", answered, func() (int, bool) {
		got := attemptsWithKey(t, w.database.Pool)
		return got, got == want
	})
}

func TestAttemptSendsCopyInTwoServersTogether(t *testing.T) {
	t.Parallel()
	const stored = 2*attemptSendsBatch + 100
	w := openOneRow(t)
	pool := w.database.Pool
	posts := w.queuedBefore(t, stored)
	gate, gatePID := w.holdCopyAt(t, posts[10])
	first := startCopy(t, pool)
	w.behind(t, "the first server", gatePID, first)
	second := startCopy(t, pool)
	w.awaitKeys(t, stored-attemptSendsBatch, second)
	oneRowCommit(t, gate)
	one, two := testwait.Receive(t, "the first server", first), testwait.Receive(t, "the second server", second)
	if one.err != nil || two.err != nil || one.copied.Queued+two.copied.Queued != stored || two.copied.Queued < stored-attemptSendsBatch {
		t.Errorf("the servers wrote %+v (%v) and %+v (%v), want each of %d attempts one time and no error", one.copied, one.err, two.copied, two.err, stored)
	}
	requireAnswers(t, pool, "after both servers", rowsThatDifferSQL)
}

func TestAttemptSendsCopyBesideAWriteOfTheBuildBefore(t *testing.T) {
	t.Parallel()
	countsATry := func(t *testing.T, tx pgx.Tx, post string) {
		t.Helper()
		oneRowExec(t, tx, "count a try of the build before", `update delivery_intents set attempt_count = 9 where post_id = $1`, post)
	}
	locks := func(t *testing.T, tx pgx.Tx, post string) {
		t.Helper()
		oneRowExec(t, tx, "lock the attempt", `select 1 from comment_deliveries where comment_id = $1 for update`, post)
	}
	triesOf := func(t *testing.T, pool *Pool, post string) (tries int) {
		t.Helper()
		if err := pool.QueryRow(t.Context(), `select send_tries from comment_deliveries where comment_id = $1`, post).Scan(&tries); err != nil {
			t.Fatal(err)
		}
		return tries
	}

	t.Run("the write holds one attempt and wants another that the copy holds", func(t *testing.T) {
		t.Parallel()
		w := openOneRow(t)
		pool := w.database.Pool
		posts := w.queuedBefore(t, 3)
		gate, gatePID := w.holdCopyAt(t, posts[0])
		writer, writerPID := w.begin(t)
		locks(t, writer, posts[1])
		copying := startCopy(t, pool)
		copyPID := w.behind(t, "the copy", gatePID, copying)
		wrote := make(chan error, 1)
		go func() {
			_, err := writer.Exec(t.Context(), `select 1 from comment_deliveries where comment_id = $1 for update`, posts[0])
			wrote <- err
		}()
		if err, early := awaitBlockedBy(t, w.database, copyPID, writerPID, wrote); early {
			t.Fatalf("the write did not wait for the batch: %v", err)
		}
		oneRowCommit(t, gate)
		if err := testwait.Receive(t, "the write to get the attempt that the copy held", wrote); err != nil {
			t.Fatalf("the write of the build before answers %v, want no error", err)
		}
		w.awaitKeys(t, 2, copying)
		countsATry(t, writer, posts[1])
		oneRowCommit(t, writer)
		if answer := testwait.Receive(t, "the copy", copying); answer.err != nil {
			t.Fatalf("the copy answers %v, want no error", answer.err)
		}
		if got := triesOf(t, pool, posts[1]); got != 9 {
			t.Errorf("the attempt that was held counts %d tries, want the 9 of the last write", got)
		}
		requireAnswers(t, pool, "after both", rowsThatDifferSQL)
	})

	t.Run("the row changes after the copy has locked its attempt", func(t *testing.T) {
		t.Parallel()
		w := openOneRow(t)
		pool := w.database.Pool
		posts := w.queuedBefore(t, 3)
		gate, gatePID := w.holdCopyAt(t, posts[0])
		copying := startCopy(t, pool)
		copyPID := w.behind(t, "the copy", gatePID, copying)
		writer, writerPID := w.begin(t)
		wrote := make(chan error, 1)
		go func() {
			_, err := writer.Exec(t.Context(), `update delivery_intents set attempt_count = 9, state = 'failed', settled_at = now() where post_id = $1`, posts[0])
			wrote <- err
		}()
		if err, early := awaitBlockedBy(t, w.database, copyPID, writerPID, wrote); early {
			t.Fatalf("the write did not wait for the batch: %v", err)
		}
		oneRowCommit(t, gate)
		if err := testwait.Receive(t, "the write", wrote); err != nil {
			t.Fatal(err)
		}
		oneRowCommit(t, writer)
		requireCopyAnswer(t, testwait.Receive(t, "the copy", copying), AttemptSends{Queued: 3})
		if got := triesOf(t, pool, posts[0]); got != 9 {
			t.Errorf("the attempt counts %d tries, want the 9 of the write that came last", got)
		}
		requireAnswers(t, pool, "after both", rowsThatDifferSQL)
	})

	t.Run("a deletion holds the comment that the copy asks for and waits for its attempt", func(t *testing.T) {
		t.Parallel()
		w := openOneRow(t)
		pool := w.database.Pool
		posts := w.queuedBefore(t, 3)
		withoutKeys, _ := w.begin(t)
		for _, table := range []string{"comments", "comment_deliveries"} {
			oneRowExec(t, withoutKeys, "disable the triggers of "+table, `alter table `+table+` disable trigger user`)
			oneRowExec(t, withoutKeys, "leave the rows of "+table+" to the key fill", `update `+table+` set project_key = null, target_project_keys = null`)
			oneRowExec(t, withoutKeys, "enable the triggers of "+table, `alter table `+table+` enable trigger user`)
		}
		oneRowCommit(t, withoutKeys)
		beginFillsOf(t, w.database, "comments", "comment_deliveries")
		gate, gatePID := w.holdCopyAt(t, posts[0])
		copying := startCopy(t, pool)
		copyPID := w.behind(t, "the copy", gatePID, copying)
		deletion, deletionPID := w.begin(t)
		oneRowExec(t, deletion, "leave the circle to the copy to find", `set local deadlock_timeout = '1min'`)
		oneRowExec(t, deletion, "delete the comment, which gives it its keys", `update comments set body = '', deleted_at = now(), deleted_by = $2
			where id = $1`, posts[0], oneRowPerson)
		deleted := make(chan error, 1)
		go func() {
			_, err := deletion.Exec(t.Context(), `select 1 from comment_deliveries where comment_id = $1 for update`, posts[0])
			deleted <- err
		}()
		if err, early := awaitBlockedBy(t, w.database, copyPID, deletionPID, deleted); early {
			t.Fatalf("the deletion did not wait for the batch: %v", err)
		}
		oneRowCommit(t, gate)
		if err := testwait.Receive(t, "the deletion to get the attempt that the copy held", deleted); err != nil {
			t.Fatalf("the deletion answers %v, want no error", err)
		}
		oneRowCommit(t, deletion)
		requireCopyAnswer(t, testwait.Receive(t, "the copy", copying), AttemptSends{Queued: 3})
		requireAnswers(t, pool, "after both", rowsThatDifferSQL)
	})

	t.Run("an attempt that stays locked ends the run", func(t *testing.T) {
		t.Parallel()
		w := openOneRow(t)
		pool := w.database.Pool
		posts := w.queuedBefore(t, 3)
		writer, _ := w.begin(t)
		locks(t, writer, posts[1])
		copied, err := copyAttemptSends(t.Context(), pool, 50*time.Millisecond)
		if err == nil || !strings.Contains(err.Error(), "attempt 1 of post "+posts[1]) || copied.Queued != 2 {
			t.Errorf("the run wrote %+v and answered %v, want the two other attempts and an error that names post %s", copied, err, posts[1])
		}
	})
}

func requireCopyAnswer(t *testing.T, answer copyAnswer, want AttemptSends) {
	t.Helper()
	requireCopied(t, "the copy", answer.copied, answer.err, want)
}

type olderWork struct {
	writes  int
	longest time.Duration
	err     error
}

func workAsTheBuildBefore(ctx context.Context, pool *Pool, posts []string, stop <-chan struct{}) (work olderWork) {
	const lock = `select 1 from comment_deliveries where comment_id = $1 for update`
	acts := [][]string{
		{lock, `update delivery_intents set attempt_count = attempt_count + 1, first_tried_at = coalesce(first_tried_at, now()),
			next_attempt_at = now() + interval '1 second', last_error = 'no answer' where post_id = $1 and state = 'pending'`},
		{lock, `update delivery_intents set state = 'sent', settled_at = now(), next_attempt_at = null where post_id = $1 and state = 'pending'`,
			`update comment_deliveries set state = 'sent', claimed_at = null where comment_id = $1 and state = 'pending'`},
		{`insert into comments (id, issue_key, author, body) values ($1, 'ROW-1', '` + oneRowPerson + `', 'For one agent.')`,
			`insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at) values ($1, 'session:new', 1, 'aside', 'pending', now())`,
			`insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, claimed_at)
				values ('comment', $1, 'session:new', 1, 'new', 'mention', 'aside', $1::uuid || ':new', now())`},
	}
	for {
		select {
		case <-stop:
			return work
		default:
		}
		act := acts[work.writes%len(acts)]
		post := posts[rand.IntN(len(posts))]
		if len(act) == len(acts[2]) && act[0] == acts[2][0] {
			post = uuid.NewString()
			posts = append(posts, post)
		}
		began := time.Now()
		if work.err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			for _, statement := range act {
				if _, err := tx.Exec(ctx, statement, post); err != nil {
					return fmt.Errorf("%s: %w", statement, err)
				}
			}
			return nil
		}); work.err != nil {
			return work
		}
		work.writes++
		work.longest = max(work.longest, time.Since(began))
	}
}

func TestAttemptSendsCopyBesideABusyBuildBefore(t *testing.T) {
	t.Parallel()
	const stored, writers, longestWrite = 65_000, 4, 3 * time.Second
	w := openOneRow(t)
	pool := w.database.Pool
	posts := w.queuedBefore(t, stored)
	stop, worked := make(chan struct{}), make(chan olderWork, writers)
	for range writers {
		go func() { worked <- workAsTheBuildBefore(t.Context(), pool, slices.Clone(posts), stop) }()
	}
	began := time.Now()
	copied, err := CopyAttemptSends(t.Context(), pool)
	took := time.Since(began)
	close(stop)
	if err != nil {
		t.Errorf("the copy answers %v, want no error", err)
	}
	var writes int
	var longest time.Duration
	for range writers {
		work := testwait.Receive(t, "a writer of the build before", worked)
		if work.err != nil {
			t.Errorf("a write of the build before answers %v, want no error", work.err)
		}
		writes, longest = writes+work.writes, max(longest, work.longest)
	}
	t.Logf("the copy of %d attempts of %d took %s beside %d writes of the build before, and the longest of these took %s", copied.Queued, stored, took, writes, longest)
	if longest > longestWrite {
		t.Errorf("a write of the build before took %s, want at most %s", longest, longestWrite)
	}
	if writes == 0 || copied.Queued == 0 {
		t.Errorf("the build before wrote %d times and the copy %d, want both at work", writes, copied.Queued)
	}
	requireAnswers(t, pool, "after the copy", rowsThatDifferSQL)
}

func TestTheStatementsOfTheCopyFindWhatStopsTheMerge(t *testing.T) {
	t.Parallel()
	w := openOneRow(t)
	pool := w.database.Pool
	const session, role = "session:one", "role:crew"
	sent := attemptWithoutKey(t, pool, session)
	olderQueues(t, pool, "message", sent, session, "sent")
	oneRowExec(t, pool, "try and end the message", `update delivery_intents set first_tried_at = now(), state = 'sent', settled_at = now() where post_id = $1`, sent)
	kept := attemptWithoutKey(t, pool, role)
	olderQueues(t, pool, "comment", kept, role, "kept")
	notice := `insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id) values ('env', $2, 'comment', $1)`
	oneRowExec(t, pool, "end the copy of the attempt", `update comment_deliveries set state = 'failed', claimed_at = null where comment_id = $1`, kept)
	oneRowExec(t, pool, "record its end", notice, kept, "crew")

	statements := []struct {
		name, sql string
		clean     []string
	}{
		{"rows that differ", rowsThatDifferSQL, nil},
		{"pairs", pairsSQL, []string{"(0,0,)"}},
		{"notices without an attempt", noticesWithoutAttemptSQL, []string{"(0,0,1,1,)"}},
		{"tried messages", triedMessagesSQL, []string{"(0,)"}},
	}
	for _, statement := range statements {
		requireAnswers(t, pool, statement.name+" in a clean database", statement.sql, statement.clean...)
	}

	differs := attemptWithoutKey(t, pool, session)
	olderQueues(t, pool, "comment", differs, session, "differs")
	oneRowExec(t, pool, "give the row another addressee", `update delivery_intents set addressee = 'two' where post_id = $1`, differs)
	requireAnswers(t, pool, "a row with another addressee", rowsThatDifferSQL, `("another addressee",t,1,`+differs+`)`)
	oneRowExec(t, pool, "give it the addressee back", `update delivery_intents set addressee = 'one', delivery = 'steer', connected_only = true where post_id = $1`, differs)
	requireAnswers(t, pool, "a row with another mode", rowsThatDifferSQL,
		`("another connected_only",t,1,`+differs+`)`, `("another mode",t,1,`+differs+`)`)
	oneRowExec(t, pool, "give it the mode back", `update delivery_intents set delivery = 'aside', connected_only = false where post_id = $1`, differs)
	retried := attemptWithoutKey(t, pool, session)
	oneRowExec(t, pool, "a Retry of a message for a running session", `insert into comment_deliveries (comment_id, target, attempt, delivery, state, connected_only)
		select comment_id, target, 2, delivery, state, $2 from comment_deliveries where comment_id = $1`, retried, model.ConnectedOnlyColumn(true))
	oneRowExec(t, pool, "its place in the queue", `insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery, connected_only, dedupe_id)
		values ('comment', $1, $2, 2, 'issue:ROW-1', 'one', 'mention', 'aside', false, 'retried')`, retried, session)
	requireAnswers(t, pool, "a Retry, whose row in the queue does not say that it is for a running session", rowsThatDifferSQL)
	oneRowExec(t, pool, "end the row at no time", `update delivery_intents set state = 'sent' where dedupe_id = 'retried'`)
	requireAnswers(t, pool, "a row that ended at no time", rowsThatDifferSQL, `("an end without a time",f,1,`+retried+`)`)
	oneRowExec(t, pool, "give the end its time", `update delivery_intents set settled_at = now() where dedupe_id = 'retried'`)
	requireAnswers(t, pool, "the same row with its time", rowsThatDifferSQL)
	w.beforeTheColumns(t, func(tx pgx.Tx) {
		oneRowExec(t, tx, "end the row alone", `update delivery_intents set state = 'sent', settled_at = now(), attempt_count = 1 where post_id = $1`, differs)
	})
	requireAnswers(t, pool, "a row with other values of the sending", rowsThatDifferSQL,
		`("another send_ended_at",f,1,`+differs+`)`, `("another send_outcome",f,1,`+differs+`)`, `("another send_tries",f,1,`+differs+`)`)
	oneRowExec(t, pool, "bring the values to the attempt", `update delivery_intents set attempt_count = 2 where post_id = $1`, differs)
	requireAnswers(t, pool, "after the next write", rowsThatDifferSQL)

	gone := uuid.NewString()
	olderQueues(t, pool, "comment", gone, session, "gone")
	requireAnswers(t, pool, "a row whose attempt is gone", rowsThatDifferSQL, `("the attempt is gone",t,1,`+gone+`)`)
	oneRowExec(t, pool, "delete the row", `delete from delivery_intents where post_id = $1`, gone)
	var older string
	w.beforeTheColumns(t, func(tx pgx.Tx) {
		older = attemptWithoutKey(t, tx, session)
		olderQueues(t, tx, "comment", older, session, "older")
	})
	requireAnswers(t, pool, "a row that no copy has brought", rowsThatDifferSQL, `("no key on the attempt",t,1,`+older+`)`)

	olderQueues(t, pool, "message", older, session, "second")
	requireAnswers(t, pool, "a pair that waits", pairsSQL, `(1,1,`+older+`)`)
	oneRowExec(t, pool, "end both", `update delivery_intents set state = 'sent', settled_at = now() where post_id = $1`, older)
	requireAnswers(t, pool, "a pair that ended", pairsSQL, `(1,0,`+older+`)`)

	oneRowExec(t, pool, "record an end for a post that went", notice, gone, "crew")
	open := attemptWithoutKey(t, pool, role)
	oneRowExec(t, pool, "record an end before its envelope is stored", notice, open, "crew")
	requireAnswers(t, pool, "a notice without an attempt", noticesWithoutAttemptSQL, `(1,1,1,3,`+gone+`)`)

	oneRowExec(t, pool, "try a message as an old build did", `update delivery_intents set first_tried_at = now(), comment_relay_first_tried_at = null,
		state = 'pending', settled_at = null where dedupe_id = 'second'`)
	requireAnswers(t, pool, "a message that an old build tried", triedMessagesSQL, `(1,`+older+`)`)
}

const readyForOneRowFile = "20270102101900_attempt_in_one_row_ready.up.sql"

func TestTheFirstStepOfTheOneRowStopsOnlyWhereSomethingWouldBeLost(t *testing.T) {
	t.Parallel()
	const session = "session:one"
	w := openOneRow(t)
	step := readMigrationText(t, readyForOneRowFile)
	after := func(name, stopsWith string, write func(t *testing.T, tx pgx.Tx)) {
		t.Run(name, func(t *testing.T) {
			tx, err := connectForTest(t, t.Context(), w.database).Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			write(t, tx)
			var pairs, pairsThatWait, triedMessages int
			if err := tx.QueryRow(t.Context(), pairsSQL).Scan(&pairs, &pairsThatWait, nil); err != nil {
				t.Fatal(err)
			}
			if err := tx.QueryRow(t.Context(), triedMessagesSQL).Scan(&triedMessages, nil); err != nil {
				t.Fatal(err)
			}
			_, err = tx.Exec(t.Context(), step)
			for reason, found := range map[string]bool{"earlier row": pairsThatWait > 0, "as a message": triedMessages > 0} {
				if stops := err != nil && strings.Contains(err.Error(), reason); stops != found {
					t.Errorf("the step stops for %q: %t, and the statement for production finds one: %t", reason, stops, found)
				}
			}
			switch {
			case stopsWith == "" && err != nil:
				t.Errorf("the step stops with %v, want it to pass", err)
			case stopsWith != "" && (err == nil || !strings.Contains(err.Error(), stopsWith)):
				t.Errorf("the step answers %v, want it to stop and to name %q", err, stopsWith)
			}
		})
	}
	queued := func(t *testing.T, tx pgx.Tx, kinds ...string) string {
		t.Helper()
		comment := attemptWithoutKey(t, tx, session)
		for i, kind := range kinds {
			olderQueues(t, tx, kind, comment, session, kind)
			oneRowExec(t, tx, "give the row its place among the rows", `update delivery_intents set created_at = now() + $2 * interval '1 second'
				where post_id = $1 and post_kind = $3`, comment, i, kind)
		}
		return comment
	}
	ends := func(t *testing.T, tx pgx.Tx, comment, kind string) {
		t.Helper()
		oneRowExec(t, tx, "end a row", `update delivery_intents set state = 'sent', settled_at = now() where post_id = $1 and post_kind = $2`, comment, kind)
	}
	triedAsMessage := func(t *testing.T, tx pgx.Tx, post string) {
		t.Helper()
		oneRowExec(t, tx, "try the message as an old build did", `update delivery_intents set first_tried_at = now(), comment_relay_first_tried_at = null where post_id = $1`, post)
	}

	after("a whole database", "", func(*testing.T, pgx.Tx) {})
	for _, index := range []string{"comment_deliveries_send_due", "comment_deliveries_send_event", "comment_deliveries_send_key",
		"comment_deliveries_send_target", "comment_deliveries_queued_no_session"} {
		after("without "+index, index, func(t *testing.T, tx pgx.Tx) {
			attemptWithoutKey(t, tx, session)
			oneRowExec(t, tx, "drop the index", `drop index `+index)
		})
		after("without "+index+" and without an attempt", "", func(t *testing.T, tx pgx.Tx) { oneRowExec(t, tx, "drop the index", `drop index `+index) })
		after(index+" is not valid", index, func(t *testing.T, tx pgx.Tx) {
			attemptWithoutKey(t, tx, session)
			oneRowExec(t, tx, "leave the index not valid", `update pg_index set indisvalid = false where indexrelid = $1::text::regclass`, index)
		})
	}
	after("the copy of the messages goes on", "moved-posts-copy", func(t *testing.T, tx pgx.Tx) {
		oneRowExec(t, tx, "open the copy again", `update moved_posts_copy set done = false`)
	})
	after("two rows of one attempt wait", "earlier row", func(t *testing.T, tx pgx.Tx) { queued(t, tx, "comment", "message") })
	after("the later of two rows waits", "earlier row", func(t *testing.T, tx pgx.Tx) { ends(t, tx, queued(t, tx, "comment", "message"), "comment") })
	after("the earlier of two rows waits", "", func(t *testing.T, tx pgx.Tx) { ends(t, tx, queued(t, tx, "comment", "message"), "message") })
	after("an old build tried a message that waits", "as a message", func(t *testing.T, tx pgx.Tx) { triedAsMessage(t, tx, queued(t, tx, "message")) })
	after("the build before tried that message as a comment", "", func(t *testing.T, tx pgx.Tx) {
		comment := queued(t, tx, "message")
		triedAsMessage(t, tx, comment)
		oneRowExec(t, tx, "try it as a comment", `update delivery_intents set comment_relay_first_tried_at = now() where post_id = $1`, comment)
	})
	after("that message ended", "", func(t *testing.T, tx pgx.Tx) {
		comment := queued(t, tx, "message")
		triedAsMessage(t, tx, comment)
		ends(t, tx, comment, "message")
	})
	after("a row that differs from its attempt", "", func(t *testing.T, tx pgx.Tx) {
		oneRowExec(t, tx, "give the row other values", `update delivery_intents set addressee = 'two', delivery = 'steer', connected_only = true
			where post_id = $1`, queued(t, tx, "comment"))
	})
	after("rows whose attempt is gone", "", func(t *testing.T, tx pgx.Tx) {
		gone := uuid.NewString()
		olderQueues(t, tx, "comment", gone, session, "gone")
		olderQueues(t, tx, "message", gone, session, "gone too")
		triedAsMessage(t, tx, gone)
	})
}

func TestARunThatStopsAtTheFirstStepOfTheOneRowChangesNothing(t *testing.T) {
	t.Parallel()
	digits, _, _ := strings.Cut(readyForOneRowFile, "_")
	version, err := strconv.Atoi(digits)
	if err != nil {
		t.Fatal(err)
	}
	admin := adminDatabaseURL(t)
	template := migratedTemplates.template(t, admin, migrationBefore(t, version))
	database := storeWithPool(t, isolatedDatabase(t, admin, template), func(*pgxpool.Config) {})
	changed := `select (select count(*) from schema_migrations where version >= ` + digits + `), to_regprocedure('public.delivery_intents_to_attempt()')`

	oneRowExec(t, database.Pool, "open the copy of the messages again", `update moved_posts_copy set done = false`)
	if err := database.Migrate(t.Context()); err == nil || !strings.Contains(err.Error(), "moved-posts-copy") {
		t.Errorf("the run answers %v, want it to stop and to name the copy", err)
	}
	requireAnswers(t, database.Pool, "after the run that stopped", changed, "(0,)")

	oneRowExec(t, database.Pool, "end the copy", `update moved_posts_copy set done = true`)
	if err := database.Migrate(t.Context()); err != nil {
		t.Fatalf("the run after the copy ended: %v", err)
	}
}

func TestTheUpgradeAfterTheWayBackCopiesWhatTheBuildBeforeDidMeanwhile(t *testing.T) {
	t.Parallel()
	const session, file = "session:one", "20270102102010_attempt_in_one_row"
	w := openOneRow(t)
	pool := w.database.Pool
	comment := attemptWithoutKey(t, pool, session)
	olderQueues(t, pool, "comment", comment, session, "sent-meanwhile")
	requireSendings(t, pool, "before the way back", comment, sendingOfAttempt{State: "pending", Key: "sent-meanwhile"})
	oneRowExec(t, pool, "record two passes", `insert into release_pass_receipts (pass, build) values ('attempt-sends-copy', 'a'), ('person-nodes-fill', 'a')`)
	marks := `select m.ctid, m.xmin, m::text from comment_watermarks m order by 3`
	before := answersOf(t, pool, marks)

	if err := runDownFile(t.Context(), connectForTest(t, t.Context(), w.database), file+".down.sql", readMigrationText(t, file+".down.sql")); err != nil {
		t.Fatal(err)
	}
	requireAnswers(t, pool, "after the down file", `select pass from release_pass_receipts where build = 'a'`, "(person-nodes-fill)")
	requireSendings(t, pool, "after the down file", comment, sendingOfAttempt{State: "pending"})
	requireAnswers(t, pool, "the marks of the lists after the down file", marks, before...)
	oneRowExec(t, pool, "send the post as the build before does", `update delivery_intents set state = 'sent', settled_at = now(), attempt_count = 1 where post_id = $1`, comment)

	oneRowExec(t, pool, "upgrade again", readMigrationText(t, file+".up.sql"))
	copied, err := CopyAttemptSends(t.Context(), pool)
	requireCopied(t, "the copy of the next upgrade", copied, err, AttemptSends{Queued: 1})
	requireSendings(t, pool, "after the next upgrade", comment, sendingOfAttempt{State: "pending", Key: "sent-meanwhile", Outcome: "sent", Ended: true})
	requireBothSidesAgree(t, pool, "after the next upgrade", comment)
}
