package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// unread_ancestry_test.go holds user_agent_unread to the walk while one transaction changes the
// ancestry of a thread and another writes under it at the same time (kept_values_settle's guards,
// 20261218171501). A write that resolved its pair from the committed chain before the other's
// change committed would otherwise recount the wrong pair. Each race runs in up to four schedules:
// both commit orders with neither settling before its commit, and each transaction settling first
// and holding its guards while the other's settlement is seen in pg_locks queued on the guard of
// the root both resolve. After both commits, each pair the race moves is compared with
// user_agent_unread_count and every pair with the base's walk.

// unreadGuardClass is the name whose hashtext is the class key of the guards' advisory namespace,
// pg_advisory_xact_lock(hashtext(unreadGuardClass), stripe).
const unreadGuardClass = "dispatch-user-agent-unread-roots"

// The statements the races write, each on the ids of the messages they name.
const (
	ancestryRetarget  = `update messages set target = 'session:s2' where id = $1::uuid`
	ancestryReparent  = `update messages set in_reply_to = $2::uuid where id = $1::uuid`
	ancestryUnparent  = `update messages set in_reply_to = null where id = $1::uuid`
	ancestryDelete    = `delete from messages where id = $1::uuid`
	ancestryDeleteTwo = `delete from messages where id in ($1::uuid, $2::uuid)`
	// ancestryDeleteFreeing deletes $1 and, in the same statement, moves its one incoming
	// reference, $2, under $3, or to no parent where $3 is null: in_reply_to's foreign key (0013)
	// has no delete action, so a message goes only once nothing replies to it.
	ancestryDeleteFreeing = `
		with freed as (update messages set in_reply_to = $3::uuid where id = $2::uuid returning id)
		delete from messages where id = $1::uuid`
)

// ancestryRig is one race's database, a clone of rosterTemplate, with the messages the race names,
// each given an id on first use, all dated at one reading of the database's clock.
type ancestryRig struct {
	database *store.Store
	at       time.Time
	mu       sync.Mutex
	ids      map[string]string
}

func newAncestryRig(t *testing.T) *ancestryRig {
	t.Helper()
	database, _ := rosterTemplate.open(t)
	return &ancestryRig{database: database, at: databaseNow(t, database.Pool), ids: map[string]string{}}
}

// id is the id of the message called name.
func (rig *ancestryRig) id(name string) string {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	if id, held := rig.ids[name]; held {
		return id
	}
	id := uuid.NewString()
	rig.ids[name] = id
	return id
}

// ascending gives the messages called names ids in ascending order, the first name the least,
// drawn again until accept holds for the ids in that order.
func (rig *ancestryRig) ascending(t *testing.T, accept func(ids []string) bool, names ...string) {
	t.Helper()
	for range 1000 {
		ids := make([]string, len(names))
		for index := range ids {
			ids[index] = uuid.NewString()
		}
		slices.Sort(ids)
		if !accept(ids) {
			continue
		}
		rig.mu.Lock()
		for index, name := range names {
			rig.ids[name] = ids[index]
		}
		rig.mu.Unlock()
		return
	}
	t.Fatalf("no draw of ids for %v met the race's condition", names)
}

// stripe is the guard stripe kept_values_settle takes for a root or cycle of the message id.
func (rig *ancestryRig) stripe(t *testing.T, id string) int {
	t.Helper()
	var stripe int
	if err := rig.database.Pool.QueryRow(context.Background(), `select user_agent_unread_stripe($1::uuid)`, id).Scan(&stripe); err != nil {
		t.Fatalf("read the guard stripe of %s: %v", id, err)
	}
	return stripe
}

// differentStripes accepts ids whose first two fall in different guard stripes.
func (rig *ancestryRig) differentStripes(t *testing.T) func(ids []string) bool {
	return func(ids []string) bool { return rig.stripe(t, ids[0]) != rig.stripe(t, ids[1]) }
}

// insert writes the message called name as the base build inserts one (frozenInsertMessage), by
// author, to target, under the message called parent, or as a root where parent is "".
func (rig *ancestryRig) insert(ctx context.Context, runner frozenRunner, name string, author []byte, target, parent string) error {
	var inReplyTo any
	if parent != "" {
		inReplyTo = rig.id(parent)
	}
	if _, err := runner.Exec(ctx, frozenInsertMessage, rig.id(name), nil, author, "Written in an ancestry race.",
		target, inReplyTo, nil, nil, nil, rig.at); err != nil {
		return fmt.Errorf("insert %s: %w", name, err)
	}
	return nil
}

// root is login's direct message to session, called name.
func (rig *ancestryRig) root(ctx context.Context, runner frozenRunner, name, login, session string) error {
	return rig.insert(ctx, runner, name, personActorJSON(login), "session:"+session, "")
}

// answer is s1's reply called name, under the message called parent.
func (rig *ancestryRig) answer(ctx context.Context, runner frozenRunner, name, parent string) error {
	return rig.insert(ctx, runner, name, sessionActorJSON(counterSession), "session:"+counterSession, parent)
}

// follow is login's own reply called name, under the message called parent.
func (rig *ancestryRig) follow(ctx context.Context, runner frozenRunner, name, login, parent string) error {
	return rig.insert(ctx, runner, name, personActorJSON(login), "session:"+counterSession, parent)
}

// exec runs statement in runner with the ids of the messages called names as its binds, "" binding
// null, and fails where it changes no row.
func (rig *ancestryRig) exec(ctx context.Context, runner frozenRunner, statement string, names ...string) error {
	binds := make([]any, len(names))
	for index, name := range names {
		if name != "" {
			binds[index] = rig.id(name)
		}
	}
	tag, err := runner.Exec(ctx, statement, binds...)
	if err != nil {
		return fmt.Errorf("%s: %w", oneLine(statement), err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s changed no row", oneLine(statement))
	}
	return nil
}

// personActorJSON is the author a person's message by login stores.
func personActorJSON(login string) []byte {
	return []byte(fmt.Sprintf(`{"kind":"user","id":%q}`, login))
}

// begin opens a transaction on a connection of its own and answers it with that connection's
// backend process id. The test's end rolls it back unless it committed, and gives the connection
// back.
func (rig *ancestryRig) begin(t *testing.T, what string) (pgx.Tx, uint32) {
	t.Helper()
	ctx := context.Background()
	conn, err := rig.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take a connection for %s: %v", what, err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		conn.Release()
		t.Fatalf("begin %s: %v", what, err)
	}
	testcleanup.Add(t, func() {
		_ = tx.Rollback(ctx)
		conn.Release()
	})
	return tx, conn.Conn().PgConn().PID()
}

// behind runs call on a goroutine while holder holds its guards, and waits until the backend pid
// that call runs on queues behind holder, then holds that it waits on the guard of meet's stripe.
// A call that answers first never waited: behind fails t without stopping it, so the row goes on
// to show what the missing wait cost, and answers the call's answer.
func (rig *ancestryRig) behind(t *testing.T, holder pgx.Tx, pid uint32, what, meet string, call func(ctx context.Context) error) <-chan error {
	t.Helper()
	ctx := context.Background()
	answered := make(chan error, 1)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		answered <- call(ctx)
	}()
	testcleanup.Add(t, func() {
		_ = holder.Rollback(ctx)
		testwait.Receive(t, what+" to return before its transaction ends", returned)
	})
	answer, early := storetest.WaitForQueuedBehind(t, holder, pid, answered)
	if early {
		t.Errorf("%s answered (%v) without waiting on the guard of %s's stripe", what, answer, meet)
		replay := make(chan error, 1)
		replay <- answer
		return replay
	}
	var waiting bool
	if err := holder.QueryRow(ctx, `
		select exists (
			select 1 from pg_locks
			where pid = $1 and not granted and locktype = 'advisory' and objsubid = 2
			  and classid = hashtext($2)::oid and objid = user_agent_unread_stripe($3::uuid)::oid
		)`, pid, unreadGuardClass, rig.id(meet)).Scan(&waiting); err != nil {
		t.Fatalf("read what %s waits for: %v", what, err)
	}
	if !waiting {
		waits, err := storetest.LockWaitsOf(ctx, holder, pid)
		if err != nil {
			t.Fatal(err)
		}
		t.Errorf("%s waits for %s, not for the guard of %s's stripe", what, waits, meet)
	}
	return answered
}

// settled runs write in tx and then every deferred trigger its statements queued.
func settled(rig *ancestryRig, write ancestryWrite, tx pgx.Tx) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		if err := write(ctx, rig, tx); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `set constraints all immediate`)
		return err
	}
}

// requirePairsCounted holds each pair's row of user_agent_unread, read through runner, to
// user_agent_unread_count in the same statement, after what.
func requirePairsCounted(t *testing.T, runner frozenRunner, what string, pairs []unreadPair) {
	t.Helper()
	for _, pair := range pairs {
		var kept, counted int
		if err := runner.QueryRow(context.Background(), `
			select coalesce((select unread from user_agent_unread where login = $1 and session_id = $2), 0),
			       user_agent_unread_count($1, $2)`, pair.login, pair.session).Scan(&kept, &counted); err != nil {
			t.Fatalf("after %s, read %v's kept and live counts: %v", what, pair, err)
		}
		if kept != counted {
			t.Errorf("after %s, user_agent_unread holds %d for %v, where user_agent_unread_count answers %d", what, kept, pair, counted)
		}
	}
}

// guardsHeld counts the guards runner's own backend holds.
func guardsHeld(t *testing.T, runner frozenRunner) int {
	t.Helper()
	var held int
	if err := runner.QueryRow(context.Background(), `
		select count(*) from pg_locks
		where pid = pg_backend_pid() and granted and locktype = 'advisory' and objsubid = 2
		  and classid = hashtext($1)::oid`, unreadGuardClass).Scan(&held); err != nil {
		t.Fatalf("count the guards this transaction holds: %v", err)
	}
	return held
}

// ancestryWrite is one transaction's statements.
type ancestryWrite func(ctx context.Context, rig *ancestryRig, tx pgx.Tx) error

// ancestryRace is two transactions' writes over one thread: first changes its ancestry, second
// writes under it. meet is the message whose root, or cycle, both settlements resolve before
// either commits, so each queues on the other's guard of its stripe; moves is every old and new
// pair the two writes move. A race whose first write settles part of itself (set constraints
// immediate) holds that part's guards from then on, so its second cannot commit first.
type ancestryRace struct {
	name          string
	ids           func(t *testing.T, rig *ancestryRig)
	setup         func(ctx context.Context, rig *ancestryRig, runner frozenRunner) error
	first, second ancestryWrite
	meet          string
	moves         []unreadPair
	settlesMidway bool
}

// ancestrySchedule is one order in which a race's two transactions settle and commit.
type ancestrySchedule struct {
	name   string
	midway bool
	run    func(t *testing.T, rig *ancestryRig, race ancestryRace)
}

func ancestrySchedules() []ancestrySchedule {
	write := func(t *testing.T, rig *ancestryRig, write ancestryWrite, tx pgx.Tx, what string) {
		t.Helper()
		if err := write(context.Background(), rig, tx); err != nil {
			t.Fatalf("%s's write: %v", what, err)
		}
	}
	commitsInOrder := func(firstCommits bool) func(t *testing.T, rig *ancestryRig, race ancestryRace) {
		return func(t *testing.T, rig *ancestryRig, race ancestryRace) {
			first, second := beginRowTx(t, rig.database), beginRowTx(t, rig.database)
			write(t, rig, race.first, first, "the first")
			write(t, rig, race.second, second, "the second")
			if firstCommits {
				commitTx(t, first, "the first")
				commitTx(t, second, "the second")
				return
			}
			commitTx(t, second, "the second")
			commitTx(t, first, "the first")
		}
	}
	settlesFirst := func(firstSettles bool) func(t *testing.T, rig *ancestryRig, race ancestryRace) {
		return func(t *testing.T, rig *ancestryRig, race ancestryRace) {
			holding, waiting, holder, waiter := race.first, race.second, "the first", "the second"
			if !firstSettles {
				holding, waiting, holder, waiter = race.second, race.first, "the second", "the first"
			}
			holderTx, _ := rig.begin(t, holder)
			waiterTx, waiterPid := rig.begin(t, waiter)
			if err := settled(rig, holding, holderTx)(context.Background()); err != nil {
				t.Fatalf("%s's write and settlement: %v", holder, err)
			}
			answered := rig.behind(t, holderTx, waiterPid, waiter+"'s settlement", race.meet, settled(rig, waiting, waiterTx))
			commitTx(t, holderTx, holder)
			if err := testwait.Receive(t, waiter+"'s settlement", answered); err != nil {
				t.Fatalf("%s's write and settlement: %v", waiter, err)
			}
			commitTx(t, waiterTx, waiter)
		}
	}
	return []ancestrySchedule{
		{name: "the first commits, then the second", midway: true, run: commitsInOrder(true)},
		{name: "the second commits, then the first", run: commitsInOrder(false)},
		{name: "the first settles and the second queues on its guard", midway: true, run: settlesFirst(true)},
		{name: "the second settles and the first queues on its guard", midway: true, run: settlesFirst(false)},
	}
}

func ancestryRaces() []ancestryRace {
	carolS1, carolS2, daveS1 := unreadPair{"carol", "s1"}, unreadPair{"carol", "s2"}, unreadPair{"dave", "s1"}
	statement := func(statement string, names ...string) ancestryWrite {
		return func(ctx context.Context, rig *ancestryRig, tx pgx.Tx) error {
			return rig.exec(ctx, tx, statement, names...)
		}
	}
	answer := func(name, parent string) ancestryWrite {
		return func(ctx context.Context, rig *ancestryRig, tx pgx.Tx) error { return rig.answer(ctx, tx, name, parent) }
	}
	// readByID is carol's read by id of the reply called name, under s1 (frozen state.go statement).
	readByID := func(name string) ancestryWrite {
		return func(ctx context.Context, rig *ancestryRig, tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, frozenReplyRead, "carol", "s1", []string{rig.id(name)})
			if err == nil && tag.RowsAffected() != 1 {
				err = fmt.Errorf("the read by id of %s wrote %d rows, want 1", name, tag.RowsAffected())
			}
			return err
		}
	}
	// The issue thread R -> N, with s1's replies X and Y under carol's N, and carol's direct
	// message D to s1, in another stripe than R.
	issueThreadIDs := func(t *testing.T, rig *ancestryRig) { rig.ascending(t, rig.differentStripes(t), "R", "D") }
	issueThread := func(ctx context.Context, rig *ancestryRig, runner frozenRunner) error {
		_, err := runner.Exec(ctx, frozenInsertMessage, rig.id("R"), listseed.BigIssue, personActorJSON("carol"),
			"An issue thread's root.", nil, nil, nil, nil, nil, rig.at)
		return errors.Join(err,
			rig.follow(ctx, runner, "N", "carol", "R"),
			rig.answer(ctx, runner, "X", "N"),
			rig.answer(ctx, runner, "Y", "N"),
			rig.root(ctx, runner, "D", "carol", "s1"),
		)
	}
	issueThreadMoved := func(ctx context.Context, rig *ancestryRig, tx pgx.Tx) error {
		if err := rig.exec(ctx, tx, ancestryReparent, "N", "D"); err != nil {
			return err
		}
		return rig.exec(ctx, tx, ancestryDelete, "R")
	}
	// The cycle A -> B -> C -> A: B is carol's direct message to s1, A her reply under it and C
	// s1's reply under A, before B is moved under C. A is the least of the three, in another
	// stripe than B, so a guard of B alone never meets a writer under the cycle.
	cycleIDs := func(t *testing.T, rig *ancestryRig) { rig.ascending(t, rig.differentStripes(t), "A", "B", "C") }
	cycle := func(ctx context.Context, rig *ancestryRig, runner frozenRunner) error {
		return errors.Join(
			rig.root(ctx, runner, "B", "carol", "s1"),
			rig.follow(ctx, runner, "A", "carol", "B"),
			rig.answer(ctx, runner, "C", "A"),
			rig.exec(ctx, runner, ancestryReparent, "B", "C"),
		)
	}
	return []ancestryRace{
		{
			name: "a direct message moved to another session, against a session's reply inserted under it",
			setup: func(ctx context.Context, rig *ancestryRig, runner frozenRunner) error {
				return errors.Join(rig.root(ctx, runner, "R", "carol", "s1"), rig.answer(ctx, runner, "R1", "R"))
			},
			first:  statement(ancestryRetarget, "R"),
			second: answer("D", "R"),
			meet:   "R",
			moves:  []unreadPair{carolS1, carolS2},
		},
		{
			// R was a root in its old row, so its old representative is R itself, which no fresh
			// resolution names once R is under Q.
			name: "a direct message moved under another person's, against a session's reply inserted under it",
			setup: func(ctx context.Context, rig *ancestryRig, runner frozenRunner) error {
				return errors.Join(rig.root(ctx, runner, "R", "carol", "s1"), rig.answer(ctx, runner, "R1", "R"),
					rig.root(ctx, runner, "Q", "dave", "s1"))
			},
			first:  statement(ancestryReparent, "R", "Q"),
			second: answer("D", "R"),
			meet:   "R",
			moves:  []unreadPair{carolS1, daveS1},
		},
		{
			name: "a reply moved under another person's direct message, against a session's reply inserted under the moved reply",
			setup: func(ctx context.Context, rig *ancestryRig, runner frozenRunner) error {
				return errors.Join(rig.root(ctx, runner, "R", "carol", "s1"), rig.answer(ctx, runner, "M", "R"),
					rig.root(ctx, runner, "Q", "dave", "s1"))
			},
			first:  statement(ancestryReparent, "M", "Q"),
			second: answer("D", "M"),
			meet:   "R",
			moves:  []unreadPair{carolS1, daveS1},
		},
		{
			// The move's saved old parent R is a seed its settlement resolves afresh, so it counts
			// R's pair as the retarget left it, not as the move's statement saw it.
			name: "a subtree moved under another person's direct message, against its former root moved to another session",
			setup: func(ctx context.Context, rig *ancestryRig, runner frozenRunner) error {
				return errors.Join(rig.root(ctx, runner, "R", "carol", "s1"), rig.answer(ctx, runner, "R1", "R"),
					rig.follow(ctx, runner, "M", "carol", "R"), rig.answer(ctx, runner, "K", "M"),
					rig.root(ctx, runner, "Q", "dave", "s1"))
			},
			first:  statement(ancestryRetarget, "R"),
			second: statement(ancestryReparent, "M", "Q"),
			meet:   "R",
			moves:  []unreadPair{carolS1, carolS2, daveS1},
		},
		{
			name: "a subtree deleted, against its former root moved to another session",
			setup: func(ctx context.Context, rig *ancestryRig, runner frozenRunner) error {
				return errors.Join(rig.root(ctx, runner, "R", "carol", "s1"), rig.answer(ctx, runner, "R1", "R"),
					rig.follow(ctx, runner, "M", "carol", "R"), rig.answer(ctx, runner, "K", "M"))
			},
			first:  statement(ancestryRetarget, "R"),
			second: statement(ancestryDeleteTwo, "M", "K"),
			meet:   "R",
			moves:  []unreadPair{carolS1, carolS2},
		},
		{
			name: "a reply read by id (frozen state.go statement), against its direct message moved to another session",
			setup: func(ctx context.Context, rig *ancestryRig, runner frozenRunner) error {
				return errors.Join(rig.root(ctx, runner, "R", "carol", "s1"), rig.answer(ctx, runner, "M", "R"),
					rig.answer(ctx, runner, "R1", "R"))
			},
			first:  statement(ancestryRetarget, "R"),
			second: readByID("M"),
			meet:   "R",
			moves:  []unreadPair{carolS1, carolS2},
		},
		{
			name: "a person's reply and a session's reply under it inserted in one transaction, against their direct message moved to another session",
			setup: func(ctx context.Context, rig *ancestryRig, runner frozenRunner) error {
				return errors.Join(rig.root(ctx, runner, "R", "carol", "s1"), rig.answer(ctx, runner, "R1", "R"))
			},
			first: statement(ancestryRetarget, "R"),
			second: func(ctx context.Context, rig *ancestryRig, tx pgx.Tx) error {
				return errors.Join(rig.follow(ctx, tx, "P", "carol", "R"), rig.answer(ctx, tx, "S", "P"))
			},
			meet:  "R",
			moves: []unreadPair{carolS1, carolS2},
		},
		{
			name: "a reply read by id deleted, against its direct message moved to another session",
			setup: func(ctx context.Context, rig *ancestryRig, runner frozenRunner) error {
				if err := errors.Join(rig.root(ctx, runner, "R", "carol", "s1"), rig.answer(ctx, runner, "M", "R"),
					rig.answer(ctx, runner, "R1", "R")); err != nil {
					return err
				}
				_, err := runner.Exec(ctx, frozenReplyRead, "carol", "s1", []string{rig.id("M")})
				return err
			},
			first:  statement(ancestryRetarget, "R"),
			second: statement(ancestryDelete, "M"),
			meet:   "R",
			moves:  []unreadPair{carolS1, carolS2},
		},
		{
			// The read-by-id row goes as the end-to-end reset deletes it, and the reply counts as
			// unread again under whichever session its root then names.
			name: "a reply's read-by-id row deleted, against its direct message moved to another session",
			setup: func(ctx context.Context, rig *ancestryRig, runner frozenRunner) error {
				if err := errors.Join(rig.root(ctx, runner, "R", "carol", "s1"), rig.answer(ctx, runner, "M", "R"),
					rig.answer(ctx, runner, "R1", "R")); err != nil {
					return err
				}
				_, err := runner.Exec(ctx, frozenReplyRead, "carol", "s1", []string{rig.id("M")})
				return err
			},
			first:  statement(ancestryRetarget, "R"),
			second: statement(`delete from user_agent_reply_read where login = 'carol' and reply_id = $1::uuid`, "M"),
			meet:   "R",
			moves:  []unreadPair{carolS1, carolS2},
		},
		{
			// R is an issue thread's root, which counts for no pair. Its delete still saves its
			// first old parent, or the old view's climb from N, moved off it in the same
			// transaction, would end at no root and guard nothing, while a writer under N resolves
			// R from the committed chain. An insert under N is no contender:
			// user_agent_thread_dismissed_clear (20261105093507) takes R `for key share`, so the
			// insert and R's delete wait on each other's transaction.
			name:   "a reply moved off an issue thread's root under a direct message and the root deleted, against a session's reply under the moved reply deleted",
			ids:    issueThreadIDs,
			setup:  issueThread,
			first:  issueThreadMoved,
			second: statement(ancestryDelete, "X"),
			meet:   "R",
			moves:  []unreadPair{carolS1},
		},
		{
			name:   "a reply moved off an issue thread's root under a direct message and the root deleted, against a read by id of a session's reply under the moved reply",
			ids:    issueThreadIDs,
			setup:  issueThread,
			first:  issueThreadMoved,
			second: readByID("X"),
			meet:   "R",
			moves:  []unreadPair{carolS1},
		},
		{
			name:   "a member of a cycle made a direct message, against a session's reply inserted under the cycle's least id",
			ids:    cycleIDs,
			setup:  cycle,
			first:  statement(ancestryUnparent, "B"),
			second: answer("D", "A"),
			meet:   "A",
			moves:  []unreadPair{carolS1},
		},
		{
			name:   "two members of a cycle made roots in one statement, against a session's reply inserted under the cycle's least id",
			ids:    cycleIDs,
			setup:  cycle,
			first:  statement(`update messages set in_reply_to = null where id in ($1::uuid, $2::uuid)`, "B", "C"),
			second: answer("D", "A"),
			meet:   "A",
			moves:  []unreadPair{carolS1},
		},
		{
			name:   "a member of a cycle deleted, the reply to it made a direct message in the same statement, against a session's reply inserted under the cycle's least id",
			ids:    cycleIDs,
			setup:  cycle,
			first:  statement(ancestryDeleteFreeing, "C", "B", ""),
			second: answer("D", "A"),
			meet:   "A",
			moves:  []unreadPair{carolS1},
		},
		{
			// The delete's old chain, C -> A -> B, passes B, which the first statement changed:
			// its walk follows B's saved old parent, C, and so finds the cycle.
			name:  "a cycle broken by one statement and a member deleted by the next, against a session's reply inserted under the cycle's least id",
			ids:   cycleIDs,
			setup: cycle,
			first: func(ctx context.Context, rig *ancestryRig, tx pgx.Tx) error {
				return errors.Join(rig.exec(ctx, tx, ancestryUnparent, "B"), rig.exec(ctx, tx, ancestryDelete, "C"))
			},
			second: answer("D", "A"),
			meet:   "A",
			moves:  []unreadPair{carolS1},
		},
		{
			// The first settlement holds the cycle's guard from then on, and the second walks
			// through B by the old parent the first saved, which that settlement left in place.
			name:  "a cycle broken and settled, then a member deleted, against a session's reply inserted under the cycle's least id",
			ids:   cycleIDs,
			setup: cycle,
			first: func(ctx context.Context, rig *ancestryRig, tx pgx.Tx) error {
				if err := rig.exec(ctx, tx, ancestryUnparent, "B"); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `set constraints all immediate`); err != nil {
					return err
				}
				return rig.exec(ctx, tx, ancestryDelete, "C")
			},
			second:        answer("D", "A"),
			meet:          "A",
			moves:         []unreadPair{carolS1},
			settlesMidway: true,
		},
		{
			// B's first old parent is C, from before both moves: the second move's old row
			// holds Z, which a guard of the old representative must not take for B's.
			name: "a member of a cycle moved twice in one transaction, against a session's reply inserted under the cycle's least id",
			ids:  cycleIDs,
			setup: func(ctx context.Context, rig *ancestryRig, runner frozenRunner) error {
				return errors.Join(cycle(ctx, rig, runner), rig.root(ctx, runner, "Z", "dave", "s2"))
			},
			first: func(ctx context.Context, rig *ancestryRig, tx pgx.Tx) error {
				return errors.Join(rig.exec(ctx, tx, ancestryReparent, "B", "Z"), rig.exec(ctx, tx, ancestryUnparent, "B"))
			},
			second: answer("D", "A"),
			meet:   "A",
			moves:  []unreadPair{carolS1},
		},
		{
			// X hangs under T, which hangs off the cycle C1 <-> C2, and both are less than the
			// cycle's members: the representative of their old chain is the least of the cycle's
			// own members, C1, which the reply under C2 resolves too, never a message on the way
			// into the cycle. X and T fall in other stripes than C1's.
			name: "a message on a tail into a cycle made a direct message, against a session's reply inserted in the cycle",
			ids: func(t *testing.T, rig *ancestryRig) {
				rig.ascending(t, func(ids []string) bool {
					cycle := rig.stripe(t, ids[2])
					return rig.stripe(t, ids[0]) != cycle && rig.stripe(t, ids[1]) != cycle
				}, "X", "T", "C1", "C2")
			},
			setup: func(ctx context.Context, rig *ancestryRig, runner frozenRunner) error {
				return errors.Join(
					rig.root(ctx, runner, "C1", "carol", "s1"),
					rig.follow(ctx, runner, "C2", "carol", "C1"),
					rig.exec(ctx, runner, ancestryReparent, "C1", "C2"),
					rig.follow(ctx, runner, "T", "carol", "C1"),
					rig.follow(ctx, runner, "X", "carol", "T"),
					rig.answer(ctx, runner, "K", "X"),
				)
			},
			first:  statement(ancestryUnparent, "X"),
			second: answer("D", "C2"),
			meet:   "C1",
			moves:  []unreadPair{carolS1},
		},
		{
			name: "a message deleted, its one reply moved under another person's direct message in the same statement, against a session's reply inserted under that reply",
			setup: func(ctx context.Context, rig *ancestryRig, runner frozenRunner) error {
				return errors.Join(
					rig.root(ctx, runner, "R", "carol", "s1"),
					rig.follow(ctx, runner, "M", "carol", "R"),
					rig.follow(ctx, runner, "K", "carol", "M"),
					rig.answer(ctx, runner, "E", "K"),
					rig.root(ctx, runner, "Q", "dave", "s1"),
				)
			},
			first:  statement(ancestryDeleteFreeing, "M", "K", "Q"),
			second: answer("D", "K"),
			meet:   "R",
			moves:  []unreadPair{carolS1, daveS1},
		},
	}
}

// TestTheKeptUnreadCountFollowsAnAncestryChangeBesideAWriteUnderIt: for each change of a thread's
// ancestry beside a write under it in another transaction, in each schedule of their settlements
// and commits, every pair the two move keeps the count user_agent_unread_count answers and every
// pair the count the base's walk answers.
func TestTheKeptUnreadCountFollowsAnAncestryChangeBesideAWriteUnderIt(t *testing.T) {
	t.Parallel()
	for _, race := range ancestryRaces() {
		t.Run(race.name, func(t *testing.T) {
			t.Parallel()
			for _, schedule := range ancestrySchedules() {
				if race.settlesMidway && !schedule.midway {
					continue
				}
				t.Run(schedule.name, func(t *testing.T) {
					t.Parallel()
					rig := newAncestryRig(t)
					if race.ids != nil {
						race.ids(t, rig)
					}
					if err := race.setup(context.Background(), rig, rig.database.Pool); err != nil {
						t.Fatalf("set up the race: %v", err)
					}
					before := liveUnread(t, rig.database)
					schedule.run(t, rig, race)
					what := race.name + ", when " + schedule.name
					requireMoved(t, before, liveUnread(t, rig.database), sameCount, race.moves)
					requirePairsCounted(t, rig.database.Pool, what, race.moves)
					requireUnreadKept(t, rig.database, what)
				})
			}
		})
	}
}

// TestASavedOldParentFindsTheCycleAnotherTransactionClosed: the mover moves N, under P under the
// direct message R1, to under X, under the direct message R2, and before it settles another
// transaction moves R1 under N and commits, closing R1 -> N -> P -> R1 in the committed chain;
// then a session's reply goes under P. The reply resolves that cycle, whose least id is N. The
// mover's statement saw R1 as N's old root, and every chain in its own view now reaches R2, so only
// its walk by N's saved old parent finds the cycle the reply resolves. In each settlement order
// the second settlement queues on the guard of N's stripe, and after both commits R2's pair counts
// the reply.
func TestASavedOldParentFindsTheCycleAnotherTransactionClosed(t *testing.T) {
	t.Parallel()
	for _, moverFirst := range []bool{true, false} {
		name := "the mover settles first"
		if !moverFirst {
			name = "the reply settles first"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := newAncestryRig(t)
			rig.ascending(t, func([]string) bool { return true }, "N", "P", "R1")
			rig.ascending(t, func(ids []string) bool { return rig.stripe(t, ids[0]) != rig.stripe(t, rig.id("N")) }, "R2")
			if err := errors.Join(
				rig.root(ctx, rig.database.Pool, "R1", "carol", "s1"),
				rig.follow(ctx, rig.database.Pool, "P", "carol", "R1"),
				rig.follow(ctx, rig.database.Pool, "N", "carol", "P"),
				rig.root(ctx, rig.database.Pool, "R2", "dave", "s2"),
				rig.follow(ctx, rig.database.Pool, "X", "dave", "R2"),
			); err != nil {
				t.Fatalf("set up the threads: %v", err)
			}
			before := liveUnread(t, rig.database)
			mover, moverPid := rig.begin(t, "the mover")
			replier, replierPid := rig.begin(t, "the reply")
			if err := rig.exec(ctx, mover, ancestryReparent, "N", "X"); err != nil {
				t.Fatalf("move N under X: %v", err)
			}
			closer := beginRowTx(t, rig.database)
			if err := rig.exec(ctx, closer, ancestryReparent, "R1", "N"); err != nil {
				t.Fatalf("move R1 under N: %v", err)
			}
			commitTx(t, closer, "the move of R1 under N")
			reply := func(ctx context.Context, rig *ancestryRig, tx pgx.Tx) error { return rig.answer(ctx, tx, "E", "P") }
			move := func(context.Context, *ancestryRig, pgx.Tx) error { return nil }
			holder, holderTx, waiter, waiterTx, waiterPid, waiting := "the mover", mover, "the reply", replier, replierPid, ancestryWrite(reply)
			if moverFirst {
				if _, err := mover.Exec(ctx, `set constraints all immediate`); err != nil {
					t.Fatalf("settle the mover: %v", err)
				}
			} else {
				if err := settled(rig, reply, replier)(ctx); err != nil {
					t.Fatalf("write and settle the reply: %v", err)
				}
				holder, holderTx, waiter, waiterTx, waiterPid, waiting = "the reply", replier, "the mover", mover, moverPid, move
			}
			answered := rig.behind(t, holderTx, waiterPid, waiter+"'s settlement", "N", settled(rig, waiting, waiterTx))
			commitTx(t, holderTx, holder)
			if err := testwait.Receive(t, waiter+"'s settlement", answered); err != nil {
				t.Fatalf("%s's settlement: %v", waiter, err)
			}
			commitTx(t, waiterTx, waiter)
			moved := []unreadPair{{"dave", "s2"}}
			what := "a move whose old chain another transaction closed into a cycle, beside a reply under it, when " + name
			requireMoved(t, before, liveUnread(t, rig.database), sameCount, moved)
			requirePairsCounted(t, rig.database.Pool, what, append(moved, unreadPair{"carol", "s1"}))
			requireUnreadKept(t, rig.database, what)
		})
	}
}

// unreadDebt is what a transaction owes user_agent_unread, read through tx: its owed pairs, its
// seeds and its saved old parents (kept_values_owed_ready), with the kept rows it sees, each row as
// text, in a fixed order, and the mark that tells its settle something is owed
// (dispatch.kept_values_owed).
type unreadDebt struct {
	pairs, seeds, parents, kept []string
	owing                       string
}

func readUnreadDebt(t *testing.T, tx pgx.Tx) unreadDebt {
	t.Helper()
	read := func(what, statement string) []string {
		var rows []string
		if err := tx.QueryRow(context.Background(), statement).Scan(&rows); err != nil {
			t.Fatalf("read the transaction's %s: %v", what, err)
		}
		return rows
	}
	var owing string
	if err := tx.QueryRow(context.Background(), `select coalesce(current_setting('dispatch.kept_values_owed', true), '')`).Scan(&owing); err != nil {
		t.Fatalf("read the transaction's owing mark: %v", err)
	}
	return unreadDebt{
		owing: owing,
		pairs: read("owed pairs", `
			select coalesce(array_agg(o.login || '/' || o.session_id order by o.login, o.session_id), '{}')
			  from pg_temp.user_agent_unread_owed o`),
		seeds: read("seeds", `
			select coalesce(array_agg(format('%s %s %s %s', s.seed, s.reader, s.exclusive_guard, s.old_view)
			                          order by s.seed, s.reader, s.exclusive_guard, s.old_view), '{}')
			  from pg_temp.user_agent_unread_seeds s`),
		parents: read("saved old parents", `
			select coalesce(array_agg(format('%s %s %s', p.node, p.parent, p.inserted) order by p.node), '{}')
			  from pg_temp.user_agent_unread_parents p`),
		kept: read("kept rows", `
			select coalesce(array_agg(format('%s/%s=%s', k.login, k.session_id, k.unread) order by k.login, k.session_id), '{}')
			  from user_agent_unread k`),
	}
}

// requireDebt holds got to want, after what.
func requireDebt(t *testing.T, what string, got, want unreadDebt) {
	t.Helper()
	if !slices.Equal(got.pairs, want.pairs) || !slices.Equal(got.seeds, want.seeds) ||
		!slices.Equal(got.parents, want.parents) || !slices.Equal(got.kept, want.kept) || got.owing != want.owing {
		t.Errorf("after %s, the transaction owes and keeps %+v, want %+v", what, got, want)
	}
}

// TestUnreadGuardsAndDebtRollBackWithTheirSavepoint: a transaction owes a pair, a seed and a saved
// parent; a direct message's move settled inside a savepoint takes guards and settles that debt,
// and the rollback to the savepoint gives back the guards, the move, the kept rows it wrote and
// the debt as it stood before the savepoint; a reply owed inside another savepoint and rolled back
// before any settlement leaves that debt as it was; and each later settlement of the transaction
// settles what was owed since the one before it.
func TestUnreadGuardsAndDebtRollBackWithTheirSavepoint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newAncestryRig(t)
	if err := errors.Join(rig.root(ctx, rig.database.Pool, "R", "carol", "s1"), rig.answer(ctx, rig.database.Pool, "R1", "R")); err != nil {
		t.Fatalf("set up the thread: %v", err)
	}
	before := liveUnread(t, rig.database)
	pairs := []unreadPair{{"carol", "s1"}, {"carol", "s2"}}
	tx := beginRowTx(t, rig.database)
	if _, err := tx.Exec(ctx, frozenReadMark, "dave", "s1", rig.at); err != nil {
		t.Fatalf("write dave's read mark: %v", err)
	}
	if err := rig.answer(ctx, tx, "D0", "R"); err != nil {
		t.Fatalf("write a reply: %v", err)
	}
	owed := readUnreadDebt(t, tx)
	if len(owed.pairs) == 0 || len(owed.seeds) == 0 || len(owed.parents) == 0 || owed.owing != "on" {
		t.Fatalf("a read mark and a reply owe %+v, want a pair, a seed, a saved parent and the owing mark", owed)
	}
	execAll(t, tx, "open the savepoint of the move", `savepoint moved`)
	if err := rig.exec(ctx, tx, ancestryRetarget, "R"); err != nil {
		t.Fatalf("move R to s2: %v", err)
	}
	immediately(t, tx)
	if held := guardsHeld(t, tx); held == 0 {
		t.Errorf("the settlement of a direct message's move holds no guard")
	}
	if settledDebt := readUnreadDebt(t, tx); len(settledDebt.pairs) != 0 || len(settledDebt.seeds) != 0 || settledDebt.owing != "" {
		t.Errorf("the settlement inside the savepoint left %+v owed, want no pair, no seed and no owing mark", settledDebt)
	}
	execAll(t, tx, "roll the move back", `rollback to savepoint moved`)
	if held := guardsHeld(t, tx); held != 0 {
		t.Errorf("%d guards of the rolled-back settlement outlived its savepoint", held)
	}
	requireDebt(t, "the rollback of a settled move to its savepoint", readUnreadDebt(t, tx), owed)
	execAll(t, tx, "open the savepoint of a reply", `savepoint replied`)
	if err := rig.answer(ctx, tx, "D1", "R"); err != nil {
		t.Fatalf("write a reply: %v", err)
	}
	execAll(t, tx, "roll the reply back", `rollback to savepoint replied`)
	requireDebt(t, "the rollback of an owed reply to its savepoint", readUnreadDebt(t, tx), owed)
	if err := rig.answer(ctx, tx, "D2", "R"); err != nil {
		t.Fatalf("write a reply: %v", err)
	}
	immediately(t, tx)
	requirePairsCounted(t, tx, "a reply settled after another rolled back unsettled", pairs)
	if err := rig.exec(ctx, tx, ancestryRetarget, "R"); err != nil {
		t.Fatalf("move R to s2: %v", err)
	}
	immediately(t, tx)
	requirePairsCounted(t, tx, "a move settled after a reply's settlement", pairs)
	commitTx(t, tx, "the transaction")
	requireMoved(t, before, liveUnread(t, rig.database), sameCount, pairs)
	requirePairsCounted(t, rig.database.Pool, "the transaction's commit", pairs)
	requireUnreadKept(t, rig.database, "a transaction that rolled a settled move and an owed reply back to their savepoints")
}

// TestASettlementOwingSeedsRefusesAnIsolationAboveReadCommitted: a reply's commit under repeatable
// read is refused with SQLSTATE 55000, since its discovery could not see a change committed while
// it waited on a guard, and leaves the counts as they were; a read mark under repeatable read, which
// owes a pair and no seed, commits.
func TestASettlementOwingSeedsRefusesAnIsolationAboveReadCommitted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newAncestryRig(t)
	if err := errors.Join(rig.root(ctx, rig.database.Pool, "R", "carol", "s1"), rig.answer(ctx, rig.database.Pool, "R1", "R")); err != nil {
		t.Fatalf("set up the thread: %v", err)
	}
	repeatable := func(what string) pgx.Tx {
		t.Helper()
		tx, err := rig.database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
		if err != nil {
			t.Fatalf("begin %s at repeatable read: %v", what, err)
		}
		testcleanup.Add(t, func() { _ = tx.Rollback(ctx) })
		return tx
	}
	before := liveUnread(t, rig.database)
	reply := repeatable("a reply")
	if err := rig.answer(ctx, reply, "D", "R"); err != nil {
		t.Fatalf("write a reply: %v", err)
	}
	var pgErr *pgconn.PgError
	if err := reply.Commit(ctx); !errors.As(err, &pgErr) || pgErr.Code != "55000" {
		t.Fatalf("the commit of a reply at repeatable read answered %v, want SQLSTATE 55000", err)
	}
	requireMoved(t, before, liveUnread(t, rig.database), sameCount, nil)
	mark := repeatable("a read mark")
	if _, err := mark.Exec(ctx, frozenReadMark, "carol", "s1", rig.at); err != nil {
		t.Fatalf("write a read mark: %v", err)
	}
	commitTx(t, mark, "a read mark at repeatable read")
	moved := []unreadPair{{"carol", "s1"}}
	requireMoved(t, before, liveUnread(t, rig.database), sameCount, moved)
	requirePairsCounted(t, rig.database.Pool, "a refused reply and a read mark at repeatable read", moved)
	requireUnreadKept(t, rig.database, "a refused reply and a read mark at repeatable read")
}

// TestARepeatedImmediateConflictMeetsPostgresDeadlockAndItsRetryCommits: two transactions that set
// their constraints immediate each settle a first write, a reply under carol's direct message Ra
// and a move of dave's Rb to another session, and then each moves a reply out of the other's
// thread into its own. Each second settlement needs exclusive the guard of a stripe the other
// holds: PostgreSQL ends one with a deadlock (SQLSTATE 40P01), and that whole transaction, run
// again as a server's commit runs it, commits, and the kept counts are the walk's.
func TestARepeatedImmediateConflictMeetsPostgresDeadlockAndItsRetryCommits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newAncestryRig(t)
	rig.ascending(t, rig.differentStripes(t), "Ra", "Rb")
	if err := errors.Join(
		rig.root(ctx, rig.database.Pool, "Ra", "carol", "s1"), rig.answer(ctx, rig.database.Pool, "Ma", "Ra"),
		rig.root(ctx, rig.database.Pool, "Rb", "dave", "s1"), rig.answer(ctx, rig.database.Pool, "Mb", "Rb"),
	); err != nil {
		t.Fatalf("set up the threads: %v", err)
	}
	before := liveUnread(t, rig.database)
	type transaction struct {
		what        string
		write, then ancestryWrite
	}
	transactions := []transaction{
		{
			what:  "the first transaction",
			write: func(ctx context.Context, rig *ancestryRig, tx pgx.Tx) error { return rig.answer(ctx, tx, "Da", "Ra") },
			then: func(ctx context.Context, rig *ancestryRig, tx pgx.Tx) error {
				return rig.exec(ctx, tx, ancestryReparent, "Mb", "Ra")
			},
		},
		{
			what: "the second transaction",
			write: func(ctx context.Context, rig *ancestryRig, tx pgx.Tx) error {
				return rig.exec(ctx, tx, ancestryRetarget, "Rb")
			},
			then: func(ctx context.Context, rig *ancestryRig, tx pgx.Tx) error {
				return rig.exec(ctx, tx, ancestryReparent, "Ma", "Rb")
			},
		},
	}
	txs := make([]pgx.Tx, len(transactions))
	pids := make([]uint32, len(transactions))
	for index, transaction := range transactions {
		txs[index], pids[index] = rig.begin(t, transaction.what)
		if err := settled(rig, transaction.write, txs[index])(ctx); err != nil {
			t.Fatalf("%s's first write and settlement: %v", transaction.what, err)
		}
	}
	answers := make([]chan error, len(transactions))
	returned := make([]chan struct{}, len(transactions))
	start := func(index int) {
		answers[index], returned[index] = make(chan error, 1), make(chan struct{})
		go func() {
			defer close(returned[index])
			answers[index] <- transactions[index].then(ctx, rig, txs[index])
		}()
		testcleanup.Add(t, func() {
			for _, tx := range txs {
				_ = tx.Rollback(ctx)
			}
			testwait.Receive(t, transactions[index].what+"'s second write to return", returned[index])
		})
	}
	start(0)
	if answer, early := storetest.WaitForQueuedBehind(t, txs[1], pids[0], answers[0]); early {
		t.Fatalf("the first transaction's second write answered (%v) without waiting on the second's guard", answer)
	}
	start(1)
	var victims []transaction
	for index, transaction := range transactions {
		err := testwait.Receive(t, transaction.what+"'s second write", answers[index])
		var pgErr *pgconn.PgError
		switch {
		case err == nil:
			commitTx(t, txs[index], transaction.what)
		case errors.As(err, &pgErr) && pgErr.Code == "40P01":
			victims = append(victims, transaction)
			t.Logf("%s: %v", transaction.what, err)
			if rollback := txs[index].Rollback(ctx); rollback != nil {
				t.Fatalf("roll %s back: %v", transaction.what, rollback)
			}
		default:
			t.Fatalf("%s's second write: %v", transaction.what, err)
		}
	}
	if len(victims) != 1 {
		t.Fatalf("%d of the two transactions met a deadlock, want PostgreSQL to end exactly one", len(victims))
	}
	retry := beginRowTx(t, rig.database)
	if err := errors.Join(victims[0].write(ctx, rig, retry), victims[0].then(ctx, rig, retry)); err != nil {
		t.Fatalf("%s, run again: %v", victims[0].what, err)
	}
	commitTx(t, retry, victims[0].what+", run again")
	moved := []unreadPair{{"carol", "s1"}, {"dave", "s1"}, {"dave", "s2"}}
	requireMoved(t, before, liveUnread(t, rig.database), sameCount, moved)
	requirePairsCounted(t, rig.database.Pool, "a deadlock's retry", moved)
	requireUnreadKept(t, rig.database, "two repeated-immediate transactions, one run again after a deadlock")
}

// TestABulkReadOfMoreThan256ThreadsHoldsAtMost256GuardsAndWaitsOnNoReply: carol reads by id one
// session reply in each of 300 direct threads in one statement (frozen state.go statement), as a
// served mark-read of many threads does, while dave's reply, under a direct message whose stripe
// one of carol's threads shares, holds its own settlement open. The read settles without queuing
// behind it, since both take their stripes shared, and holds at most 256 guards, one per stripe,
// not one per thread.
func TestABulkReadOfMoreThan256ThreadsHoldsAtMost256GuardsAndWaitsOnNoReply(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const threads = 300
	rig := newAncestryRig(t)
	var roots, replies []string
	if err := rig.database.Pool.QueryRow(ctx, `
		with roots as (
			insert into messages (id, author, body, target, created_at)
			select gen_random_uuid(), '{"kind":"user","id":"carol"}'::jsonb, 'One of many threads.', 'session:s1', $1
			  from generate_series(1, $2::int)
			returning id
		), replies as (
			insert into messages (id, author, body, target, in_reply_to, created_at)
			select gen_random_uuid(), '{"kind":"session","id":"s1"}'::jsonb, 'Answered.', 'session:s1', roots.id, $1
			  from roots
			returning id, in_reply_to
		)
		select array_agg(in_reply_to::text order by id), array_agg(id::text order by id) from replies`,
		rig.at, threads).Scan(&roots, &replies); err != nil {
		t.Fatalf("write %d direct threads of carol's: %v", threads, err)
	}
	rig.ascending(t, func(ids []string) bool {
		var shared bool
		if err := rig.database.Pool.QueryRow(ctx,
			`select user_agent_unread_stripe($1::uuid) = any(select user_agent_unread_stripe(root) from unnest($2::uuid[]) root)`,
			ids[0], roots).Scan(&shared); err != nil {
			t.Fatalf("compare guard stripes: %v", err)
		}
		return shared
	}, "Rd")
	if err := rig.root(ctx, rig.database.Pool, "Rd", "dave", "s1"); err != nil {
		t.Fatalf("set up dave's thread: %v", err)
	}
	holder := beginRowTx(t, rig.database)
	if err := rig.answer(ctx, holder, "Dd", "Rd"); err != nil {
		t.Fatalf("write dave's reply: %v", err)
	}
	immediately(t, holder)
	bulk, pid := rig.begin(t, "the bulk read")
	type reading struct {
		guards int
		err    error
	}
	answered := make(chan reading, 1)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		var got reading
		if _, got.err = bulk.Exec(ctx, frozenReplyRead, "carol", "s1", replies); got.err == nil {
			if _, got.err = bulk.Exec(ctx, `set constraints all immediate`); got.err == nil {
				got.err = bulk.QueryRow(ctx, `
					select count(*) from pg_locks
					where pid = pg_backend_pid() and granted and locktype = 'advisory' and objsubid = 2
					  and classid = hashtext($1)::oid`, unreadGuardClass).Scan(&got.guards)
			}
		}
		answered <- got
	}()
	testcleanup.Add(t, func() {
		_ = holder.Rollback(ctx)
		testwait.Receive(t, "the bulk read to return", returned)
	})
	got, early := storetest.WaitForQueuedBehind(t, holder, pid, answered)
	if !early {
		waits, _ := storetest.LockWaitsOf(ctx, holder, pid)
		t.Fatalf("the bulk read of %d threads queued behind a reply's settlement, waiting for %s", threads, waits)
	}
	if got.err != nil {
		t.Fatalf("read %d replies by id and settle: %v", threads, got.err)
	}
	if got.guards == 0 || got.guards > 256 {
		t.Errorf("the bulk read of %d threads holds %d guards, want between 1 and 256", threads, got.guards)
	}
	t.Logf("the bulk read of %d threads holds %d guards", threads, got.guards)
	commitTx(t, bulk, "the bulk read")
	commitTx(t, holder, "dave's reply")
	moved := []unreadPair{{"carol", "s1"}, {"dave", "s1"}}
	requirePairsCounted(t, rig.database.Pool, "a bulk read beside a reply", moved)
	requireUnreadKept(t, rig.database, "a bulk read of 300 threads beside a reply")
}
