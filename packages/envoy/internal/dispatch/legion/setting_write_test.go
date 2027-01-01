//go:build testhooks

package legion

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAMessageOfTheStoreASettingNamedBeforeMakesNoStartingRead(t *testing.T) {
	t.Parallel()
	const namedRun, namedStore = "8d2b6f41-3e7a-4c95-b0d8-1a5f9c3e7b26", "4b9e1c7a-6f2d-4a83-9e5b-0c7d3f8a1e64"
	rig := newIntakeRig(t)
	previous := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", previous.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")

	implementing := strings.Replace(planning("INFRA"), `"planning"`, `"implementing"`, 1)
	named := newFakeDaemon(t, strings.Replace(strings.Replace(daemonState("INFRA", 5, implementing), rigStateID, namedStore, 1), rigRun, namedRun, 1))
	if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", named.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
		t.Fatalf("point INFRA at the named daemon: %v", err)
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.lastSeq != nil || c.stateID != nil || c.readOwed || c.readHolder != nil ||
		c.previousStateID == nil || *c.previousStateID != rigStateID {
		t.Fatalf("INFRA's cursor after the write is %s, want no sequence, no store, nothing owed, no holder and the store %s it held recorded", c, rigStateID)
	}

	rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "merging")))
	rig.settled()
	if served := named.served(); served != 0 {
		t.Errorf("the named daemon served %d reads before the wake, want none: a message of the daemon the setting named before makes no starting read", served)
	}
	if served := previous.served(); served != 1 {
		t.Errorf("the daemon named before served %d reads, want its starting one alone", served)
	}
	if reads := wholeReadsOf(t, rig.database, "INFRA"); len(reads) != 1 {
		t.Errorf("whole reads = %v, want the first daemon's starting read alone", reads)
	}
	if drops := rig.awaitLogRecords(forgottenLine, 1); len(drops) != 1 || drops[0]["project"] != "INFRA" || drops[0]["stateId"] != rigStateID || drops[0]["seq"] != float64(11) {
		t.Errorf("the drops logged = %v, want one naming INFRA, the message's store and its sequence", drops)
	}
	if held := rig.logRecords(heldLine); len(held) != 0 {
		t.Errorf("the messages sent back = %v, want none", held)
	}

	rig.wakeUp()
	rig.awaitWholeReads(2)
	reads := wholeReadsOf(t, rig.database, "INFRA")
	requireWholeRead(t, reads[len(reads)-1], ReadReasonStart, true)
	rig.publishIn("INFRA", namedRun, namedStore, time.Now().UTC().Truncate(time.Microsecond), false, change(6, "INFRA-1", moved("phase", "testing")))
	rig.publishIn("INFRA", namedRun, namedStore, time.Now().UTC().Truncate(time.Microsecond), false, change(7, "INFRA-1", moved("phase", "reviewing")))
	rig.settled()
	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); !slices.Equal(got, []string{`"planning"`, `"implementing"`, `"testing"`, `"reviewing"`}) {
		t.Errorf("the phase's history is %v, want the first daemon's planning, the named daemon's read's implementing and its events' testing and reviewing, and no merging", got)
	}
	requireLastSeq(t, rig.database, "INFRA", 7)
	if served := named.served(); served != 1 {
		t.Errorf("the named daemon served %d reads, want the wake's alone", served)
	}
}

func TestAWriteBackToTheDaemonOfTheStoreASettingNamedBeforeAppliesItsMessages(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	actor := model.Actor{Kind: "user", ID: "alice@example.com"}

	other := newFakeDaemon(t, "")
	other.refuses(http.StatusServiceUnavailable)
	if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", other.URL, actor); err != nil {
		t.Fatalf("point INFRA at the other daemon: %v", err)
	}
	rig.wakeUp()
	rig.awaitWholeReads(2)
	reads := wholeReadsOf(t, rig.database, "INFRA")
	requireWholeRead(t, reads[len(reads)-1], ReadReasonStart, false)

	rig.clock.advance(ReadRetryAfter + time.Second)
	daemon.serves(daemonState("INFRA", 12, strings.Replace(planning("INFRA"), `"planning"`, `"implementing"`, 1)))
	if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", daemon.URL, actor); err != nil {
		t.Fatalf("point INFRA back at its first daemon: %v", err)
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.stateID != nil || c.previousStateID != nil || c.previousStateURL != nil {
		t.Fatalf("INFRA's cursor after the write back is %s, want no store and no store recorded", c)
	}
	rig.wakeUp()
	rig.awaitWholeReads(3)
	reads = wholeReadsOf(t, rig.database, "INFRA")
	requireWholeRead(t, reads[len(reads)-1], ReadReasonStart, true)
	if c := cursorOf(t, rig.database, "INFRA"); c.readOwed || c.lastSeq == nil || *c.lastSeq != 12 || c.stateID == nil || *c.stateID != rigStateID ||
		c.previousStateID != nil {
		t.Fatalf("INFRA's cursor after the good read is %s, want it at the read's 12 with the store %s, nothing owed and no store recorded", c, rigStateID)
	}

	rig.publish("INFRA", change(13, "INFRA-1", moved("phase", "testing")))
	rig.publish("INFRA", change(14, "INFRA-1", moved("phase", "reviewing")))
	rig.settled()
	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); !slices.Equal(got, []string{`"planning"`, `"implementing"`, `"testing"`, `"reviewing"`}) {
		t.Errorf("the phase's history is %v, want the reads' planning and implementing, then the daemon's events' testing and reviewing", got)
	}
	requireLastSeq(t, rig.database, "INFRA", 14)
	if drops := rig.logRecords(forgottenLine); len(drops) != 0 {
		t.Errorf("the drops logged = %v, want none: the daemon the setting names again is read and followed", drops)
	}
	if served := daemon.served(); served != 2 {
		t.Errorf("the daemon served %d reads, want its first starting read and the write back's", served)
	}
}

func TestAWriteBackWhoseFirstReadFailsIsReadAgainAtItsDaemonsNextMessage(t *testing.T) {
	t.Parallel()
	const left = 3 * time.Second
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	actor := model.Actor{Kind: "user", ID: "alice@example.com"}

	other := newFakeDaemon(t, "")
	other.refuses(http.StatusServiceUnavailable)
	if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", other.URL, actor); err != nil {
		t.Fatalf("point INFRA at the other daemon: %v", err)
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.previousStateID == nil || *c.previousStateID != rigStateID ||
		c.previousStateURL == nil || *c.previousStateURL != daemon.URL {
		t.Fatalf("INFRA's cursor after the write naming another daemon is %s, want the store %s recorded with the URL %s it followed", c, rigStateID, daemon.URL)
	}
	rig.wakeUp()
	rig.awaitWholeReads(2)
	reads := wholeReadsOf(t, rig.database, "INFRA")
	requireWholeRead(t, reads[len(reads)-1], ReadReasonStart, false)

	rig.clock.advance(ReadRetryAfter + time.Second)
	daemon.refuses(http.StatusServiceUnavailable)
	if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", daemon.URL, actor); err != nil {
		t.Fatalf("point INFRA back at its first daemon: %v", err)
	}
	rig.wakeUp()
	rig.awaitWholeReads(3)
	reads = wholeReadsOf(t, rig.database, "INFRA")
	requireWholeRead(t, reads[len(reads)-1], ReadReasonStart, false)
	if c := cursorOf(t, rig.database, "INFRA"); !slices.Equal(c.readReasons, []string{ReadReasonRetry}) || c.stateID != nil || c.readHolder != nil ||
		c.previousStateID != nil || c.previousStateURL != nil {
		t.Errorf("INFRA's cursor after the failed read is %s, want the read owed for retry, no store, no holder and no store recorded", c)
	}
	before := currentValues(t, rig.database, "INFRA")

	daemon.serves(daemonState("INFRA", 12, strings.Replace(planning("INFRA"), `"planning"`, `"testing"`, 1)))
	rig.clock.advance(ReadRetryAfter - left)
	rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "implementing")))
	holder := rig.lastStreamSeq()
	rig.settledHolding(1)
	if served := daemon.served(); served != 2 {
		t.Errorf("the daemon served %d reads before the read was due, want its first starting read and the failed one", served)
	}
	if after := currentValues(t, rig.database, "INFRA"); !maps.Equal(after, before) {
		t.Errorf("legion_current = %v, want %v: no message is applied while the cursor holds no store", after, before)
	}

	back, parked := rig.parked()[holder]
	if !parked {
		t.Fatalf("control: the daemon's message is not parked on the rig's clock while it holds the owed read: %v", rig.parked())
	}
	if due := lastReadStartedAt(t, rig, "INFRA").Add(ReadRetryAfter); back.Before(due) {
		t.Errorf("the daemon's message went back to the stream until %s on the intake's clock, want until the owed read is due, ReadRetryAfter after the failed read began, at %s",
			back.Format(time.RFC3339Nano), due.Format(time.RFC3339Nano))
	}
	rig.clock.advance(left)
	rig.settled()
	if served := daemon.served(); served != 3 {
		t.Errorf("the daemon served %d reads, want one more once the read was due", served)
	}
	reads = wholeReadsOf(t, rig.database, "INFRA")
	requireWholeRead(t, reads[len(reads)-1], ReadReasonRetry, true)
	if got := rig.heldValues(holder, "handBack"); !slices.Equal(got, oneTo(1)) {
		t.Errorf("the cursor counted the hand-backs %v of the daemon's message, want 1: it held the read once", got)
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.readOwed || c.lastSeq == nil || *c.lastSeq != 12 || c.stateID == nil || *c.stateID != rigStateID ||
		c.readHolder != nil || c.readHolds != 0 {
		t.Fatalf("INFRA's cursor after the good read is %s, want it at the read's 12 with the store %s, nothing owed and no holder", c, rigStateID)
	}

	rig.publish("INFRA", change(13, "INFRA-1", moved("phase", "reviewing")))
	rig.settled()
	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); !slices.Equal(got, []string{`"planning"`, `"testing"`, `"reviewing"`}) {
		t.Errorf("the phase's history is %v, want the first read's planning, the retry's testing and the daemon's event's reviewing", got)
	}
	requireLastSeq(t, rig.database, "INFRA", 13)
	if drops := rig.logRecords(forgottenLine); len(drops) != 0 {
		t.Errorf("the drops logged = %v, want none: the daemon the setting names again is not the daemon it named before", drops)
	}
}

func TestATakeOverFinishesAMessageOfTheStoreASettingNamedBeforeAfterTheTakeOversRead(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")

	named := newFakeDaemon(t, "")
	named.refuses(http.StatusServiceUnavailable)
	if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", named.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
		t.Fatalf("point INFRA at another daemon: %v", err)
	}
	rig.wakeUp()
	rig.awaitWholeReads(2)
	reads := wholeReadsOf(t, rig.database, "INFRA")
	requireWholeRead(t, reads[len(reads)-1], ReadReasonStart, false)

	release := named.holds(t)
	rig.clock.advance(ReadRetryAfter + time.Second)
	rig.stop()
	rig.start()
	rig.waitFor(func() bool { return named.served() >= 2 }, func() string {
		return fmt.Sprintf("the take-over did not read the named daemon again: it served %d reads", named.served())
	})
	rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "merging")))
	message := rig.lastStreamSeq()
	testwait.Until(t, "the message of the daemon the setting named before to wait on INFRA's runner, or to be judged", func() (string, bool) {
		return rig.judgedOrWaiting("INFRA")
	})
	if waiting, floor := rig.waitingOn("INFRA"), rig.consumerInfo().AckFloor.Stream; waiting != 1 || floor >= message {
		t.Errorf("the message of the daemon the setting named before was finished while the take-over's read was in flight, or waits on no runner: %d messages wait on INFRA's runner and the durable's ack floor is %d, want the message at %d waiting there unacknowledged: it did not wait on the project's runner",
			waiting, floor, message)
	}

	release()
	rig.settled()
	reads = wholeReadsOf(t, rig.database, "INFRA")
	requireWholeRead(t, reads[len(reads)-1], ReadReasonRetry, false)
	rig.drained("INFRA")
	if served := named.served(); served != 2 {
		t.Errorf("the named daemon served %d reads, want the write's and the take-over's: the message of the daemon named before made a read or called for one", served)
	}
	if held := rig.logRecords(heldLine); len(held) != 0 {
		t.Errorf("the messages sent back = %v, want none: the message of the daemon named before holds no read", held)
	}
	if c := cursorOf(t, rig.database, "INFRA"); !slices.Equal(c.readReasons, []string{ReadReasonRetry}) || c.readHolder != nil || c.stateID != nil {
		t.Errorf("INFRA's cursor is %s, want the read owed for retry, no holder and no store", c)
	}
	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); slices.Contains(got, `"merging"`) {
		t.Errorf("the phase's history is %v: the message of the daemon the setting named before was applied", got)
	}
	if drops := rig.awaitLogRecords(forgottenLine, 1); len(drops) != 1 || drops[0]["stateId"] != rigStateID || drops[0]["seq"] != float64(11) {
		t.Errorf("the drops logged = %v, want one, of the message at 11 in the store %s", drops, rigStateID)
	}
}

func TestAMessageOfTheStoreASettingNamedBeforeCallsForTheOwedRead(t *testing.T) {
	t.Parallel()
	const namedRun, namedStore = "7a3d9e2b-4c1f-4b86-9e5a-2f8c6d1b3e74", "5d8b2e6f-1a4c-4f97-b3e0-6c9a2d7f1b58"
	implementing := strings.Replace(planning("INFRA"), `"planning"`, `"implementing"`, 1)
	repoint := func(t *testing.T, named *fakeDaemon) (*intakeRig, *fakeDaemon) {
		t.Helper()
		rig := newIntakeRig(t)
		rig.windowed(testwait.UntilGiveUp(t))
		daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
		seedLegionProject(t, rig.database, "INFRA", daemon.URL)
		rig.start()
		reads := testwait.Until(t, "INFRA's starting read to be recorded", func() (wholeReadsReading, bool) {
			reads, err := wholeReadsOn(rig.reading, rig.database, "INFRA")
			return wholeReadsReading{Reads: reads, Err: err}, err == nil && len(reads) >= 1
		}).Reads
		requireWholeRead(t, reads[0], ReadReasonStart, true)
		lines := testwait.Until(t, "the log line of INFRA's starting read", func() ([]map[string]any, bool) {
			lines := rig.logRecords(wholeReadLine)
			return lines, len(lines) >= 1
		})
		if line := lines[0]; line["level"] != "INFO" || line["project"] != "INFRA" || line["reason"] != ReadReasonStart || line["ok"] != true {
			t.Fatalf("the starting read's line = %v, want INFO for project INFRA, reason %s and ok", line, ReadReasonStart)
		}
		rig.clock.advance(ReadRetryAfter + time.Second)
		if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", named.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
			t.Fatalf("point INFRA at a second URL: %v", err)
		}
		rig.wakeUp()
		testwait.Until(t, "the write's wake to read the daemon behind the second URL", func() (wholeReadsReading, bool) {
			reads, err := wholeReadsOn(rig.reading, rig.database, "INFRA")
			return wholeReadsReading{Reads: reads, Err: err}, err == nil && len(reads) >= 2
		})
		return rig, daemon
	}

	t.Run("the same store behind a new URL whose first read fails", func(t *testing.T) {
		t.Parallel()
		alias := newFakeDaemon(t, "")
		alias.refuses(http.StatusServiceUnavailable)
		rig, daemon := repoint(t, alias)
		reads := wholeReadsOf(t, rig.database, "INFRA")
		requireWholeRead(t, reads[len(reads)-1], ReadReasonStart, false)
		if c := cursorOf(t, rig.database, "INFRA"); !slices.Equal(c.readReasons, []string{ReadReasonRetry}) || c.stateID != nil || c.readHolder != nil ||
			c.previousStateID == nil || *c.previousStateID != rigStateID || c.previousStateURL == nil || *c.previousStateURL != daemon.URL {
			t.Fatalf("INFRA's cursor after the failed starting read is %s, want the read owed for retry, no store, no holder and the store %s recorded with the URL %s",
				c, rigStateID, daemon.URL)
		}

		alias.serves(daemonState("INFRA", 12, implementing))
		release := alias.holds(t)
		rig.clock.advance(ReadRetryAfter + time.Second)
		rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "merging")))
		rig.settled()
		testwait.Until(t, "the daemon behind the second URL to serve the read the message of its store called for after its failed starting read", func() (int, bool) {
			served := alias.served()
			return served, served >= 2
		})
		release()
		rig.awaitWholeReads(3)
		reads = wholeReadsOf(t, rig.database, "INFRA")
		requireWholeRead(t, reads[len(reads)-1], ReadReasonRetry, true)
		if c := cursorOf(t, rig.database, "INFRA"); c.readOwed || c.lastSeq == nil || *c.lastSeq != 12 || c.stateID == nil || *c.stateID != rigStateID ||
			c.readHolder != nil || c.readHolds != 0 || c.previousStateID != nil || c.previousStateURL != nil {
			t.Fatalf("INFRA's cursor after the good read is %s, want it at the read's 12 in the store %s, nothing owed, no holder and no store recorded", c, rigStateID)
		}
		if held := rig.logRecords(heldLine); len(held) != 0 {
			t.Errorf("the messages sent back = %v, want none: no message holds the read", held)
		}

		rig.publish("INFRA", change(13, "INFRA-1", moved("phase", "testing")))
		rig.settled()
		if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); !slices.Equal(got, []string{`"planning"`, `"implementing"`, `"testing"`}) {
			t.Errorf("the phase's history is %v, want the first read's planning, the good read's implementing and the next message's testing, and no merging", got)
		}
		requireLastSeq(t, rig.database, "INFRA", 13)
		if drops := rig.awaitLogRecords(forgottenLine, 1); len(drops) != 1 || drops[0]["stateId"] != rigStateID || drops[0]["seq"] != float64(11) {
			t.Errorf("the drops logged = %v, want one, of the message at 11 before the good read", drops)
		}
		if served := alias.served(); served != 2 {
			t.Errorf("the daemon behind the second URL served %d reads, want the failed starting read and the good one", served)
		}
	})

	t.Run("another store, verified", func(t *testing.T) {
		t.Parallel()
		named := newFakeDaemon(t, strings.Replace(strings.Replace(daemonState("INFRA", 5, implementing), rigStateID, namedStore, 1), rigRun, namedRun, 1))
		rig, _ := repoint(t, named)
		reads := wholeReadsOf(t, rig.database, "INFRA")
		requireWholeRead(t, reads[len(reads)-1], ReadReasonStart, true)
		if _, err := rig.database.Pool.Exec(t.Context(), `
			update legion_event_cursors set read_reasons = '{retry}', last_read_started_at = now() - interval '2 minutes', read_holder = null, read_holds = 0
			where project = 'INFRA'
		`); err != nil {
			t.Fatalf("write INFRA's cursor: %v", err)
		}
		_, current, found, err := readPosition(t.Context(), rig.database.Pool, "INFRA", false)
		if err != nil || !found {
			t.Fatalf("read INFRA's cursor: found %v, %v", found, err)
		}
		if current.stateID == nil || *current.stateID != namedStore || !current.forgets(rigStateID) || !current.readFor("", rig.clock.Now(), 0, false, nil).read {
			t.Fatalf("INFRA's cursor is %s, want the store %s, the store %s dropped, and a read that a call no message makes would make now",
				cursorOf(t, rig.database, "INFRA"), namedStore, rigStateID)
		}
		deferredBefore, madeBefore := rig.clock.deferrals()

		rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "merging")))
		rig.settled()
		rig.awaitWholeReads(3)
		reads = wholeReadsOf(t, rig.database, "INFRA")
		requireWholeRead(t, reads[len(reads)-1], ReadReasonRetry, true)
		rig.drained("INFRA")
		if deferred, made := rig.clock.deferrals(); deferred != deferredBefore || made != madeBefore {
			t.Errorf("the intake deferred %d calls and made %d of them by then, want %d and %d, as before the message: a deferred call makes a read of its own",
				deferred, made, deferredBefore, madeBefore)
		}
		if served := named.served(); served != 2 {
			t.Errorf("the daemon the setting names served %d reads, want its starting read and the owed read the message made: the message called for more than the owed read", served)
		}
		if c := cursorOf(t, rig.database, "INFRA"); c.readOwed || c.stateID == nil || *c.stateID != namedStore ||
			c.previousStateID == nil || *c.previousStateID != rigStateID {
			t.Errorf("INFRA's cursor is %s, want nothing owed after the good read, the store %s and the store %s still recorded", c, namedStore, rigStateID)
		}
		if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); slices.Contains(got, `"merging"`) {
			t.Errorf("the phase's history is %v: the message of the store the setting named before was applied", got)
		}
		if drops := rig.awaitLogRecords(forgottenLine, 1); len(drops) != 1 || drops[0]["stateId"] != rigStateID {
			t.Errorf("the drops logged = %v, want one naming the store %s", drops, rigStateID)
		}
	})

	t.Run("a burst queues one read", func(t *testing.T) {
		t.Parallel()
		const burst = 4
		named := newFakeDaemon(t, "")
		named.refuses(http.StatusServiceUnavailable)
		rig, _ := repoint(t, named)
		reads := wholeReadsOf(t, rig.database, "INFRA")
		requireWholeRead(t, reads[len(reads)-1], ReadReasonStart, false)

		var lasts func()
		lasts = func() {
			rig.clock.advance(ReadRetryAfter)
			named.lagsNext(lasts)
		}
		named.lagsNext(lasts)
		release := named.holds(t)
		rig.clock.advance(ReadRetryAfter + time.Second)
		deferredBefore, madeBefore := rig.clock.deferrals()
		lock, err := rig.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("open the transaction that holds INFRA's cursor: %v", err)
		}
		t.Cleanup(func() { _ = lock.Rollback(context.Background()) })
		if _, err := lock.Exec(t.Context(), `select 1 from legion_event_cursors where project = 'INFRA' for update`); err != nil {
			t.Fatalf("hold INFRA's cursor: %v", err)
		}
		for i := range burst {
			rig.publish("INFRA", change(11+i, "INFRA-1", moved("phase", "merging")))
		}
		keyedThrough(t, rig, "BURSTFENCE")
		last := rig.lastStreamSeq()
		if err := lock.Rollback(t.Context()); err != nil {
			t.Fatalf("let INFRA's cursor go: %v", err)
		}
		testwait.Until(t, fmt.Sprintf("the intake to acknowledge every message through stream sequence %d while the read the burst called for waits for the daemon", last), func() (string, bool) {
			info, err := rig.durableInfoOn(rig.reading)
			if err != nil {
				return err.Error(), false
			}
			return fmt.Sprintf("%+v", info), info.AckFloor.Stream >= last && info.NumAckPending == 0 && info.NumPending == 0
		})
		testwait.Until(t, "the daemon the setting names to serve the read the burst called for after its failed starting read", func() (int, bool) {
			served := named.served()
			return served, served >= 2
		})
		release()
		reads = testwait.Until(t, "INFRA's third whole read, the one the burst called for, to be recorded", func() (wholeReadsReading, bool) {
			reads, err := wholeReadsOn(rig.reading, rig.database, "INFRA")
			return wholeReadsReading{Reads: reads, Err: err}, err == nil && len(reads) >= 3
		}).Reads
		requireWholeRead(t, reads[len(reads)-1], ReadReasonRetry, false)
		rig.drained("INFRA")
		if deferred, made := rig.clock.deferrals(); deferred != deferredBefore || made != madeBefore {
			t.Errorf("the intake deferred %d calls and made %d of them by then, want %d and %d, as before the burst: a deferred call makes a read of its own",
				deferred, made, deferredBefore, madeBefore)
		}
		if served := named.served(); served != 2 {
			t.Errorf("the daemon the setting names served %d reads after a burst of %d messages of the store the setting named before, want the failed starting read and one read for the burst",
				served, burst)
		}
		if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); slices.Contains(got, `"merging"`) {
			t.Errorf("the phase's history is %v: a message of the store the setting named before was applied", got)
		}
		if held := rig.logRecords(heldLine); len(held) != 0 {
			t.Errorf("the messages sent back = %v, want none: no message holds the read", held)
		}
	})
}

func TestAMessageOfTheStoreASettingNamedBeforeCallsForNoReadBeforeTheOwedReadIsDue(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	named := newFakeDaemon(t, "")
	named.refuses(http.StatusServiceUnavailable)
	if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", named.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
		t.Fatalf("point INFRA at the named daemon: %v", err)
	}
	rig.wakeUp()
	rig.awaitWholeReads(2)
	if c := cursorOf(t, rig.database, "INFRA"); !slices.Equal(c.readReasons, []string{ReadReasonRetry}) || c.stateID != nil || c.readHolder != nil ||
		c.previousStateID == nil || *c.previousStateID != rigStateID {
		t.Fatalf("INFRA's cursor after the failed starting read is %s, want the read owed for retry, no store, no holder and the store %s recorded", c, rigStateID)
	}

	rig.clock.advance(ReadRetryAfter - 10*time.Second)
	rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "merging")))
	rig.settled()
	rig.drained("INFRA")
	if served := named.served(); served != 1 {
		t.Errorf("the named daemon served %d reads, want its failed starting read alone: the message of the store the setting named before called for a read that was not due", served)
	}
	if c := cursorOf(t, rig.database, "INFRA"); !slices.Equal(c.readReasons, []string{ReadReasonRetry}) || c.readHolder != nil || c.readHolds != 0 {
		t.Errorf("INFRA's cursor is %s, want the read still owed for retry and no holder", c)
	}
	if held := rig.logRecords(heldLine); len(held) != 0 {
		t.Errorf("the messages sent back = %v, want none: the message of the store the setting named before holds no read", held)
	}
	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); slices.Contains(got, `"merging"`) {
		t.Errorf("the phase's history is %v: the message of the store the setting named before was applied", got)
	}
	if drops := rig.awaitLogRecords(forgottenLine, 1); len(drops) != 1 || drops[0]["stateId"] != rigStateID || drops[0]["seq"] != float64(11) {
		t.Errorf("the drops logged = %v, want one, of the message at 11 in the store %s", drops, rigStateID)
	}
}

func TestAWriteOfTheSameURLDeletesTheHeldPartsOfASplitTransaction(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		writeRead int
		reasons   []string
	}{
		{"the write's read holds the transaction", 12, []string{ReadReasonStart, ReadReasonStart}},
		{"the write's read is older than the transaction", 10, []string{ReadReasonStart, ReadReasonStart, ReadReasonGap}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIntakeRig(t)
			daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
			seedLegionProject(t, rig.database, "INFRA", daemon.URL)
			rig.start()
			rig.awaitStartingRead("INFRA")

			at := time.Now().UTC().Truncate(time.Microsecond)
			rig.publishIn("INFRA", rig.run, rigStateID, at, true, change(11, "INFRA-1", moved("phase", "merging")))
			rig.settled()
			if held := heldPartCount(t, rig.database, "INFRA"); held != 1 {
				t.Fatalf("%d parts held after the first part, want 1", held)
			}
			daemon.serves(daemonState("INFRA", tc.writeRead, inPhase("implementing")))
			if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", daemon.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
				t.Fatalf("write INFRA's setting again: %v", err)
			}
			if held := heldPartCount(t, rig.database, "INFRA"); held != 0 {
				t.Fatalf("%d parts held after the write of the same URL, want none", held)
			}
			rig.wakeUp()
			rig.awaitWholeReads(2)

			rig.clock.advance(ReadRetryAfter + time.Second)
			daemon.serves(daemonState("INFRA", 12, inPhase("implementing")))
			rig.publishIn("INFRA", rig.run, rigStateID, at, false, change(12, "INFRA-1", claimMoved("tester", "working")))
			rig.settled()
			if reasons := rig.wholeReadReasons("INFRA"); !slices.Equal(reasons, tc.reasons) {
				t.Errorf("INFRA's whole reads %v, want %v", reasons, tc.reasons)
			}
			if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); slices.Contains(got, `"merging"`) {
				t.Errorf("the phase's history is %v: the first part was applied", got)
			}
			if claim, written := currentValues(t, rig.database, "INFRA")["INFRA-1/claim.tester"]; written {
				t.Errorf("the tester's claim is %s: the last part was applied", claim)
			}
			requireLastSeq(t, rig.database, "INFRA", 12)
			if held := heldPartCount(t, rig.database, "INFRA"); held != 0 {
				t.Errorf("%d parts held after the last part, want none", held)
			}
		})
	}
}

func TestAWriteOfTheSameURLWhileAReadOfItIsInFlightTakesThatReadAsItsStartingPoint(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")

	release := daemon.holds(t)
	daemon.serves(daemonState("INFRA", 12, inPhase("testing")))
	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "testing")))
	rig.waitFor(func() bool { return daemon.served() >= 2 }, func() string {
		return "INFRA's gap read never began"
	})
	if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", daemon.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
		t.Fatalf("write INFRA's setting again with its own URL: %v", err)
	}
	wrote := rig.clock.Now()
	if c := cursorOf(t, rig.database, "INFRA"); c.stateURL != "" || c.lastSeq != nil || c.stateID != nil || c.readOwed || c.readHolder != nil {
		t.Fatalf("INFRA's cursor after the write of its own URL during the gap read is %s, want it reset: following no daemon, no sequence, no store, nothing owed and no holder", c)
	}
	rig.wakeUp()
	testwait.Until(t, "the intake to handle the write's wake, or INFRA's daemon to serve a read beside the gap read", func() (string, bool) {
		sent, handled := rig.wakes()
		served := daemon.served()
		return fmt.Sprintf("%d wakes sent, %d handled, %d reads served", sent, handled, served), handled >= sent || served > 2
	})
	if served := daemon.served(); served != 2 {
		t.Fatalf("INFRA's daemon served %d reads while the gap read was in flight, want that read alone: the write's wake read beside it", served)
	}
	release()
	rig.settled()

	reads := wholeReadsOf(t, rig.database, "INFRA")
	if len(reads) != 2 {
		t.Fatalf("INFRA's whole reads are %v, want the starting read and the gap read", reads)
	}
	requireWholeRead(t, reads[1], ReadReasonGap, true)
	if started := lastReadStartedAt(t, rig, "INFRA"); !started.Before(wrote) {
		t.Errorf("INFRA's newest whole read began at %s on the intake's clock, want before the write at %s: the gap read answers the write", started, wrote)
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.stateURL != daemon.URL || c.stateID == nil || *c.stateID != rigStateID || c.lastSeq == nil || *c.lastSeq != 12 ||
		c.readOwed || c.readHolder != nil || c.readHolds != 0 {
		t.Errorf("INFRA's cursor after the gap read is %s, want it following %s in the store %s at the read's 12, with nothing owed and no holder", c, daemon.URL, rigStateID)
	}
	rig.drained("INFRA")
	if served, deferred := daemon.served(), rig.clock.deferredCalls(); served != 2 || deferred != 0 {
		t.Errorf("after the gap read INFRA's daemon served %d reads and the intake deferred %d calls, want 2 and none: the write's wake read the daemon or deferred a call", served, deferred)
	}
	rig.clock.advance(ReadRetryAfter + time.Second)
	if deferred, made := rig.clock.deferrals(); deferred != 0 || made != 0 {
		t.Errorf("the intake deferred %d calls and made %d of them, want none", deferred, made)
	}

	rig.publish("INFRA", change(13, "INFRA-1", moved("phase", "reviewing")))
	rig.settled()
	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); !slices.Equal(got, []string{`"planning"`, `"testing"`, `"reviewing"`}) {
		t.Errorf("the phase's history is %v, want the starting read's planning, the gap read's testing and the event's reviewing", got)
	}
	requireLastSeq(t, rig.database, "INFRA", 13)
	if served := daemon.served(); served != 2 {
		t.Errorf("INFRA's daemon served %d reads, want the starting read and the gap read: the event past the read's snapshot made a read", served)
	}
}

func TestASettingDeletedDuringAHoldDropsTheHeldMessage(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")

	daemon.refuses(http.StatusServiceUnavailable)
	rig.clock.jumps(ReadRetryAfter - holdAtLeast)
	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "merging")))
	holder := rig.lastStreamSeq()
	rig.waitFor(func() bool { return len(rig.logRecords(heldLine)) >= 1 }, func() string {
		return "the gap's message never went back to the stream holding INFRA's read"
	})
	started := lastReadStartedAt(t, rig, "INFRA")
	if deleted, err := DeleteSettings(t.Context(), rig.database.Pool, "INFRA"); err != nil || !deleted {
		t.Fatalf("delete INFRA's setting: deleted %v, %v", deleted, err)
	}
	deletedAt, atDelete := time.Now(), len(rig.logRecords(heldLine))
	deliveredAtDelete := rig.consumerInfo().Delivered.Consumer
	if !rig.runUntil(rig.finishedThrough(holder), stateMaxHolds*holdAtLeast) {
		t.Fatalf("the held message is not finished after the delete of INFRA's setting: %+v", rig.consumerInfo())
	}
	rig.clock.jumps(0)
	if took := time.Since(deletedAt); took >= 5*time.Second {
		t.Errorf("the held message was finished %s after the delete, want less than 5 s: its next delivery after the delete", took.Round(time.Millisecond))
	}
	if delivered := rig.consumerInfo().Delivered.Consumer - deliveredAtDelete; delivered != 1 {
		t.Errorf("the durable delivered the held message %d times after the delete, want once: the drop came at its next delivery", delivered)
	}
	if after := len(rig.heldValues(holder, "handBack")) - atDelete; after > 1 {
		t.Errorf("the held message went back %d more times after the delete, want at most the one in flight at the delete", after)
	}
	if drops := rig.awaitLogRecords(droppedLine, 1); drops[0]["project"] != "INFRA" {
		t.Errorf("the drops logged = %v, want one naming INFRA", drops)
	}
	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); slices.Contains(got, `"merging"`) {
		t.Errorf("the phase's history is %v: the held message was applied", got)
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.stateURL != "" || c.readOwed || c.readHolder != nil || c.readHolds != 0 ||
		!slices.Equal(c.releasedHolders, []int64{int64(holder)}) {
		t.Errorf("INFRA's cursor after the delete of its setting is %s, want it kept and reset: following no daemon, nothing owed, no holder and no hand-back counted, with the held message's stream sequence %d recorded as released", c, holder)
	}
	if after := lastReadStartedAt(t, rig, "INFRA"); after.Before(started) {
		t.Errorf("the start of INFRA's newest whole read is %s after the delete of its setting, want the %s it had before the delete, or a later one", after, started)
	}
	if parts := heldPartCount(t, rig.database, "INFRA"); parts != 0 {
		t.Errorf("%d parts held after the delete of INFRA's setting, want none", parts)
	}
}

func TestAWriteOfTheSameURLKeepsTheHoldAndAWriteOfAnotherURLRecordsItsRelease(t *testing.T) {
	t.Parallel()
	const settingURL, anotherURL = "http://127.0.0.1:1", "http://another-daemon.example"
	for _, tc := range []struct {
		name    string
		follows string
		reason  string
	}{
		{name: "a cursor that follows the setting's URL", follows: settingURL, reason: ReadReasonRetry},
		{name: "a cursor that follows no daemon yet", follows: "", reason: ReadReasonStart},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database, _ := configured(t, settingURL)
			columns := func() string {
				t.Helper()
				var row string
				if err := database.Pool.QueryRow(t.Context(), `select to_jsonb(c)::text from legion_event_cursors c where project = 'INFRA'`).Scan(&row); err != nil {
					t.Fatalf("read INFRA's cursor: %v", err)
				}
				return row
			}
			held := func() string {
				t.Helper()
				if _, err := database.Pool.Exec(t.Context(), `delete from legion_event_cursors where project = 'INFRA'`); err != nil {
					t.Fatalf("delete INFRA's cursor: %v", err)
				}
				if _, err := database.Pool.Exec(t.Context(), `
					insert into legion_event_cursors (project, state_url, read_reasons, last_read_started_at, read_holder, read_holds,
						skipped_state_ids, skipped_seqs)
					values ('INFRA', $1, array[$2], now() - interval '10 seconds', 42, 3, array[$3], '{12}')
				`, tc.follows, tc.reason, rigStateID); err != nil {
					t.Fatalf("write INFRA's cursor: %v", err)
				}
				if _, err := database.Pool.Exec(t.Context(), `
					insert into legion_event_parts (project, first_seq, last_seq, run, state_id, at, bytes, events)
					values ('INFRA', 11, 11, $1, $2, now(), 2, '[]')
				`, rigRun, rigStateID); err != nil {
					t.Fatalf("hold a part of INFRA's: %v", err)
				}
				return columns()
			}
			write := func(stateURL string) {
				t.Helper()
				if _, err := PutSettings(t.Context(), database.Pool, "INFRA", stateURL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
					t.Fatalf("write INFRA's setting naming %s: %v", stateURL, err)
				}
			}

			before := held()
			write(settingURL)
			if after := columns(); after != before {
				t.Errorf("INFRA's cursor after a write of the setting's own URL is %s, want it as it was, %s: the holder 42, its 3 hand-backs, the reason %s and the skipped sequence", after, before, tc.reason)
			}
			if parts := heldPartCount(t, database, "INFRA"); parts != 1 {
				t.Errorf("%d parts held after a write of the setting's own URL, want the one held before it", parts)
			}

			held()
			write(anotherURL)
			c := cursorOf(t, database, "INFRA")
			if c.readOwed || c.readHolder != nil || c.readHolds != 0 || !slices.Equal(c.releasedHolders, []int64{42}) {
				t.Errorf("INFRA's cursor after a write of another URL is %s, want it reset, nothing owed, no holder and no hand-back counted, with 42 recorded as released", c)
			}
			if parts := heldPartCount(t, database, "INFRA"); parts != 0 {
				t.Errorf("%d parts held after a write of another URL, want none", parts)
			}
		})
	}
}

func TestTheReleasedHoldersKeepTheNewestEight(t *testing.T) {
	t.Parallel()
	const settingURL, anotherURL, thirdURL = "http://127.0.0.1:1", "http://another-daemon.example", "http://third-daemon.example"
	const holder = 109
	database, _ := configured(t, settingURL)
	released := []int64{101, 102, 103, 104, 105, 106, 107, 108}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into legion_event_cursors (project, state_url, read_reasons, last_read_started_at, read_holder, read_holds, released_holders)
		values ('INFRA', $1, '{retry}', now() - interval '10 seconds', $2, 2, $3)
	`, settingURL, holder, released); err != nil {
		t.Fatalf("write INFRA's cursor: %v", err)
	}
	write := func(stateURL string) {
		t.Helper()
		if _, err := PutSettings(t.Context(), database.Pool, "INFRA", stateURL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
			t.Fatalf("write INFRA's setting naming %s: %v", stateURL, err)
		}
	}

	write(anotherURL)
	want := []int64{102, 103, 104, 105, 106, 107, 108, 109}
	if c := cursorOf(t, database, "INFRA"); !slices.Equal(c.releasedHolders, want) || c.readHolder != nil || c.readHolds != 0 || c.readOwed {
		t.Errorf("INFRA's cursor after a ninth write of another URL that found a holder is %s, want %v recorded as released: the newest 8, the oldest, 101, dropped and the holder 109 last; and no holder, no hand-back counted and nothing owed",
			c, want)
	}
	write(thirdURL)
	if c := cursorOf(t, database, "INFRA"); !slices.Equal(c.releasedHolders, want) {
		t.Errorf("INFRA's cursor after a write of a third URL that found no holder is %s, want the %v recorded before it kept", c, want)
	}
}

func TestTwoFirstWritesOfOneURLTakeTurnsAndTheSecondKeepsTheHold(t *testing.T) {
	t.Parallel()
	const settingURL = "http://127.0.0.1:1"
	database, _ := configured(t, settingURL)
	seedProject(t, database, "LINUX")
	first, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("open the first write's transaction: %v", err)
	}
	defer func() { _ = first.Rollback(context.Background()) }()
	if _, err := first.Exec(t.Context(), `
		insert into legion_settings (project, state_url, created_by) values ('LINUX', $1, '{"kind":"user","id":"alice@example.com"}')
	`, settingURL); err != nil {
		t.Fatalf("write LINUX's first setting: %v", err)
	}
	if _, err := first.Exec(t.Context(), `
		insert into legion_event_cursors (project, state_url, read_reasons, read_holder, read_holds) values ('LINUX', '', '{start}', 42, 3)
	`); err != nil {
		t.Fatalf("write LINUX's cursor: %v", err)
	}

	second := make(chan error, 1)
	writing := storetest.NewRunningStatements(settingInsert)
	secondPool := storetest.Traced(t, database.Pool, writing, nil)
	go func() {
		_, err := PutSettings(context.Background(), secondPool, "LINUX", settingURL, model.Actor{Kind: "user", ID: "bob@example.com"})
		second <- err
	}()
	if _, err, early := storetest.WaitForRunningQueuedBehind(t, first, writing, second); early {
		t.Fatalf("the second write of LINUX's setting ended (%v) while the first was open; want it to wait for the first", err)
	}
	if err := first.Commit(t.Context()); err != nil {
		t.Fatalf("commit the first write: %v", err)
	}
	if err := <-second; err != nil {
		t.Fatalf("write LINUX's setting a second time with the same URL: %v", err)
	}
	if c := cursorOf(t, database, "LINUX"); c.stateURL != "" || c.readHolder == nil || *c.readHolder != 42 || c.readHolds != 3 ||
		!slices.Equal(c.readReasons, []string{ReadReasonStart}) || len(c.releasedHolders) != 0 {
		t.Errorf("LINUX's cursor after the second write of the URL the first wrote is %s, want it as the first left it: following no daemon yet, the starting read owed and held by 42, gone back 3 times, and no release recorded", c)
	}
}

const settingInsert = "insert into legion_settings (project, state_url, created_by, updated_at)"

func daemonStateIn(project string, stateSeq int, issues, store, run string) string {
	return strings.Replace(strings.Replace(daemonState(project, stateSeq, issues), rigStateID, store, 1), rigRun, run, 1)
}

func inPhase(phase string) string {
	return strings.Replace(planning("INFRA"), `"planning"`, fmt.Sprintf("%q", phase), 1)
}

func (r *intakeRig) pointAt(daemon *fakeDaemon, reads int) {
	r.t.Helper()
	if _, err := PutSettings(r.t.Context(), r.database.Pool, "INFRA", daemon.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
		r.t.Fatalf("point INFRA at %s: %v", daemon.URL, err)
	}
	r.wakeUp()
	r.awaitWholeReads(reads)
	r.clock.advance(ReadRetryAfter + time.Second)
}
