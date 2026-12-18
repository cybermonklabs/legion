package legion

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// This file holds the tests of the writes that change where a project is read from: a write of
// its setting and a delete, each taking turns with the writes of its observations, the record that
// retires a typed address, a delete an earlier build made, and a take-over's starting point of a
// project recorded from its snapshot.

// awaitQueuedBehind waits for a backend to queue behind a lock holder's transaction owns
// (storetest.LockWaiters), and fails the test where done answers first: what it waits for, which
// what names, never waited for holder.
func awaitQueuedBehind[T any](t *testing.T, holder pgx.Tx, what string, done <-chan T) {
	t.Helper()
	testwait.Until(t, what+" to wait for the open transaction", func() (int, bool) {
		select {
		case answer := <-done:
			t.Fatalf("%s answered (%v) while the transaction it must wait for was open", what, answer)
		default:
		}
		waiting, err := storetest.LockWaiters(context.Background(), holder)
		if err != nil {
			t.Fatalf("count the backends behind the open transaction: %v", err)
		}
		return waiting, waiting > 0
	})
}

// TestAPutWhileASnapshotProjectAppliesWaitsForIt: a write of a project's setting and a write of its
// observations take turns, whatever rows the project has (lockReadSourceWrite, readSource). A
// project recorded from its snapshot has no setting row whose lock a write could wait on.
//   - OSSV's cursor follows the bus at 10: a transaction opens as an apply opens (lockPosition)
//     and moves the cursor to 11. A PUT naming an address waits for it, and then resets the cursor
//     it committed: it follows no daemon, and the store it held is recorded as the bus's.
//   - LINUX has no cursor yet: a transaction opens as a whole read's record opens (lockCursor),
//     which inserts one, and records a snapshot read on it, following the bus at 10. A PUT waits
//     for it, finds the cursor it committed, and resets it so. A PUT that did not wait would find no
//     cursor and leave the read's cursor following the bus beside an address.
//   - BET: a write of its setting opens and writes an address. A transaction that opens as an
//     apply opens waits for it, and reads the address it committed.
func TestAPutWhileASnapshotProjectAppliesWaitsForIt(t *testing.T) {
	t.Parallel()
	const address = "http://daemon.internal.example"
	database := storetest.Open(t)
	actor := model.Actor{Kind: "user", ID: "alice@example.com"}
	put := func(project string) <-chan error {
		done := make(chan error, 1)
		go func() {
			_, err := PutSettings(context.Background(), database.Pool, project, address, actor)
			done <- err
		}()
		return done
	}
	begin := func(t *testing.T) pgx.Tx {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("open a transaction: %v", err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}
	followsTheBus := func(c cursor) cursor {
		run, seq, store := rigRun, int64(10), rigStateID
		c.exists, c.stateURL, c.run, c.lastSeq, c.stateID = true, BusIdentity, &run, &seq, &store
		return c
	}
	requireResetFromTheBus := func(t *testing.T, project string) {
		t.Helper()
		if c := cursorOf(t, database, project); c.stateURL != "" || c.lastSeq != nil || c.previousStateID == nil ||
			*c.previousStateID != rigStateID || c.previousStateURL == nil || *c.previousStateURL != BusIdentity {
			t.Errorf("%s's cursor after the PUT is %s, want it reset: following no daemon, with the store it held recorded as the bus's", project, c)
		}
	}

	t.Run("an apply of a cursor that follows the bus", func(t *testing.T) {
		seedProject(t, database, "OSSV")
		if _, err := database.Pool.Exec(t.Context(), `
			insert into legion_event_cursors (project, state_url, run, last_seq, state_id) values ('OSSV', $1, $2, 10, $3)
		`, BusIdentity, rigRun, rigStateID); err != nil {
			t.Fatalf("write OSSV's cursor: %v", err)
		}
		apply := begin(t)
		source, current, found, err := lockPosition(t.Context(), apply, "OSSV")
		if err != nil || !found || source.StateURL != "" || !current.follows(BusIdentity) {
			t.Fatalf("OSSV's position is %+v, %+v (found %v, %v), want the bus followed", source, current, found, err)
		}
		done := put("OSSV")
		awaitQueuedBehind(t, apply, "the PUT of OSSV", done)
		if _, err := apply.Exec(t.Context(), `update legion_event_cursors set last_seq = 11 where project = 'OSSV'`); err != nil {
			t.Fatalf("move OSSV's cursor: %v", err)
		}
		if err := apply.Commit(t.Context()); err != nil {
			t.Fatalf("commit the apply of OSSV: %v", err)
		}
		if err := <-done; err != nil {
			t.Fatalf("PUT OSSV's setting: %v", err)
		}
		requireResetFromTheBus(t, "OSSV")
	})

	t.Run("a read's record that gives the project its cursor", func(t *testing.T) {
		seedProject(t, database, "LINUX")
		record := begin(t)
		source, current, found, err := lockCursor(t.Context(), record, "LINUX")
		if err != nil || !found || source.StateURL != "" || !current.exists {
			t.Fatalf("LINUX's locked cursor is %+v, %+v (found %v, %v), want one inserted for a project with no address", source, current, found, err)
		}
		done := put("LINUX")
		awaitQueuedBehind(t, record, "the PUT of LINUX", done)
		if err := writeCursor(t.Context(), record, "LINUX", followsTheBus(current)); err != nil {
			t.Fatalf("write LINUX's cursor: %v", err)
		}
		if err := record.Commit(t.Context()); err != nil {
			t.Fatalf("commit the record of LINUX's read: %v", err)
		}
		if err := <-done; err != nil {
			t.Fatalf("PUT LINUX's setting: %v", err)
		}
		requireResetFromTheBus(t, "LINUX")
	})

	t.Run("an apply while a write of the setting is open", func(t *testing.T) {
		seedProject(t, database, "BET")
		write := begin(t)
		if err := write.QueryRow(t.Context(), lockReadSourceWrite, "BET").Scan(nil); err != nil {
			t.Fatalf("take BET's read-source lock: %v", err)
		}
		if _, _, err := writeSetting(t.Context(), write, "BET", address, []byte(`{"kind":"user","id":"alice@example.com"}`)); err != nil {
			t.Fatalf("write BET's setting: %v", err)
		}
		type position struct {
			source ReadSource
			err    error
		}
		done := make(chan position, 1)
		go func() {
			tx, err := database.Pool.Begin(context.Background())
			if err != nil {
				done <- position{err: err}
				return
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			source, _, _, err := lockPosition(context.Background(), tx, "BET")
			done <- position{source: source, err: err}
		}()
		awaitQueuedBehind(t, write, "the apply of BET", done)
		if err := write.Commit(t.Context()); err != nil {
			t.Fatalf("commit BET's setting: %v", err)
		}
		if got := <-done; got.err != nil || got.source.StateURL != address {
			t.Errorf("the apply read BET's source %+v (%v), want the address the write committed", got.source, got.err)
		}
	})
}

// TestARetiringRecordAndAMessageJudgedBesideTheRunnerTakeTurns: the record of a good snapshot read
// that retires the project's typed address and a message judged beside the project's runner
// (judgeCrowded) both lock the project's position, and both complete. INFRA's address is typed,
// and its cursor follows it at 10 in the rig's store. A transaction opens as such a record opens
// (lockRecord, retiring), and a second opens beside it as judgeCrowded opens (lockCursor) and then
// commits. The second waits for the first, which retires the address and commits: neither is
// aborted as a deadlock (40P01), and the address is retired. A record that opened as lockCursor
// alone would share the address's row (`for share`) with the second, which would wait on the
// cursor the record holds while the record waited to update that row.
func TestARetiringRecordAndAMessageJudgedBesideTheRunnerTakeTurns(t *testing.T) {
	t.Parallel()
	const address = "http://daemon.internal.example"
	database := storetest.Open(t)
	seedTypedProject(t, database, "INFRA", address)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into legion_event_cursors (project, state_url, run, last_seq, state_id) values ('INFRA', $1, $2, 10, $3)
	`, address, rigRun, rigStateID); err != nil {
		t.Fatalf("write INFRA's cursor: %v", err)
	}
	record, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("open the record's transaction: %v", err)
	}
	t.Cleanup(func() { _ = record.Rollback(context.Background()) })
	source, current, found, err := lockRecord(t.Context(), record, "INFRA", true)
	if err != nil || !found || !source.typed() || !current.follows(address) {
		t.Fatalf("INFRA's position under the record is %+v, %+v (found %v, %v), want its typed address followed", source, current, found, err)
	}
	done := make(chan error, 1)
	go func() {
		tx, err := database.Pool.Begin(context.Background())
		if err != nil {
			done <- err
			return
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if _, _, _, err := lockCursor(context.Background(), tx, "INFRA"); err != nil {
			done <- err
			return
		}
		done <- tx.Commit(context.Background())
	}()
	awaitQueuedBehind(t, record, "the crowded judgement of INFRA", done)
	if retired, err := retireAddress(t.Context(), record, "INFRA"); err != nil || !retired {
		t.Fatalf("retire INFRA's address while the crowded judgement waits: retired %v, %v", retired, err)
	}
	if err := record.Commit(t.Context()); err != nil {
		t.Fatalf("commit the record: %v", err)
	}
	if err := <-done; err != nil {
		t.Errorf("the crowded judgement of INFRA: %v, want it to lock the position once the record committed", err)
	}
	if retiredAt(t, database, "INFRA") == nil {
		t.Errorf("INFRA's address is typed after the record committed, want it retired")
	}
}

// TestADeleteForgetsASnapshotRecordedProject: a delete forgets the project's daemon, and the
// project's next state message, from the same store and with no boot, makes a starting read, so a
// project whose daemon runs is recorded again with no write.
//   - OSSV has no address and is recorded from its snapshot. The delete forgets it: its cursor
//     follows no daemon and keeps no store, readers take OSSV as not configured, and a second
//     delete finds nothing to forget. A minute on, OSSV's daemon moves, and the message, of the
//     store the cursor held, makes a starting read of the bus, which records OSSV again.
//   - INFRA's address was typed, and its first read retired it. The delete deletes the address and
//     forgets the daemon as for OSSV, and INFRA's next message is read from the bus.
//   - QUIET is a project with nothing to forget: no address, and no cursor.
func TestADeleteForgetsASnapshotRecordedProject(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	rig.acceptBound = 20 * time.Second
	daemons := rig.snapshotDaemons()
	address := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedTypedProject(t, rig.database, "INFRA", address.URL)
	seedProject(t, rig.database, "OSSV")
	seedProject(t, rig.database, "QUIET")
	for _, project := range []string{"INFRA", "OSSV"} {
		daemons.answer(project, wholeAnswer(t, daemonState(project, 10, planning(project)), 10, 1))
	}
	rig.start()
	rig.publish("OSSV", change(11, "OSSV-1", moved("phase", "implementing")))
	rig.awaitWholeReads(2)
	rig.settled()
	if retiredAt(t, rig.database, "INFRA") == nil {
		t.Fatalf("INFRA's address is typed after its daemon answered its starting read, want it retired")
	}

	for _, project := range []string{"OSSV", "INFRA"} {
		if deleted, err := DeleteSettings(t.Context(), rig.database.Pool, project); err != nil || !deleted {
			t.Fatalf("delete %s's daemon: deleted %v, %v", project, deleted, err)
		}
		if c := cursorOf(t, rig.database, project); c.stateURL != "" || c.stateID != nil || c.lastSeq != nil || c.previousStateID != nil ||
			len(c.foreignStateIDs) != 0 || c.readOwed {
			t.Errorf("%s's cursor after the delete is %s, want it to follow no daemon, keep no store and record none", project, c)
		}
		if isConfigured(t, rig.database, project) {
			t.Errorf("%s reads as configured after the delete, want not configured", project)
		}
		if deleted, err := DeleteSettings(t.Context(), rig.database.Pool, project); err != nil || deleted {
			t.Errorf("a second delete of %s answered deleted %v, %v, want nothing to forget", project, deleted, err)
		}
	}
	if _, err := GetSettings(t.Context(), rig.database.Pool, "INFRA"); !errors.Is(err, ErrNoSettings) {
		t.Errorf("INFRA's setting after the delete reads %v, want none", err)
	}
	if deleted, err := DeleteSettings(t.Context(), rig.database.Pool, "QUIET"); err != nil || deleted {
		t.Errorf("the delete of QUIET answered deleted %v, %v, want nothing to forget", deleted, err)
	}

	rig.clock.advance(ReadRetryAfter + time.Second)
	daemons.answer("OSSV", wholeAnswer(t, daemonState("OSSV", 12, inPhaseOf("OSSV", "testing")), 12, 1))
	daemons.answer("INFRA", wholeAnswer(t, daemonState("INFRA", 11, inPhase("implementing")), 11, 1))
	rig.publish("OSSV", change(12, "OSSV-1", moved("phase", "testing")))
	rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "implementing")))
	rig.settled()
	for project, seq := range map[string]int64{"OSSV": 12, "INFRA": 11} {
		reads := wholeReadsOf(t, rig.database, project)
		if len(reads) != 2 {
			t.Errorf("%s's whole reads are %v, want its first starting read and the one after the delete", project, reads)
			continue
		}
		requireWholeRead(t, reads[1], ReadReasonStart, true)
		if c := cursorOf(t, rig.database, project); c.stateURL != BusIdentity || c.lastSeq == nil || *c.lastSeq != seq {
			t.Errorf("%s's cursor is %s, want it to follow the bus at %d", project, c, seq)
		}
		if !isConfigured(t, rig.database, project) {
			t.Errorf("%s reads as not configured after its daemon was read again, want configured", project)
		}
	}
	if forgotten := rig.logRecords(forgottenLine); len(forgotten) != 0 {
		t.Errorf("messages dropped as the daemon's the setting named before: %v, want none", forgotten)
	}
	if got := history(t, rig.database, "OSSV", "OSSV-1", FieldPhase); !slices.Equal(got, []string{`"planning"`, `"implementing"`, `"testing"`}) {
		t.Errorf("OSSV-1's phase history is %v, want planning, implementing and testing", got)
	}
	if served := address.served(); served != 0 {
		t.Errorf("INFRA's address served %d reads, want none: its daemon answered every request", served)
	}
}

// TestAMessageOfTheStoreAnEarlierBuildsDeleteRecordedIsRecordedFromItsSnapshot: a delete made by a
// Dispatch of an earlier build reset the cursor and kept the store the deleted address had named as
// the daemon the setting named before (previousStateID), which a delete of this build clears. With
// no address the project's source is the bus, so the next message of that store, which is no boot,
// is not dropped as that daemon's: it calls for the project's starting read, which its daemon
// answers, and the project is recorded again with no write. The state such a delete leaves is made
// here by this build's write of another URL, which records the store and the URL as that reset
// recorded them, and a delete of the row that writes nothing else.
func TestAMessageOfTheStoreAnEarlierBuildsDeleteRecordedIsRecordedFromItsSnapshot(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	rig.acceptBound = 20 * time.Second
	daemons := rig.snapshotDaemons()
	address := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedTypedProject(t, rig.database, "INFRA", address.URL)
	daemons.answer("INFRA", wholeAnswer(t, daemonState("INFRA", 10, planning("INFRA")), 10, 1))
	rig.start()
	rig.awaitWholeReads(1)
	rig.settled()

	other := newFakeDaemon(t, "")
	if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", other.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
		t.Fatalf("name another daemon of INFRA: %v", err)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `delete from legion_settings where project = 'INFRA'`); err != nil {
		t.Fatalf("delete INFRA's setting as an earlier build's delete deletes it: %v", err)
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.stateURL != "" || c.stateID != nil || c.previousStateID == nil || *c.previousStateID != rigStateID {
		t.Fatalf("control: INFRA's cursor is %s, want it to follow no daemon with the store %s recorded as the daemon the setting named before", c, rigStateID)
	}

	daemons.answer("INFRA", wholeAnswer(t, daemonState("INFRA", 11, inPhase("implementing")), 11, 1))
	rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "implementing")))
	// The message holds the starting read until the minute of the read before it has passed. The
	// hold's hand-back is armed only once the batch that owes the read commits, which can be after
	// any fixed move of the clock, so the clock moves to whatever the rig armed, once it is quiet.
	if !rig.runUntil(func() bool { return len(wholeReadsOf(t, rig.database, "INFRA")) >= 2 }, 2*ReadRetryAfter, 30*time.Second) {
		t.Fatalf("INFRA's message never made its starting read: its whole reads are %v", wholeReadsOf(t, rig.database, "INFRA"))
	}
	rig.settled()

	if forgotten := rig.logRecords(forgottenLine); len(forgotten) != 0 {
		t.Errorf("messages dropped as the daemon's the setting named before: %v, want none: INFRA has no address", forgotten)
	}
	reads := wholeReadsOf(t, rig.database, "INFRA")
	if len(reads) != 2 {
		t.Fatalf("INFRA's whole reads are %v, want its first starting read and the one its message called for", reads)
	}
	requireWholeRead(t, reads[1], ReadReasonStart, true)
	if c := cursorOf(t, rig.database, "INFRA"); c.stateURL != BusIdentity || c.lastSeq == nil || *c.lastSeq != 11 {
		t.Errorf("INFRA's cursor is %s, want it to follow the bus at 11", c)
	}
	if !isConfigured(t, rig.database, "INFRA") {
		t.Errorf("INFRA reads as not configured after its daemon answered, want configured")
	}
	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); !slices.Equal(got, []string{`"planning"`, `"implementing"`}) {
		t.Errorf("INFRA-1's phase history is %v, want planning, then implementing", got)
	}
	if served := other.served(); served != 0 {
		t.Errorf("the deleted address served %d reads, want none", served)
	}
}

// TestATakeOverQueuesASnapshotRecordedProjectsStartingPoint: a take-over queues the starting point
// of each project with an address and of each whose cursor follows the bus (readSourceProjects), so
// a project recorded from its snapshot whose read is owed and due, and held by no message, is read
// at the take-over, as a project with an address is. OSSV and QUIETBUS have no address and are
// recorded from their snapshots. While no intake runs, OSSV's read is owed for retry, held by no
// message; QUIETBUS owes nothing. A minute on, a second intake takes over: it reads OSSV for retry,
// and does not read QUIETBUS.
func TestATakeOverQueuesASnapshotRecordedProjectsStartingPoint(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	rig.acceptBound = 20 * time.Second
	daemons := rig.snapshotDaemons()
	for _, project := range []string{"OSSV", "QUIETBUS"} {
		seedProject(t, rig.database, project)
		daemons.answer(project, wholeAnswer(t, daemonState(project, 10, planning(project)), 10, 1))
	}
	rig.start()
	for _, project := range []string{"OSSV", "QUIETBUS"} {
		rig.publish(project, change(11, project+"-1", moved("phase", "implementing")))
	}
	rig.awaitWholeReads(2)
	rig.settled()
	rig.stop()
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update legion_event_cursors set read_reasons = '{retry}', read_holder = null, read_holds = 0 where project = 'OSSV'
	`); err != nil {
		t.Fatalf("owe OSSV's read for retry: %v", err)
	}

	rig.clock.advance(ReadRetryAfter + time.Second)
	rig.start()
	reads := rig.awaitWholeReadsOf("OSSV", 2)
	requireWholeRead(t, reads[1], ReadReasonRetry, true)
	rig.drained("OSSV")
	rig.drained("QUIETBUS")
	if c := cursorOf(t, rig.database, "OSSV"); c.readOwed || c.stateURL != BusIdentity {
		t.Errorf("OSSV's cursor after the take-over's read is %s, want it to follow the bus and owe nothing", c)
	}
	if reads := wholeReadsOf(t, rig.database, "QUIETBUS"); len(reads) != 1 {
		t.Errorf("QUIETBUS's whole reads are %v, want its starting read alone: it owes nothing", reads)
	}
}
