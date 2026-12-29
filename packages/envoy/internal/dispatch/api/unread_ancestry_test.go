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

const unreadGuardClass = "dispatch-user-agent-unread-roots"

const (
	ancestryRetarget      = `update messages set target = 'session:s2' where id = $1::uuid`
	ancestryReparent      = `update messages set in_reply_to = $2::uuid where id = $1::uuid`
	ancestryUnparent      = `update messages set in_reply_to = null where id = $1::uuid`
	ancestryDelete        = `delete from messages where id = $1::uuid`
	ancestryDeleteTwo     = `delete from messages where id in ($1::uuid, $2::uuid)`
	ancestryDeleteFreeing = `
		with freed as (update messages set in_reply_to = $3::uuid where id = $2::uuid returning id)
		delete from messages where id = $1::uuid`
)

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

func (rig *ancestryRig) stripe(t *testing.T, id string) int {
	t.Helper()
	var stripe int
	if err := rig.database.Pool.QueryRow(context.Background(), `select user_agent_unread_stripe($1::uuid)`, id).Scan(&stripe); err != nil {
		t.Fatalf("read the guard stripe of %s: %v", id, err)
	}
	return stripe
}

func (rig *ancestryRig) apart(t *testing.T, names ...string) {
	t.Helper()
	rig.mu.Lock()
	defer rig.mu.Unlock()
	taken := map[int]bool{}
	for _, id := range rig.ids {
		taken[rig.stripe(t, id)] = true
	}
	for _, name := range names {
		if _, held := rig.ids[name]; held {
			continue
		}
		id := uuid.NewString()
		for taken[rig.stripe(t, id)] {
			id = uuid.NewString()
		}
		taken[rig.stripe(t, id)] = true
		rig.ids[name] = id
	}
}

func (rig *ancestryRig) differentStripes(t *testing.T) func(ids []string) bool {
	return func(ids []string) bool { return rig.stripe(t, ids[0]) != rig.stripe(t, ids[1]) }
}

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

func (rig *ancestryRig) root(ctx context.Context, runner frozenRunner, name, login, session string) error {
	return rig.insert(ctx, runner, name, personActorJSON(login), "session:"+session, "")
}

func (rig *ancestryRig) answer(ctx context.Context, runner frozenRunner, name, parent string) error {
	return rig.insert(ctx, runner, name, sessionActorJSON(counterSession), "session:"+counterSession, parent)
}

func (rig *ancestryRig) follow(ctx context.Context, runner frozenRunner, name, login, parent string) error {
	return rig.insert(ctx, runner, name, personActorJSON(login), "session:"+counterSession, parent)
}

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

func personActorJSON(login string) []byte {
	return []byte(fmt.Sprintf(`{"kind":"user","id":%q}`, login))
}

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

func settledWrite(rig *ancestryRig, write ancestryWrite, tx pgx.Tx) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		if err := write(ctx, rig, tx); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `set constraints all immediate`)
		return err
	}
}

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

type ancestryWrite func(ctx context.Context, rig *ancestryRig, tx pgx.Tx) error

type ancestryRace struct {
	name          string
	ids           func(t *testing.T, rig *ancestryRig)
	setup         func(ctx context.Context, rig *ancestryRig, runner frozenRunner) error
	first, second ancestryWrite
	meet          string
	moves         []unreadPair
	settlesMidway bool
}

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
			if err := settledWrite(rig, holding, holderTx)(context.Background()); err != nil {
				t.Fatalf("%s's write and settlement: %v", holder, err)
			}
			answered := rig.behind(t, holderTx, waiterPid, waiter+"'s settlement", race.meet, settledWrite(rig, waiting, waiterTx))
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
	readByID := func(name string) ancestryWrite {
		return func(ctx context.Context, rig *ancestryRig, tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, frozenReplyRead, "carol", "s1", []string{rig.id(name)})
			if err == nil && tag.RowsAffected() != 1 {
				err = fmt.Errorf("the read by id of %s wrote %d rows, want 1", name, tag.RowsAffected())
			}
			return err
		}
	}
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
					rig.apart(t, "D", "P", "S")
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
			rig.apart(t, "E")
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
				if err := settledWrite(rig, reply, replier)(ctx); err != nil {
					t.Fatalf("write and settle the reply: %v", err)
				}
				holder, holderTx, waiter, waiterTx, waiterPid, waiting = "the reply", replier, "the mover", mover, moverPid, move
			}
			answered := rig.behind(t, holderTx, waiterPid, waiter+"'s settlement", "N", settledWrite(rig, waiting, waiterTx))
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

func TestAnUncommittedReplyAndItsReadByIDSettleTogether(t *testing.T) {
	t.Parallel()
	for _, republished := range []bool{false, true} {
		name := "publication beside a missing-ID read"
		want := 1
		if republished {
			name = "republication beside deletion of the surviving read"
			want = 2
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, schedule := range []string{"publisher commits first", "reader commits first", "publisher settles first", "reader settles first"} {
				t.Run(schedule, func(t *testing.T) {
					t.Parallel()
					ctx := context.Background()
					rig := newAncestryRig(t)
					if err := errors.Join(rig.root(ctx, rig.database.Pool, "R", "carol", "s1"),
						rig.answer(ctx, rig.database.Pool, "R1", "R")); err != nil {
						t.Fatalf("set up the direct thread: %v", err)
					}
					if republished {
						if err := rig.answer(ctx, rig.database.Pool, "M", "R"); err != nil {
							t.Fatal(err)
						}
						if _, err := rig.database.Pool.Exec(ctx, frozenReplyRead, "carol", "s1", []string{rig.id("M")}); err != nil {
							t.Fatalf("read the original reply: %v", err)
						}
						if err := rig.exec(ctx, rig.database.Pool, ancestryDelete, "M"); err != nil {
							t.Fatalf("delete the original reply, keeping its read: %v", err)
						}
					}
					publisher, publisherPID := rig.begin(t, "the publisher")
					reader, readerPID := rig.begin(t, "the reader")
					if err := rig.answer(ctx, publisher, "M", "R"); err != nil {
						t.Fatalf("publish the uncommitted reply: %v", err)
					}
					if republished {
						if err := rig.exec(ctx, reader, `delete from user_agent_reply_read where login = 'carol' and reply_id = $1::uuid`, "M"); err != nil {
							t.Fatalf("delete the surviving read: %v", err)
						}
					} else if tag, err := reader.Exec(ctx, frozenReplyRead, "carol", "s1", []string{rig.id("M")}); err != nil || tag.RowsAffected() != 1 {
						t.Fatalf("read the not-yet-visible reply: wrote %d rows, error %v", tag.RowsAffected(), err)
					}
					switch schedule {
					case "publisher commits first":
						commitTx(t, publisher, "the publisher")
						commitTx(t, reader, "the reader")
					case "reader commits first":
						commitTx(t, reader, "the reader")
						commitTx(t, publisher, "the publisher")
					default:
						holder, waiter, waiterPID := publisher, reader, readerPID
						if schedule == "reader settles first" {
							holder, waiter, waiterPID = reader, publisher, publisherPID
						}
						immediately(t, holder)
						answered := make(chan error, 1)
						returned := make(chan struct{})
						go func() {
							defer close(returned)
							_, err := waiter.Exec(ctx, `set constraints all immediate`)
							answered <- err
						}()
						testcleanup.Add(t, func() {
							_ = holder.Rollback(ctx)
							testwait.Receive(t, "the waiting settlement to return", returned)
						})
						answer, early := storetest.WaitForQueuedBehind(t, holder, waiterPID, answered)
						if early {
							t.Errorf("the second settlement returned %v while the reply and its read were mutually invisible", answer)
						} else {
							var advisory bool
							if err := holder.QueryRow(ctx, `
								select exists (select 1 from pg_locks where pid = $1 and not granted
								  and locktype = 'advisory' and classid = hashtext($2)::oid)`,
								waiterPID, unreadGuardClass).Scan(&advisory); err != nil {
								t.Fatalf("read the second settlement's guard wait: %v", err)
							}
							if !advisory {
								t.Errorf("the second settlement waits on a source or kept row instead of an unread guard")
							}
						}
						commitTx(t, holder, "the first settlement")
						if !early {
							answer = testwait.Receive(t, "the second settlement", answered)
						}
						if answer != nil {
							t.Fatalf("the second settlement: %v", answer)
						}
						commitTx(t, waiter, "the second settlement")
					}
					if live := liveUnread(t, rig.database)[unreadPair{"carol", "s1"}]; live != want {
						t.Fatalf("the live walk counts %d replies after %s, want %d", live, schedule, want)
					}
					requireUnreadKept(t, rig.database, name+", "+schedule)
				})
			}
		})
	}
}

func TestAnOldViewRebuildVisitsEachCycleComponentLinearly(t *testing.T) {
	t.Parallel()
	for _, size := range []int{32, 128} {
		t.Run(fmt.Sprintf("%d cycle seeds", size), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := newAncestryRig(t)
			tx := beginRowTx(t, rig.database)
			var ids []string
			for index := range size {
				name := fmt.Sprintf("cycle %d", index)
				if index == 0 {
					if err := rig.root(ctx, tx, name, "carol", "s1"); err != nil {
						t.Fatal(err)
					}
				} else if err := rig.follow(ctx, tx, name, "carol", fmt.Sprintf("cycle %d", index-1)); err != nil {
					t.Fatal(err)
				}
				ids = append(ids, rig.id(name))
			}
			if err := rig.exec(ctx, tx, ancestryReparent, "cycle 0", fmt.Sprintf("cycle %d", size-1)); err != nil {
				t.Fatal(err)
			}
			commitTx(t, tx, "the cycle")
			execAll(t, rig.database.Pool, "count source-link visits",
				`alter function user_agent_unread_link(uuid, boolean) rename to unread_link_uncounted`,
				`create sequence unread_link_visits`,
				`create function user_agent_unread_link(of_node uuid, old_view boolean, out link_parent uuid, out link_ends boolean)
				 returns record language plpgsql volatile as $$
				 begin
				   perform nextval('unread_link_visits');
				   select l.link_parent, l.link_ends into link_parent, link_ends
				     from unread_link_uncounted(of_node, old_view) l;
				 end;
				 $$`)
			deleter := beginRowTx(t, rig.database)
			if tag, err := deleter.Exec(ctx, `delete from messages where id = any($1::uuid[])`, ids); err != nil || tag.RowsAffected() != int64(size) {
				t.Fatalf("delete all %d cycle members: wrote %d rows, error %v", size, tag.RowsAffected(), err)
			}
			var before, after int64
			if err := deleter.QueryRow(ctx, `select nextval('unread_link_visits')`).Scan(&before); err != nil {
				t.Fatal(err)
			}
			immediately(t, deleter)
			if err := deleter.QueryRow(ctx, `select nextval('unread_link_visits')`).Scan(&after); err != nil {
				t.Fatal(err)
			}
			visits := after - before - 1
			t.Logf("one old-view rebuild of %d cycle seeds made %d source-link visits", size, visits)
			if visits > int64(16*size) {
				t.Errorf("one old-view rebuild of %d cycle seeds made %d source-link visits, want at most %d", size, visits, 16*size)
			}
			commitTx(t, deleter, "the cycle deletion")
			requireUnreadKept(t, rig.database, "deletion of a many-seed cycle")
		})
	}
}

func TestAMissingReplyReadAndItsGuardRollBackWithASavepoint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newAncestryRig(t)
	if err := errors.Join(rig.root(ctx, rig.database.Pool, "R", "carol", "s1"),
		rig.answer(ctx, rig.database.Pool, "R1", "R")); err != nil {
		t.Fatal(err)
	}
	reader := beginRowTx(t, rig.database)
	if _, err := reader.Exec(ctx, frozenReplyRead, "carol", "s1", []string{rig.id("M")}); err != nil {
		t.Fatalf("read a missing reply: %v", err)
	}
	owed := readUnreadDebt(t, reader)
	execAll(t, reader, "open the settlement savepoint", `savepoint settled`)
	immediately(t, reader)
	if held := guardsHeld(t, reader); held == 0 {
		t.Errorf("the settlement of a missing-ID read holds no synchronization guard")
	}
	execAll(t, reader, "roll the missing-ID settlement back", `rollback to savepoint settled`)
	if held := guardsHeld(t, reader); held != 0 {
		t.Errorf("%d missing-ID guards outlived the settlement savepoint", held)
	}
	requireDebt(t, "rollback of the missing-ID settlement", readUnreadDebt(t, reader), owed)
	if err := reader.Rollback(ctx); err != nil {
		t.Fatalf("roll back the read: %v", err)
	}
	if err := rig.answer(ctx, rig.database.Pool, "M", "R"); err != nil {
		t.Fatal(err)
	}
	if live := liveUnread(t, rig.database)[unreadPair{"carol", "s1"}]; live != 2 {
		t.Fatalf("the rolled-back missing-ID read leaves %d unread replies, want 2", live)
	}
	requireUnreadKept(t, rig.database, "publication after a missing-ID read rolled back")
	retry := beginRowTx(t, rig.database)
	if _, err := retry.Exec(ctx, frozenReplyRead, "carol", "s1", []string{rig.id("M")}); err != nil {
		t.Fatalf("run the complete read transaction again: %v", err)
	}
	commitTx(t, retry, "the complete read transaction, run again")
	if live := liveUnread(t, rig.database)[unreadPair{"carol", "s1"}]; live != 1 {
		t.Fatalf("the repeated read leaves %d unread replies, want 1", live)
	}
	requireUnreadKept(t, rig.database, "the missing-ID read transaction run again after rollback")
}

func TestAReplyPublicationAndMissingReadOverlapInsideDeferredCommits(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{
		"publication beside a missing-ID read",
		"republication beside deletion of the surviving read",
		"publication beside a missing-ID key update",
		"message id rename beside a missing-ID read",
	} {
		republished := kind == "republication beside deletion of the surviving read"
		keyUpdated := kind == "publication beside a missing-ID key update"
		renamed := kind == "message id rename beside a missing-ID read"
		want := 1
		if republished {
			want = 2
		} else if renamed {
			want = 0
		}
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			for _, readerFirst := range []bool{false, true} {
				name := "publisher settles first"
				if readerFirst {
					name = "reader settles first"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					ctx := context.Background()
					rig := newAncestryRig(t)
					rig.apart(t, "R", "M", "S")
					if renamed {
						rig.apart(t, "R1")
					}
					if err := errors.Join(rig.root(ctx, rig.database.Pool, "R", "carol", "s1"),
						rig.answer(ctx, rig.database.Pool, "R1", "R")); err != nil {
						t.Fatal(err)
					}
					if renamed {
						if live := liveUnread(t, rig.database)[unreadPair{"carol", "s1"}]; live != 1 {
							t.Fatalf("before renaming the reply, the live walk counts %d replies, want 1", live)
						}
						var marked int
						if err := rig.database.Pool.QueryRow(ctx, `
							select count(*) from user_agent_reply_read where login = 'carol' and reply_id = any($1::uuid[])`,
							[]string{rig.id("R1"), rig.id("M")}).Scan(&marked); err != nil {
							t.Fatalf("check both ids before publication: %v", err)
						}
						if marked != 0 {
							t.Fatalf("%d read marks name the old or new reply id before publication, want 0", marked)
						}
						requireUnreadKept(t, rig.database, "the unread reply before its id changes")
					}
					if republished {
						if err := rig.answer(ctx, rig.database.Pool, "M", "R"); err != nil {
							t.Fatal(err)
						}
						if _, err := rig.database.Pool.Exec(ctx, frozenReplyRead, "carol", "s1", []string{rig.id("M")}); err != nil {
							t.Fatal(err)
						}
						if err := rig.exec(ctx, rig.database.Pool, ancestryDelete, "M"); err != nil {
							t.Fatal(err)
						}
					}
					if keyUpdated {
						if _, err := rig.database.Pool.Exec(ctx, frozenReplyRead, "carol", "s1", []string{rig.id("S")}); err != nil {
							t.Fatalf("read the original missing id: %v", err)
						}
					}
					gatedTable, gatedOperation := "messages", "insert"
					if renamed {
						gatedOperation = "update"
					}
					if readerFirst {
						gatedTable = "user_agent_reply_read"
						gatedOperation = "insert"
						if republished {
							gatedOperation = "delete"
						} else if keyUpdated {
							gatedOperation = "update"
						}
					}
					execAll(t, rig.database.Pool, "pause the first commit after unread settlement",
						`create function unread_commit_gate() returns trigger language plpgsql as $$
						 begin
						   perform pg_advisory_xact_lock(hashtext('unread commit gate'), 0);
						   return null;
						 end;
						 $$`,
						`create constraint trigger zz_unread_commit_gate after `+gatedOperation+` on `+gatedTable+`
						 deferrable initially deferred for each row execute function unread_commit_gate()`)
					holder := beginRowTx(t, rig.database)
					if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(hashtext('unread commit gate'), 0)`); err != nil {
						t.Fatal(err)
					}
					publisher, publisherPID := rig.begin(t, "the publisher")
					reader, readerPID := rig.begin(t, "the reader")
					if renamed {
						if err := rig.exec(ctx, publisher, `delete from message_block_state where message_id = $1::uuid`, "R1"); err != nil {
							t.Fatalf("delete the reply's block state before renaming it: %v", err)
						}
						if err := rig.exec(ctx, publisher, `update messages set id = $2::uuid where id = $1::uuid`, "R1", "M"); err != nil {
							t.Fatalf("publish the reply under its new id: %v", err)
						}
						var visible bool
						if err := reader.QueryRow(ctx, `select exists (select 1 from messages where id = $1::uuid)`, rig.id("M")).Scan(&visible); err != nil {
							t.Fatalf("check the reader's view of the uncommitted new id: %v", err)
						}
						if visible {
							t.Fatal("the reader sees the new message id before the publisher commits")
						}
					} else if err := rig.answer(ctx, publisher, "M", "R"); err != nil {
						t.Fatal(err)
					}
					if republished {
						if err := rig.exec(ctx, reader, `delete from user_agent_reply_read where login = 'carol' and reply_id = $1::uuid`, "M"); err != nil {
							t.Fatal(err)
						}
					} else if keyUpdated {
						if err := rig.exec(ctx, reader, `update user_agent_reply_read set reply_id = $2::uuid where login = 'carol' and reply_id = $1::uuid`, "S", "M"); err != nil {
							t.Fatalf("move the read to the not-yet-visible reply: %v", err)
						}
					} else if _, err := reader.Exec(ctx, frozenReplyRead, "carol", "s1", []string{rig.id("M")}); err != nil {
						t.Fatal(err)
					}
					first, firstPID, second, secondPID := publisher, publisherPID, reader, readerPID
					if readerFirst {
						first, firstPID, second, secondPID = reader, readerPID, publisher, publisherPID
					}
					start := func(tx pgx.Tx) <-chan error {
						answer := make(chan error, 1)
						returned := make(chan struct{})
						go func() {
							defer close(returned)
							answer <- tx.Commit(ctx)
						}()
						testcleanup.Add(t, func() {
							_ = holder.Rollback(ctx)
							testwait.Receive(t, "the deferred commit to return", returned)
						})
						return answer
					}
					firstAnswer := start(first)
					if answer, early := storetest.WaitForQueuedBehind(t, holder, firstPID, firstAnswer); early {
						t.Fatalf("the gated commit returned %v before reaching its post-settlement gate", answer)
					}
					secondAnswer := start(second)
					answer, early := storetest.WaitForQueuedBehind(t, holder, secondPID, secondAnswer)
					if early {
						t.Errorf("the second commit returned %v before the mutually invisible write's settlement committed", answer)
					}
					if err := holder.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
					if err := testwait.Receive(t, "the first deferred commit", firstAnswer); err != nil {
						t.Fatalf("the first deferred commit: %v", err)
					}
					if !early {
						answer = testwait.Receive(t, "the second deferred commit", secondAnswer)
					}
					if answer != nil {
						t.Fatalf("the second deferred commit: %v", answer)
					}
					if live := liveUnread(t, rig.database)[unreadPair{"carol", "s1"}]; live != want {
						t.Fatalf("the live walk counts %d replies, want %d", live, want)
					}
					requireUnreadKept(t, rig.database, "overlapping default-deferred commits, "+kind+", "+name)
				})
			}
		})
	}
}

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

func TestAWriteOwingKeptValuesRefusesAnIsolationAboveReadCommitted(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name      string
		statement string
		arguments func(t *testing.T, rig *ancestryRig) []any
		truncate  bool
	}{
		{
			name:      "a reply owing seeds",
			statement: frozenInsertMessage,
			arguments: func(t *testing.T, rig *ancestryRig) []any {
				return []any{rig.id("D"), nil, sessionActorJSON("s1"), "A reply under fixed isolation.", "session:s1",
					rig.id("R"), nil, nil, nil, rig.at}
			},
		},
		{
			name:      "a pair-only read mark",
			statement: frozenReadMark,
			arguments: func(t *testing.T, rig *ancestryRig) []any {
				return []any{"carol", "s1", rig.at}
			},
		},
		{
			name:      "a pair-only Clear",
			statement: frozenClear,
			arguments: func(t *testing.T, rig *ancestryRig) []any {
				return []any{"carol", "s1", rig.at}
			},
		},
		{
			name:      "an event by a session",
			statement: frozenAppendEvent,
			arguments: func(t *testing.T, rig *ancestryRig) []any {
				return []any{nil, nil, nil, "child.status", sessionActorJSON("s1"), []byte(`{"seeded":true}`), false}
			},
		},
		{
			name:      "an ask state change",
			statement: frozenSettleAsk,
			arguments: func(t *testing.T, rig *ancestryRig) []any {
				binds := withdrawnBinds(t)
				return []any{rig.id("ask"), binds.state, binds.keepAnswer, binds.answer, binds.keepResolution, binds.resolution, binds.from}
			},
		},
		{
			name:      "an issue close with an open session ask",
			statement: `update issues set closed_at = $2 where key = $1`,
			arguments: func(t *testing.T, rig *ancestryRig) []any {
				return []any{listseed.BigIssue, rig.at}
			},
		},
		{name: "truncate events", statement: `truncate events cascade`, truncate: true},
		{name: "truncate asks", statement: `truncate asks cascade`, truncate: true},
		{name: "truncate messages", statement: `truncate messages cascade`, truncate: true},
		{name: "truncate user_agent_read", statement: `truncate user_agent_read`, truncate: true},
		{name: "truncate user_agent_state", statement: `truncate user_agent_state`, truncate: true},
		{name: "truncate user_agent_reply_read", statement: `truncate user_agent_reply_read`, truncate: true},
	}
	for _, level := range []pgx.TxIsoLevel{pgx.ReadCommitted, pgx.RepeatableRead, pgx.Serializable} {
		t.Run(string(level), func(t *testing.T) {
			t.Parallel()
			for _, row := range rows {
				t.Run(row.name, func(t *testing.T) {
					t.Parallel()
					ctx := context.Background()
					rig := newAncestryRig(t)
					if err := errors.Join(rig.root(ctx, rig.database.Pool, "R", "carol", "s1"),
						rig.answer(ctx, rig.database.Pool, "R1", "R")); err != nil {
						t.Fatalf("set up the thread: %v", err)
					}
					if _, err := rig.database.Pool.Exec(ctx, frozenReadMark, "carol", "s1", rig.at.Add(-time.Hour)); err != nil {
						t.Fatalf("set up the earlier read mark: %v", err)
					}
					if _, err := rig.database.Pool.Exec(ctx, frozenClear, "carol", "s1", rig.at.Add(-time.Hour)); err != nil {
						t.Fatalf("set up the earlier Clear: %v", err)
					}
					if _, err := rig.database.Pool.Exec(ctx, frozenReplyRead, "carol", "s1", []string{rig.id("missing")}); err != nil {
						t.Fatalf("set up a missing-ID read: %v", err)
					}
					if _, err := rig.database.Pool.Exec(ctx, frozenInsertAsk, rig.id("ask"), listseed.BigIssue, nil,
						sessionActorJSON("s1"), "An open ask before the isolated write?", []byte(`[]`), false, "med", nil,
						"question", rig.at, nil, nil); err != nil {
						t.Fatalf("set up the open session ask: %v", err)
					}
					appendEventAs(t, rig.database.Pool, "", "", "s1")
					beforeUnread, beforeActivity := liveUnread(t, rig.database), liveActivity(t, rig.database)
					tx, err := rig.database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: level})
					if err != nil {
						t.Fatalf("begin %s at %s: %v", row.name, level, err)
					}
					testcleanup.Add(t, func() { _ = tx.Rollback(ctx) })
					var arguments []any
					if row.arguments != nil {
						arguments = row.arguments(t, rig)
					}
					tag, err := tx.Exec(ctx, row.statement, arguments...)
					if err == nil && !row.truncate && tag.RowsAffected() != 1 {
						t.Fatalf("%s wrote %d rows, want 1", row.name, tag.RowsAffected())
					}
					if row.truncate && level != pgx.ReadCommitted {
						var pgErr *pgconn.PgError
						if !errors.As(err, &pgErr) || pgErr.Code != "55000" {
							t.Errorf("%s at %s answered %v before commit, want SQLSTATE 55000 from its statement trigger", row.name, level, err)
						}
					}
					if err == nil {
						err = tx.Commit(ctx)
					} else if rollbackErr := tx.Rollback(ctx); rollbackErr != nil {
						t.Fatalf("roll back the refused %s: %v", row.name, rollbackErr)
					}
					if level == pgx.ReadCommitted {
						if err != nil {
							t.Fatalf("%s at READ COMMITTED: %v", row.name, err)
						}
					} else {
						var pgErr *pgconn.PgError
						if !errors.As(err, &pgErr) || pgErr.Code != "55000" {
							t.Errorf("%s at %s answered %v, want SQLSTATE 55000", row.name, level, err)
						}
						requireMoved(t, beforeUnread, liveUnread(t, rig.database), sameCount, nil)
						requireMoved(t, beforeActivity, liveActivity(t, rig.database), sameActivity, nil)
					}
					requirePairsCounted(t, rig.database.Pool, row.name+" at "+string(level), []unreadPair{{"carol", "s1"}})
					requireUnreadKept(t, rig.database, row.name+" at "+string(level))
					requireActivityKept(t, rig.database, row.name+" at "+string(level))
				})
			}
			t.Run("a Clear overlaps a committed read mark", func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				rig := newAncestryRig(t)
				rig.at = rig.at.Add(-30 * time.Minute)
				if err := errors.Join(rig.root(ctx, rig.database.Pool, "R", "carol", "s1"),
					rig.answer(ctx, rig.database.Pool, "R1", "R")); err != nil {
					t.Fatalf("set up the earlier reply: %v", err)
				}
				if _, err := rig.database.Pool.Exec(ctx, frozenClear, "carol", "s1", rig.at.Add(20*time.Minute)); err != nil {
					t.Fatalf("clear through the reply: %v", err)
				}
				if live := liveUnread(t, rig.database)[unreadPair{"carol", "s1"}]; live != 0 {
					t.Fatalf("the initial Clear leaves %d unread replies, want 0", live)
				}
				clear, err := rig.database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: level})
				if err != nil {
					t.Fatalf("begin the Clear at %s: %v", level, err)
				}
				testcleanup.Add(t, func() { _ = clear.Rollback(ctx) })
				if _, err := clear.Exec(ctx, frozenClear, "carol", "s1", rig.at.Add(-20*time.Minute)); err != nil {
					t.Fatalf("move the Clear before the reply: %v", err)
				}
				if _, err := rig.database.Pool.Exec(ctx, frozenReadMark, "carol", "s1", rig.at.Add(10*time.Minute)); err != nil {
					t.Fatalf("commit a read mark after the Clear's snapshot: %v", err)
				}
				err = clear.Commit(ctx)
				if level == pgx.ReadCommitted {
					if err != nil {
						t.Fatalf("commit the overlapping Clear at READ COMMITTED: %v", err)
					}
				} else {
					var pgErr *pgconn.PgError
					if !errors.As(err, &pgErr) || pgErr.Code != "55000" {
						t.Errorf("the overlapping Clear at %s answered %v, want SQLSTATE 55000", level, err)
					}
				}
				if live := liveUnread(t, rig.database)[unreadPair{"carol", "s1"}]; live != 0 {
					t.Fatalf("the committed read mark leaves %d unread replies, want 0", live)
				}
				requirePairsCounted(t, rig.database.Pool, "the overlapping Clear at "+string(level), []unreadPair{{"carol", "s1"}})
				requireUnreadKept(t, rig.database, "the overlapping Clear at "+string(level))
			})
		})
	}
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
	rig.apart(t, "Da")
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
		if err := settledWrite(rig, transaction.write, txs[index])(ctx); err != nil {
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
