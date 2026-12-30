//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const lockOrderRounds = 20

type lockOrderWrite func(ctx context.Context, tx pgx.Tx) error

func commitBehind(t *testing.T, database *store.Store, holder pgx.Tx, what string, write lockOrderWrite) <-chan error {
	t.Helper()
	ctx := context.Background()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take a connection for %s: %v", what, err)
	}
	pid := conn.Conn().PgConn().PID()
	answered := make(chan error, 1)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		defer conn.Release()
		answered <- pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error { return write(ctx, tx) })
	}()
	testcleanup.Add(t, func() {
		_ = holder.Rollback(ctx)
		testwait.Receive(t, what+" to return before its connection goes back", returned)
	})
	if answer, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
		t.Fatalf("%s answered (%v) before it queued behind the held row", what, answer)
	}
	return answered
}

func commitInOppositeOrders(t *testing.T, database *store.Store, holder pgx.Tx, round int, first, second lockOrderWrite, queued func(t *testing.T, holder pgx.Tx)) int {
	t.Helper()
	commits := []<-chan error{
		commitBehind(t, database, holder, fmt.Sprintf("round %d's first transaction", round), first),
		commitBehind(t, database, holder, fmt.Sprintf("round %d's second transaction", round), second),
	}
	if queued != nil {
		queued(t, holder)
	}
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("end round %d's hold: %v", round, err)
	}
	deadlocks := 0
	for index, commit := range commits {
		err := testwait.Receive(t, fmt.Sprintf("round %d's transaction %d to commit", round, index+1), commit)
		var pgErr *pgconn.PgError
		switch {
		case err == nil:
		case errors.As(err, &pgErr) && pgErr.Code == "40P01":
			deadlocks++
			t.Logf("round %d: transaction %d: %v", round, index+1, err)
		default:
			t.Fatalf("round %d: transaction %d: %v", round, index+1, err)
		}
	}
	return deadlocks
}

func holdKeptRow(t *testing.T, database *store.Store, what, statement string, arguments ...any) pgx.Tx {
	t.Helper()
	holder := apitest.BeginRowTx(t, database)
	var held int
	if err := holder.QueryRow(context.Background(), statement, arguments...).Scan(&held); err != nil {
		t.Fatalf("hold %s: %v", what, err)
	}
	return holder
}

// Two issue closes each withdraw an open ask of session A and one of session B, as a close
// withdraws its issue's open asks (frozen asks.Settle statement), the first A's then B's and the
// second B's then A's, and commit at once: in every round both commit, and agent_activity then
// holds what the live read answers.
func TestTwoClosesWithdrawingTwoSessionsAsksInOppositeOrdersBothCommit(t *testing.T) {
	t.Parallel()
	database, _ := apitest.RosterTemplate.Open(t)
	sessions := []string{"ses-lock-order-a", "ses-lock-order-b"}
	asks := map[string][]string{}
	for _, session := range sessions {
		for range 2 * lockOrderRounds {
			asks[session] = append(asks[session], apitest.InsertAskAs(t, database.Pool, listseed.BigIssue, session))
		}
	}
	withdrawn := apitest.WithdrawnBinds(t)
	withdraw := func(ids ...string) lockOrderWrite {
		return func(ctx context.Context, tx pgx.Tx) error {
			for _, id := range ids {
				if _, err := tx.Exec(ctx, apitest.FrozenSettleAsk, id, withdrawn.State, withdrawn.KeepAnswer, withdrawn.Answer,
					withdrawn.KeepResolution, withdrawn.Resolution, withdrawn.From); err != nil {
					return fmt.Errorf("withdraw ask %s: %w", id, err)
				}
			}
			return nil
		}
	}
	deadlocked := 0
	for round := range lockOrderRounds {
		a, b := asks[sessions[0]], asks[sessions[1]]
		holder := holdKeptRow(t, database, sessions[0]+"'s agent_activity row",
			`select 1 from agent_activity where session_id = $1 for update`, sessions[0])
		if commitInOppositeOrders(t, database, holder, round,
			withdraw(a[2*round], b[2*round]), withdraw(b[2*round+1], a[2*round+1]), nil) > 0 {
			deadlocked++
		}
	}
	if deadlocked > 0 {
		t.Errorf("%d of %d rounds of two closes withdrawing asks of %s and %s in opposite orders deadlocked at their commits", deadlocked, lockOrderRounds, sessions[0], sessions[1])
	}
	apitest.RequireActivityKept(t, database, "the rounds of withdrawals in opposite orders")
}

// Two transactions each insert s1's reply under alice's direct message and one under bob's, as
// the base build inserts a reply (frozenInsertMessage), the first alice's then bob's and the
// second bob's then alice's, and commit at once: in every round both commit, and user_agent_unread
// then holds what the walk answers.
func TestTwoRepliesToTwoPeopleInOppositeOrdersBothCommit(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCounterRig(t)
	reply := func(at any, parents ...string) lockOrderWrite {
		return func(ctx context.Context, tx pgx.Tx) error {
			for _, parent := range parents {
				if _, err := tx.Exec(ctx, apitest.FrozenInsertMessage, uuid.NewString(), nil, apitest.SessionActorJSON(apitest.CounterSession),
					"Answered in opposite orders.", "session:"+apitest.CounterSession, parent, nil, nil, nil, at); err != nil {
					return fmt.Errorf("insert s1's reply under %s: %w", parent, err)
				}
			}
			return nil
		}
	}
	deadlocked := 0
	for round := range lockOrderRounds {
		at := rig.Now(t)
		holder := holdKeptRow(t, rig.Database, "alice's user_agent_unread row for s1",
			`select 1 from user_agent_unread where login = 'alice' and session_id = $1 for update`, apitest.CounterSession)
		if commitInOppositeOrders(t, rig.Database, holder, round,
			reply(at, rig.AliceRoot.ID, rig.BobRoot.ID), reply(at, rig.BobRoot.ID, rig.AliceRoot.ID), nil) > 0 {
			deadlocked++
		}
	}
	if deadlocked > 0 {
		t.Errorf("%d of %d rounds of two transactions replying to alice and bob in opposite orders deadlocked at their commits", deadlocked, lockOrderRounds)
	}
	testserver.RequireUnreadKept(t, rig.Database, "the rounds of replies in opposite orders")
}

// Two transactions each move one person's direct message to another session and reply in the
// other's thread, the first moving carol's and replying to dave's and the second moving dave's and
// replying to carol's, and commit at once: in every round both commit, and user_agent_unread then
// holds what the walk answers. Each settlement takes the guard of the message it moves exclusive
// and the guard of the one it replies under shared (kept_values_settle), the two in different
// stripes, so the two settlements want both stripes in opposite modes; taken in one order of
// their stripes, neither holds one the other waits for while it waits for the other's. The round's
// hold is both stripes, taken exclusive, so both settlements are seen queued on a guard before it
// ends and they take the stripes at once.
func TestTwoTransactionsMovingAndReplyingInTwoThreadsInOppositeOrdersBothCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := testserver.NewAncestryRig(t)
	rig.Ascending(t, rig.DifferentStripes(t), "carol's", "dave's")
	if err := errors.Join(
		rig.Root(ctx, rig.Database.Pool, "carol's", "carol", "s1"), rig.Answer(ctx, rig.Database.Pool, "carol's answer", "carol's"),
		rig.Root(ctx, rig.Database.Pool, "dave's", "dave", "s1"), rig.Answer(ctx, rig.Database.Pool, "dave's answer", "dave's"),
	); err != nil {
		t.Fatalf("set up the threads: %v", err)
	}
	stripes := []int{rig.Stripe(t, rig.Id("carol's")), rig.Stripe(t, rig.Id("dave's"))}
	targets := []string{"session:s2", "session:" + apitest.CounterSession}
	moveAndReply := func(round int, moved, answered string) lockOrderWrite {
		return func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `update messages set target = $2 where id = $1::uuid`, rig.Id(moved), targets[round%2]); err != nil {
				return fmt.Errorf("move %s to %s: %w", moved, targets[round%2], err)
			}
			return rig.Answer(ctx, tx, fmt.Sprintf("round %d's answer to %s", round, answered), answered)
		}
	}
	onGuards := func(t *testing.T, holder pgx.Tx) {
		t.Helper()
		var waiting int
		if err := holder.QueryRow(ctx, `
			select count(*) from pg_locks
			where not granted and locktype = 'advisory' and objsubid = 2 and classid = hashtext($1)::oid
			  and pg_backend_pid() = any(pg_blocking_pids(pid))`, apitest.UnreadGuardClass).Scan(&waiting); err != nil {
			t.Fatalf("read the settlements waiting on the held guards: %v", err)
		}
		if waiting != 2 {
			t.Fatalf("%d settlements wait on the held guards, want both", waiting)
		}
	}
	deadlocked := 0
	for round := range lockOrderRounds {
		holder := apitest.BeginRowTx(t, rig.Database)
		if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(hashtext($1), $2), pg_advisory_xact_lock(hashtext($1), $3)`,
			apitest.UnreadGuardClass, stripes[0], stripes[1]); err != nil {
			t.Fatalf("hold the two threads' guards: %v", err)
		}
		if commitInOppositeOrders(t, rig.Database, holder, round,
			moveAndReply(round, "carol's", "dave's"), moveAndReply(round, "dave's", "carol's"), onGuards) > 0 {
			deadlocked++
		}
	}
	if deadlocked > 0 {
		t.Errorf("%d of %d rounds of two transactions moving and replying in carol's and dave's threads in opposite orders deadlocked at their commits", deadlocked, lockOrderRounds)
	}
	testserver.RequireUnreadKept(t, rig.Database, "the rounds of moves and replies in opposite orders")
}

// A mark of a comment list takes the list's watermark row at the commit, and the settlement takes the
// session's activity row and the thread's guard there too. Two writes on different issues share no
// owner's lock, so nothing but these rows orders them.
func TestAListMarkBesideAnotherIssuesSettlementBothCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const session = apitest.CounterSession
	handler, database := testserver.NewTestHandlerWithStore(t)
	rig := &apitest.AncestryRig{Database: database, At: testserver.DatabaseNow(t, database.Pool), Ids: map[string]string{}}
	one := apitest.CreateInteractionIssue(t, handler, "MARKA", "The first issue", "A spec.").Key
	two := apitest.CreateInteractionIssue(t, handler, "MARKB", "The second issue", "A spec.").Key
	if err := errors.Join(rig.Root(ctx, database.Pool, "alice's", "alice", session), rig.Answer(ctx, database.Pool, "a first answer", "alice's")); err != nil {
		t.Fatalf("set up the direct thread: %v", err)
	}
	apitest.AppendEventAs(t, database.Pool, one, "", session)
	event := func(ctx context.Context, tx pgx.Tx, issue string) error {
		_, err := tx.Exec(ctx, apitest.FrozenAppendEvent, issue, nil, nil, "child.status", apitest.SessionActorJSON(session), []byte(`{"seeded":true}`), false)
		return err
	}
	comment := func(issue string) lockOrderWrite {
		return func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `insert into comments (id, issue_key, author, body) values ($1, $2, $3, 'Written beside another issue.')`,
				uuid.NewString(), issue, apitest.SessionActorJSON(session)); err != nil {
				return fmt.Errorf("comment on %s: %w", issue, err)
			}
			return event(ctx, tx, issue)
		}
	}
	directReply := func(name string) lockOrderWrite {
		return func(ctx context.Context, tx pgx.Tx) error {
			if err := rig.Answer(ctx, tx, name, "alice's"); err != nil {
				return err
			}
			return event(ctx, tx, two)
		}
	}
	for _, other := range []struct {
		name  string
		write func(round int) lockOrderWrite
	}{
		{"a session's comment on another issue", func(int) lockOrderWrite { return comment(two) }},
		{"a session's direct reply", func(round int) lockOrderWrite { return directReply(fmt.Sprintf("answer %d", round)) }},
	} {
		deadlocked := 0
		for round := range lockOrderRounds {
			writes := []lockOrderWrite{comment(one), other.write(round)}
			later := []lockOrderWrite{comment(one), other.write(lockOrderRounds + round)}
			if round%2 == 1 {
				slices.Reverse(writes)
				slices.Reverse(later)
			}
			holder := holdKeptRow(t, database, "the session's activity row", `select 1 from agent_activity where session_id = $1 for update`, session)
			if commitInOppositeOrders(t, database, holder, round, writes[0], writes[1], nil) > 0 {
				deadlocked++
			}

			first := apitest.BeginRowTx(t, database)
			if err := later[0](ctx, first); err != nil {
				t.Fatal(err)
			}
			if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `set local lock_timeout = '2s'`); err != nil {
					return err
				}
				return later[1](ctx, tx)
			}); err != nil {
				t.Errorf("round %d, a comment beside %s: the second write waits for one that has not reached its commit: %v", round, other.name, err)
			}
			if err := first.Commit(ctx); err != nil {
				t.Fatalf("commit the open write: %v", err)
			}
		}
		if deadlocked > 0 {
			t.Errorf("%d of %d rounds of a comment beside %s deadlocked at their commits", deadlocked, lockOrderRounds, other.name)
		}
	}
	apitest.RequireActivityKept(t, database, "writes on different issues")
	testserver.RequireUnreadKept(t, database, "writes on different issues")
}
