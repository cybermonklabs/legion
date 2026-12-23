package legion

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestATakeOverDuringAHeldReadThatTimesOutKeepsTheFloorAboutElevenMinutes(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		takeOvers []int
	}{
		{"one take-over", []int{4}},
		{"two take-overs", []int{3, 6}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			const failures = stateMaxHolds + 1
			rig := newIntakeRig(t)
			daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
			seedLegionProject(t, rig.database, "INFRA", daemon.URL)
			rig.start()
			rig.awaitStartingRead("INFRA")

			daemon.stalls(func() { rig.clock.advance(RequestTimeout) })
			from := rig.clock.Now()
			rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "merging")))
			holder := rig.lastStreamSeq()
			var before []int
			for _, at := range test.takeOvers {
				rig.withhold(at)
				if !rig.runUntil(func() bool { return len(rig.logRecords(heldLine)) >= at }, time.Minute, time.Minute) {
					t.Fatalf("the message went back %d times, want %d before take-over %d", len(rig.logRecords(heldLine)), at, len(before)+1)
				}
				rig.stop()
				before = append(before, len(rig.logRecords(heldLine)))
				rig.start()
			}

			var info *natsgo.ConsumerInfo
			if !rig.runUntil(func() bool {
				info = rig.consumerInfo()
				return info.AckFloor.Stream >= holder && info.NumAckPending == 0 && info.NumPending == 0
			}, 2*time.Minute, 2*time.Minute) {
				t.Fatalf("the message that holds INFRA's read is not acknowledged after %d hand-backs, %v of them before each take-over: %+v",
					len(rig.logRecords(heldLine)), before, info)
			}
			held := rig.clock.Now().Sub(from)
			if got := rig.heldValues(holder, "handBack"); len(got) != stateMaxHolds {
				t.Errorf("the message went back %d times in all, %v of them before each take-over, want %d", len(got), before, stateMaxHolds)
			}
			reads := time.Duration(failures) * RequestTimeout
			if held >= reads+time.Minute {
				t.Errorf("on the intake's clock the message held the ack floor for %s across %d take-overs, want less than the %s of its %d reads and a minute: INFRA's daemon served %d reads that timed out, %d more than the message's own; each take-over's read of the owed project ran ahead of the held message's redelivery",
					held.Round(time.Second), len(test.takeOvers), reads, failures, daemon.served()-1, daemon.served()-1-failures)
			}
			rig.requireReadsServed("INFRA", daemon)
		})
	}
}

func TestASettingWrittenDuringAHeldReadThatTimesOutKeepsTheFloorAboutElevenMinutes(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		writes  []int
		another bool
	}{
		{"the same daemon", []int{4}, false},
		{"the same daemon three times", []int{2, 4, 6}, false},
		{"another daemon that does not answer", []int{4}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			const failures = stateMaxHolds + 1
			const within = 10 * time.Second
			rig := newIntakeRig(t)
			daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
			seedLegionProject(t, rig.database, "INFRA", daemon.URL)
			rig.start()
			rig.awaitStartingRead("INFRA")

			stall := func() { rig.clock.advance(RequestTimeout) }
			daemon.stalls(stall)
			from := rig.clock.Now()
			rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "merging")))
			holder := rig.lastStreamSeq()
			named := daemon
			if test.another {
				named = newFakeDaemon(t, "")
				named.stalls(stall)
			}
			var wroteAt, end time.Time
			var atWrite int
			for i, at := range test.writes {
				withheld := rig.withhold(at)
				if !rig.runUntil(func() bool { return len(rig.logRecords(heldLine)) >= at }, time.Minute, time.Minute) {
					t.Fatalf("the message went back %d times, want %d before write %d of the setting", len(rig.logRecords(heldLine)), at, i+1)
				}
				atWrite, wroteAt = len(rig.logRecords(heldLine)), time.Now()
				if _, err := PutSettings(context.Background(), rig.database.Pool, "INFRA", named.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
					t.Fatalf("write INFRA's setting again: %v", err)
				}
				rig.wakeUp()
				end = time.Now().Add(within)
				rig.wakeLanded("INFRA")
				withheld.release()
			}

			var info *natsgo.ConsumerInfo
			acknowledged := func() bool {
				info = rig.consumerInfo()
				return info.AckFloor.Stream >= holder && info.NumAckPending == 0 && info.NumPending == 0
			}
			if test.another {
				last := test.writes[len(test.writes)-1]
				line := rig.logRecords(heldLine)[last-1]
				if delay, _ := line["delay"].(float64); time.Duration(delay) != holdAtLeast {
					t.Errorf("hand-back %d of the message, which the write that named another daemon came at, is %s long, want holdAtLeast (%s), as every hand-back after a stalled read: %v",
						last, time.Duration(delay), holdAtLeast, line)
				}
				late := !time.Now().Before(end)
				if finished := rig.runUntil(acknowledged, within, time.Until(end)); late || !finished {
					t.Fatalf("the message of the daemon the setting named before was not finished within %s of the write that named another daemon, %d hand-backs in all, %d at the write: %+v",
						within, len(rig.logRecords(heldLine)), atWrite, info)
				}
				if after := len(rig.heldValues(holder, "handBack")) - atWrite; after > 1 {
					t.Errorf("the message of the daemon the setting named before went back %d more times after the write that named another daemon, want at most the one in flight at the write", after)
				}
				if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); slices.Contains(got, `"merging"`) {
					t.Errorf("the phase's history is %v: the message of the daemon the setting named before was applied", got)
				}
				if named.served() < 1 {
					t.Errorf("the daemon the setting names was never read")
				}
				rig.requireReadsServed("INFRA", daemon, named)
				t.Logf("finished %s after the write, %d hand-backs in all", time.Since(wroteAt).Round(time.Millisecond), len(rig.logRecords(heldLine)))
				return
			}
			if !rig.runUntil(acknowledged, 2*time.Minute, 2*time.Minute) {
				t.Fatalf("the message that holds INFRA's read is not acknowledged after %d hand-backs: %+v", len(rig.logRecords(heldLine)), info)
			}
			held := rig.clock.Now().Sub(from)
			handBacks := rig.heldValues(holder, "handBack")
			reads := time.Duration(failures) * RequestTimeout
			if len(handBacks) > stateMaxHolds || held >= reads+time.Minute {
				t.Errorf("the message went back %d times, counted %v, and held the ack floor for %s on the intake's clock across %d write(s) of the setting, want at most %d hand-backs and less than %s, its %d reads and a minute: each write's read joins the held read",
					len(handBacks), handBacks, held.Round(time.Second), len(test.writes), stateMaxHolds, reads+time.Minute, failures)
			}
			rig.requireReadsServed("INFRA", daemon)
		})
	}
}

func startingReadHeld(t *testing.T, left time.Duration) (rig *intakeRig, daemon *fakeDaemon, holder uint64, from, due time.Time, first *withheldHandBack) {
	t.Helper()
	rig = newIntakeRig(t)
	daemon = newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitWholeReads(1)
	requireWholeRead(t, wholeReadsOf(t, rig.database, "INFRA")[0], ReadReasonStart, true)
	due = lastReadStartedAt(t, rig, "INFRA").Add(ReadRetryAfter)

	if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", daemon.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
		t.Fatalf("write INFRA's setting again with its own URL: %v", err)
	}
	rig.wakeUp()
	if c := cursorOf(t, rig.database, "INFRA"); c.lastSeq != nil || c.stateID != nil || c.readOwed || c.readHolder != nil {
		t.Fatalf("INFRA's cursor after a write of its own URL that found no holder is %s, want it reset: no sequence, no store, nothing owed and no holder", c)
	}
	rig.awaitDeferredCalls(1, "the wake of the write of INFRA's own URL")
	if deferred := rig.clock.deferredCalls(); deferred != 1 {
		t.Fatalf("the intake deferred %d calls by the write of INFRA's own URL, want the one call of its wake: the take-over found the starting read due", deferred)
	}

	daemon.stalls(func() { rig.clock.advance(RequestTimeout) })
	rig.clock.advance(due.Add(-left).Sub(rig.clock.Now()))
	from = rig.clock.Now()
	holder = rig.lastStreamSeq() + 1
	first = rig.withholdOf(holder)
	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "merging")))
	held := rig.awaitLogRecords(heldLine, 1)[0]
	if delay, _ := held["delay"].(float64); held["streamSeq"] != float64(holder) || held["reason"] != ReadReasonStart || held["handBack"] != float64(1) ||
		time.Duration(delay) > left || time.Duration(delay) < left-5*time.Second {
		t.Fatalf("the message sent back = %v, want the message at 12 (stream sequence %d) holding the starting read once, for the %s or so left of the minute", held, holder, left)
	}
	if !requireStartingReadHeld(t, rig, holder, 1, "its message held the starting read") {
		t.FailNow()
	}
	return rig, daemon, holder, from, due, first
}

func requireStartingReadHeld(t *testing.T, rig *intakeRig, holder uint64, holds int, after string) bool {
	t.Helper()
	c := cursorOf(t, rig.database, "INFRA")
	if c.stateURL != "" || c.readHolder == nil || *c.readHolder != int64(holder) || c.readHolds != holds ||
		!slices.Equal(c.readReasons, []string{ReadReasonStart}) || c.lastSeq != nil || c.stateID != nil {
		t.Errorf("INFRA's cursor after %s is %s, want it to follow no daemon yet, owe the starting read alone and name the message at stream sequence %d as its holder, gone back %d times",
			after, c, holder, holds)
		return false
	}
	return true
}

func TestASettingWrittenWhileAMessageHoldsTheStartingReadKeepsTheFloorAboutElevenMinutes(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		early bool
		later []int
	}{
		{"once while the starting read is held", false, nil},
		{"twice while the starting read is held and twice after it was made", true, []int{4, 6}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			const left = 10 * time.Second
			rig, daemon, holder, from, due, first := startingReadHeld(t, left)
			write := func() {
				t.Helper()
				if _, err := PutSettings(context.Background(), rig.database.Pool, "INFRA", daemon.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
					t.Fatalf("write INFRA's setting again with its own URL: %v", err)
				}
			}
			if test.early {
				write()
				requireStartingReadHeld(t, rig, holder, 1, "a write of its own URL before the starting read was due")
				rig.wakeUp()
				rig.wakeLanded("INFRA")
				if deferred := rig.clock.deferredCalls(); deferred != 1 {
					t.Errorf("the intake deferred %d calls by the write before the starting read was due, want the one of startingReadHeld's write: the write's wake deferred a call while the message held the starting read", deferred)
				}
			}
			rig.clock.advance(due.Add(time.Second).Sub(rig.clock.Now()))
			write()
			requireStartingReadHeld(t, rig, holder, 1, "a write of its own URL once the starting read was due")
			rig.wakeUp()
			rig.wakeLanded("INFRA")
			first.release()
			for i, at := range test.later {
				if !rig.runUntil(func() bool { return len(rig.logRecords(heldLine)) >= at }, time.Minute, time.Minute) {
					t.Fatalf("the message went back %d times, want %d before write %d after the starting read was made", len(rig.logRecords(heldLine)), at, i+1)
				}
				write()
				if c := cursorOf(t, rig.database, "INFRA"); c.readHolder == nil || *c.readHolder != int64(holder) || c.readHolds < at {
					t.Errorf("INFRA's cursor after write %d of its own URL after the starting read was made is %s, want the message at stream sequence %d still its holder, gone back %d times at the least",
						i+1, c, holder, at)
				}
				rig.wakeUp()
			}

			requireHoldEndedWithinElevenMinutes(t, rig, holder, from, "no write of the same URL starts the count again")
			if served := daemon.served(); served != 1+stateMaxHolds {
				t.Errorf("INFRA's daemon served %d reads, want the good starting read and the message's %d: a wake read while the message held the starting read",
					served, stateMaxHolds)
			}
			if deferred := rig.clock.deferredCalls(); deferred != 1 {
				t.Errorf("the intake deferred %d calls, want the one of startingReadHeld's write: a write while the message held the starting read deferred a call", deferred)
			}
			rig.requireReadsServed("INFRA", daemon)
		})
	}
}

func TestATakeOverWhileAMessageHoldsTheStartingReadKeepsTheFloorAboutElevenMinutes(t *testing.T) {
	t.Parallel()
	const left, clamp = 10 * time.Second, 5 * time.Second
	rig, daemon, holder, from, due, _ := startingReadHeld(t, left)

	rig.stop()
	rig.clock.advance(due.Add(time.Second).Sub(rig.clock.Now()))
	lock, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("open the transaction that locks legion_settings: %v", err)
	}
	defer func() { _ = lock.Rollback(context.Background()) }()
	if _, err := lock.Exec(t.Context(), `lock table legion_settings in access exclusive mode`); err != nil {
		t.Fatalf("lock legion_settings: %v", err)
	}
	away := len(rig.logRecords(heldLine))
	clamped := rig.withholdOf(holder)
	var back atomic.Bool
	rig.startOn(func() time.Time {
		now := rig.clock.Now()
		if !back.Load() && len(rig.logRecords(heldLine)) == away {
			if still := due.Add(-clamp); now.After(still) {
				return still
			}
			return now
		}
		back.Store(true)
		return now
	})
	var readers, lister int
	rig.waitFor(10*time.Second, func() bool {
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select count(*) filter (where mode = 'RowShareLock'), count(*) filter (where mode = 'AccessShareLock')
			from pg_locks
			where relation = 'legion_settings'::regclass and not granted
				and database = (select oid from pg_database where datname = current_database())
		`).Scan(&readers, &lister); err != nil {
			t.Fatalf("read the waits on legion_settings: %v", err)
		}
		return readers >= 1 && lister >= 1
	}, func() string {
		return fmt.Sprintf("%d statements wait for legion_settings for share and %d to read it, want the redelivery's and the take-over's settings read", readers, lister)
	})
	before := daemon.served()
	if err := lock.Commit(t.Context()); err != nil {
		t.Fatalf("let legion_settings go: %v", err)
	}

	held := rig.awaitLogRecords(heldLine, away+1)[away]
	if delay, _ := held["delay"].(float64); held["streamSeq"] != float64(holder) || held["reason"] != ReadReasonStart || held["handBack"] != float64(2) ||
		time.Duration(delay) != clamp {
		t.Fatalf("the take-over's redelivery went back as %v, want the message at stream sequence %d holding the starting read for its second hand-back, for %s", held, holder, clamp)
	}
	rig.drained(settingsKey)
	rig.drained("INFRA")
	if served := daemon.served(); served != before {
		t.Errorf("INFRA's daemon served %d reads from the take-over on, before the message came back from its hand-back of %s: the take-over's starting point read while the message held the starting read",
			served-before, clamp)
	}
	clamped.release()

	requireHoldEndedWithinElevenMinutes(t, rig, holder, from, "no take-over starts the count again")
	if served := daemon.served(); served != stateMaxHolds {
		t.Errorf("INFRA's daemon served %d reads, want the good starting read and the message's %d: the take-over's starting point read while the message held the starting read",
			served, stateMaxHolds-1)
	}
	if deferred := rig.clock.deferredCalls(); deferred != 1 {
		t.Errorf("the intake deferred %d calls, want the one of startingReadHeld's write: the take-over's starting point deferred a call while the message held the starting read", deferred)
	}
	rig.requireReadsServed("INFRA", daemon)
}

func TestATakeOverWhileAMessageHoldsTheStartingReadBeforeItIsDueDefersNoCall(t *testing.T) {
	t.Parallel()
	const left = 45 * time.Second
	rig, _, holder, _, _, _ := startingReadHeld(t, left)

	rig.stop()
	away := len(rig.logRecords(heldLine))
	rig.start()
	held := rig.awaitLogRecords(heldLine, away+1)[away]
	if held["streamSeq"] != float64(holder) || held["reason"] != ReadReasonStart || held["handBack"] != float64(2) {
		t.Fatalf("the take-over's redelivery went back as %v, want the message at stream sequence %d holding the starting read for its second hand-back", held, holder)
	}
	rig.drained("INFRA")
	if deferred := rig.clock.deferredCalls(); deferred != 1 {
		t.Errorf("the intake deferred %d calls, want the one of startingReadHeld's write: the take-over's starting point deferred a call while the message held the starting read", deferred)
	}
	requireStartingReadHeld(t, rig, holder, 2, "the take-over")
}

func requireHoldEndedWithinElevenMinutes(t *testing.T, rig *intakeRig, holder uint64, from time.Time, why string) {
	t.Helper()
	var info *natsgo.ConsumerInfo
	if !rig.runUntil(func() bool {
		info = rig.consumerInfo()
		return info.AckFloor.Stream >= holder && info.NumAckPending == 0 && info.NumPending == 0
	}, 2*time.Minute, 2*time.Minute) {
		t.Fatalf("the message that holds INFRA's read is not acknowledged after %d hand-backs: %+v", len(rig.logRecords(heldLine)), info)
	}
	held := rig.clock.Now().Sub(from)
	if got := rig.heldValues(holder, "handBack"); !slices.Equal(got, oneTo(stateMaxHolds)) {
		t.Errorf("the cursor counted the hand-backs %v, want %v: %s", got, oneTo(stateMaxHolds), why)
	}
	reads := time.Duration(stateMaxHolds+1) * RequestTimeout
	if held >= reads+time.Minute {
		t.Errorf("on the intake's clock the message held the ack floor for %s, want less than %s, its %d reads and a minute",
			held.Round(time.Second), reads+time.Minute, stateMaxHolds+1)
	}
}

func TestAReadCutShortByAStopKeepsItsStart(t *testing.T) {
	t.Parallel()
	const left = 5 * time.Second
	rig := newIntakeRig(t)
	rig.stopBudget = 200 * time.Millisecond
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	first := lastReadStartedAt(t, rig, "INFRA")

	release := daemon.holds(t)
	from := rig.clock.Now()
	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "testing")))
	holder := rig.lastStreamSeq()
	rig.waitFor(20*time.Second, func() bool { return daemon.served() >= 2 }, func() string {
		return "INFRA's message at 12 never made the gap read"
	})
	to := rig.clock.Now()
	rig.stop()

	if reads := wholeReadsOf(t, rig.database, "INFRA"); len(reads) != 1 {
		t.Fatalf("INFRA's whole reads after the stop are %v, want the starting read alone: the stop cut the gap read short", reads)
	}
	cut := lastReadStartedAt(t, rig, "INFRA")
	if cut.Before(from) || cut.After(to) {
		t.Errorf("after the stop INFRA's cursor keeps %s as the start of its newest whole read, want the start of the gap read the stop cut short, between %s and %s; the starting read began at %s",
			cut.Format(time.RFC3339Nano), from.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano), first.Format(time.RFC3339Nano))
		cut = from
	}

	daemon.serves(daemonState("INFRA", 12, inPhase("testing")))
	release()
	due := cut.Add(ReadRetryAfter)
	rig.clock.advance(due.Add(-left).Sub(rig.clock.Now()))
	rig.start()
	end := time.Now().Add(left + 15*time.Second)
	notReadAgain := func() string {
		return fmt.Sprintf("INFRA was not read again once the minute after the read the stop cut short ended: its cursor is %s", cursorOf(t, rig.database, "INFRA"))
	}
	readAgain := func() bool { return len(wholeReadsOf(t, rig.database, "INFRA")) >= 2 }
	var parked bool
	rig.waitFor(time.Until(end), func() bool {
		_, parked = rig.parked()[holder]
		return parked || readAgain()
	}, notReadAgain)
	if parked && !rig.runUntil(readAgain, left, time.Until(end)) {
		t.Fatal(notReadAgain())
	}
	requireWholeRead(t, wholeReadsOf(t, rig.database, "INFRA")[1], ReadReasonGap, true)
	if started := lastReadStartedAt(t, rig, "INFRA"); started.Before(due) {
		t.Errorf("the read after the take-over began %s after the read the stop cut short, on the intake's clock, want at least %s",
			started.Sub(cut), ReadRetryAfter)
	}
	rig.settled()
	if deferred := rig.clock.deferredCalls(); deferred != 0 {
		t.Errorf("the intake deferred %d calls, want none: the take-over owes no read", deferred)
	}
	rig.drained("INFRA")
	if served := daemon.served(); served != 3 {
		t.Errorf("INFRA's daemon served %d reads, want the starting read, the gap read the stop cut short and one read after the take-over", served)
	}
}

func TestASettingNamingAnotherDaemonFinishesTheOldDaemonsMessagesWithNoRead(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	rig.windowed(testwait.UntilGiveUp(t))
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")

	stall := func() { rig.clock.advance(RequestTimeout) }
	daemon.stalls(stall)
	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "merging")))
	holder := rig.lastStreamSeq()
	if !rig.runUntil(func() bool { return len(rig.logRecords(heldLine)) >= 2 }, 2*time.Minute, testwait.UntilGiveUp(t)) {
		t.Fatalf("the message went back %d times, want 2 before the write", len(rig.logRecords(heldLine)))
	}
	if delay, _ := rig.logRecords(heldLine)[1]["delay"].(float64); time.Duration(delay) != holdAtLeast {
		t.Errorf("the message's second hand-back, which the write naming another daemon comes at, is %s long, want holdAtLeast (%s): the read before it lasted RequestTimeout on the intake's clock, so the read is due again at once",
			time.Duration(delay), holdAtLeast)
	}
	named := newFakeDaemon(t, "")
	named.refuses(http.StatusServiceUnavailable)
	var lag func()
	lag = func() {
		stall()
		named.lagsNext(lag)
	}
	named.lagsNext(lag)
	answer := named.holds(t)
	// The message is held from its second hand-back, which the runUntil above stopped at, so no
	// delivery of it is under way at the write: each hand-back after this one came after the write.
	atWrite := rig.heldValues(holder, "delivery")
	if _, err := PutSettings(context.Background(), rig.database.Pool, "INFRA", named.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
		t.Fatalf("point INFRA at another daemon: %v", err)
	}
	rig.wakeUp()
	testwait.Until(t, "the old daemon's held message to wait on INFRA's runner behind the write's starting read, held at the new daemon's gate", func() (string, bool) {
		served, waiting := named.served(), rig.waitingOn("INFRA")
		return fmt.Sprintf("the new daemon served %d reads, %d messages wait on INFRA's runner", served, waiting), served == 1 && waiting == 1
	})
	answer()
	// The wait ends at the message's finish or at a hand-back of it after the write, whichever comes
	// first, so a product that hands it back once more is told from state, not by a wait that ends.
	testwait.Until(t, "the old daemon's held message to be finished, or to go back to the stream once more", func() (string, bool) {
		info, err := rig.durableInfoOn(rig.reading)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%+v", info), rig.finishedThrough(holder)() || len(rig.logRecords(heldLine)) > len(atWrite)
	})
	if got := rig.heldValues(holder, "delivery"); !slices.Equal(got, atWrite) {
		t.Fatalf("the old daemon's held message went back to the stream from deliveries %v after the write naming another daemon, want none: R3 finishes it at its next redelivery",
			got[len(atWrite):])
	}
	if served := named.served(); served != 1 {
		t.Errorf("the daemon the setting names served %d reads by the time the old daemon's message was finished, want 1, the write's own starting read: the old daemon's message made a read", served)
	}

	testwait.Until(t, "the new daemon's starting read to fail, owing INFRA's read for retry", func() (string, bool) {
		c, err := cursorOn(rig.reading, rig.database, "INFRA")
		if errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		if err != nil {
			return err.Error(), false
		}
		return c.String(), c.readOwed
	})
	if c := cursorOf(t, rig.database, "INFRA"); !slices.Equal(c.readReasons, []string{ReadReasonRetry}) || c.stateID != nil || c.readHolder != nil {
		t.Fatalf("INFRA's cursor after the new daemon's failed starting read is %s, want the read owed for retry, no store and no holder", c)
	}
	rig.clock.advance(ReadRetryAfter + time.Second)
	before := named.served()
	deferredBefore, madeBefore := rig.clock.deferrals()
	reads := len(wholeReadsOf(t, rig.database, "INFRA"))
	owed := named.holds(t)
	rig.publish("INFRA", change(13, "INFRA-1", moved("phase", "testing")))
	later := rig.lastStreamSeq()
	testwait.Until(t, "the later message of the old daemon's store to be finished, or to go back to the stream", func() (string, bool) {
		handedBack := slices.ContainsFunc(rig.logRecords(heldLine), func(line map[string]any) bool { return line["streamSeq"] == float64(later) })
		info, err := rig.durableInfoOn(rig.reading)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%+v", info), rig.finishedThrough(later)() || handedBack
	})
	if slices.ContainsFunc(rig.logRecords(heldLine), func(line map[string]any) bool { return line["streamSeq"] == float64(later) }) {
		t.Fatalf("the later message of the old daemon's store went back to the stream before it was finished, want it acknowledged at its first delivery: it waited on a read, or held one")
	}
	if recorded := wholeReadsOf(t, rig.database, "INFRA"); len(recorded) != reads {
		t.Errorf("INFRA's whole reads once the later message of the old daemon's store was acknowledged are %v, %d of them since its publish, want none while the read it calls for is held at the new daemon's gate: it waited for that read, or made it",
			recorded, len(recorded)-reads)
	}
	named.awaitServed(t, "the read the later message calls for to reach the new daemon, held at its gate", before+1)
	owed()
	testwait.Until(t, "the owed read the later message called for to be recorded", func() (string, bool) {
		recorded, err := wholeReadsOn(rig.reading, rig.database, "INFRA")
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprint(len(recorded)), len(recorded) > reads
	})
	rig.drained("INFRA")
	if deferred, made := rig.clock.deferrals(); deferred != deferredBefore || made != madeBefore {
		t.Errorf("the intake deferred %d calls and made %d of them by then, want %d and %d, as before the later message of the old daemon's store: a deferred call makes a read of its own",
			deferred, made, deferredBefore, madeBefore)
	}
	if served := named.served(); served != before+1 {
		t.Errorf("the daemon the setting names served %d reads after the later message of the old daemon's store, want %d: that message called for more than the one owed read", served, before+1)
	}
	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); slices.Contains(got, `"merging"`) || slices.Contains(got, `"testing"`) {
		t.Errorf("the phase's history is %v: a message of the daemon the setting named before was applied", got)
	}
	rig.requireReadsServed("INFRA", daemon, named)
}

func TestAnEventOfTheSameStoreDuringTheReadThatVerifiesANewURLIsApplied(t *testing.T) {
	t.Parallel()
	implementing := strings.Replace(planning("INFRA"), `"planning"`, `"implementing"`, 1)
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")

	relocated := newFakeDaemon(t, daemonState("INFRA", 11, implementing))
	release := relocated.holds(t)
	if _, err := PutSettings(context.Background(), rig.database.Pool, "INFRA", relocated.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
		t.Fatalf("point INFRA at the URL its daemon moved to: %v", err)
	}
	rig.wakeUp()
	rig.waitFor(20*time.Second, func() bool { return relocated.served() >= 1 }, func() string {
		return "the write's starting read of the URL the daemon moved to never began"
	})

	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "testing")))
	rig.waitFor(20*time.Second, func() bool { return rig.consumerInfo().NumPending == 0 }, func() string {
		return fmt.Sprintf("the message at 12 was not delivered while the read was held: %+v", rig.consumerInfo())
	})
	testwait.Until(t, "the message at 12 to wait on INFRA's runner behind the held read, or to be judged", func() (string, bool) {
		return rig.judgedOrWaiting("INFRA")
	})
	if waiting := rig.waitingOn("INFRA"); waiting != 1 {
		t.Errorf("%d messages wait on INFRA's runner behind the read of the URL the daemon moved to, want the message at 12: it was judged beside the runner while the read was in flight", waiting)
	}
	release()
	rig.awaitWholeReads(2)
	if c := cursorOf(t, rig.database, "INFRA"); c.stateID == nil || *c.stateID != rigStateID {
		t.Fatalf("control: INFRA's cursor after the read of the URL the daemon moved to is %s, want the store %s it serves", c, rigStateID)
	}

	rig.clock.advance(ReadRetryAfter + time.Second)
	if !rig.runUntil(func() bool {
		return slices.Contains(history(t, rig.database, "INFRA", "INFRA-1", FieldPhase), `"testing"`)
	}, ReadRetryAfter, 75*time.Second) {
		t.Errorf("75 s after the read that verified the store, with the project quiet, INFRA-1's phase history is %v and INFRA's cursor is %s: the event at 12, published past the read's snapshot while it was in flight, was never applied and nothing owes the read that would",
			history(t, rig.database, "INFRA", "INFRA-1", FieldPhase), cursorOf(t, rig.database, "INFRA"))
	}
}

func TestAStoreMarkedAsNoDaemonOfTheProjectIsFoundAgainWhenTheSettingsURLServesIt(t *testing.T) {
	t.Parallel()
	const bootRun = "5d2e8a1c-7b3f-4e9a-a6c0-1f8b4d2e7c93"
	rig := newIntakeRig(t)
	a := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", a.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	b := newFakeDaemon(t, "")
	b.refuses(http.StatusServiceUnavailable)
	rig.pointAt(b, 2)
	c := newFakeDaemon(t, daemonStateIn("INFRA", 5, inPhase("implementing"), cStore, cRun))
	rig.pointAt(c, 3)
	rig.publishIn("INFRA", bRun, bStore, time.Now().UTC().Truncate(time.Microsecond), false, change(20, "INFRA-1", moved("phase", "merging")))
	rig.settled()
	rig.waitFor(20*time.Second, func() bool { return slices.Equal(cursorOf(t, rig.database, "INFRA").foreignStateIDs, []string{bStore}) }, func() string {
		return fmt.Sprintf("control: B's store is not marked as no daemon of INFRA after B's message: INFRA's cursor is %s", cursorOf(t, rig.database, "INFRA"))
	})

	c.serves(daemonStateIn("INFRA", 40, inPhase("reviewing"), bStore, bootRun))
	rig.clock.advance(ReadRetryAfter + time.Second)
	rig.publishIn("INFRA", bootRun, bStore, time.Now().UTC().Truncate(time.Microsecond), false, booted(41, stateSchema, 2))
	rig.publishIn("INFRA", bootRun, bStore, time.Now().UTC().Truncate(time.Microsecond), false, change(42, "INFRA-1", moved("phase", "testing")))
	if !rig.runUntil(func() bool {
		c := cursorOf(t, rig.database, "INFRA")
		return c.stateID != nil && *c.stateID == bStore && slices.Contains(history(t, rig.database, "INFRA", "INFRA-1", FieldPhase), `"testing"`)
	}, ReadRetryAfter, 75*time.Second) {
		t.Errorf("75 s after the daemon behind the setting's URL came to serve B's store and booted there, INFRA's cursor is %s and INFRA-1's phase history is %v; C's URL served %d reads: the boot and the event of the store marked as no daemon of INFRA were dropped, and nothing read the setting's daemon to find its store again",
			cursorOf(t, rig.database, "INFRA"), history(t, rig.database, "INFRA", "INFRA-1", FieldPhase), c.served())
	}
}

func TestTheRecordedOldStoreIsFoundAgainWhenTheSettingsURLServesIt(t *testing.T) {
	t.Parallel()
	const bootRun = "8b3d1f6e-2a4c-4d79-b0e5-3c7a9f1d6e28"
	rig := newIntakeRig(t)
	a := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", a.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	b := newFakeDaemon(t, "")
	b.refuses(http.StatusServiceUnavailable)
	rig.pointAt(b, 2)
	c := newFakeDaemon(t, daemonStateIn("INFRA", 5, inPhase("implementing"), cStore, cRun))
	rig.pointAt(c, 3)
	if cur := cursorOf(t, rig.database, "INFRA"); cur.stateID == nil || *cur.stateID != cStore || cur.previousStateID == nil || *cur.previousStateID != rigStateID {
		t.Fatalf("control: INFRA's cursor after C's starting read is %s, want C's store %s and A's store %s recorded", cur, cStore, rigStateID)
	}

	c.serves(daemonStateIn("INFRA", 40, inPhase("reviewing"), rigStateID, bootRun))
	rig.clock.advance(ReadRetryAfter + time.Second)
	rig.publishIn("INFRA", bootRun, rigStateID, time.Now().UTC().Truncate(time.Microsecond), false, booted(41, stateSchema, 2))
	rig.publishIn("INFRA", bootRun, rigStateID, time.Now().UTC().Truncate(time.Microsecond), false, change(42, "INFRA-1", moved("phase", "testing")))
	if !rig.runUntil(func() bool {
		c := cursorOf(t, rig.database, "INFRA")
		return c.stateID != nil && *c.stateID == rigStateID && c.previousStateID == nil &&
			slices.Contains(history(t, rig.database, "INFRA", "INFRA-1", FieldPhase), `"testing"`)
	}, ReadRetryAfter, 75*time.Second) {
		t.Errorf("75 s after the daemon behind the setting's URL came to serve A's store, the recorded old store, and booted there, INFRA's cursor is %s and INFRA-1's phase history is %v; C's URL served %d reads: the boot and the event of the recorded old store were dropped, and nothing read the setting's daemon to find its store again",
			cursorOf(t, rig.database, "INFRA"), history(t, rig.database, "INFRA", "INFRA-1", FieldPhase), c.served())
	}
}

func TestABootOfAMarkedOrOldStoreWhoseReadFindsTheCursorsStoreUnchangedAppliesNothing(t *testing.T) {
	t.Parallel()
	const bootRun = "2c7a9e41-6d3b-4f85-a0e2-8b1d5c4f7a63"
	for _, tc := range []struct {
		name  string
		store string
		marks []string
	}{
		{name: "a store marked as no daemon of the project", store: bStore, marks: []string{bStore}},
		{name: "the recorded old store", store: rigStateID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIntakeRig(t)
			a := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
			seedLegionProject(t, rig.database, "INFRA", a.URL)
			rig.start()
			rig.awaitStartingRead("INFRA")
			b := newFakeDaemon(t, "")
			b.refuses(http.StatusServiceUnavailable)
			rig.pointAt(b, 2)
			c := newFakeDaemon(t, daemonStateIn("INFRA", 5, inPhase("implementing"), cStore, cRun))
			rig.pointAt(c, 3)
			if tc.marks != nil {
				rig.publishIn("INFRA", bRun, bStore, time.Now().UTC().Truncate(time.Microsecond), false, change(20, "INFRA-1", moved("phase", "merging")))
				rig.settled()
			}
			if cur := cursorOf(t, rig.database, "INFRA"); cur.stateID == nil || *cur.stateID != cStore || !slices.Equal(cur.foreignStateIDs, tc.marks) {
				t.Fatalf("control: INFRA's cursor before the boot is %s, want C's store %s and the marks %v", cur, cStore, tc.marks)
			}
			before := c.served()

			rig.clock.advance(ReadRetryAfter + time.Second)
			rig.publishIn("INFRA", bootRun, tc.store, time.Now().UTC().Truncate(time.Microsecond), false, booted(41, stateSchema, 2))
			rig.publishIn("INFRA", bootRun, tc.store, time.Now().UTC().Truncate(time.Microsecond), false, change(42, "INFRA-1", moved("phase", "testing")))
			rig.settled()
			cur := cursorOf(t, rig.database, "INFRA")
			if got := c.served() - before; got != 1 {
				t.Errorf("the boot of %s made %d reads of C's URL, want the one store read", tc.store, got)
			}
			if cur.stateID == nil || *cur.stateID != cStore || cur.lastSeq == nil || *cur.lastSeq != 5 ||
				cur.previousStateID == nil || *cur.previousStateID != rigStateID || !slices.Equal(cur.foreignStateIDs, tc.marks) {
				t.Errorf("after a read that found C's store unchanged, INFRA's cursor is %s; want C's store %s at 5, the recorded old store %s, and the marks %v",
					cur, cStore, rigStateID, tc.marks)
			}
			if phases := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); slices.Contains(phases, `"testing"`) {
				t.Errorf("INFRA-1's phase history is %v: an event of %s, which is no daemon of INFRA, was applied", phases, tc.store)
			}

			rig.clock.advance(ReadRetryAfter + time.Second)
			rig.publishIn("INFRA", bootRun, tc.store, time.Now().UTC().Truncate(time.Microsecond), false, change(43, "INFRA-1", moved("phase", "reviewing")))
			rig.settled()
			if got := c.served() - before; got != 1 {
				t.Errorf("after a later message of %s, C's URL served %d reads since the boot, want the boot's one: that message called for a read", tc.store, got)
			}
			if phases := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); slices.Contains(phases, `"reviewing"`) {
				t.Errorf("INFRA-1's phase history is %v: a later event of %s was applied", phases, tc.store)
			}
		})
	}
}

func TestEventsPastTheCapDuringTheReadThatFindsAForgottenStoreAreApplied(t *testing.T) {
	t.Parallel()
	const bootRun = "7e1c4a92-3b5d-4f68-9c0a-5d2e8b1f6a47"
	type heldRead struct {
		daemon     *fakeDaemon
		release    func()
		store, run string
		first      int
		waiting    int
	}
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, rig *intakeRig) heldRead
	}{
		{"the same store behind a new URL", func(t *testing.T, rig *intakeRig) heldRead {
			relocated := newFakeDaemon(t, daemonState("INFRA", 11, inPhase("implementing")))
			release := relocated.holds(t)
			if _, err := PutSettings(context.Background(), rig.database.Pool, "INFRA", relocated.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
				t.Fatalf("point INFRA at the URL its daemon moved to: %v", err)
			}
			rig.wakeUp()
			rig.waitFor(20*time.Second, func() bool { return relocated.served() >= 1 }, func() string {
				return "the write's starting read of the URL the daemon moved to never began"
			})
			return heldRead{relocated, release, rigStateID, rigRun, 12, 0}
		}},
		{"a marked store whose boot finds it", func(t *testing.T, rig *intakeRig) heldRead {
			b := newFakeDaemon(t, "")
			b.refuses(http.StatusServiceUnavailable)
			rig.pointAt(b, 2)
			c := newFakeDaemon(t, daemonStateIn("INFRA", 5, inPhase("implementing"), cStore, cRun))
			rig.pointAt(c, 3)
			rig.publishIn("INFRA", bRun, bStore, time.Now().UTC().Truncate(time.Microsecond), false, change(20, "INFRA-1", moved("phase", "merging")))
			rig.settled()
			rig.waitFor(20*time.Second, func() bool { return slices.Equal(cursorOf(t, rig.database, "INFRA").foreignStateIDs, []string{bStore}) }, func() string {
				return fmt.Sprintf("control: B's store is not marked: INFRA's cursor is %s", cursorOf(t, rig.database, "INFRA"))
			})
			c.serves(daemonStateIn("INFRA", 40, inPhase("implementing"), bStore, bootRun))
			release := c.holds(t)
			before := c.served()
			rig.clock.advance(ReadRetryAfter + time.Second)
			rig.publishIn("INFRA", bootRun, bStore, time.Now().UTC().Truncate(time.Microsecond), false, booted(41, stateSchema, 2))
			rig.waitFor(20*time.Second, func() bool { return c.served() > before }, func() string {
				return "control: the boot of B's store made no store read of C's URL"
			})
			return heldRead{c, release, bStore, bootRun, 42, 1}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIntakeRig(t)
			daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
			seedLegionProject(t, rig.database, "INFRA", daemon.URL)
			rig.start()
			rig.awaitStartingRead("INFRA")
			h := tc.setup(t, rig)

			at := time.Now().UTC().Truncate(time.Microsecond)
			seq := h.first
			for range stateMaxWaiting - h.waiting {
				rig.publishIn("INFRA", h.run, h.store, at, false, change(seq, "INFRA-1", moved("phase", "testing")))
				seq++
			}
			rig.waitFor(20*time.Second, func() bool {
				info := rig.consumerInfo()
				return info.NumPending == 0 && info.NumAckPending >= stateMaxWaiting
			}, func() string {
				return fmt.Sprintf("control: INFRA holds %+v, want %d messages waiting on its runner", rig.consumerInfo(), stateMaxWaiting)
			})
			rig.clock.advance(ReadRetryAfter - 5*time.Second)
			last := seq + 2
			var first uint64
			for i, phase := range []string{"merging", "accepting", "reviewing"} {
				rig.publishIn("INFRA", h.run, h.store, at, false, change(seq+i, "INFRA-1", moved("phase", phase)))
				if i == 0 {
					first = rig.lastStreamSeq()
				}
			}
			rig.waitFor(20*time.Second, func() bool { return rig.consumerInfo().NumPending == 0 }, func() string {
				return fmt.Sprintf("control: the messages past the cap were not delivered: %+v", rig.consumerInfo())
			})
			testwait.Until(t, "every message past the cap to be judged beside INFRA's runner while the read is held", func() (string, bool) {
				return rig.judgedOrWaiting("INFRA")
			})
			if held, handBacks := rig.consumerInfo().NumAckPending, rig.handBacksOf(); handBacks[first] != 1 || held != stateMaxWaiting+1 {
				t.Errorf("while the read that verifies the store %s is in flight, INFRA holds %d messages and the hand-backs by stream sequence are %v, want %d held, %d waiting on the runner and the first message past the cap (%d), gone back once holding the read after it: the messages past the cap were dropped as a store's that is no daemon of INFRA",
					h.store, held, handBacks, stateMaxWaiting+1, stateMaxWaiting, first)
			}
			h.daemon.serves(daemonStateIn("INFRA", last, inPhase("reviewing"), h.store, h.run))
			h.release()
			rig.waitFor(20*time.Second, func() bool {
				c := cursorOf(t, rig.database, "INFRA")
				return c.stateID != nil && *c.stateID == h.store
			}, func() string {
				return fmt.Sprintf("control: the held read did not verify the store %s: INFRA's cursor is %s", h.store, cursorOf(t, rig.database, "INFRA"))
			})
			rig.clock.advance(6 * time.Second)
			if !rig.runUntil(func() bool {
				return currentValues(t, rig.database, "INFRA")["INFRA-1/phase"] == `"reviewing"`
			}, ReadRetryAfter, 75*time.Second) {
				t.Errorf("75 s after the read that verified the store %s, with INFRA quiet, INFRA-1's phase is %s and INFRA's cursor is %s: the events past the cap, published while that read was in flight, were dropped as a store's that is no daemon of INFRA, and nothing owes the read that would take them",
					h.store, currentValues(t, rig.database, "INFRA")["INFRA-1/phase"], cursorOf(t, rig.database, "INFRA"))
			}
		})
	}
}

func TestABootOfTheOldStoreWhileTheNewURLIsUnverifiedHoldsNoRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		due    bool
		served int
	}{
		{"before the owed read is due", false, 1},
		{"once the owed read is due", true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			unverified := newFakeDaemon(t, "")
			unverified.refuses(http.StatusServiceUnavailable)
			rig := newIntakeRig(t)
			daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
			seedLegionProject(t, rig.database, "INFRA", daemon.URL)
			rig.start()
			rig.awaitStartingRead("INFRA")
			if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", unverified.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
				t.Fatalf("point INFRA at a URL whose reads fail: %v", err)
			}
			rig.wakeUp()
			rig.awaitWholeReads(2)
			if tc.due {
				rig.clock.advance(ReadRetryAfter + time.Second)
			}
			rig.publish("INFRA", booted(11, stateSchema, 2))
			if drops := rig.awaitLogRecords(forgottenLine, 1); len(drops) != 1 || drops[0]["stateId"] != rigStateID {
				t.Errorf("the drops logged = %v, want one, of the boot of the store %s the setting named before", drops, rigStateID)
			}
			rig.drained("INFRA")
			if served := unverified.served(); served > tc.served {
				t.Errorf("the URL the write named served %d reads, want %d: the boot of the store the setting named before made a read of its own", served, tc.served)
			}
			if c := cursorOf(t, rig.database, "INFRA"); c.readHolder != nil || c.readHolds != 0 || c.stateID != nil || !slices.Equal(c.readReasons, []string{ReadReasonRetry}) {
				t.Errorf("INFRA's cursor is %s, want the read owed for retry alone, no holder and no store: the boot of the store the setting named before holds the read", c)
			}
			if held := rig.logRecords(heldLine); len(held) != 0 {
				t.Errorf("the messages sent back = %v, want none: no message of the store the setting named before holds the read", held)
			}
		})
	}
}

func TestEventsPastTheCapBehindAHeldMessageOfADroppedStoreAreAppliedWhenTheReadFindsAnotherStore(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")

	named := newFakeDaemon(t, daemonStateIn("INFRA", 5, inPhase("implementing"), bStore, bRun))
	release := named.holds(t)
	if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", named.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
		t.Fatalf("point INFRA at another daemon: %v", err)
	}
	rig.wakeUp()
	rig.waitFor(20*time.Second, func() bool { return named.served() >= 1 }, func() string {
		return "the write's starting read of the daemon it names never began"
	})

	for seq := 11; seq < 11+stateMaxWaiting; seq++ {
		rig.publish("INFRA", change(seq, "INFRA-1", moved("phase", "testing")))
	}
	rig.waitFor(20*time.Second, func() bool {
		info := rig.consumerInfo()
		return info.NumPending == 0 && info.NumAckPending >= stateMaxWaiting
	}, func() string {
		return fmt.Sprintf("control: INFRA holds %+v, want %d messages waiting on its runner", rig.consumerInfo(), stateMaxWaiting)
	})
	rig.clock.advance(ReadRetryAfter - 5*time.Second)
	rig.publish("INFRA", change(11+stateMaxWaiting, "INFRA-1", moved("phase", "merging")))
	pastCap := rig.lastStreamSeq()
	rig.waitFor(20*time.Second, func() bool { return rig.consumerInfo().NumPending == 0 }, func() string {
		return fmt.Sprintf("control: the old daemon's message past the cap was not delivered: %+v", rig.consumerInfo())
	})

	rig.publishIn("INFRA", bRun, bStore, time.Now().UTC().Truncate(time.Microsecond), false, change(6, "INFRA-1", moved("phase", "reviewing")))
	rig.waitFor(20*time.Second, func() bool { return rig.consumerInfo().NumPending == 0 }, func() string {
		return fmt.Sprintf("control: the new daemon's message past the cap was not delivered: %+v", rig.consumerInfo())
	})
	testwait.Until(t, "both messages past the cap to be judged beside INFRA's runner while the read is held", func() (string, bool) {
		return rig.judgedOrWaiting("INFRA")
	})
	if held, handBacks := rig.consumerInfo().NumAckPending, rig.handBacksOf(); handBacks[pastCap] != 1 || held != stateMaxWaiting+1 {
		t.Errorf("while the read of the daemon the setting names is in flight, INFRA holds %d messages and the hand-backs by stream sequence are %v, want %d held, %d waiting on the runner and the old daemon's message past the cap (%d), gone back once holding the read after it",
			held, handBacks, stateMaxWaiting+1, stateMaxWaiting, pastCap)
	}
	named.serves(daemonStateIn("INFRA", 6, inPhase("reviewing"), bStore, bRun))
	release()
	rig.waitFor(20*time.Second, func() bool {
		c := cursorOf(t, rig.database, "INFRA")
		return c.stateID != nil && *c.stateID == bStore
	}, func() string {
		return fmt.Sprintf("control: the held read did not verify the store %s: INFRA's cursor is %s", bStore, cursorOf(t, rig.database, "INFRA"))
	})
	rig.clock.advance(6 * time.Second)
	if !rig.runUntil(func() bool {
		return currentValues(t, rig.database, "INFRA")["INFRA-1/phase"] == `"reviewing"`
	}, ReadRetryAfter, 75*time.Second) {
		t.Errorf("75 s after the read that verified the store %s, with INFRA quiet, INFRA-1's phase is %s, INFRA's cursor is %s and the daemon it names served %d reads: its event past the cap joined the gap read that a message of the store the setting named before held, and that message's redelivery made no read",
			bStore, currentValues(t, rig.database, "INFRA")["INFRA-1/phase"], cursorOf(t, rig.database, "INFRA"), named.served())
	}
}

func TestEventsPastTheCapDuringAnOwedGapReadAreAppliedOnceTheProjectGoesQuiet(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")

	daemon.serves(daemonState("INFRA", 15, inPhase("implementing")))
	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "implementing")))
	rig.waitFor(20*time.Second, func() bool {
		c := cursorOf(t, rig.database, "INFRA")
		return c.lastSeq != nil && *c.lastSeq == 15
	}, func() string {
		return fmt.Sprintf("control: the gap read at 12 did not land at 15: INFRA's cursor is %s", cursorOf(t, rig.database, "INFRA"))
	})

	rig.clock.advance(ReadRetryAfter - 3*time.Second)
	release := daemon.holds(t)
	daemon.serves(daemonState("INFRA", 40, inPhase("testing")))
	rig.publish("INFRA", change(17, "INFRA-1", moved("phase", "testing")))
	rig.waitFor(20*time.Second, func() bool {
		return slices.Equal(cursorOf(t, rig.database, "INFRA").readReasons, []string{ReadReasonGap})
	}, func() string {
		return fmt.Sprintf("control: INFRA's cursor does not owe the gap read: %s", cursorOf(t, rig.database, "INFRA"))
	})
	rig.clock.advance(5 * time.Second)
	if !rig.runUntil(func() bool { return daemon.served() >= 3 }, 3*time.Second, 30*time.Second) {
		t.Fatalf("control: the held message at 17 never made the gap read it owed: INFRA's cursor is %s", cursorOf(t, rig.database, "INFRA"))
	}
	if c := cursorOf(t, rig.database, "INFRA"); !slices.Equal(c.readReasons, []string{ReadReasonGap}) {
		t.Fatalf("control: INFRA's cursor is %s while the owed gap read is in flight, want gap owed", c)
	}

	daemon.serves(daemonState("INFRA", 43, inPhase("reviewing")))
	at := time.Now().UTC().Truncate(time.Microsecond)
	for seq := 18; seq < 18+stateMaxWaiting-1; seq++ {
		rig.publishIn("INFRA", rigRun, rigStateID, at, false, change(seq, "INFRA-1", moved("phase", "testing")))
	}
	rig.waitFor(20*time.Second, func() bool {
		info := rig.consumerInfo()
		return info.NumPending == 0 && info.NumAckPending >= stateMaxWaiting
	}, func() string {
		return fmt.Sprintf("control: INFRA holds %+v, want %d messages waiting on its runner", rig.consumerInfo(), stateMaxWaiting)
	})
	rig.clock.advance(ReadRetryAfter - 5*time.Second)
	var first uint64
	for i, phase := range []string{"merging", "accepting", "reviewing"} {
		rig.publishIn("INFRA", rigRun, rigStateID, at, false, change(41+i, "INFRA-1", moved("phase", phase)))
		if i == 0 {
			first = rig.lastStreamSeq()
		}
	}
	rig.waitFor(20*time.Second, func() bool { return rig.consumerInfo().NumPending == 0 }, func() string {
		return fmt.Sprintf("control: the messages past the cap were not delivered: %+v", rig.consumerInfo())
	})
	testwait.Until(t, "every message past the cap to be judged beside INFRA's runner while the read is in flight", func() (string, bool) {
		return rig.judgedOrWaiting("INFRA")
	})
	if held, handBacks := rig.consumerInfo().NumAckPending, rig.handBacksOf(); handBacks[first] != 1 || held != stateMaxWaiting+1 {
		t.Errorf("while the owed gap read is in flight, INFRA holds %d messages and the hand-backs by stream sequence are %v, want %d held, %d waiting on the runner and the message at 41 (%d), gone back once holding the read after it",
			held, handBacks, stateMaxWaiting+1, stateMaxWaiting, first)
	}
	release()
	rig.waitFor(20*time.Second, func() bool {
		c := cursorOf(t, rig.database, "INFRA")
		return c.lastSeq != nil && *c.lastSeq >= 40
	}, func() string {
		return fmt.Sprintf("control: the owed gap read did not land at 40: INFRA's cursor is %s", cursorOf(t, rig.database, "INFRA"))
	})
	rig.clock.advance(6 * time.Second)
	if !rig.runUntil(func() bool {
		return currentValues(t, rig.database, "INFRA")["INFRA-1/phase"] == `"reviewing"`
	}, ReadRetryAfter, 75*time.Second) {
		t.Errorf("75 s after the owed gap read at 40, with INFRA quiet, INFRA-1's phase is %s, INFRA's cursor is %s and the daemon served %d reads: the gap the messages past the cap owed was folded into the read in flight, whose record cleared it",
			currentValues(t, rig.database, "INFRA")["INFRA-1/phase"], cursorOf(t, rig.database, "INFRA"), daemon.served())
	}
}

func TestMessagesPastTheCapDuringAnOwedGapReadHoldOneMessageOfTheWindow(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")

	daemon.serves(daemonState("INFRA", 15, inPhase("implementing")))
	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "implementing")))
	rig.waitFor(20*time.Second, func() bool {
		c := cursorOf(t, rig.database, "INFRA")
		return c.lastSeq != nil && *c.lastSeq == 15
	}, func() string {
		return fmt.Sprintf("control: the gap read at 12 did not land at 15: INFRA's cursor is %s", cursorOf(t, rig.database, "INFRA"))
	})
	rig.clock.advance(ReadRetryAfter - 3*time.Second)
	release := daemon.holds(t)
	daemon.serves(daemonState("INFRA", 40, inPhase("testing")))
	rig.publish("INFRA", change(17, "INFRA-1", moved("phase", "testing")))
	maker := rig.lastStreamSeq()
	rig.waitFor(20*time.Second, func() bool {
		c := cursorOf(t, rig.database, "INFRA")
		return c.readHolder != nil && *c.readHolder == int64(maker) && slices.Equal(c.readReasons, []string{ReadReasonGap})
	}, func() string {
		return fmt.Sprintf("control: the message at 17 does not hold the owed gap read: INFRA's cursor is %s", cursorOf(t, rig.database, "INFRA"))
	})
	rig.clock.advance(5 * time.Second)
	if !rig.runUntil(func() bool { return daemon.served() >= 3 }, 3*time.Second, 30*time.Second) {
		t.Fatalf("control: the held message at 17 never made the gap read it owed: INFRA's cursor is %s", cursorOf(t, rig.database, "INFRA"))
	}

	daemon.serves(daemonState("INFRA", 43, inPhase("reviewing")))
	at := time.Now().UTC().Truncate(time.Microsecond)
	for seq := 18; seq < 18+stateMaxWaiting-1; seq++ {
		rig.publishIn("INFRA", rigRun, rigStateID, at, false, change(seq, "INFRA-1", moved("phase", "testing")))
	}
	rig.waitFor(20*time.Second, func() bool {
		info := rig.consumerInfo()
		return info.NumPending == 0 && info.NumAckPending >= stateMaxWaiting
	}, func() string {
		return fmt.Sprintf("control: INFRA holds %+v, want %d messages waiting on its runner", rig.consumerInfo(), stateMaxWaiting)
	})
	rig.clock.advance(ReadRetryAfter - 20*time.Second)
	var first uint64
	for i, phase := range []string{"merging", "accepting", "reviewing"} {
		rig.publishIn("INFRA", rigRun, rigStateID, at, false, change(41+i, "INFRA-1", moved("phase", phase)))
		if i == 0 {
			first = rig.lastStreamSeq()
		}
	}
	rig.waitFor(20*time.Second, func() bool { return rig.consumerInfo().NumPending == 0 }, func() string {
		return fmt.Sprintf("control: the messages past the cap were not delivered: %+v", rig.consumerInfo())
	})
	testwait.Until(t, "every message past the cap to be judged beside INFRA's runner while the read is in flight", func() (string, bool) {
		return rig.judgedOrWaiting("INFRA")
	})
	if held := rig.consumerInfo().NumAckPending; held != stateMaxWaiting+1 {
		t.Errorf("INFRA holds %d messages of the window while its owed gap read is in flight, want %d: %d waiting on its runner and the first message past the cap",
			held, stateMaxWaiting+1, stateMaxWaiting)
	}
	if handBacks := rig.handBacksOf(); len(handBacks) != 2 || handBacks[maker] != 1 || handBacks[first] != 1 {
		t.Errorf("the hand-backs by stream sequence are %v, want the message at 17 (%d) once, before it made the read, and the first message past the cap (%d) once", handBacks, maker, first)
	}

	release()
	rig.waitFor(20*time.Second, func() bool {
		c := cursorOf(t, rig.database, "INFRA")
		return c.lastSeq != nil && *c.lastSeq >= 40
	}, func() string {
		return fmt.Sprintf("control: the owed gap read did not land at 40: INFRA's cursor is %s", cursorOf(t, rig.database, "INFRA"))
	})
	if !testwait.Holds(20*time.Second, 25*time.Millisecond, func() bool { return rig.consumerInfo().NumAckPending == 1 }) {
		t.Errorf("INFRA holds %d messages of the window after the read at 40, want the first message past the cap alone", rig.consumerInfo().NumAckPending)
	}
	if c := cursorOf(t, rig.database, "INFRA"); !slices.Equal(c.readReasons, []string{ReadReasonGap}) || c.readHolder == nil ||
		*c.readHolder != int64(first) || c.readHolds != 1 {
		t.Errorf("INFRA's cursor after the read at 40 is %s, want the gap read owed and held by the first message past the cap (%d), gone back once", c, first)
	}
	if handBacks := rig.handBacksOf(); handBacks[maker] != 1 {
		t.Errorf("the message at 17 went back %d times, want once: once its read lands it holds nothing", handBacks[maker])
	}
}

func TestAMessageOfANewStorePastTheCapDuringAReadOfTheOldStoreIsFound(t *testing.T) {
	t.Parallel()
	const newRun, newStore = "e4b81c2d-7a9f-4e36-b0d5-3c8a1f6e9b27", "f8d2a6c1-3e7b-4c95-a0f4-6b9e2d8c1a53"
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")

	release := daemon.holds(t)
	daemon.serves(daemonState("INFRA", 30, inPhase("implementing")))
	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "implementing")))
	rig.waitFor(20*time.Second, func() bool { return daemon.served() >= 2 }, func() string {
		return "INFRA's gap read never began"
	})
	daemon.serves(daemonStateIn("INFRA", 41, inPhase("reviewing"), newStore, newRun))
	rig.clock.advance(ReadRetryAfter - 5*time.Second)
	for seq := 13; seq < 13+stateMaxWaiting-1; seq++ {
		rig.publish("INFRA", change(seq, "INFRA-1", moved("phase", "implementing")))
	}
	rig.waitFor(20*time.Second, func() bool {
		info := rig.consumerInfo()
		return info.NumPending == 0 && info.NumAckPending >= stateMaxWaiting
	}, func() string {
		return fmt.Sprintf("control: INFRA holds %+v, want %d messages waiting on its runner", rig.consumerInfo(), stateMaxWaiting)
	})
	rig.publish("INFRA", change(29, "INFRA-1", moved("phase", "implementing")))
	pastCap := rig.lastStreamSeq()
	rig.waitFor(20*time.Second, func() bool { return rig.consumerInfo().NumPending == 0 }, func() string {
		return fmt.Sprintf("control: the message past the cap was not delivered: %+v", rig.consumerInfo())
	})
	rig.publishIn("INFRA", newRun, newStore, time.Now().UTC().Truncate(time.Microsecond), false, booted(41, stateSchema, 2))
	rig.waitFor(20*time.Second, func() bool { return rig.consumerInfo().NumPending == 0 }, func() string {
		return fmt.Sprintf("control: the new store's boot was not delivered: %+v", rig.consumerInfo())
	})
	testwait.Until(t, "both messages past the cap to be judged beside INFRA's runner while the read is held", func() (string, bool) {
		return rig.judgedOrWaiting("INFRA")
	})
	if held, handBacks := rig.consumerInfo().NumAckPending, rig.handBacksOf(); handBacks[pastCap] != 1 || held != stateMaxWaiting+1 {
		t.Errorf("while the read of the rig's store is in flight, INFRA holds %d messages and the hand-backs by stream sequence are %v, want %d held, %d waiting on the runner and the message at 29 (%d), gone back once holding the read after it, with the new store's boot acknowledged",
			held, handBacks, stateMaxWaiting+1, stateMaxWaiting, pastCap)
	}
	release()
	rig.waitFor(20*time.Second, func() bool {
		c := cursorOf(t, rig.database, "INFRA")
		return c.lastSeq != nil && *c.lastSeq >= 30
	}, func() string {
		return fmt.Sprintf("control: the read did not land at 30: INFRA's cursor is %s", cursorOf(t, rig.database, "INFRA"))
	})
	t.Logf("after the read: INFRA's cursor is %s", cursorOf(t, rig.database, "INFRA"))
	rig.clock.advance(6 * time.Second)
	if !rig.runUntil(func() bool {
		c := cursorOf(t, rig.database, "INFRA")
		return c.stateID != nil && *c.stateID == newStore
	}, ReadRetryAfter, 75*time.Second) {
		t.Errorf("75 s after the read of the rig's store at 30, with INFRA quiet, INFRA's cursor is %s and the daemon served %d reads, want the store %s the daemon behind INFRA's URL now serves: the new store's boot past the cap was acknowledged unapplied and the read's record owed nothing for it",
			cursorOf(t, rig.database, "INFRA"), daemon.served(), newStore)
	}
}
