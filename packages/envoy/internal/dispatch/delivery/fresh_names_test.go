package delivery

// The fresh consumer names of Dispatch's three held durables (fresh_names.go), each row run for
// delivery-events, delivery-jobs and legion-state-events through the rig of fresh_harness_test.go:
// envoy-dispatch processes over one Postgres, connecting through the auth service by the names
// their take-overs give each connection. Each race regression fails at the build before the fresh
// mode, whose take-over deletes and creates one fixed name; each compatibility control passes at
// both. The rows named TestForcedOrder… run on both hooked nats-server versions under
// scripts/forced-order.sh as well as here.

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/consumernames/pgstore"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Compatibility control, the fixed mode: a process of the default mode takes its fixed durable
// over, delivers from it, and writes no selection row; with the selection table gone it still
// does, since its take-over reads nothing of the table (only its start and its reconnects read
// the sentinel, CheckNamingMode).
func TestTheFixedModeTakesItsFixedDurableAndReadsNoSelectionTable(t *testing.T) {
	t.Parallel()
	for _, kind := range durableKinds {
		t.Run(kind.logical, func(t *testing.T) {
			pool, _ := deliveryTestPool(t)
			hub := startFreshHub(t)
			hub.createStream(t, 0)
			spy := spyConsumerCalls(t, hub)
			first := startDurableProcess(t, hub, pool, kind, fixedNames)
			_, js := hub.admin(t)
			waitFor(t, func() bool {
				info, err := js.ConsumerInfo(bus.Stream, kind.logical)
				return err == nil && info.PushBound
			}, func() string { return "the fixed durable " + kind.logical + " is not delivering" })
			sent := hub.publish(t, kind, 3)
			awaitHandled(t, sent, first)
			if rows := selectionRows(t, pool); rows != 0 {
				t.Fatalf("the fixed mode wrote %d selection rows", rows)
			}
			first.stop()
			if _, err := pool.Exec(t.Context(), `drop table if exists intake_consumers`); err != nil {
				t.Fatalf("drop the selection table: %v", err)
			}
			second := startDurableProcess(t, hub, pool, kind, fixedNames)
			sent = append(sent, hub.publish(t, kind, 3)...)
			awaitHandled(t, sent, first, second)
			created := spy.createdNames()
			if len(created) == 0 {
				t.Fatal("UNKNOWN: the spy saw no consumer create at all, so it shows nothing")
			}
			for _, name := range created {
				if name != kind.logical {
					t.Errorf("the fixed mode created %s, want only its fixed durable %s", name, kind.logical)
				}
			}
		})
	}
}

// The fixed mode refuses to start over a selection table the cutover converted, naming the
// setting, and starts over one the fixed names own: no table, no sentinel, a cutover not run or
// one rolled back. The fresh mode is refused nothing here. The unconverted rows are the control:
// the same check, on a store it must pass, passes.
func TestTheFixedModeRefusesAStoreTheCutoverConverted(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		prepare func(t *testing.T, pool *store.Pool)
		mode    consumernames.Mode
		refused bool
	}{
		"fixed over a converted store":       {func(t *testing.T, pool *store.Pool) { writeCutover(t, pool, consumernames.CutoverDone) }, consumernames.ModeFixed, true},
		"the default over a converted store": {func(t *testing.T, pool *store.Pool) { writeCutover(t, pool, consumernames.CutoverDone) }, "", true},
		"fixed with no sentinel":             {func(*testing.T, *store.Pool) {}, consumernames.ModeFixed, false},
		"fixed with no table": {func(t *testing.T, pool *store.Pool) {
			if _, err := pool.Exec(t.Context(), `drop table intake_consumers`); err != nil {
				t.Fatalf("drop the table: %v", err)
			}
		}, consumernames.ModeFixed, false},
		"fixed before the cutover":        {func(t *testing.T, pool *store.Pool) { writeCutover(t, pool, "") }, consumernames.ModeFixed, false},
		"fixed after a rollback":          {func(t *testing.T, pool *store.Pool) { writeCutover(t, pool, consumernames.CutoverRolledBack) }, consumernames.ModeFixed, false},
		"fresh over a converted store":    {func(t *testing.T, pool *store.Pool) { writeCutover(t, pool, consumernames.CutoverDone) }, consumernames.ModeFresh, false},
		"fresh over an unconverted store": {func(*testing.T, *store.Pool) {}, consumernames.ModeFresh, false},
	} {
		t.Run(name, func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			row.prepare(t, pool)
			err := CheckNamingMode(ctx, pool, row.mode)
			switch {
			case row.refused && (err == nil || !strings.Contains(err.Error(), "ENVOY_CONSUMER_NAMES=fixed") || !strings.Contains(err.Error(), "ENVOY_CONSUMER_NAMES=fresh")):
				t.Fatalf("CheckNamingMode = %v, want a refusal naming ENVOY_CONSUMER_NAMES=fixed and what to set", err)
			case !row.refused && err != nil:
				t.Fatalf("CheckNamingMode = %v, want the process to start", err)
			}
		})
	}
}

// scriptedMarker is a database whose reads of the cutover row answer, in turn, each of answers:
// an error the Scan returns, or the sentinel's record. Past the last it repeats the last.
type scriptedMarker struct {
	mu      sync.Mutex
	answers []any
	reads   int
}

func (s *scriptedMarker) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	s.mu.Lock()
	defer s.mu.Unlock()
	answer := s.answers[min(s.reads, len(s.answers)-1)]
	s.reads++
	return scriptedRow{ctx: ctx, answer: answer}
}

func (s *scriptedMarker) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads
}

type scriptedRow struct {
	ctx    context.Context
	answer any
}

// errHangs is an answer that waits for the read's context to end, as a database that does not
// answer does.
var errHangs = errors.New("the database does not answer")

func (r scriptedRow) Scan(dest ...any) error {
	switch answer := r.answer.(type) {
	case error:
		if errors.Is(answer, errHangs) {
			<-r.ctx.Done()
			return r.ctx.Err()
		}
		return answer
	case string:
		*dest[0].(*[]byte) = []byte(answer)
		*dest[1].(*int64) = 1
	}
	return nil
}

// A fixed process decides on the marker it read and on nothing else. A missing table or sentinel
// row is no marker, and the process starts. A read Postgres refused (42501), a database it cannot
// reach, one that does not answer, or a row it cannot read -- a row at Dispatch's sentinel key that
// is no sentinel of Dispatch's: another family's, one naming no family, or one under another key --
// it reads again until it can, and never starts unread: the call returns only with the marker read,
// or when its context ends. The control is the same unreachable database answering at last: done
// refuses, and no marker starts.
func TestTheFixedModeReadsItsMarkerBeforeItRuns(t *testing.T) {
	// Not parallel: it shortens namingMarkerRetry, the package variable every fixed process's marker
	// read waits on.
	shrink := namingMarkerRetry
	namingMarkerRetry = 10 * time.Millisecond
	t.Cleanup(func() { namingMarkerRetry = shrink })
	unreachable := errors.New("dial tcp 127.0.0.1:5432: connect: connection refused")
	for name, row := range map[string]struct {
		answers []any
		refused bool
	}{
		"a read Postgres refused, then no marker": {[]any{&pgconn.PgError{Code: "42501", Message: "permission denied for table intake_consumers"}, pgx.ErrNoRows}, false},
		"no table":                      {[]any{&pgconn.PgError{Code: "42P01", Message: "relation does not exist"}}, false},
		"no sentinel":                   {[]any{pgx.ErrNoRows}, false},
		"unreachable, then done":        {[]any{unreachable, unreachable, `{"key":"envoy.sentinel/dispatch","family":"dispatch","cutover":"done"}`}, true},
		"not answering, then no marker": {[]any{errHangs, errHangs, pgx.ErrNoRows}, false},
		"a row it cannot read, then one before cutover": {[]any{`{"cutover":`, `{"key":"envoy.sentinel/dispatch","family":"dispatch"}`}, false},
		"a daemon's sentinel, then no marker":           {[]any{`{"key":"envoy.sentinel/dispatch","family":"daemon/p","cutover":"done"}`, pgx.ErrNoRows}, false},
		"the session's sentinel, then no marker":        {[]any{`{"key":"envoy.sentinel/dispatch","family":"session","cutover":"done"}`, pgx.ErrNoRows}, false},
		"a sentinel of no family, then no marker":       {[]any{`{"key":"envoy.sentinel/dispatch","cutover":"done"}`, pgx.ErrNoRows}, false},
		"another key's sentinel, then no marker":        {[]any{`{"key":"envoy.sentinel/session","family":"dispatch","cutover":"done"}`, pgx.ErrNoRows}, false},
	} {
		t.Run(name, func(t *testing.T) {
			db := &scriptedMarker{answers: row.answers}
			err := CheckNamingMode(t.Context(), db, consumernames.ModeFixed)
			if row.refused != (err != nil) {
				t.Fatalf("CheckNamingMode = %v, want refused %t", err, row.refused)
			}
			if want := len(row.answers); db.count() < want {
				t.Fatalf("it read the marker %d times, want at least %d: it decided before it read", db.count(), want)
			}
		})
	}
	t.Run("never answering, it never starts", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		defer cancel()
		db := &scriptedMarker{answers: []any{unreachable}}
		if err := CheckNamingMode(ctx, db, consumernames.ModeFixed); err == nil {
			t.Fatal("CheckNamingMode started a fixed process over a marker it never read")
		}
		if db.count() < 2 {
			t.Fatalf("it read the marker %d times in 300 ms, want it to keep reading", db.count())
		}
	})
}

// readSignal is a database whose every read of a row signals read once its Scan has returned.
type readSignal struct {
	pgstore.Querier
	read chan struct{}
}

func (r readSignal) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return signalledRow{Row: r.Querier.QueryRow(ctx, sql, args...), read: r.read}
}

type signalledRow struct {
	pgx.Row
	read chan struct{}
}

func (r signalledRow) Scan(dest ...any) error {
	defer func() { r.read <- struct{}{} }()
	return r.Row.Scan(dest...)
}

// A fixed process whose database role may not read the cutover row has not read its marker:
// Postgres's refusal of the read (SQLSTATE 42501) is a read error, never no marker, so the start
// reads again until its context ends and never starts, and each take-over refuses before it
// changes anything. Only a missing table or row is no marker.
func TestAFixedProcessWhoseRoleMayNotReadTheMarkerNeverRuns(t *testing.T) {
	// Not parallel: it shortens namingMarkerRetry, the package variable every fixed process's marker
	// read waits on.
	shrink := namingMarkerRetry
	namingMarkerRetry = 10 * time.Millisecond
	t.Cleanup(func() { namingMarkerRetry = shrink })
	pool, ctx := deliveryTestPool(t)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection: %v", err)
	}
	role := fmt.Sprintf("t4_marker_reader_%d", time.Now().UnixNano())
	if _, err := conn.Exec(ctx, "create role "+role+" nologin"); err != nil {
		t.Fatalf("create the reading role: %v", err)
	}
	if _, err := conn.Exec(ctx, "set role "+role); err != nil {
		t.Fatalf("take the reading role: %v", err)
	}
	// The connection holds the role, and the start's deadline below can close it mid-read, so it
	// goes back to no pool: it is taken out and closed. The role is dropped through the pool, and a
	// role still there afterwards fails the row, so none outlives it on a long-lived server.
	t.Cleanup(func() {
		_ = conn.Hijack().Close(context.Background())
		if _, err := pool.Exec(context.Background(), "drop role "+role); err != nil {
			t.Errorf("drop the reading role %s: %v", role, err)
		}
		var left int
		if err := pool.QueryRow(context.Background(), "select count(*) from pg_roles where rolname = $1", role).Scan(&left); err != nil || left != 0 {
			t.Errorf("the reading role %s is still there after the row (%d, %v)", role, left, err)
		}
	})
	db := conn.Conn()

	// The role's read is refused, so the rows below test the refusal.
	_, err = readFixedMarker(ctx, db)
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "42501" {
		t.Fatalf("the role's read of the cutover row = %v, want refused (42501)", err)
	}
	d := &heldDurable{name: bus.DispatchDeliveryDurable, throttle: &bindThrottle{}, tuning: tuningFor(t)}
	d.guardFixedNames(db, func(err error) { t.Errorf("told the store converted over a marker it could not read: %v", err) })
	if d.fixedNamesAllowed(ctx) {
		t.Fatal("a take-over went on over a marker its role may not read")
	}
	// Last: the start's deadline can cut a read in flight, which closes the connection.
	starting, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := CheckNamingMode(starting, db, consumernames.ModeFixed); err == nil {
		t.Fatal("the fixed process started over a marker its role may not read")
	}
}

// A fixed process's read of its marker after a reconnect is retried every namingMarkerRetry until
// it answers: one reconnect whose first read the database fails, and whose next read finds the
// cutover done, makes the process exit, with no second reconnect.
func TestAFixedProcessRetriesAFailedMarkerReadAfterAReconnect(t *testing.T) {
	// Not parallel: it shortens namingMarkerRetry, the package variable every fixed process's marker
	// read waits on.
	shrink := namingMarkerRetry
	namingMarkerRetry = 10 * time.Millisecond
	t.Cleanup(func() { namingMarkerRetry = shrink })
	db := &scriptedMarker{answers: []any{errors.New("dial tcp 127.0.0.1:5432: connect: connection refused"), `{"key":"envoy.sentinel/dispatch","family":"dispatch","cutover":"done"}`}}
	reconnects := make(chan struct{}, 1)
	told := make(chan error, 1)
	go WatchFixedMarker(t.Context(), db, reconnects, func(err error) { told <- err })
	reconnects <- struct{}{}
	select {
	case err := <-told:
		if !strings.Contains(err.Error(), "ENVOY_CONSUMER_NAMES=fixed") {
			t.Fatalf("told %v, want the refusal naming ENVOY_CONSUMER_NAMES=fixed", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("one reconnect whose first read failed told the process nothing (%d reads)", db.count())
	}
}

// A fixed intake reads the cutover marker under its consumer lease before its take-over deletes or
// creates anything, so a fixed process the cutover converted the store under never creates its
// fixed durable again, whichever of its connections comes back first. The convert writes the
// marker done and deletes the fixed durable; the intake's own connection then reconnects, and
// neither the database listener nor the publisher signals anything. The intake's next take-over
// reads done, refuses, and tells the process to exit, naming the setting.
func TestAFixedIntakeRefusesAConvertedStoreAtItsTakeOver(t *testing.T) {
	// Not parallel: its quiet window, a sleep of two durableBindInterval, is close to the two
	// take-over attempts it waits through, which a loaded machine's other tests would stretch past it.
	for _, kind := range durableKinds {
		t.Run(kind.logical, func(t *testing.T) {
			pool, _ := deliveryTestPool(t)
			hub := startFreshHub(t)
			hub.createStream(t, 0)
			converted := make(chan error, 16)
			process := startDurableProcess(t, hub, pool, kind, fixedNames, guardedFixed(func(err error) {
				select {
				case converted <- err:
				default:
				}
			}))
			_, js := hub.admin(t)
			waitFor(t, func() bool {
				info, err := js.ConsumerInfo(bus.Stream, kind.logical)
				return err == nil && info.PushBound
			}, func() string { return "the fixed durable " + kind.logical + " is not delivering" })
			spy := spyConsumerCalls(t, hub)

			writeCutover(t, pool, consumernames.CutoverDone)
			if err := js.DeleteConsumer(bus.Stream, kind.logical); err != nil {
				t.Fatalf("the convert's delete of %s: %v", kind.logical, err)
			}
			if err := process.held.nats.Conn.ForceReconnect(); err != nil {
				t.Fatalf("reconnect the intake's connection: %v", err)
			}
			waitFor(t, func() bool {
				return len(converted) > 0 || slices.Contains(spy.createdNames(), kind.logical)
			}, func() string { return "the intake neither refused nor created anything after the convert" })
			if slices.Contains(spy.createdNames(), kind.logical) {
				t.Fatalf("the fixed intake created %s again over a converted store", kind.logical)
			}
			if err := <-converted; !strings.Contains(err.Error(), "ENVOY_CONSUMER_NAMES=fixed") {
				t.Fatalf("told %v, want the refusal naming ENVOY_CONSUMER_NAMES=fixed", err)
			}
			// Later attempts refuse too: two more of them create nothing.
			time.Sleep(2 * durableBindInterval)
			if slices.Contains(spy.createdNames(), kind.logical) {
				t.Fatalf("a later take-over created %s again over a converted store", kind.logical)
			}
		})
	}
}

// Defence in depth: a fixed process reads its marker again each time its database or NATS
// reconnects, and is told to exit once it reads done. The control: a reconnect before done was
// written, and done written with no reconnect after it, tell it nothing, so it is the reconnect
// after done that reads it. Each read is awaited before the row writes, so no read races a write.
func TestAFixedProcessExitsWhenAReconnectReadsTheCutoverDone(t *testing.T) {
	// Not parallel: it holds a 500 ms quiet window, a select on time.After, in which the process
	// must not exit before the next reconnect, and a busy machine shortens what that window proves.
	pool, ctx := deliveryTestPool(t)
	db := readSignal{Querier: pool, read: make(chan struct{}, 1)}
	reconnects := make(chan struct{})
	told := make(chan error, 1)
	go WatchFixedMarker(ctx, db, reconnects, func(err error) { told <- err })
	awaitRead := func() {
		t.Helper()
		select {
		case <-db.read:
		case <-time.After(10 * time.Second):
			t.Fatal("the reconnect read nothing")
		}
	}
	reconnects <- struct{}{}
	awaitRead()
	writeCutover(t, pool, consumernames.CutoverDone)
	select {
	case err := <-told:
		t.Fatalf("told %v with no reconnect since done was written", err)
	case <-time.After(500 * time.Millisecond):
	}
	reconnects <- struct{}{}
	awaitRead()
	select {
	case err := <-told:
		if err == nil || !strings.Contains(err.Error(), "ENVOY_CONSUMER_NAMES=fixed") {
			t.Fatalf("told %v, want the refusal naming ENVOY_CONSUMER_NAMES=fixed", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a reconnect after done was written told the process nothing")
	}
}

// freshRig is one row's hub, database and stream, with what the cutover leaves written: on one
// copy, the lone hub through the auth service.
func freshRig(t *testing.T, maxConsumers int) (*freshHub, *store.Pool) {
	t.Helper()
	return freshRigOn(t, hubTopologies[0], maxConsumers)
}

// freshRigOn is freshRig on topology.
func freshRigOn(t *testing.T, topology hubTopology, maxConsumers int) (*freshHub, *store.Pool) {
	t.Helper()
	pool, _ := deliveryTestPool(t)
	hub := topology.start(t)
	hub.createStream(t, maxConsumers)
	readyForFresh(t, pool)
	return hub, pool
}

// onEveryHub runs row on one copy, an R1 cluster and R3: a consumer's store, and so what a
// take-over leaves behind, differ between a lone server and a cluster's Raft-replicated one.
func onEveryHub(t *testing.T, row func(t *testing.T, topology hubTopology)) {
	for _, topology := range hubTopologies {
		t.Run(topology.name, func(t *testing.T) { row(t, topology) })
	}
}

// Race regression, the fixed-name spy: across a holder's stop, a standby's take-over and a second
// change of holder, no consumer name is sent to a create twice, and no fixed name is created or
// deleted, while every message reaches a process. The build before the fresh mode deletes and
// creates its fixed durable at each take-over.
func TestNoConsumerNameIsCreatedTwice(t *testing.T) {
	t.Parallel()
	for _, kind := range durableKinds {
		t.Run(kind.logical, func(t *testing.T) {
			hub, pool := freshRig(t, 0)
			spy := spyConsumerCalls(t, hub)
			first := startDurableProcess(t, hub, pool, kind, freshNames)
			awaitDelivering(t, hub, pool, kind.logical)
			second := startDurableProcess(t, hub, pool, kind, freshNames)
			sent := hub.publish(t, kind, 4)
			awaitHandled(t, sent, first, second)

			first.stop()
			sent = append(sent, hub.publish(t, kind, 4)...)
			awaitHandled(t, sent, first, second)
			third := startDurableProcess(t, hub, pool, kind, freshNames)
			second.stop()
			sent = append(sent, hub.publish(t, kind, 4)...)
			awaitHandled(t, sent, first, second, third)

			spy.requireEachNameCreatedOnce(t)
			if created := spy.createdNames(); len(created) < 3 {
				t.Errorf("creates %v: want one per holder, three at least, or the row changed no holder", created)
			}
		})
	}
}

// Race regression: every reader of the durable reads the record's current. The take-over binds
// the current's physical name at its deliver subject, the check reads the current and writes its
// ack floor as the record's last floor, and a current removed outside the intake is created again
// at the last floor + 1, so the messages published while it was gone arrive, and no first-create
// rule (DeliverNew for the jobs durable) skips them. The check that finds it gone says so at ERROR
// with that start, as the fixed mode's says of its lost durable (durableLost).
func TestEveryReaderFindsTheCurrentName(t *testing.T) {
	t.Parallel()
	for _, kind := range durableKinds {
		t.Run(kind.logical, func(t *testing.T) {
			logs := captureIntakeLogs(t)
			hub, pool := freshRig(t, 0)
			process := startDurableProcess(t, hub, pool, kind, freshNames)
			current := awaitDelivering(t, hub, pool, kind.logical)
			if !strings.HasPrefix(current, kind.logical+"~") {
				t.Fatalf("the record selects %q, want a fresh generation of %s", current, kind.logical)
			}
			_, js := hub.admin(t)
			info, err := js.ConsumerInfo(bus.Stream, current)
			if err != nil {
				t.Fatalf("read the current %s: %v", current, err)
			}
			if subject := process.deliverySubject(); subject != info.Config.DeliverSubject {
				t.Fatalf("the intake is not subscribed at the current's deliver subject %s", info.Config.DeliverSubject)
			}
			sent := hub.publish(t, kind, 3)
			awaitHandled(t, sent, process)
			// The check writes the current's floor every intakeHoldRenew.
			waitFor(t, func() bool {
				floor := selectionRecord(t, pool, kind.logical).LastFloor
				return floor != nil && floor.Name == current && floor.Floor == sent[len(sent)-1] && floor.StreamID != ""
			}, func() string {
				return fmt.Sprintf("the record's last floor is %+v, want %d read from %s", selectionRecord(t, pool, kind.logical).LastFloor, sent[len(sent)-1], current)
			})

			if err := js.DeleteConsumer(bus.Stream, current); err != nil {
				t.Fatalf("delete the current outside the intake: %v", err)
			}
			gone := hub.publish(t, kind, 3)
			waitFor(t, func() bool {
				next := currentName(t, pool, kind.logical)
				return next != "" && next != current
			}, func() string { return "no generation replaced the current removed outside the intake" })
			next := awaitDelivering(t, hub, pool, kind.logical)
			created, err := js.ConsumerInfo(bus.Stream, next)
			if err != nil {
				t.Fatalf("read the new current %s: %v", next, err)
			}
			if created.Config.DeliverPolicy != natsgo.DeliverByStartSequencePolicy || created.Config.OptStartSeq != sent[len(sent)-1]+1 {
				t.Errorf("the new current %s starts by %v at %d, want by start sequence at the last floor + 1, %d",
					next, created.Config.DeliverPolicy, created.Config.OptStartSeq, sent[len(sent)-1]+1)
			}
			awaitHandled(t, gone, process)
			lost := slices.IndexFunc(logs(), func(record map[string]any) bool {
				return record["msg"] == freshCurrentLost && record["level"] == "ERROR" && record["physical"] == current &&
					record["start_seq"] == float64(sent[len(sent)-1]+1)
			})
			if lost < 0 {
				t.Errorf("no ERROR line %q names %s and start_seq %d; logged %q", freshCurrentLost, current, sent[len(sent)-1]+1, loggedMessages(logs()))
			}
		})
	}
}

// A fresh take-over runs its owner's callback once it has bound the durable (NewHeldDurable's
// bound), as the fixed take-over does (finishTakeOver): the Legion state intake queues its
// projects' whole reads there (legion.Intake.takenOver), so a fresh holder that never ran it would
// deliver every state message against a cursor no starting point read. Each take-over runs it
// once: a current removed outside the intake is taken over again, and the callback runs again.
func TestAFreshTakeOverRunsItsOwnersBoundCallback(t *testing.T) {
	t.Parallel()
	for _, kind := range durableKinds {
		t.Run(kind.logical, func(t *testing.T) {
			hub, pool := freshRig(t, 0)
			var bound atomic.Int32
			startDurableProcess(t, hub, pool, kind, freshNames, onBound(func() { bound.Add(1) }))
			current := awaitDelivering(t, hub, pool, kind.logical)
			waitFor(t, func() bool { return bound.Load() == 1 }, func() string {
				return fmt.Sprintf("the take-over that bound %s ran its owner's callback %d times, want once", current, bound.Load())
			})
			_, js := hub.admin(t)
			if err := js.DeleteConsumer(bus.Stream, current); err != nil {
				t.Fatalf("delete the current outside the intake: %v", err)
			}
			waitFor(t, func() bool {
				next := currentName(t, pool, kind.logical)
				return next != "" && next != current
			}, func() string { return "no generation replaced the current removed outside the intake" })
			next := awaitDelivering(t, hub, pool, kind.logical)
			waitFor(t, func() bool { return bound.Load() == 2 }, func() string {
				return fmt.Sprintf("the take-over that bound %s after %s ran the callback %d times in all, want twice", next, current, bound.Load())
			})
		})
	}
}

// A fresh take-over of a current a newer build made creates the next generation with that build's
// settings. The current carries the configuration generation after this build's, with an ack wait
// and a pending bound this build does not set, written by an update the server allows; once its
// holder stops, another process's take-over creates a fresh generation from it (createConfig,
// newestConfig), named the generation's own name while the predecessor still exists, and that
// generation carries the newer build's settings and delivers every message published since the
// stop. A create that named the predecessor would read it and be refused, and no generation would
// replace it.
func TestAFreshTakeOverOfANewerBuildsCurrentCreatesTheNextGenerationWithItsSettings(t *testing.T) {
	t.Parallel()
	newerGeneration := strconv.Itoa(consumerConfigGeneration + 1)
	const newerAckWait, newerMaxAckPending = 7 * time.Minute, 9
	for _, kind := range durableKinds {
		t.Run(kind.logical, func(t *testing.T) {
			logs := captureIntakeLogs(t)
			hub, pool := freshRig(t, 0)
			first := startDurableProcess(t, hub, pool, kind, freshNames)
			current := awaitDelivering(t, hub, pool, kind.logical)
			_, js := hub.admin(t)
			info, err := js.ConsumerInfo(bus.Stream, current)
			if err != nil {
				t.Fatalf("read the current %s: %v", current, err)
			}
			newer := info.Config
			newer.Metadata = bus.OwnMetadata(info.Config.Metadata, 1)
			newer.Metadata[generationKey] = newerGeneration
			newer.AckWait, newer.MaxAckPending = newerAckWait, newerMaxAckPending
			updated, err := js.UpdateConsumer(bus.Stream, &newer)
			if err != nil {
				t.Fatalf("give the current %s the newer build's settings: %v", current, err)
			}
			if updated.Config.Metadata[generationKey] != newerGeneration || updated.Config.AckWait != newerAckWait || updated.Config.MaxAckPending != newerMaxAckPending {
				t.Fatalf("the update left %s at generation %q, ack_wait %s, max_ack_pending %d, want the newer build's %q %s %d",
					current, updated.Config.Metadata[generationKey], updated.Config.AckWait, updated.Config.MaxAckPending, newerGeneration, newerAckWait, newerMaxAckPending)
			}
			sent := hub.publish(t, kind, 3)
			awaitHandled(t, sent, first)

			first.stop()
			sent = hub.publish(t, kind, 3)
			second := startDurableProcess(t, hub, pool, kind, freshNames)
			waitFor(t, func() bool { return successorOf(t, pool, kind.logical, current) != "" }, func() string {
				return fmt.Sprintf("no generation replaced %s, a newer build's current: record %+v; logged %q",
					current, selectionRecord(t, pool, kind.logical), loggedMessages(logs()))
			})
			next := awaitDelivering(t, hub, pool, kind.logical)
			if !strings.HasPrefix(next, kind.logical+"~") || next == current {
				t.Fatalf("the record selects %q after %s, want the next fresh generation of %s", next, current, kind.logical)
			}
			created, err := js.ConsumerInfo(bus.Stream, next)
			if err != nil {
				t.Fatalf("read the next generation %s: %v", next, err)
			}
			if created.Config.Metadata[generationKey] != newerGeneration || created.Config.AckWait != newerAckWait || created.Config.MaxAckPending != newerMaxAckPending {
				t.Errorf("the take-over created %s at generation %q, ack_wait %s, max_ack_pending %d, want the newer build's %q %s %d",
					next, created.Config.Metadata[generationKey], created.Config.AckWait, created.Config.MaxAckPending, newerGeneration, newerAckWait, newerMaxAckPending)
			}
			sent = append(sent, hub.publish(t, kind, 3)...)
			awaitHandled(t, sent, second)
		})
	}
}

// A recover of a replace a crashed holder left open keeps a newer build's settings as a replace
// does. The current carries the configuration generation after this build's, with an ack wait and a
// pending bound this build does not set; once its holder stops, the row is left as a holder that
// crashed after reserving its replace of the current leaves it, with a candidate it never created
// and the start saved at the current's floor + 1. The next process's take-over finishes that
// replace (Names' recover), and the generation it creates carries the newer build's settings and
// delivers every message published since the stop, as the replace of
// TestAFreshTakeOverOfANewerBuildsCurrentCreatesTheNextGenerationWithItsSettings does. A recover
// that never reads the current creates the generation with this build's settings.
func TestAFreshRecoverOfANewerBuildsCurrentCreatesTheNextGenerationWithItsSettings(t *testing.T) {
	t.Parallel()
	newerGeneration := strconv.Itoa(consumerConfigGeneration + 1)
	const newerAckWait, newerMaxAckPending = 7 * time.Minute, 9
	for _, kind := range durableKinds {
		t.Run(kind.logical, func(t *testing.T) {
			logs := captureIntakeLogs(t)
			hub, pool := freshRig(t, 0)
			first := startDurableProcess(t, hub, pool, kind, freshNames)
			current := awaitDelivering(t, hub, pool, kind.logical)
			_, js := hub.admin(t)
			info, err := js.ConsumerInfo(bus.Stream, current)
			if err != nil {
				t.Fatalf("read the current %s: %v", current, err)
			}
			newer := info.Config
			newer.Metadata = bus.OwnMetadata(info.Config.Metadata, 1)
			newer.Metadata[generationKey] = newerGeneration
			newer.AckWait, newer.MaxAckPending = newerAckWait, newerMaxAckPending
			if _, err := js.UpdateConsumer(bus.Stream, &newer); err != nil {
				t.Fatalf("give the current %s the newer build's settings: %v", current, err)
			}
			sent := hub.publish(t, kind, 3)
			awaitHandled(t, sent, first)

			first.stop()
			stopped, err := js.ConsumerInfo(bus.Stream, current)
			if err != nil {
				t.Fatalf("read the current %s after its holder stopped: %v", current, err)
			}
			records := dispatchRecords(t, pool)
			record, revision, err := records.Read(t.Context(), kind.logical)
			if err != nil {
				t.Fatalf("read %s's row: %v", kind.logical, err)
			}
			record.Start = stopped.AckFloor.Stream + 1
			record.Op = &consumernames.Op{
				Kind: consumernames.OpReplace, Owner: "a holder that crashed", Old: current,
				Candidate: kind.logical + "~CrashedHoldersCandidate0", CreateWithin: time.Second,
				ReservedAt: time.Now().Add(-time.Minute),
			}
			if _, err := records.Write(t.Context(), kind.logical, record, revision); err != nil {
				t.Fatalf("leave %s's replace of %s open: %v", kind.logical, current, err)
			}
			sent = hub.publish(t, kind, 3)
			second := startDurableProcess(t, hub, pool, kind, freshNames)
			waitFor(t, func() bool { return successorOf(t, pool, kind.logical, current) != "" }, func() string {
				return fmt.Sprintf("no generation replaced %s, a newer build's current, after the open replace: record %+v; logged %q",
					current, selectionRecord(t, pool, kind.logical), loggedMessages(logs()))
			})
			next := awaitDelivering(t, hub, pool, kind.logical)
			if !strings.HasPrefix(next, kind.logical+"~") || next == current {
				t.Fatalf("the record selects %q after %s, want the next fresh generation of %s", next, current, kind.logical)
			}
			created, err := js.ConsumerInfo(bus.Stream, next)
			if err != nil {
				t.Fatalf("read the next generation %s: %v", next, err)
			}
			if created.Config.Metadata[generationKey] != newerGeneration || created.Config.AckWait != newerAckWait || created.Config.MaxAckPending != newerMaxAckPending {
				t.Errorf("the recover created %s at generation %q, ack_wait %s, max_ack_pending %d, want the newer build's %q %s %d",
					next, created.Config.Metadata[generationKey], created.Config.AckWait, created.Config.MaxAckPending, newerGeneration, newerAckWait, newerMaxAckPending)
			}
			sent = append(sent, hub.publish(t, kind, 3)...)
			awaitHandled(t, sent, second)
		})
	}
}

// A fresh take-over at the stream's consumer cap keeps a newer build's settings as an uncapped
// replace does (TestAFreshTakeOverOfANewerBuildsCurrentCreatesTheNextGenerationWithItsSettings).
// The current carries the configuration generation after this build's, with an ack wait and a
// pending bound this build does not set, and fills the stream's cap of one consumer; once its
// holder stops, another process's take-over is refused at the cap, deletes the current to free its
// slot and creates the next generation after that delete (consumernames.Names.launch). That
// generation carries the newer build's settings and delivers every message published since the
// stop. A create that read its predecessor only once the delete had removed it would find it gone
// and create the generation with this build's settings.
func TestAFreshTakeOverOfANewerBuildsCurrentAtAFullCapCreatesTheNextGenerationWithItsSettings(t *testing.T) {
	t.Parallel()
	newerGeneration := strconv.Itoa(consumerConfigGeneration + 1)
	const newerAckWait, newerMaxAckPending = 7 * time.Minute, 9
	const capacity = 1
	for _, kind := range durableKinds {
		t.Run(kind.logical, func(t *testing.T) {
			logs := captureIntakeLogs(t)
			hub, pool := freshRig(t, capacity)
			spy := spyConsumerCalls(t, hub)
			first := startDurableProcess(t, hub, pool, kind, freshNames)
			current := awaitDelivering(t, hub, pool, kind.logical)
			_, js := hub.admin(t)
			info, err := js.ConsumerInfo(bus.Stream, current)
			if err != nil {
				t.Fatalf("read the current %s: %v", current, err)
			}
			newer := info.Config
			newer.Metadata = bus.OwnMetadata(info.Config.Metadata, 1)
			newer.Metadata[generationKey] = newerGeneration
			newer.AckWait, newer.MaxAckPending = newerAckWait, newerMaxAckPending
			if _, err := js.UpdateConsumer(bus.Stream, &newer); err != nil {
				t.Fatalf("give the current %s the newer build's settings: %v", current, err)
			}
			sent := hub.publish(t, kind, 3)
			awaitHandled(t, sent, first)

			first.stop()
			stream, err := js.StreamInfo(bus.Stream)
			if err != nil {
				t.Fatalf("read the stream: %v", err)
			}
			if stream.Config.MaxConsumers != capacity || stream.State.Consumers != capacity {
				t.Fatalf("control: the stream holds %d consumers under a cap of %d, want its cap of %d full with the current %s",
					stream.State.Consumers, stream.Config.MaxConsumers, capacity, current)
			}
			sent = hub.publish(t, kind, 3)
			second := startDurableProcess(t, hub, pool, kind, freshNames)
			waitFor(t, func() bool { return successorOf(t, pool, kind.logical, current) != "" }, func() string {
				return fmt.Sprintf("no generation replaced %s, a newer build's current at a full cap: record %+v; logged %q",
					current, selectionRecord(t, pool, kind.logical), loggedMessages(logs()))
			})
			next := awaitDelivering(t, hub, pool, kind.logical)
			if !strings.HasPrefix(next, kind.logical+"~") || next == current {
				t.Fatalf("the record selects %q after %s, want the next fresh generation of %s", next, current, kind.logical)
			}
			if refused := slices.DeleteFunc(spy.createdNames(), func(name string) bool { return name == current || name == next }); len(refused) == 0 {
				t.Fatalf("control: the take-over sent no create but %s's, so the cap refused none and the current was not deleted before the create", next)
			}
			created, err := js.ConsumerInfo(bus.Stream, next)
			if err != nil {
				t.Fatalf("read the next generation %s: %v", next, err)
			}
			if created.Config.Metadata[generationKey] != newerGeneration || created.Config.AckWait != newerAckWait || created.Config.MaxAckPending != newerMaxAckPending {
				t.Errorf("the take-over at the cap created %s at generation %q, ack_wait %s, max_ack_pending %d, want the newer build's %q %s %d",
					next, created.Config.Metadata[generationKey], created.Config.AckWait, created.Config.MaxAckPending, newerGeneration, newerAckWait, newerMaxAckPending)
			}
			sent = append(sent, hub.publish(t, kind, 3)...)
			awaitHandled(t, sent, second)
		})
	}
}

// A fresh take-over of a current whose floor lies past the stream's end saves the start moved back
// to the first message the stream holds before it creates anything, creates the next generation
// there, and says so at ERROR, as the fixed take-over does
// (TestATakeOverOfADurableWhoseFloorLiesPastTheStreamsEndStartsAtItsFirstMessage). The first
// process creates the durable's first generation on a one-copy stream of 20 messages, acknowledged
// up to 20 (firstGenerationAtTheEnd). Once it stops, the stream's whole first message block is cut
// (cutTheStream), so the restarted server leaves the current at its floor of 20, past the stream's
// end, and two messages are published after the cut, at 1 and 2. The second process replaces the
// current at its floor + 1, 21 (consumernames' saveReplaceStart), which the record saves as 1
// before the create, and creates the generation at 1, so both reach it. Created at 21, the
// generation would deliver nothing until the stream passed 20; and 21 saved is the start a retry,
// the create after a delete at the consumer cap and the next holder's recover read, which skip the
// messages stored after the cut once the stream has grown back past 21 (the rows below). Each of
// the three replaces by start sequence, whatever the native policy of its first create, so the row
// runs for all three.
func TestAFreshTakeOverOfACurrentWhoseFloorLiesPastTheStreamsEndStartsAtItsFirstMessage(t *testing.T) {
	t.Parallel()
	const before = 20
	for _, kind := range durableKinds {
		t.Run(kind.logical, func(t *testing.T) {
			logs := captureIntakeLogs(t)
			hub, pool := freshRig(t, 0)
			first, current := firstGenerationAtTheEnd(t, hub, pool, kind, before)
			first.stop()
			after, js := cutTheStream(t, hub, kind)
			cut, err := js.ConsumerInfo(bus.Stream, current)
			if err != nil {
				t.Fatalf("read the current %s after the cut: %v", current, err)
			}
			if cut.AckFloor.Stream <= after[len(after)-1] {
				t.Fatalf("control: after the cut the server reports the current %s's ack floor as %d, want it above the stream's last sequence %d: the current this case is for is the one nats-server v2.15.1 leaves at its floor of %d",
					current, cut.AckFloor.Stream, after[len(after)-1], before)
			}

			var savedAtCreate atomic.Uint64
			second := startDurableProcess(t, hub, pool, kind, freshNames, atStep(func(p *durableProcess, point, _ string) error {
				if point == stepSubscribed {
					if record, _, err := p.store.Read(context.Background(), kind.logical); err == nil {
						savedAtCreate.CompareAndSwap(0, record.Start)
					}
				}
				return nil
			}))
			next := awaitSuccessor(t, hub, pool, kind, current, logs)
			requireSavedAt(t, "the replace's", savedAtCreate.Load(), after[0])
			requireCreatedAt(t, js, next, after[0])
			awaitHandled(t, after, second)
			requireStartMovedBack(t, logs, kind, cut.AckFloor.Stream+1, after[0])
		})
	}
}

// A recover of a replace a crashed holder left open, whose saved start the stream's cut left past
// its end, saves the start moved back to the first message the stream holds before it creates
// anything, so the next holder's recover starts there too. The first process creates the durable's
// first generation on a one-copy stream of 20 messages, acknowledged up to 20; once it stops, its
// row is left as a holder that crashed after reserving its replace of that current leaves it, with
// a candidate it never created and the start saved at the current's floor + 1, 21 (the shape of
// TestAFreshRecoverOfANewerBuildsCurrentCreatesTheNextGenerationWithItsSettings). The stream's
// whole first block is then cut, so 21 lies past its end, and two messages are stored at 1 and 2.
// A second process recovers the replace and is killed once it has bound its candidate, before its
// create: by then the record saves the start 1, and the move is said at ERROR. The stream grows
// back past 21, and a third process's recover creates the generation at the saved start, so every
// message stored after the cut reaches it. With 21 still saved, that recover would create the
// generation at 21, within the stream by then, and the messages stored at 1 to 20 would never be
// delivered.
func TestAFreshRecoverOfAReplaceWhoseStartLiesPastTheStreamsEndSavesItsFirstMessage(t *testing.T) {
	t.Parallel()
	const before = 20
	for _, kind := range durableKinds {
		t.Run(kind.logical, func(t *testing.T) {
			logs := captureIntakeLogs(t)
			hub, pool := freshRig(t, 0)
			first, current := firstGenerationAtTheEnd(t, hub, pool, kind, before)
			first.stop()
			records := dispatchRecords(t, pool)
			record, revision, err := records.Read(t.Context(), kind.logical)
			if err != nil {
				t.Fatalf("read %s's row: %v", kind.logical, err)
			}
			record.Start = before + 1
			record.Op = &consumernames.Op{
				Kind: consumernames.OpReplace, Owner: "a holder that crashed", Old: current,
				Candidate: kind.logical + "~CrashedHoldersCandidate0", CreateWithin: time.Second,
				ReservedAt: time.Now().Add(-time.Minute),
			}
			if _, err := records.Write(t.Context(), kind.logical, record, revision); err != nil {
				t.Fatalf("leave %s's replace of %s open: %v", kind.logical, current, err)
			}
			after, js := cutTheStream(t, hub, kind)

			recovered := killedBeforeItsCreate(t, hub, pool, kind, logs)
			requireSavedAt(t, "the recover's", recovered.Start, after[0])
			requireStartMovedBack(t, logs, kind, before+1, after[0])
			grown := hub.publish(t, kind, before)
			third := startDurableProcess(t, hub, pool, kind, freshNames)
			next := awaitSuccessor(t, hub, pool, kind, current, logs)
			requireCreatedAt(t, js, next, after[0])
			awaitHandled(t, append(after, grown...), third)
		})
	}
}

// A fresh take-over at the stream's consumer cap saves its start moved back to the first message
// the stream holds before its first create, so the create it sends once it has deleted the current
// to free its slot starts there too. The first process creates the durable's first generation on a
// one-copy stream of 20 messages, capped at one consumer, acknowledged up to 20; once it stops, the
// stream's whole first block is cut, so the current's floor + 1, 21, lies past its end, and two
// messages are stored at 1 and 2. A second process replaces the current: its creates are refused at
// the cap, and before it deletes the current the record saves the start 1. The stream grows back
// past 21 there, before that delete, and the create after the delete makes the generation at the
// saved start, so every message stored after the cut reaches it, and the move is said at ERROR.
// With 21 saved, that create would make the generation at 21, within the stream by then, and the
// messages stored at 1 to 20 would never be delivered.
func TestAFreshTakeOverAtAFullCapCreatesAfterItsDeleteAtTheSavedFirstMessage(t *testing.T) {
	t.Parallel()
	const before, capacity = 20, 1
	for _, kind := range durableKinds {
		t.Run(kind.logical, func(t *testing.T) {
			logs := captureIntakeLogs(t)
			hub, pool := freshRig(t, capacity)
			first, current := firstGenerationAtTheEnd(t, hub, pool, kind, before)
			first.stop()
			after, js := cutTheStream(t, hub, kind)
			// The spy subscribes on the restarted server, so it sees every create of the take-over.
			spy := spyConsumerCalls(t, hub)
			stream, err := js.StreamInfo(bus.Stream)
			if err != nil {
				t.Fatalf("read the stream: %v", err)
			}
			if stream.Config.MaxConsumers != capacity || stream.State.Consumers != capacity {
				t.Fatalf("control: the stream holds %d consumers under a cap of %d, want its cap of %d full with the current %s",
					stream.State.Consumers, stream.Config.MaxConsumers, capacity, current)
			}

			atDelete, grown := make(chan struct{}), make(chan struct{})
			var reach sync.Once
			second := startDurableProcess(t, hub, pool, kind, freshNames, atStep(func(_ *durableProcess, point, name string) error {
				if point == stepDelete && name == current {
					reach.Do(func() {
						close(atDelete)
						<-grown
					})
				}
				return nil
			}))
			release := sync.OnceFunc(func() { close(grown) })
			t.Cleanup(release)
			waitFor(t, func() bool {
				select {
				case <-atDelete:
					return true
				default:
					return false
				}
			}, func() string {
				return fmt.Sprintf("the take-over never came to delete the current %s at the full cap: record %+v; logged %q",
					current, selectionRecord(t, pool, kind.logical), loggedMessages(logs()))
			})
			requireSavedAt(t, "the create after the delete at the cap's", selectionRecord(t, pool, kind.logical).Start, after[0])
			sent := append(after, hub.publish(t, kind, before)...)
			release()

			next := awaitSuccessor(t, hub, pool, kind, current, logs)
			if refused := slices.DeleteFunc(spy.createdNames(), func(name string) bool { return name == current || name == next }); len(refused) == 0 {
				t.Fatalf("control: the take-over sent no create but %s's, so the cap refused none and the current was not deleted before the create", next)
			}
			requireCreatedAt(t, js, next, after[0])
			awaitHandled(t, sent, second)
			requireStartMovedBack(t, logs, kind, before+1, after[0])
		})
	}
}

// A fresh take-over that creates a lost current again saves its start, the current's last floor +
// 1, moved back to the first message the stream holds when the stream's cut left it past its end,
// before it creates anything, so the next holder's recover starts there too. The first process
// creates the durable's first generation on an empty one-copy stream, at its next message, 1, the
// start the record saves; it is delivered 20 messages and acknowledges them, and its check writes
// that floor as the record's last floor (a current delivered nothing writes none, lastFloor). Once
// it stops, the current is deleted outside the intake and the stream's whole first block is cut,
// so the last floor + 1, 21, lies past its end, and two messages are stored at 1 and 2. A second
// process finds the current gone and creates it again (consumernames' missing current), and is
// killed once it has bound its candidate, before its create: by then the record saves the start 1,
// and the move is said at ERROR. The stream grows back past 21, and a third process's recover
// creates the generation at the saved start, so every message stored after the cut reaches it.
// With 21 saved, that recover would create the generation at 21, within the stream by then, and
// the messages stored at 1 to 20 would never be delivered.
func TestAFreshCreateOfALostCurrentWhoseStartLiesPastTheStreamsEndSavesItsFirstMessage(t *testing.T) {
	t.Parallel()
	const before = 20
	for _, kind := range durableKinds {
		t.Run(kind.logical, func(t *testing.T) {
			logs := captureIntakeLogs(t)
			hub, pool := freshRig(t, 0)
			first := startDurableProcess(t, hub, pool, kind, freshNames)
			current := awaitDelivering(t, hub, pool, kind.logical)
			if saved := selectionRecord(t, pool, kind.logical).Start; saved != 1 {
				t.Fatalf("control: the record saves the first generation's start %d, want 1, the empty stream's next message, so only the last floor gives a start past the cut's end", saved)
			}
			sent := hub.publish(t, kind, before)
			awaitHandled(t, sent, first)
			// The check writes the current's floor every intakeHoldRenew, once the current has been
			// delivered a message.
			waitFor(t, func() bool {
				floor := selectionRecord(t, pool, kind.logical).LastFloor
				return floor != nil && floor.Name == current && floor.Floor == before && floor.StreamID != ""
			}, func() string {
				return fmt.Sprintf("the record's last floor is %+v, want %d read from %s", selectionRecord(t, pool, kind.logical).LastFloor, before, current)
			})
			first.stop()
			_, js := hub.admin(t)
			if err := js.DeleteConsumer(bus.Stream, current); err != nil {
				t.Fatalf("delete the current outside the intake: %v", err)
			}
			after, js := cutTheStream(t, hub, kind)

			recreated := killedBeforeItsCreate(t, hub, pool, kind, logs)
			if recreated.Op.Kind != consumernames.OpCreate || recreated.Current != current {
				t.Fatalf("control: the killed take-over left %+v, want a create of the lost current %s open", recreated, current)
			}
			requireSavedAt(t, "the lost current's", recreated.Start, after[0])
			requireStartMovedBack(t, logs, kind, before+1, after[0])
			grown := hub.publish(t, kind, before)
			third := startDurableProcess(t, hub, pool, kind, freshNames)
			next := awaitSuccessor(t, hub, pool, kind, current, logs)
			requireCreatedAt(t, js, next, after[0])
			awaitHandled(t, append(after, grown...), third)
		})
	}
}

// A candidate the next holder adopts after its creator moved its start back from past the
// stream's end has the move's ERROR line, which is written where the move is saved. The first
// process creates the durable's first generation on a one-copy stream of 20 messages, acknowledged
// up to 20; once it stops, the stream's whole first block is cut, so the current's floor + 1, 21,
// lies past its end, and two messages are stored at 1 and 2. A second process replaces the current,
// and is killed as the server answers its create, so the server holds its candidate, created at 1,
// and the process never reads the answer, as a process killed between the two leaves it. A third
// process's Step 0 adopts the candidate, both messages reach a process (the killed one may have
// been handed them before it died, and one the server pushed to its connection as it closed comes
// back only after the candidate's ack wait), and the line names the start read, 21, and the one
// saved, 1.
// A line written only once a create's answer is read is written by no process here.
func TestACandidateAdoptedAfterItsStartWasMovedBackHasTheMovesErrorLine(t *testing.T) {
	t.Parallel()
	const before = 20
	for _, kind := range durableKinds {
		t.Run(kind.logical, func(t *testing.T) {
			logs := captureIntakeLogs(t)
			tuning := tuningFor(t)
			create := tuning.createDurable
			var creating atomic.Pointer[durableProcess]
			tuning.createDurable = func(js natsgo.JetStreamContext, config *natsgo.ConsumerConfig, opts ...natsgo.JSOpt) (*natsgo.ConsumerInfo, error) {
				info, err := create(js, config, opts...)
				if p := creating.Swap(nil); p != nil && err == nil {
					// The server holds the candidate; its creator dies before it reads the answer.
					p.kill()
					return nil, errKilled
				}
				return info, err
			}
			hub, pool := freshRig(t, 0)
			first, current := firstGenerationAtTheEnd(t, hub, pool, kind, before)
			first.stop()
			after, js := cutTheStream(t, hub, kind)

			var arm sync.Once
			killed := startDurableProcess(t, hub, pool, kind, freshNames, atStep(func(p *durableProcess, point, _ string) error {
				if p.leases.cut.Load() {
					return errKilled
				}
				if point == stepSubscribed {
					arm.Do(func() { creating.Store(p) })
				}
				return nil
			}))
			waitFor(t, killed.leases.cut.Load, func() string {
				return fmt.Sprintf("the take-over never sent its create: record %+v; logged %q", selectionRecord(t, pool, kind.logical), loggedMessages(logs()))
			})
			reserved := selectionRecord(t, pool, kind.logical)
			if reserved.Op == nil || reserved.Op.Candidate == "" {
				t.Fatalf("the killed take-over left no candidate: %+v", reserved)
			}
			candidate := reserved.Op.Candidate
			made, err := js.ConsumerInfo(bus.Stream, candidate)
			if err != nil {
				t.Fatalf("control: read the candidate %s the killed process created: %v", candidate, err)
			}
			if made.Config.OptStartSeq != after[0] {
				t.Fatalf("control: the killed process created its candidate %s at %d, want %d, the first message the stream holds", candidate, made.Config.OptStartSeq, after[0])
			}
			requireSavedAt(t, "the adopted candidate's", reserved.Start, after[0])

			third := startDurableProcess(t, hub, pool, kind, freshNames)
			if adopted := awaitSuccessor(t, hub, pool, kind, current, logs); adopted != candidate {
				t.Fatalf("the current is %s, want the killed process's candidate %s adopted", adopted, candidate)
			}
			// The killed process subscribed its candidate before the create, so it may have been
			// handed the messages before it died. A message the server pushed to its connection as
			// it closed is pending on the candidate, and the server sends it again only once the
			// candidate's ack wait has passed (5 minutes for the events durable); the shared wait
			// (waitFor) runs to the test binary's deadline, which outlasts it.
			awaitHandled(t, after, killed, third)
			requireStartMovedBack(t, logs, kind, before+1, after[0])
		})
	}
}

// firstGenerationAtTheEnd runs the first process of a row whose start the stream's cut leaves past
// its end: it creates kind's first generation on a one-copy stream of before messages, and the
// server reports it acknowledged up to before: each of the three durables starts after them
// (DeliverNew), which the server reports as a floor of before. It answers the process and the
// generation.
func firstGenerationAtTheEnd(t *testing.T, hub *freshHub, pool *store.Pool, kind durableKind, before int) (*durableProcess, string) {
	t.Helper()
	hub.publish(t, kind, before)
	first := startDurableProcess(t, hub, pool, kind, freshNames)
	current := awaitDelivering(t, hub, pool, kind.logical)
	_, js := hub.admin(t)
	var floor uint64
	waitFor(t, func() bool {
		info, err := js.ConsumerInfo(bus.Stream, current)
		if err == nil {
			floor = info.AckFloor.Stream
		}
		return floor == uint64(before)
	}, func() string {
		return fmt.Sprintf("the server reports the current %s's ack floor as %d, want %d, the stream's last sequence", current, floor, before)
	})
	return first, current
}

// cutTheStream cuts the stream's whole first message block (testnats CutStream), so the restarted
// server holds no message and leaves every consumer at the floor it had, past the stream's end;
// then it publishes two messages, which the stream stores at 1 and 2. It answers their sequences,
// and the JetStream of an admin connection to the restarted server.
func cutTheStream(t *testing.T, hub *freshHub, kind durableKind) ([]uint64, natsgo.JetStreamContext) {
	t.Helper()
	hub.server.CutStream(t, bus.Stream, func(int64) int64 { return 0 })
	_, js := hub.admin(t)
	var stored uint64
	var readErr error
	waitFor(t, func() bool {
		stream, err := js.StreamInfo(bus.Stream)
		if readErr = err; err == nil {
			stored = stream.State.LastSeq
		}
		return err == nil
	}, func() string {
		return fmt.Sprintf("the stream answered no state read after the cut and the restart: %v", readErr)
	})
	if stored != 0 {
		t.Fatalf("the stream's last sequence after the whole block was cut is %d, want 0", stored)
	}
	return hub.publish(t, kind, 2), js
}

// killedBeforeItsCreate runs a process whose take-over is killed once it has bound its candidate,
// before its create (killAt stepSubscribed), and answers the record the kill left, which the next
// holder's recover reads.
func killedBeforeItsCreate(t *testing.T, hub *freshHub, pool *store.Pool, kind durableKind, logs func() []map[string]any) consumernames.Record {
	t.Helper()
	killed := startDurableProcess(t, hub, pool, kind, freshNames, killAt(stepSubscribed))
	waitFor(t, killed.leases.cut.Load, func() string {
		return fmt.Sprintf("the take-over never reached %s: record %+v; logged %q", stepSubscribed, selectionRecord(t, pool, kind.logical), loggedMessages(logs()))
	})
	record := selectionRecord(t, pool, kind.logical)
	if record.Op == nil {
		t.Fatalf("the killed take-over left no operation open: %+v", record)
	}
	return record
}

// awaitSuccessor waits for a generation other than old to be kind's current and to deliver, and
// answers its name.
func awaitSuccessor(t *testing.T, hub *freshHub, pool *store.Pool, kind durableKind, old string, logs func() []map[string]any) string {
	t.Helper()
	waitFor(t, func() bool { return successorOf(t, pool, kind.logical, old) != "" }, func() string {
		return fmt.Sprintf("no generation replaced %s: record %+v; logged %q", old, selectionRecord(t, pool, kind.logical), loggedMessages(logs()))
	})
	return awaitDelivering(t, hub, pool, kind.logical)
}

// requireSavedAt fails t unless saved, the start the record saved before what's create, is want,
// the first message the stream holds after the cut: every create of the operation after it -- a
// retry's, the create after a delete at the consumer cap, the next holder's recover -- starts at
// the saved start, and one saved past the stream's end skips every message stored after the cut
// below it once the stream has grown back past it.
func requireSavedAt(t *testing.T, what string, saved, want uint64) {
	t.Helper()
	if saved != want {
		t.Errorf("before %s create the record saved the start %d, want %d, the first message the stream holds after the cut", what, saved, want)
	}
}

// requireCreatedAt fails t unless the generation next starts by start sequence at want, the first
// message the stream holds after the cut.
func requireCreatedAt(t *testing.T, js natsgo.JetStreamContext, next string, want uint64) {
	t.Helper()
	created, err := js.ConsumerInfo(bus.Stream, next)
	if err != nil {
		t.Fatalf("read the next generation %s: %v", next, err)
	}
	if created.Config.OptStartSeq != want {
		t.Fatalf("the take-over created %s at %d, want %d, the first message the stream holds: the messages stored after the cut below %d never reach it",
			next, created.Config.OptStartSeq, want, created.Config.OptStartSeq)
	}
}

// requireStartMovedBack fails t unless an ERROR line savedStartMovedBackLine names kind's durable
// with start_seq read, the start the take-over read, and saved_start moved, the one it saved.
func requireStartMovedBack(t *testing.T, logs func() []map[string]any, kind durableKind, read, moved uint64) {
	t.Helper()
	said := slices.ContainsFunc(logs(), func(record map[string]any) bool {
		return record["msg"] == savedStartMovedBackLine && record["level"] == "ERROR" && record["name"] == kind.logical &&
			record["start_seq"] == float64(read) && record["saved_start"] == float64(moved)
	})
	if !said {
		t.Errorf("no ERROR line %q names %s with start_seq %d and saved_start %d; logged %q",
			savedStartMovedBackLine, kind.logical, read, moved, loggedMessages(logs()))
	}
}

// Race regression, lost selection state: with the table, its sentinel or the durable's row
// missing, or the cutover not run or rolled back, the fresh take-over refuses before it creates
// anything, says so at ERROR naming the durable and why, and never falls back to the fixed name.
// Once the cutover's records are there, the same process delivers, with no restart. The build
// before the fresh mode creates its fixed durable whatever the table holds.
func TestForcedOrderLostSelectionStateRefusesTheTakeOver(t *testing.T) {
	// Not parallel: its quiet window, a sleep of two durableBindInterval, is close to the two
	// take-over attempts it waits through, which a loaded machine's other tests would stretch past it.
	onEveryHub(t, lostSelectionStateRefusesTheTakeOver)
}

func lostSelectionStateRefusesTheTakeOver(t *testing.T, topology hubTopology) {
	for _, kind := range durableKinds {
		for name, row := range map[string]struct {
			lose func(t *testing.T, pool *store.Pool)
			why  string
		}{
			"no table": {func(t *testing.T, pool *store.Pool) {
				if _, err := pool.Exec(t.Context(), `drop table intake_consumers`); err != nil {
					t.Fatalf("drop the table: %v", err)
				}
			}, "selection store is missing"},
			"no sentinel": {func(t *testing.T, pool *store.Pool) {
				if _, err := pool.Exec(t.Context(), `delete from intake_consumers where logical = $1`, dispatchSentinelKey); err != nil {
					t.Fatalf("delete the sentinel: %v", err)
				}
			}, "sentinel is missing"},
			"the cutover not run": {func(t *testing.T, pool *store.Pool) { writeCutover(t, pool, "") }, "the cutover has not run"},
			"the cutover rolled back": {func(t *testing.T, pool *store.Pool) {
				writeCutover(t, pool, consumernames.CutoverRolledBack)
			}, "the cutover has not run"},
			"no row of the durable": {func(t *testing.T, pool *store.Pool) {
				if _, err := pool.Exec(t.Context(), `delete from intake_consumers where logical = $1`, consumernames.PGKey(consumernames.DispatchFamily, kind.logical)); err != nil {
					t.Fatalf("delete the durable's row: %v", err)
				}
			}, "no selection row"},
		} {
			t.Run(kind.logical+"/"+name, func(t *testing.T) {
				records := captureIntakeLogs(t)
				hub, pool := freshRigOn(t, topology, 0)
				row.lose(t, pool)
				spy := spyConsumerCalls(t, hub)
				startDurableProcess(t, hub, pool, kind, freshNames)
				hub.publish(t, kind, 2)
				refused := func() bool {
					for _, record := range records() {
						message, _ := record["msg"].(string)
						if record["level"] == "ERROR" && record["name"] == kind.logical && strings.Contains(message, row.why) {
							return true
						}
					}
					return false
				}
				waitFor(t, refused, func() string {
					return fmt.Sprintf("no ERROR naming %s and %q", kind.logical, row.why)
				})
				// Two more attempts' worth.
				time.Sleep(2 * durableBindInterval)
				if created := spy.createdNames(); len(created) != 0 {
					t.Fatalf("the refused take-over created %v", created)
				}
				// Control: the spy sees a create, so its empty answer above is no blind spot.
				spy.requireSeesACreate(t, hub)
				if name == "no table" {
					return
				}
				readyAgain(t, pool, kind.logical)
				awaitDelivering(t, hub, pool, kind.logical)
				spy.requireEachNameCreatedOnce(t)
			})
		}
	}
}

// readyAgain writes the cutover's records again over whatever a row left of them.
func readyAgain(t *testing.T, pool *store.Pool, logical string) {
	t.Helper()
	writeCutover(t, pool, consumernames.CutoverDone)
	if _, err := dispatchRecords(t, pool).Write(t.Context(), logical, consumernames.Record{}, 0); err != nil && !errors.Is(err, consumernames.ErrConflict) {
		t.Fatalf("write %s's row: %v", logical, err)
	}
}

// Race regression, every interruption of a take-over: the holder stops, and the standby that
// takes the durable over is killed at one point of its take-over -- after it reserved the
// replace, after it bound its candidate and before the create (a crash between the subscribe and
// the create), after the create answered and before the publish (whose candidate the next holder
// adopts and binds at the candidate's own deliver subject), or after the publish and before the
// predecessor's delete. A third process takes the durable over once the killed one's hold lapses,
// in another process: every message published before and during the interruption reaches a
// process, no name is sent to a create twice, and the record ends with no operation open.
func TestForcedOrderEveryInterruptionOfAFreshTakeOverIsFinishedByTheNextHolder(t *testing.T) {
	t.Parallel()
	onEveryHub(t, everyInterruptionOfAFreshTakeOverIsFinishedByTheNextHolder)
}

func everyInterruptionOfAFreshTakeOverIsFinishedByTheNextHolder(t *testing.T, topology hubTopology) {
	for _, kind := range durableKinds {
		for _, point := range []string{stepReserved, stepSubscribed, stepCreated, stepDelete} {
			t.Run(kind.logical+"/"+point, func(t *testing.T) {
				hub, pool := freshRigOn(t, topology, 0)
				spy := spyConsumerCalls(t, hub)
				holder := startDurableProcess(t, hub, pool, kind, freshNames)
				first := awaitDelivering(t, hub, pool, kind.logical)
				sent := hub.publish(t, kind, 3)
				awaitHandled(t, sent, holder)

				killed := startDurableProcess(t, hub, pool, kind, freshNames, killAt(point))
				holder.stop()
				waitFor(t, killed.leases.cut.Load, func() string {
					return "the standby's take-over never reached " + point
				})
				reserved := selectionRecord(t, pool, kind.logical)
				sent = append(sent, hub.publish(t, kind, 3)...)

				next := startDurableProcess(t, hub, pool, kind, freshNames)
				current := awaitDelivering(t, hub, pool, kind.logical)
				awaitHandled(t, sent, holder, killed, next)
				record := selectionRecord(t, pool, kind.logical)
				if record.Op != nil {
					t.Errorf("the record still holds an operation: %+v", record.Op)
				}
				if point == stepCreated {
					// The killed process created its candidate and never published it: the next
					// holder adopted it, bound at the candidate's own deliver subject.
					if reserved.Op == nil || current != reserved.Op.Candidate {
						t.Errorf("the current is %s, want the killed process's candidate adopted (%+v)", current, reserved.Op)
					}
					_, js := hub.admin(t)
					info, err := js.ConsumerInfo(bus.Stream, current)
					if err != nil {
						t.Fatalf("read the adopted candidate: %v", err)
					}
					if subject := next.deliverySubject(); subject != info.Config.DeliverSubject {
						t.Errorf("the next holder is not bound at the adopted candidate's own deliver subject %s", info.Config.DeliverSubject)
					}
				}
				spy.requireEachNameCreatedOnce(t)
				// The first generation is retired and, once the next holder's check has run,
				// deleted.
				_, js := hub.admin(t)
				waitFor(t, func() bool {
					_, err := js.ConsumerInfo(bus.Stream, first)
					return errors.Is(err, natsgo.ErrConsumerNotFound)
				}, func() string { return "the first generation " + first + " was never deleted" })
			})
		}
	}
}

// Dispatch's durable creator names as the family table does: its Config's prefix, fixed name,
// metadata and key rule are the table's for Dispatch's store (consumernames.FamilyNaming of
// DispatchFamily), the first two the durable's own name, the key rule taking only Dispatch's three
// durables; and consumernames.CheckFamily, the one public fence, gives the answer each case pins.
// The controls, run with a fault and seen failing: a creator whose prefix is not the table's, and
// one whose key rule is LogicalNaming's, which takes any key.
func TestTheDispatchDurableCreatorNamesAsTheFamilyTable(t *testing.T) {
	t.Parallel()
	for i, kind := range durableKinds {
		other := durableKinds[(i+1)%len(durableKinds)].logical
		t.Run(kind.logical, func(t *testing.T) {
			store, err := pgstore.New(consumernames.DispatchFamily, nil)
			if err != nil {
				t.Fatal(err)
			}
			d := &heldDurable{name: kind.logical}
			if err := d.nameFreshly(store, nil, nil); err != nil {
				t.Fatal(err)
			}
			names := d.fresh.names
			table, err := consumernames.FamilyNaming(consumernames.DispatchFamily, kind.logical)
			if err != nil {
				t.Fatal(err)
			}
			creator := names.Naming()
			if got, want := creator.Prefix(kind.logical), table.Prefix(kind.logical); got != want || got != kind.logical {
				t.Errorf("the creator's prefix of %s is %q, the table's %q; want both %q", kind.logical, got, want, kind.logical)
			}
			if got := creator.Fixed(kind.logical); got != table.Fixed(kind.logical) || got != kind.logical {
				t.Errorf("the creator's fixed name of %s is %q, the table's %q; want both the durable's own", kind.logical, got, table.Fixed(kind.logical))
			}
			if got, want := creator.Metadata(kind.logical), table.Metadata(kind.logical); !maps.Equal(got, want) {
				t.Errorf("the creator's metadata of %s is %v, the table's %v", kind.logical, got, want)
			}
			if creator.CheckKey == nil {
				t.Fatalf("the creator of %s has no key rule; want the table's", kind.logical)
			}
			for _, key := range []string{bus.DispatchDeliveryDurable, bus.DispatchJobDurable, bus.DispatchLegionStateDurable, "legion-go-p-github", "notifications"} {
				own, family := creator.CheckKey(key), table.CheckKey(key)
				if (own == nil) != (family == nil) {
					t.Errorf("the creator's key rule on %q = %v, the table's %v; want the same answer", key, own, family)
				}
				if want := slices.ContainsFunc(durableKinds, func(k durableKind) bool { return k.logical == key }); (own == nil) != want {
					t.Errorf("the creator's key rule on %q = %v; want it taken %t, as Dispatch's store takes only its three durables", key, own, want)
				}
			}
			reserved := time.Unix(1_700_000_000, 0)
			for _, c := range []struct {
				name   string
				record consumernames.Record
				served bool
			}{
				{"its own current", consumernames.Record{Current: kind.logical + "~A", Start: 3}, true},
				{"an open replace of its fixed name", consumernames.Record{Start: 3, Op: &consumernames.Op{Kind: consumernames.OpReplace, Old: kind.logical, Candidate: kind.logical + "~B", ReservedAt: reserved}}, true},
				{"a current of the session prefix", consumernames.Record{Current: "session~A", Start: 3}, false},
				{"the other durable's current", consumernames.Record{Current: other + "~A", Start: 3}, false},
				{"the other durable's old name", consumernames.Record{Start: 3, Op: &consumernames.Op{Kind: consumernames.OpReplace, Old: other, Candidate: kind.logical + "~B", ReservedAt: reserved}}, false},
			} {
				if err := consumernames.CheckFamily(consumernames.DispatchFamily, kind.logical, c.record); (err == nil) != c.served {
					t.Errorf("%s: CheckFamily = %v, want served %t", c.name, err, c.served)
				}
			}
		})
	}
}

// An adopted candidate is held to its durable's own create, by the listener's check
// (bus.Client.ConsumerAdoptable). A take-over killed after its create answered leaves its candidate
// for the next holder's Step 0 to adopt; here that candidate is made again under its name, at its
// start, with one setting changed, before the next holder starts. One with another ack policy,
// which no update changes, is refused: the take-over says why at ERROR, nothing is published, and
// the record keeps the operation open on that candidate. One with another durable's filter, which
// an update changes, is adopted and brought back to the durable's own filter before the next
// holder binds it, which then delivers the messages published since. Each case holds again for a
// candidate stamped with the configuration generation after this build's, as a newer build's
// create stamps it: the check holds a candidate to the create createFresh would send for its
// operation, built from the predecessor, here this build's, never to the candidate's own config.
// Control: with no adoption check, the first is adopted and the second delivers on the other
// filter; with adoptionCreate building the create from the candidate itself, both stamped cases
// are adopted as made.
func TestAnAdoptedCandidateIsHeldToItsDurablesCreate(t *testing.T) {
	// Not parallel: its quiet window, a sleep of two durableBindInterval, is close to the two
	// take-over attempts it waits through, which a loaded machine's other tests would stretch past it.
	newer := func(c *natsgo.ConsumerConfig) {
		c.Metadata[generationKey] = strconv.Itoa(consumerConfigGeneration + 1)
	}
	for i, kind := range durableKinds {
		other := durableKinds[(i+1)%len(durableKinds)].config(tuningFor(t)).FilterSubject
		for name, row := range map[string]struct {
			change  func(*natsgo.ConsumerConfig)
			adopted bool
		}{
			"another ack policy": {func(c *natsgo.ConsumerConfig) { c.AckPolicy = natsgo.AckAllPolicy }, false},
			"another filter":     {func(c *natsgo.ConsumerConfig) { c.FilterSubject = other }, true},
			"another ack policy, stamped by a newer build": {func(c *natsgo.ConsumerConfig) { newer(c); c.AckPolicy = natsgo.AckAllPolicy }, false},
			"another filter, stamped by a newer build":     {func(c *natsgo.ConsumerConfig) { newer(c); c.FilterSubject = other }, true},
		} {
			t.Run(kind.logical+"/"+name, func(t *testing.T) {
				records := captureIntakeLogs(t)
				hub, pool := freshRig(t, 0)
				holder := startDurableProcess(t, hub, pool, kind, freshNames)
				awaitDelivering(t, hub, pool, kind.logical)
				killed := startDurableProcess(t, hub, pool, kind, freshNames, killAt(stepCreated))
				holder.stop()
				waitFor(t, killed.leases.cut.Load, func() string {
					return "the standby's take-over never reached " + stepCreated
				})
				reserved := selectionRecord(t, pool, kind.logical)
				if reserved.Op == nil || reserved.Op.Candidate == "" {
					t.Fatalf("the killed take-over left no candidate: %+v", reserved)
				}
				candidate := reserved.Op.Candidate
				_, js := hub.admin(t)
				made, err := js.ConsumerInfo(bus.Stream, candidate)
				if err != nil {
					t.Fatalf("read the killed process's candidate: %v", err)
				}
				config := made.Config
				config.DeliverSubject = natsgo.NewInbox()
				config.Metadata = bus.OwnMetadata(config.Metadata, 0)
				row.change(&config)
				if err := js.DeleteConsumer(bus.Stream, candidate); err != nil {
					t.Fatalf("delete the candidate to make it again: %v", err)
				}
				if _, err := js.AddConsumer(bus.Stream, &config); err != nil {
					t.Fatalf("make the candidate again with %s: %v", name, err)
				}
				sent := hub.publish(t, kind, 2)
				next := startDurableProcess(t, hub, pool, kind, freshNames)

				if !row.adopted {
					refused := func() bool {
						for _, record := range records() {
							message, _ := record["msg"].(string)
							if record["level"] == "ERROR" && record["name"] == kind.logical &&
								strings.Contains(message, candidate) && strings.Contains(message, "never gives") {
								return true
							}
						}
						return false
					}
					waitFor(t, refused, func() string {
						return fmt.Sprintf("no ERROR naming %s's refused candidate %s; record %+v", kind.logical, candidate, selectionRecord(t, pool, kind.logical))
					})
					// Two more attempts' worth.
					time.Sleep(2 * durableBindInterval)
					if record := selectionRecord(t, pool, kind.logical); record.Current == candidate || record.Op == nil || record.Op.Candidate != candidate {
						t.Fatalf("the refused candidate %s was published, or its operation closed: %+v", candidate, record)
					}
					if subject := next.deliverySubject(); subject != "" {
						t.Fatalf("the next holder delivers at %s from a refused candidate", subject)
					}
					return
				}
				if current := awaitDelivering(t, hub, pool, kind.logical); current != candidate {
					t.Fatalf("the current is %s, want the adopted candidate %s", current, candidate)
				}
				info, err := js.ConsumerInfo(bus.Stream, candidate)
				if err != nil {
					t.Fatalf("read the adopted candidate: %v", err)
				}
				if want := kind.config(tuningFor(t)).FilterSubject; info.Config.FilterSubject != want {
					t.Fatalf("the adopted candidate filters %s, want its durable's own %s", info.Config.FilterSubject, want)
				}
				awaitHandled(t, sent, next)
			})
		}
	}
}

// A candidate built from a newer build's predecessor is adopted with that predecessor's settings.
// The current carries the configuration generation after this build's, with an ack wait and a
// pending bound this build does not set. A standby's take-over creates its candidate from that
// current, so with the newer build's settings, and is killed as the server answers the create,
// before it deletes the current, which the server still holds. The next process's Step 0 adopts the
// candidate: the check holds it to the create createFresh would send for its operation, built from
// that predecessor (adoptionCreate), so the candidate is neither refused nor corrected, keeps the
// newer build's settings and delivers every message published since.
// Control: with adoptionCreate building the create from this build's config alone, the adopted
// candidate is corrected to this build's ack wait and pending bound.
func TestACandidateBuiltFromANewerBuildsPredecessorIsAdoptedWithItsSettings(t *testing.T) {
	t.Parallel()
	newerGeneration := strconv.Itoa(consumerConfigGeneration + 1)
	const newerAckWait, newerMaxAckPending = 7 * time.Minute, 9
	newerSettings := func(info *natsgo.ConsumerInfo) bool {
		return info.Config.Metadata[generationKey] == newerGeneration &&
			info.Config.AckWait == newerAckWait && info.Config.MaxAckPending == newerMaxAckPending
	}
	for _, kind := range durableKinds {
		t.Run(kind.logical, func(t *testing.T) {
			logs := captureIntakeLogs(t)
			hub, pool := freshRig(t, 0)
			holder := startDurableProcess(t, hub, pool, kind, freshNames)
			current := awaitDelivering(t, hub, pool, kind.logical)
			_, js := hub.admin(t)
			info, err := js.ConsumerInfo(bus.Stream, current)
			if err != nil {
				t.Fatalf("read the current %s: %v", current, err)
			}
			newer := info.Config
			newer.Metadata = bus.OwnMetadata(info.Config.Metadata, 1)
			newer.Metadata[generationKey] = newerGeneration
			newer.AckWait, newer.MaxAckPending = newerAckWait, newerMaxAckPending
			if _, err := js.UpdateConsumer(bus.Stream, &newer); err != nil {
				t.Fatalf("give the current %s the newer build's settings: %v", current, err)
			}

			killed := startDurableProcess(t, hub, pool, kind, freshNames, killAt(stepCreated))
			holder.stop()
			waitFor(t, killed.leases.cut.Load, func() string {
				return "the standby's take-over never reached " + stepCreated
			})
			reserved := selectionRecord(t, pool, kind.logical)
			if reserved.Op == nil || reserved.Op.Candidate == "" || reserved.Op.Old != current {
				t.Fatalf("the killed take-over left no replace of %s with a candidate: %+v", current, reserved)
			}
			candidate := reserved.Op.Candidate
			if _, err := js.ConsumerInfo(bus.Stream, current); err != nil {
				t.Fatalf("control: read the predecessor %s the server still holds: %v", current, err)
			}
			made, err := js.ConsumerInfo(bus.Stream, candidate)
			if err != nil {
				t.Fatalf("control: read the killed process's candidate %s: %v", candidate, err)
			}
			if !newerSettings(made) {
				t.Fatalf("control: the killed process created %s at generation %q, ack_wait %s, max_ack_pending %d, want the newer build's %q %s %d",
					candidate, made.Config.Metadata[generationKey], made.Config.AckWait, made.Config.MaxAckPending, newerGeneration, newerAckWait, newerMaxAckPending)
			}

			// Published once the standby is killed, so none reaches its connection.
			sent := hub.publish(t, kind, 2)
			next := startDurableProcess(t, hub, pool, kind, freshNames)
			if adopted := awaitSuccessor(t, hub, pool, kind, current, logs); adopted != candidate {
				t.Fatalf("the current is %s, want the killed process's candidate %s adopted", adopted, candidate)
			}
			// The correction of an adopted candidate runs before its bind, so once the messages
			// reach the next holder, any correction has run.
			awaitHandled(t, sent, next)
			adopted, err := js.ConsumerInfo(bus.Stream, candidate)
			if err != nil {
				t.Fatalf("read the adopted candidate %s: %v", candidate, err)
			}
			if !newerSettings(adopted) {
				t.Errorf("the adopted candidate %s is at generation %q, ack_wait %s, max_ack_pending %d, want its predecessor's, the newer build's %q %s %d",
					candidate, adopted.Config.Metadata[generationKey], adopted.Config.AckWait, adopted.Config.MaxAckPending, newerGeneration, newerAckWait, newerMaxAckPending)
			}
		})
	}
}

// A fresh process whose first take-over fails after its create stops cleanly. The take-over
// subscribes its candidate, creates it, and is handed every message while its handler runs the
// first; then its selection store stops answering, as in a database incident, so the publish of
// the candidate fails, with the hold kept, and the take-over drops the candidate, which hands back
// the messages behind the handler. Its intake then delivers from no generation, so it holds no
// client of its own (heldDurable.nats is nil until a take-over succeeds), and every later attempt
// fails at its first read of the store. The stop that follows confirms the hand-backs on the
// connection they were published on and releases the hold, and the next holder is delivered every
// message.
func TestAStopAfterAFirstTakeOverFailedPastItsCreateCompletes(t *testing.T) {
	t.Parallel()
	for _, kind := range durableKinds {
		t.Run(kind.logical, func(t *testing.T) {
			hub, pool := freshRig(t, 0)
			created, queued := make(chan string, 1), make(chan struct{})
			var once sync.Once
			process := startDurableProcess(t, hub, pool, kind, freshNames, blockingHandlers(), atStep(func(p *durableProcess, point, name string) error {
				if point != stepCreated {
					return nil
				}
				once.Do(func() {
					created <- name
					select {
					case <-queued:
					case <-time.After(30 * time.Second):
					}
					p.store.cut.Store(true)
				})
				return nil
			}))
			var candidate string
			select {
			case candidate = <-created:
			case <-time.After(30 * time.Second):
				t.Fatal("the first take-over never created its candidate")
			}
			sent := hub.publish(t, kind, 3)
			_, js := hub.admin(t)
			waitFor(t, func() bool {
				info, err := js.ConsumerInfo(bus.Stream, candidate)
				return err == nil && process.times(sent[0]) > 0 && info.NumAckPending == len(sent)
			}, func() string { return "the candidate never handed the process every message" })
			close(queued)
			waitFor(t, func() bool {
				process.held.mu.Lock()
				defer process.held.mu.Unlock()
				return process.held.delivering != nil && process.held.delivering.handedBack()
			}, func() string { return "the failed take-over never handed its queued messages back" })

			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				process.stop()
			}()
			select {
			case <-stopped:
			case <-time.After(30 * time.Second):
				t.Fatal("the stop did not complete")
			}
			next := startDurableProcess(t, hub, pool, kind, freshNames)
			awaitDelivering(t, hub, pool, kind.logical)
			awaitHandled(t, sent, next)
		})
	}
}

// Race regression, an auth service outage: the auth service stops after the standby reserved its
// replace, so the connection its generations are granted on is never admitted. The take-over
// stops there with nothing deleted: the current stays, and once the service is back the next
// attempt settles the reserved replace and delivers every message published meanwhile. While the
// service is down, no later attempt reserves another candidate: each would be retired unborn, and
// the record's retired list, with a cleanup connection for each of its names, would grow every
// attempt for as long as the outage lasts. On a cluster the outage is every member's: each sends
// its clients to the one service.
func TestForcedOrderACalloutOutageStopsTheTakeOverBeforeAnythingIsDeleted(t *testing.T) {
	// Not parallel: its quiet window during the outage, a sleep of four generationConnectWithin and
	// durableBindInterval, is close to the four take-over attempts it waits through, which a loaded
	// machine's other tests would stretch past it.
	onEveryHub(t, aCalloutOutageStopsTheTakeOverBeforeAnythingIsDeleted)
}

func aCalloutOutageStopsTheTakeOverBeforeAnythingIsDeleted(t *testing.T, topology hubTopology) {
	for _, kind := range durableKinds {
		t.Run(kind.logical, func(t *testing.T) {
			hub, pool := freshRigOn(t, topology, 0)
			spy := spyConsumerCalls(t, hub)
			holder := startDurableProcess(t, hub, pool, kind, freshNames)
			first := awaitDelivering(t, hub, pool, kind.logical)
			sent := hub.publish(t, kind, 2)
			awaitHandled(t, sent, holder)

			outage := make(chan struct{})
			var reserved atomic.Int32
			standby := startDurableProcess(t, hub, pool, kind, freshNames, atStep(func(_ *durableProcess, point, _ string) error {
				if point == stepReserved {
					reserved.Add(1)
					select {
					case <-outage:
					default:
						hub.stopService()
						close(outage)
					}
				}
				return nil
			}))
			holder.stop()
			select {
			case <-outage:
			case <-time.After(30 * time.Second):
				t.Fatal("the standby's take-over never reserved its replace")
			}
			sent = append(sent, hub.publish(t, kind, 2)...)
			// Attempts during the outage, four at least: none may delete the current, and none may
			// reserve another candidate.
			time.Sleep(4 * (generationConnectWithin + durableBindInterval))
			if n := reserved.Load(); n != 1 {
				t.Errorf("the standby reserved %d candidates during the outage, want 1", n)
			}
			_, js := hub.admin(t)
			if _, err := js.ConsumerInfo(bus.Stream, first); err != nil {
				t.Fatalf("the current %s is gone during the outage: %v", first, err)
			}
			if record := selectionRecord(t, pool, kind.logical); record.Current != first {
				t.Fatalf("the record selects %s during the outage, want %s still", record.Current, first)
			}

			hub.startService(t)
			current := awaitDelivering(t, hub, pool, kind.logical)
			if current == first {
				t.Fatalf("the standby never took the durable over after the outage")
			}
			awaitHandled(t, sent, holder, standby)
			spy.requireEachNameCreatedOnce(t)
		})
	}
}

// Race regression, two processes given one generation: a standby reserves its replace and binds
// its candidate, then pauses before the create while its hold lapses and its database session
// ends, releasing the consumer lease as a session a network cut off is in the end; the next holder
// settles the replace in another process, and the paused one, released, sends no create of a
// candidate it lost the hold over. Each generation is created at most once, and one current
// delivers.
func TestForcedOrderTwoProcessesGivenOneGenerationCreateItOnce(t *testing.T) {
	// Not parallel: its quiet window, a sleep of two durableBindInterval, is close to the two
	// take-over attempts it waits through, which a loaded machine's other tests would stretch past it.
	onEveryHub(t, twoProcessesGivenOneGenerationCreateItOnce)
}

func twoProcessesGivenOneGenerationCreateItOnce(t *testing.T, topology hubTopology) {
	for _, kind := range durableKinds {
		t.Run(kind.logical, func(t *testing.T) {
			hub, pool := freshRigOn(t, topology, 0)
			spy := spyConsumerCalls(t, hub)
			holder := startDurableProcess(t, hub, pool, kind, freshNames)
			awaitDelivering(t, hub, pool, kind.logical)

			paused, resume := make(chan string, 1), make(chan struct{})
			slow := startDurableProcess(t, hub, pool, kind, freshNames, atStep(func(p *durableProcess, point, name string) error {
				if point != stepSubscribed {
					return nil
				}
				select {
				case paused <- name:
					p.leases.cut.Store(true)
					endLeaseSession(t, pool, consumerLease(kind.logical))
					<-resume
				default:
				}
				return nil
			}))
			// Registered after the process, so it runs first: a row that fails while the process is
			// paused still lets its stop return.
			release := sync.OnceFunc(func() { close(resume) })
			t.Cleanup(release)
			holder.stop()
			var candidate string
			select {
			case candidate = <-paused:
			case <-time.After(30 * time.Second):
				t.Fatal("the standby never bound its candidate")
			}
			sent := hub.publish(t, kind, 3)
			next := startDurableProcess(t, hub, pool, kind, freshNames)
			current := awaitDelivering(t, hub, pool, kind.logical)
			if current == candidate {
				t.Fatalf("the next holder selected the paused process's candidate %s, which was never created", candidate)
			}
			release()
			awaitHandled(t, sent, holder, slow, next)
			time.Sleep(2 * durableBindInterval)
			spy.requireEachNameCreatedOnce(t)
			if slices.Contains(spy.createdNames(), candidate) {
				t.Errorf("the paused process created %s after it lost its hold", candidate)
			}
		})
	}
}

// Compatibility control, the consumer cap: at a full consumer cap a take-over of each durable answers as
// the build before the fresh mode does -- the durable delivers again and its pending messages
// arrive -- and nothing updates the stream's max_consumers.
func TestForcedOrderATakeOverAtAFullCapDeliversWithNoCapUpdate(t *testing.T) {
	t.Parallel()
	onEveryHub(t, aTakeOverAtAFullCapDeliversWithNoCapUpdate)
}

func aTakeOverAtAFullCapDeliversWithNoCapUpdate(t *testing.T, topology hubTopology) {
	for _, kind := range durableKinds {
		t.Run(kind.logical, func(t *testing.T) {
			const capacity = 3
			hub, pool := freshRigOn(t, topology, capacity)
			spy := spyConsumerCalls(t, hub)
			holder := startDurableProcess(t, hub, pool, kind, freshNames, blockingHandlers())
			awaitDelivering(t, hub, pool, kind.logical)
			_, js := hub.admin(t)
			for i := range capacity - 1 {
				if _, err := js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Durable: fmt.Sprintf("filler-%d", i), AckPolicy: natsgo.AckExplicitPolicy}); err != nil {
					t.Fatalf("fill the cap: %v", err)
				}
			}
			pending := hub.publish(t, kind, 3)
			waitFor(t, func() bool { return holder.times(pending[0]) > 0 }, func() string {
				return "the holder was never handed the first pending message"
			})
			standby := startDurableProcess(t, hub, pool, kind, freshNames)
			holder.stop()
			awaitHandled(t, pending, standby)
			spy.mu.Lock()
			updates := slices.Clone(spy.updates)
			spy.mu.Unlock()
			for _, update := range updates {
				if strings.Contains(update, "max_consumers") {
					t.Errorf("a stream update changed max_consumers: %s", update)
				}
			}
			info, err := js.StreamInfo(bus.Stream)
			if err != nil {
				t.Fatalf("read the stream: %v", err)
			}
			if info.Config.MaxConsumers != capacity {
				t.Errorf("the stream's max_consumers is %d, want %d unchanged", info.Config.MaxConsumers, capacity)
			}
		})
	}
}
