//go:build testhooks

package legion

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault) to read the line as cmd/dispatch's own handler writes it.
func TestTheWholeReadLineNamesTheSequenceUnderDispatchsOwnHandler(t *testing.T) {
	logs := &logtest.Buffer{}
	logtest.SetDefault(t, logging.NewCloudHandler(logs))
	daemon := newFakeDaemon(t, daemonState("INFRA", 15, planning("INFRA")))
	database, setting := configured(t, daemon.URL)
	if err := ReadWhole(t.Context(), database.Pool, setting, ReadReasonStart); err != nil {
		t.Fatalf("read INFRA's daemon whole: %v", err)
	}
	if line := logs.Lines(wholeReadLine); !strings.Contains(line, `"stateSeq":15,`) {
		t.Errorf("the whole read's line under Dispatch's handler is %q, want it to name stateSeq 15", strings.TrimSpace(line))
	}
}

func TestAMessageOfADaemonTheSettingNoLongerNamesLeavesTheNamedDaemonsEventsApplied(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	previous := newFakeDaemon(t, daemonState("INFRA", 2000000, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", previous.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	requireLastSeq(t, rig.database, "INFRA", 2000000)

	named := newFakeDaemon(t, daemonState("INFRA", 5, strings.Replace(planning("INFRA"), `"planning"`, `"implementing"`, 1)))
	if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", named.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
		t.Fatalf("point INFRA at the named daemon: %v", err)
	}
	rig.wakeUp()
	rig.awaitWholeReads(2)
	requireLastSeq(t, rig.database, "INFRA", 5)
	rig.clock.advance(ReadRetryAfter + time.Second)

	rig.publishOf("INFRA", "0b6f2d1e-7c4a-4e93-a8d5-3f1b9e6c2a70", time.Now().UTC().Truncate(time.Microsecond),
		change(2000001, "INFRA-1", moved("phase", "merging")))
	rig.settled()
	rig.publish("INFRA", change(6, "INFRA-1", moved("phase", "testing")))
	rig.publish("INFRA", change(7, "INFRA-1", moved("phase", "reviewing")))
	rig.settled()

	if phase := currentValues(t, rig.database, "INFRA")["INFRA-1/phase"]; phase != `"reviewing"` {
		t.Errorf("INFRA-1's phase is %s, want the named daemon's newest event's reviewing: its events after the other daemon's message were skipped", phase)
	}
	for _, value := range history(t, rig.database, "INFRA", "INFRA-1", FieldPhase) {
		if value == `"merging"` {
			t.Errorf("INFRA-1's phase history %v holds merging, which only the daemon the setting no longer names wrote", history(t, rig.database, "INFRA", "INFRA-1", FieldPhase))
			break
		}
	}
	requireLastSeq(t, rig.database, "INFRA", 7)
}

func TestAWholeReadOfADaemonThatRunsNoWorkflowNamesThatReason(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	noWorkflow := strings.Replace(daemonState("INFRA", 0, planning("INFRA")), `"dispatch_url":"http://dispatch.internal.example",`, ``, 1)
	daemon := newFakeDaemon(t, noWorkflow)
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitWholeReads(1)

	reads := readRecords(t, rig.database, "INFRA")
	requireWholeRead(t, reads[0], ReadReasonStart, false)
	if reads[0].error == nil || !strings.Contains(*reads[0].error, ErrNoDispatchURL.Error()) {
		t.Errorf("the whole read of a daemon that runs no workflow recorded the error %v, want it to name that reason: %q", orNone(reads[0].error), ErrNoDispatchURL.Error())
	}
}

func TestAFailedWholeReadSetsNoRun(t *testing.T) {
	t.Parallel()
	const otherRun = "9e3c5a71-2f4d-4b86-a0c9-6d1e8b7f3a52"
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	delays := rig.startHandingBackOnNATS()
	rig.awaitStartingRead("INFRA")

	other := strings.Replace(daemonState("INFRA", 25, planning("INFRA")), rigRun, otherRun, 1)
	other = strings.Replace(other, `"daemon":{"project":"INFRA"`, `"daemon":{"project":"LINUX"`, 1)
	daemon.serves(other)
	daemon.refusesFor(1, http.StatusServiceUnavailable)
	retry := make(chan struct{})
	release := sync.OnceFunc(func() { close(retry) })
	t.Cleanup(release)
	daemon.lagsNext(func() {
		rig.clock.advance(ReadRetryAfter)
		daemon.lagsNext(func() { <-retry })
	})
	rig.publish("INFRA", change(20, "INFRA-1", moved("phase", "implementing")))
	holder := rig.lastStreamSeq()
	rig.settledHolding(1)
	if c := cursorOf(t, rig.database, "INFRA"); !c.readOwed || c.run == nil || *c.run != rigRun {
		t.Fatalf("after the refused gap read the cursor is %+v under the run %s, want a read owed under %s", c, orNone(c.run), rigRun)
	}
	if got := delays(); !slices.Equal(got, []time.Duration{holdAtLeast}) {
		t.Errorf("the intake handed the message back to NATS (delivery.HeldMessage.HandBackAfter) with the delays %v, want one hand-back of %s", got, holdAtLeast)
	}
	if held := rig.logRecords(heldLine); len(held) != 1 {
		t.Errorf("the hand-backs logged = %v, want one, of the message at stream sequence %d for %s", held, holder, holdAtLeast)
	} else if delay, _ := held[0]["delay"].(float64); held[0]["streamSeq"] != float64(holder) || time.Duration(delay) != holdAtLeast {
		t.Errorf("the hand-back logged = %v, want the message at stream sequence %d sent back for %s", held[0], holder, holdAtLeast)
	}

	release()
	rig.awaitWholeReads(3)

	reads := readRecords(t, rig.database, "INFRA")
	requireWholeRead(t, reads[len(reads)-1], ReadReasonRetry, false)
	if c := cursorOf(t, rig.database, "INFRA"); c.run == nil || *c.run != rigRun || !c.readOwed {
		t.Errorf("after a failed read served by %s the cursor follows the run %s with a read owed %v, want %s, its last good read's, and the read still owed",
			otherRun, orNone(c.run), c.readOwed, rigRun)
	}
}

func TestATakeOverReadsAProjectWhoseOwedReadNoMessageHolds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		project string
		reason  string
		before  func(t *testing.T, rig *intakeRig) (daemon *fakeDaemon, reads int)
	}{
		{
			name: "a read owed since a failed starting read", project: "INFRA", reason: ReadReasonRetry,
			before: func(t *testing.T, rig *intakeRig) (*fakeDaemon, int) {
				daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
				daemon.refuses(http.StatusServiceUnavailable)
				seedLegionProject(t, rig.database, "INFRA", daemon.URL)
				rig.start()
				rig.awaitWholeReads(1)
				requireWholeRead(t, wholeReadsOf(t, rig.database, "INFRA")[0], ReadReasonStart, false)
				requireOwedWithNoHolder(t, rig, "INFRA")
				return daemon, 1
			},
		},
		{
			name: "a read owed since its holder was let go", project: "INFRA", reason: ReadReasonRetry,
			before: func(t *testing.T, rig *intakeRig) (*fakeDaemon, int) {
				daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
				seedLegionProject(t, rig.database, "INFRA", daemon.URL)
				rig.start()
				rig.awaitStartingRead("INFRA")
				daemon.refuses(http.StatusServiceUnavailable)
				rig.clock.jumps(ReadRetryAfter - holdAtLeast)
				rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "merging")))
				holder := rig.lastStreamSeq()
				if !rig.runUntil(rig.finishedThrough(holder), time.Minute, time.Minute) {
					t.Fatalf("the message that holds INFRA's read is not acknowledged after %d hand-backs", len(rig.logRecords(heldLine)))
				}
				rig.clock.jumps(0)
				if released := rig.awaitLogRecords(releasedLine, 1); len(released) != 1 || released[0]["streamSeq"] != float64(holder) {
					t.Fatalf("the release lines = %v, want one naming the message at %d", released, holder)
				}
				requireOwedWithNoHolder(t, rig, "INFRA")
				return daemon, stateMaxHolds + 2
			},
		},
		{
			name: "a project with no cursor", project: "LINUX", reason: ReadReasonStart,
			before: func(t *testing.T, rig *intakeRig) (*fakeDaemon, int) {
				infra := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
				seedLegionProject(t, rig.database, "INFRA", infra.URL)
				rig.start()
				rig.awaitStartingRead("INFRA")
				linux := newFakeDaemon(t, daemonState("LINUX", 20, planning("LINUX")))
				seedLegionProject(t, rig.database, "LINUX", linux.URL)
				return linux, 1
			},
		},
		{
			name: "a project that owes nothing", project: "INFRA", reason: "",
			before: func(t *testing.T, rig *intakeRig) (*fakeDaemon, int) {
				daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
				seedLegionProject(t, rig.database, "INFRA", daemon.URL)
				rig.start()
				rig.awaitStartingRead("INFRA")
				if c := cursorOf(t, rig.database, "INFRA"); c.readOwed || c.lastSeq == nil || *c.lastSeq != 10 {
					t.Fatalf("INFRA's cursor after its good starting read is %s, want it at 10 with nothing owed", c)
				}
				return daemon, 1
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIntakeRig(t)
			daemon, reads := tc.before(t, rig)

			served := daemon.served()
			daemon.serves(daemonState(tc.project, 30, planning(tc.project)))
			rig.clock.advance(ReadRetryAfter + time.Second)
			rig.stop()
			rig.start()
			if tc.reason == "" {
				rig.drained(tc.project)
				if n := daemon.served(); n != served {
					t.Errorf("%s's daemon served %d reads at the take-over, want none: its cursor owes no read", tc.project, n-served)
				}
				if c := cursorOf(t, rig.database, tc.project); c.readOwed || c.lastSeq == nil || *c.lastSeq != 10 {
					t.Errorf("after the take-over %s's cursor is %s, want it at its starting read's 10 with nothing owed", tc.project, c)
				}
				return
			}
			rig.awaitWholeReads(reads + 1)

			got := wholeReadsOf(t, rig.database, tc.project)
			requireWholeRead(t, got[len(got)-1], tc.reason, true)
			if n := daemon.served(); n != served+1 {
				t.Errorf("%s's daemon served %d reads at the take-over, want 1", tc.project, n-served)
			}
			if c := cursorOf(t, rig.database, tc.project); c.readOwed || c.readHolder != nil || c.readHolds != 0 || c.lastSeq == nil || *c.lastSeq != 30 {
				t.Errorf("after the take-over's read %s's cursor is %s, want it at the read's 30 with nothing owed and no holder", tc.project, c)
			}
		})
	}
}

func requireOwedWithNoHolder(t *testing.T, rig *intakeRig, project string) {
	t.Helper()
	if c := cursorOf(t, rig.database, project); !slices.Equal(c.readReasons, []string{ReadReasonRetry}) || c.readHolder != nil || c.readHolds != 0 {
		t.Fatalf("%s's cursor is %s, want the read owed for retry, no holder and no hand-back counted", project, c)
	}
}

func lastReadStartedAt(t *testing.T, rig *intakeRig, project string) time.Time {
	t.Helper()
	var started *time.Time
	if err := rig.database.Pool.QueryRow(t.Context(), `select last_read_started_at from legion_event_cursors where project = $1`, project).Scan(&started); err != nil || started == nil {
		t.Fatalf("read the start of %s's newest whole read: %v, %v", project, orNone(started), err)
	}
	return *started
}

func requireBReadAMinuteAfterA(t *testing.T, rig *intakeRig, a, b *fakeDaemon, first time.Time, advance time.Duration, aServed int, why string) {
	t.Helper()
	wholeReads := aServed + 1
	rig.clock.advance(advance)
	rig.waitFor(10*time.Second, func() bool { return b.served() >= 1 && len(wholeReadsOf(t, rig.database, "INFRA")) >= wholeReads }, func() string {
		return fmt.Sprintf("B was not read once a minute had passed since the read of A began: it served %d reads, and INFRA's whole reads are %v",
			b.served(), wholeReadsOf(t, rig.database, "INFRA"))
	})
	reads := wholeReadsOf(t, rig.database, "INFRA")
	if len(reads) != wholeReads || a.served() != aServed || b.served() != 1 {
		t.Fatalf("INFRA's whole reads are %v, and A served %d and B %d, want %d whole reads, %d of A and the last of B by %s", reads, a.served(), b.served(), wholeReads, aServed, why)
	}
	requireWholeRead(t, reads[wholeReads-1], ReadReasonStart, true)
	if deferred, made := rig.clock.deferrals(); deferred != 1 || made != 1 {
		t.Errorf("the intake deferred %d calls and made %d of them, want %s, made: the call that read B deferred none", deferred, made, why)
	}
	if apart := lastReadStartedAt(t, rig, "INFRA").Sub(first); apart < ReadRetryAfter {
		t.Errorf("the read of B started %s after the read of A on the intake's clock, want at least %s", apart, ReadRetryAfter)
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.stateURL != b.URL || c.stateID == nil || *c.stateID != bStore || c.lastSeq == nil || *c.lastSeq != 20 {
		t.Errorf("INFRA's cursor is %s, want it following B's URL %s in B's store %s at 20", c, b.URL, bStore)
	}
}

func TestTwoWritesOfTheSettingTenSecondsApartStartTheirReadsAMinuteApart(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	a := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", a.URL)
	rig.start()
	rig.awaitWholeReads(1)
	rig.clock.advance(ReadRetryAfter + time.Second)
	write := func(daemon *fakeDaemon) {
		t.Helper()
		if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", daemon.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
			t.Fatalf("write INFRA's setting: %v", err)
		}
		rig.wakeUp()
	}

	write(a)
	rig.awaitWholeReads(2)
	first := lastReadStartedAt(t, rig, "INFRA")
	b := newFakeDaemon(t, daemonStateIn("INFRA", 20, inPhase("implementing"), bStore, bRun))
	rig.clock.advance(10 * time.Second)
	write(b)
	rig.wakeLanded("INFRA")
	if served := b.served(); served != 0 {
		t.Fatalf("the write naming B read B about 10 s after the read of A began, on the intake's clock: want no read before a minute has passed")
	}
	rig.awaitDeferredCalls(1, "the write naming B")
	if deferred := rig.clock.deferredCalls(); deferred != 1 {
		t.Fatalf("the intake deferred %d calls by the write naming B, want the one call of that write's wake: the take-over and the first write found the starting read due", deferred)
	}
	if armed := rig.clock.Armed(); len(armed) != 1 || armed[0].Before(first.Add(ReadRetryAfter)) {
		t.Fatalf("the deadlines armed on the intake's clock are %v, want the write's one deferred call, at %s or later, a minute after the read of A began: B would be read before a minute had passed since the read of A began, on the intake's clock",
			armed, first.Add(ReadRetryAfter))
	}
	rig.clock.advance(45 * time.Second)
	requireBReadAMinuteAfterA(t, rig, a, b, first, 5*time.Second, 2, "the second write's one call")
}

func TestADeleteAndAWriteOfTheSettingWithinAMinuteStartTheirReadsAMinuteApart(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	a := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", a.URL)
	rig.start()
	rig.awaitWholeReads(1)
	requireWholeRead(t, wholeReadsOf(t, rig.database, "INFRA")[0], ReadReasonStart, true)
	first := lastReadStartedAt(t, rig, "INFRA")
	b := newFakeDaemon(t, daemonStateIn("INFRA", 20, inPhase("implementing"), bStore, bRun))

	rig.clock.advance(10 * time.Second)
	if deleted, err := DeleteSettings(t.Context(), rig.database.Pool, "INFRA"); err != nil || !deleted {
		t.Fatalf("delete INFRA's setting: deleted %v, %v", deleted, err)
	}
	if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", b.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
		t.Fatalf("write INFRA's setting naming B: %v", err)
	}
	rig.wakeUp()
	rig.wakeLanded("INFRA")
	if served := b.served(); served != 0 {
		t.Fatalf("the write naming B after the delete read B about 10 s after the read of A began, on the intake's clock: want no read before a minute has passed")
	}
	rig.awaitDeferredCalls(1, "the write naming B after the delete")
	if deferred := rig.clock.deferredCalls(); deferred != 1 {
		t.Fatalf("the intake deferred %d calls by the write naming B after the delete, want the one call of its wake: the take-over found the starting read due", deferred)
	}
	requireBReadAMinuteAfterA(t, rig, a, b, first, 50*time.Second, 1, "the write's one call")
}

func TestATakeOverThatFindsTheStartingReadNotDueDefersOneCallThatMakesIt(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	a := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", a.URL)
	rig.start()
	rig.awaitWholeReads(1)
	requireWholeRead(t, wholeReadsOf(t, rig.database, "INFRA")[0], ReadReasonStart, true)
	first := lastReadStartedAt(t, rig, "INFRA")
	if deferred := rig.clock.deferredCalls(); deferred != 0 {
		t.Fatalf("the intake deferred %d calls by the first take-over, want none: it found the starting read due", deferred)
	}

	b := newFakeDaemon(t, daemonStateIn("INFRA", 20, inPhase("implementing"), bStore, bRun))
	rig.clock.advance(10 * time.Second)
	rig.stop()
	if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", b.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
		t.Fatalf("write INFRA's setting naming B: %v", err)
	}
	rig.start()
	rig.drained("INFRA")
	if served := b.served(); served != 0 {
		t.Fatalf("the second take-over read B about 10 s after the read of A began, on the intake's clock: want no read before a minute has passed")
	}
	rig.awaitDeferredCalls(1, "the second take-over")
	if deferred, made := rig.clock.deferrals(); deferred != 1 || made != 0 {
		t.Fatalf("the intake deferred %d calls and made %d of them by the second take-over, want the one call that take-over defers, not made yet", deferred, made)
	}
	requireBReadAMinuteAfterA(t, rig, a, b, first, 50*time.Second, 1, "the second take-over's one call")
}

func TestADeferredCallThatFindsTheStartingReadNotDueDefersNoOtherCall(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	a := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", a.URL)
	var ahead atomic.Int64
	rig.startOn(func() time.Time { return rig.clock.Now().Add(time.Duration(ahead.Load())) })
	rig.awaitWholeReads(1)
	requireWholeRead(t, wholeReadsOf(t, rig.database, "INFRA")[0], ReadReasonStart, true)
	due := lastReadStartedAt(t, rig, "INFRA").Add(ReadRetryAfter)
	b := newFakeDaemon(t, daemonStateIn("INFRA", 20, inPhase("implementing"), bStore, bRun))
	write := func() {
		t.Helper()
		if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", b.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
			t.Fatalf("write INFRA's setting naming B: %v", err)
		}
	}

	rig.clock.advance(10 * time.Second)
	write()
	rig.wakeUp()
	rig.awaitDeferredCalls(1, "the write naming B 10 s after the read of A began, on the intake's clock,")
	if served := b.served(); served != 0 {
		t.Fatalf("B served %d reads at the first write's wake, want none: the starting read was not due", served)
	}

	ahead.Store(int64(due.Add(time.Second).Sub(rig.clock.peek())))
	write()
	rig.wakeUp()
	rig.waitFor(10*time.Second, func() bool { return len(wholeReadsOf(t, rig.database, "INFRA")) >= 2 }, func() string {
		return fmt.Sprintf("the second write's wake did not read B once the minute had ended: B served %d reads, and INFRA's cursor is %s",
			b.served(), cursorOf(t, rig.database, "INFRA"))
	})
	requireWholeRead(t, wholeReadsOf(t, rig.database, "INFRA")[1], ReadReasonStart, true)
	write()
	if c := cursorOf(t, rig.database, "INFRA"); c.stateURL != "" || c.lastSeq != nil || c.readOwed || c.readHolder != nil {
		t.Fatalf("INFRA's cursor after the third write is %s, want it reset: following no daemon, nothing owed and no holder", c)
	}
	if deferred, made := rig.clock.deferrals(); deferred != 1 || made != 0 {
		t.Fatalf("the intake deferred %d calls and made %d of them by the third write, want the first write's one call, not made yet", deferred, made)
	}

	rig.clock.advance(time.Duration(ahead.Swap(0)))
	rig.waitFor(5*time.Second, func() bool { _, made := rig.clock.deferrals(); return made >= 1 }, func() string {
		return "the first write's deferred call was not made once the minute had ended on the rig's clock"
	})
	rig.drained("INFRA")
	if deferred := rig.clock.deferredCalls(); deferred != 1 {
		t.Errorf("the intake deferred %d calls, want the first write's 1: the deferred call found the starting read not due and deferred another", deferred)
	}
	if served := b.served(); served != 1 {
		t.Errorf("B served %d reads, want the second write's alone: the deferred call read B", served)
	}

	rig.wakeUp()
	rig.awaitDeferredCalls(2, "the intake, by the third write's wake,")
	rig.wakeLanded("INFRA")
	if served, deferred := b.served(), rig.clock.deferredCalls(); served != 1 || deferred != 2 {
		t.Errorf("after the third write's wake B served %d reads and the intake deferred %d calls, want 1 and 2: that wake read B or deferred more than its one call", served, deferred)
	}
}

func TestAGapFoundRightAfterAGoodStartingReadIsReadWhenItsMinuteEnds(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitWholeReads(1)
	requireWholeRead(t, wholeReadsOf(t, rig.database, "INFRA")[0], ReadReasonStart, true)
	started := lastReadStartedAt(t, rig, "INFRA")

	daemon.serves(daemonState("INFRA", 12, inPhase("testing")))
	rig.clock.advance(10 * time.Second)
	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "testing")))
	holder := rig.lastStreamSeq()
	held := rig.awaitLogRecords(heldLine, 1)
	if delay, _ := held[0]["delay"].(float64); held[0]["streamSeq"] != float64(holder) || held[0]["reason"] != ReadReasonGap ||
		time.Duration(delay) < 45*time.Second || time.Duration(delay) > 50*time.Second {
		t.Fatalf("the message sent back = %v, want the message at 12 (stream sequence %d) holding the gap read for what is left of the starting read's minute, about 50 s", held[0], holder)
	}
	rig.settledHolding(1)
	rig.drained("INFRA")
	if served := daemon.served(); served != 1 {
		t.Fatalf("INFRA's daemon served %d reads within the starting read's minute, want the starting read alone", served)
	}
	if !rig.runUntil(func() bool { return len(wholeReadsOf(t, rig.database, "INFRA")) >= 2 }, 50*time.Second, 70*time.Second) {
		t.Fatalf("the gap read was not made once the starting read's minute ended: INFRA's cursor is %s", cursorOf(t, rig.database, "INFRA"))
	}
	reads := wholeReadsOf(t, rig.database, "INFRA")
	requireWholeRead(t, reads[1], ReadReasonGap, true)
	if apart := lastReadStartedAt(t, rig, "INFRA").Sub(started); apart < ReadRetryAfter || apart > ReadRetryAfter+10*time.Second {
		t.Errorf("the gap read started %s after the starting read on the intake's clock, want a minute, within 10 s", apart)
	}
	rig.waitFor(5*time.Second, func() bool { return currentValues(t, rig.database, "INFRA")["INFRA-1/phase"] == `"testing"` }, func() string {
		return fmt.Sprintf("INFRA-1's phase is %s after the gap read, want 12's testing", currentValues(t, rig.database, "INFRA")["INFRA-1/phase"])
	})
}

func TestAWrittenSettingReachesTheIntakeOnItsNotification(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	seedProject(t, rig.database, "INFRA")
	wake := hubtest.Wakes(t, rig.database, SettingsChannel)[0]
	testwait.Receive(t, "the wake that follows the hub's LISTEN", wake)
	rig.startWith(func(in *Intake) { in.settingsWake = wake })

	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", daemon.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
		t.Fatalf("write INFRA's setting: %v", err)
	}
	daemon.awaitServed(t, "the intake to read the daemon that the setting names", 1)
}
