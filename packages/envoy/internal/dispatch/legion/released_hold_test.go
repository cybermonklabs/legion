//go:build testhooks

package legion

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	bRun, bStore = "3c9e5a71-8b2d-4f06-a4e1-7d0b6c2f9a38", "9a4f2c6e-1d7b-4e38-b5a0-2e8c7f1d6b49"
	cRun, cStore = "6f1b8d2a-4e7c-4a59-9d3b-0c5e2a7f8b16", "1e7c3b9d-5a2f-4c86-8e0b-4d6a1f9c2e73"
)

func (r *intakeRig) windowed(readWindow time.Duration) {
	r.t.Helper()
	r.stateOptions = append(r.stateOptions, WithTimeout(readWindow))
}

func (r *intakeRig) finishedThrough(seq uint64) func() bool {
	return func() bool {
		info, err := r.durableInfoOn(r.reading)
		return err == nil && info.AckFloor.Stream >= seq && info.NumAckPending == 0 && info.NumPending == 0
	}
}

func (r *intakeRig) handBacksOf() map[uint64]int {
	handBacks := map[uint64]int{}
	for _, line := range r.logRecords(heldLine) {
		if seq, named := line["streamSeq"].(float64); named {
			handBacks[uint64(seq)]++
		}
	}
	return handBacks
}

func TestEachWriteOfAnotherDaemonEndsTheHoldOfTheMessageBeforeIt(t *testing.T) {
	t.Parallel()
	const readWindow = 3 * time.Second
	rig := newIntakeRig(t)
	rig.windowed(readWindow)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	stall := func() { rig.clock.advance(RequestTimeout) }

	hold := func(name string, named *fakeDaemon, run, store string) uint64 {
		t.Helper()
		rig.waitFor(time.Minute, func() bool { return named.served() >= 1 && cursorOf(t, rig.database, "INFRA").readOwed }, func() string {
			return fmt.Sprintf("the starting read of %s has not failed: INFRA's cursor is %s", name, cursorOf(t, rig.database, "INFRA"))
		})
		rig.publishIn("INFRA", run, store, time.Now().UTC().Truncate(time.Microsecond), false, change(1, "INFRA-1", moved("phase", "merging")))
		held := rig.lastStreamSeq()
		rig.waitFor(time.Minute, func() bool { return rig.handBacksOf()[held] >= 1 }, func() string {
			return fmt.Sprintf("%s's message never went back to the stream holding INFRA's read: %v", name, rig.logRecords(heldLine))
		})
		return held
	}
	write := func(name string, named *fakeDaemon, held uint64, marks []string) {
		t.Helper()
		atWrite := rig.handBacksOf()[held]
		wroteAt := time.Now()
		if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", named.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
			t.Fatalf("point INFRA at %s: %v", name, err)
		}
		rig.wakeUp()
		rig.waitFor(time.Minute, rig.finishedThrough(held), func() string {
			return fmt.Sprintf("the held message at %d is not finished a minute after the write naming %s: %+v", held, name, rig.consumerInfo())
		})
		if took := time.Since(wroteAt); took >= readWindow+time.Second {
			t.Errorf("the held message at %d was finished %s after the write naming %s, want less than %s, the write's starting read of %s and a second",
				held, took.Round(time.Millisecond), name, readWindow+time.Second, readWindow)
		}
		rig.drained("INFRA")
		if served := named.served(); served != 1 {
			t.Errorf("%s served %d reads once the held message at %d was finished, want the write's starting read alone: the message waited for another read of %s, or made one",
				name, served, held, name)
		}
		if after := rig.handBacksOf()[held] - atWrite; after > 1 {
			t.Errorf("the held message at %d went back %d more times after the write naming %s, want at most the one in flight at the write", held, after, name)
		}
		if c := cursorOf(t, rig.database, "INFRA"); !slices.Equal(c.foreignStateIDs, marks) || len(c.releasedHolders) != 0 {
			t.Errorf("INFRA's cursor after the write naming %s is %s, want the stores %v marked as no daemon of INFRA and no message to release", name, c, marks)
		}
	}

	b := newFakeDaemon(t, "")
	b.stalls(stall)
	if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", b.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
		t.Fatalf("point INFRA at B: %v", err)
	}
	rig.wakeUp()
	heldB := hold("B", b, bRun, bStore)

	c := newFakeDaemon(t, "")
	c.stalls(stall)
	write("C", c, heldB, []string{bStore})
	heldC := hold("C", c, cRun, cStore)

	d := newFakeDaemon(t, "")
	d.stalls(stall)
	write("D", d, heldC, []string{cStore})

	for seq, handBacks := range rig.handBacksOf() {
		if handBacks > stateMaxHolds {
			t.Errorf("the message at %d went back %d times, want %d at the most", seq, handBacks, stateMaxHolds)
		}
	}
	released := rig.awaitLogRecords(writeReleasedLine, 2)
	if len(released) != 2 || released[0]["streamSeq"] != float64(heldB) || released[0]["stateId"] != bStore ||
		released[1]["streamSeq"] != float64(heldC) || released[1]["stateId"] != cStore || released[0]["level"] != "INFO" {
		t.Errorf("the releases logged = %v, want B's message at %d, then C's at %d, each at INFO with its store", released, heldB, heldC)
	}
	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); slices.Contains(got, `"merging"`) {
		t.Errorf("the phase's history is %v: a held message was applied", got)
	}
	rig.requireReadsServed("INFRA", daemon, b, c, d)
}

func TestAHeldMessageOfTheStoreASettingNamedBeforeWritesNothingWhenTheNewURLServesThatStore(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")

	daemon.stalls(func() { rig.clock.advance(RequestTimeout) })
	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "merging")))
	holder := rig.lastStreamSeq()
	rig.waitFor(time.Minute, func() bool { return rig.handBacksOf()[holder] >= 1 }, func() string {
		return fmt.Sprintf("the gap's message never went back to the stream holding INFRA's read: %v", rig.logRecords(heldLine))
	})

	relocated := newFakeDaemon(t, daemonState("INFRA", 13, inPhase("implementing")))
	if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", relocated.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
		t.Fatalf("point INFRA at the URL its daemon moved to: %v", err)
	}
	rig.wakeUp()
	if !rig.runUntil(rig.finishedThrough(holder), holdAtLeast, time.Minute) {
		t.Fatalf("the held message is not finished a minute after the write, with the rig's clock moved on to the end of its hand-back of %s at the most: %+v",
			holdAtLeast, rig.consumerInfo())
	}
	rig.waitFor(20*time.Second, func() bool {
		c := cursorOf(t, rig.database, "INFRA")
		return c.lastSeq != nil && *c.lastSeq == 13
	}, func() string {
		return fmt.Sprintf("the write's starting read of the URL the daemon moved to is not recorded: INFRA's cursor is %s", cursorOf(t, rig.database, "INFRA"))
	})
	if c := cursorOf(t, rig.database, "INFRA"); c.stateID == nil || *c.stateID != rigStateID || c.previousStateID != nil || len(c.foreignStateIDs) != 0 ||
		len(c.releasedHolders) != 0 || c.readOwed || c.readHolder != nil {
		t.Errorf("INFRA's cursor is %s, want it at the read's 13 in the store %s, no store recorded or marked, no message to release, nothing owed and no holder", c, rigStateID)
	}
	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); slices.Contains(got, `"merging"`) || !slices.Contains(got, `"implementing"`) {
		t.Errorf("the phase's history is %v, want the read's implementing and not the held message's merging", got)
	}
	released := rig.awaitLogRecords(writeReleasedLine, 1)
	if len(released) != 1 || released[0]["streamSeq"] != float64(holder) || released[0]["stateId"] != rigStateID {
		t.Errorf("the releases logged = %v, want one naming the held message at %d and the store %s", released, holder, rigStateID)
	}
	if served := relocated.served(); served != 1 {
		t.Errorf("the URL the daemon moved to served %d reads, want the write's starting read alone", served)
	}
	rig.requireReadsServed("INFRA", daemon, relocated)
}

func TestASecondWriteOfAnotherDaemonKeepsTheReleaseOfAMessageStillOut(t *testing.T) {
	t.Parallel()
	const aRun, aStore = "d5a8c3e1-9f2b-4d76-8a0e-3b7c1f6d2e94", "2f9d6b3a-8e1c-4a57-b6d0-9c4e7a1f3b82"
	const left = 15 * time.Second
	rig := newIntakeRig(t)
	a := newFakeDaemon(t, "")
	a.refuses(http.StatusServiceUnavailable)
	seedLegionProject(t, rig.database, "INFRA", a.URL)
	rig.start()
	rig.awaitWholeReads(1)
	requireWholeRead(t, wholeReadsOf(t, rig.database, "INFRA")[0], ReadReasonStart, false)
	due := lastReadStartedAt(t, rig, "INFRA").Add(ReadRetryAfter)
	rig.clock.advance(due.Add(-left).Sub(rig.clock.Now()))

	hold := func(name, run, store string) (uint64, *withheldHandBack) {
		t.Helper()
		out := rig.withholdOf(rig.lastStreamSeq() + 1)
		rig.publishIn("INFRA", run, store, time.Now().UTC().Truncate(time.Microsecond), false, change(1, "INFRA-1", moved("phase", "merging")))
		held := rig.lastStreamSeq()
		rig.waitFor(time.Minute, func() bool { return rig.handBacksOf()[held] >= 1 }, func() string {
			return fmt.Sprintf("%s's message never went back to the stream holding INFRA's read: %v", name, rig.logRecords(heldLine))
		})
		if _, back := out.await(); back.Before(due) {
			t.Errorf("%s's message went back to the stream until %s on the intake's clock, want until INFRA's next read is due, ReadRetryAfter after A's failed starting read began, at %s",
				name, back.Format(time.RFC3339Nano), due.Format(time.RFC3339Nano))
		}
		return held, out
	}
	write := func(name string, named *fakeDaemon) []int64 {
		t.Helper()
		if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", named.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
			t.Fatalf("point INFRA at %s: %v", name, err)
		}
		released := cursorOf(t, rig.database, "INFRA").releasedHolders
		rig.wakeUp()
		rig.wakeLanded("INFRA")
		return released
	}

	h1, h1Out := hold("A", aRun, aStore)
	if delay, _ := rig.logRecords(heldLine)[0]["delay"].(float64); time.Duration(delay) > left || time.Duration(delay) < left-5*time.Second {
		t.Fatalf("A's message went back to the stream for %s, want the %s or so left of the minute, so it is still out at the second write", time.Duration(delay), left)
	}
	b := newFakeDaemon(t, "")
	b.refuses(http.StatusServiceUnavailable)
	if released := write("B", b); !slices.Equal(released, []int64{int64(h1)}) {
		t.Fatalf("INFRA's released holders after the write naming B are %v, want A's message at %d alone", released, h1)
	}
	h2, h2Out := hold("B", bRun, bStore)
	c := newFakeDaemon(t, daemonStateIn("INFRA", 20, inPhase("implementing"), cStore, cRun))
	if released, want := write("C", c), []int64{int64(h1), int64(h2)}; !slices.Equal(released, want) {
		t.Errorf("INFRA's released holders after the write naming C are %v, want %v: A's message, still out, then B's", released, want)
	}
	h1Out.release()
	h2Out.release()
	if next, armed := rig.clock.nextDue(); !armed || next.Before(due) {
		t.Fatalf("the earliest deadline armed on the rig's clock once A's and B's messages are let go is %s (armed %v), want none before INFRA's next read is due at %s: a hand-back or a deferred call comes back before the read is due: %v",
			next.Format(time.RFC3339Nano), armed, due.Format(time.RFC3339Nano), rig.clock.Armed())
	}
	rig.clock.advance(left)

	rig.waitFor(time.Minute, func() bool { return len(cursorOf(t, rig.database, "INFRA").releasedHolders) == 0 }, func() string {
		return fmt.Sprintf("INFRA's cursor still records released messages a minute after the write naming C: %s", cursorOf(t, rig.database, "INFRA"))
	})
	testwait.Holds(5*time.Second, 25*time.Millisecond, func() bool { return len(rig.logRecords(writeReleasedLine)) >= 2 })
	var released []string
	for _, line := range rig.logRecords(writeReleasedLine) {
		released = append(released, fmt.Sprintf("%v %v %v", line["streamSeq"], line["stateId"], line["level"]))
	}
	slices.Sort(released)
	want := []string{fmt.Sprintf("%d %s INFO", h1, aStore), fmt.Sprintf("%d %s INFO", h2, bStore)}
	slices.Sort(want)
	if !slices.Equal(released, want) {
		t.Errorf("the releases logged = %v, want %v: A's message and B's, each once at INFO with its store", released, want)
	}
	for name, held := range map[string]uint64{"A": h1, "B": h2} {
		if handBacks := rig.handBacksOf()[held]; handBacks != 1 {
			t.Errorf("%s's message at %d went back to the stream %d times, want once, before the write that ended its hold", name, held, handBacks)
		}
	}
	rig.waitFor(time.Minute, rig.finishedThrough(h2), func() string {
		return fmt.Sprintf("the released messages are not finished a minute after the write naming C: %+v", rig.consumerInfo())
	})
	rig.waitFor(20*time.Second, func() bool {
		cur := cursorOf(t, rig.database, "INFRA")
		return cur.stateID != nil && *cur.stateID == cStore
	}, func() string {
		return fmt.Sprintf("C's starting read is not recorded: INFRA's cursor is %s", cursorOf(t, rig.database, "INFRA"))
	})

	if cur := cursorOf(t, rig.database, "INFRA"); !slices.Equal(slices.Sorted(slices.Values(cur.foreignStateIDs)), slices.Sorted(slices.Values([]string{aStore, bStore}))) ||
		len(cur.releasedHolders) != 0 || cur.readOwed || cur.readHolder != nil {
		t.Errorf("INFRA's cursor is %s, want A's store and B's marked as no daemon of INFRA, no message recorded as released, nothing owed and no holder", cur)
	}
	if served := []int{a.served(), b.served(), c.served()}; !slices.Equal(served, []int{1, 0, 1}) {
		t.Errorf("A, B and C served %v reads, want [1 0 1]: A's failed starting read and C's starting read alone, and no read of a released message", served)
	}
	if reads := wholeReadsOf(t, rig.database, "INFRA"); len(reads) != 2 {
		t.Errorf("INFRA's whole reads are %v, want A's failed starting read and C's starting read alone", reads)
	} else {
		requireWholeRead(t, reads[1], ReadReasonStart, true)
	}
	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); slices.Contains(got, `"merging"`) {
		t.Errorf("the phase's history is %v: a released message was applied", got)
	}
}

func markedRig(t *testing.T) (*intakeRig, *fakeDaemon) {
	t.Helper()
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
	reads := wholeReadsOf(t, rig.database, "INFRA")
	requireWholeRead(t, reads[len(reads)-1], ReadReasonStart, true)
	if cur := cursorOf(t, rig.database, "INFRA"); cur.stateID == nil || *cur.stateID != cStore || cur.previousStateID == nil ||
		*cur.previousStateID != rigStateID || len(cur.foreignStateIDs) != 0 {
		t.Fatalf("INFRA's cursor after C's starting read is %s, want C's store %s, A's store %s recorded and no store marked", cur, cStore, rigStateID)
	}

	for i := range 3 {
		rig.publishIn("INFRA", bRun, bStore, time.Now().UTC().Truncate(time.Microsecond), false, change(20+i, "INFRA-1", moved("phase", "merging")))
	}
	rig.settled()
	rig.drained("INFRA")
	if served := c.served(); served != 2 {
		t.Fatalf("C served %d reads, want its starting read and one store read for B's messages", served)
	}
	reads = wholeReadsOf(t, rig.database, "INFRA")
	requireWholeRead(t, reads[len(reads)-1], ReadReasonStore, true)
	if cur := cursorOf(t, rig.database, "INFRA"); !slices.Equal(cur.foreignStateIDs, []string{bStore}) || cur.stateID == nil || *cur.stateID != cStore ||
		cur.readOwed || cur.readHolder != nil {
		t.Fatalf("INFRA's cursor after B's messages is %s, want B's store %s marked, C's store %s, nothing owed and no holder", cur, bStore, cStore)
	}
	if held := rig.logRecords(heldLine); len(held) != 0 {
		t.Fatalf("the messages sent back = %v, want none: no message of B holds a read", held)
	}
	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); slices.Contains(got, `"merging"`) {
		t.Fatalf("the phase's history is %v: a message of B was applied", got)
	}
	if served := b.served(); served != 1 {
		t.Fatalf("B served %d reads, want its failed starting read alone", served)
	}
	return rig, b
}

func TestADaemonWhoseReadsAllFailedMakesOneReadOnceTheSettingNamesAVerifiedDaemon(t *testing.T) {
	t.Parallel()
	rig, _ := markedRig(t)
	if drops := rig.awaitLogRecords(otherStoreLine, 1); len(drops) != 1 || drops[0]["stateId"] != bStore || drops[0]["cursorStateId"] != cStore {
		t.Errorf("the drops logged = %v, want one naming B's store %s and C's store %s", drops, bStore, cStore)
	}
	if drops := rig.logRecords(forgottenLine); len(drops) != 0 {
		t.Errorf("the drops logged as the daemon the setting named before = %v, want none: B's store is no store a write recorded", drops)
	}
}

func TestAWriteBackToADaemonMarkedAsNoDaemonOfTheProjectAppliesItsMessages(t *testing.T) {
	t.Parallel()
	rig, b := markedRig(t)
	rig.clock.advance(ReadRetryAfter + time.Second)
	b.serves(daemonStateIn("INFRA", 30, inPhase("testing"), bStore, bRun))
	if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", b.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
		t.Fatalf("point INFRA back at B: %v", err)
	}
	if c := cursorOf(t, rig.database, "INFRA"); len(c.foreignStateIDs) != 0 || c.previousStateID == nil || *c.previousStateID != cStore {
		t.Fatalf("INFRA's cursor after the write back to B is %s, want no store marked and C's store %s recorded", c, cStore)
	}
	rig.wakeUp()
	rig.awaitWholeReads(5)
	reads := wholeReadsOf(t, rig.database, "INFRA")
	requireWholeRead(t, reads[len(reads)-1], ReadReasonStart, true)
	if c := cursorOf(t, rig.database, "INFRA"); c.stateID == nil || *c.stateID != bStore || c.lastSeq == nil || *c.lastSeq != 30 || len(c.foreignStateIDs) != 0 {
		t.Fatalf("INFRA's cursor after the read of B is %s, want it at the read's 30 in B's store %s, with no store marked", c, bStore)
	}

	rig.publishIn("INFRA", bRun, bStore, time.Now().UTC().Truncate(time.Microsecond), false, change(31, "INFRA-1", moved("phase", "reviewing")))
	rig.publishIn("INFRA", bRun, bStore, time.Now().UTC().Truncate(time.Microsecond), false, change(32, "INFRA-1", claimMoved("tester", "working")))
	rig.settled()
	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); !slices.Equal(got, []string{`"planning"`, `"implementing"`, `"testing"`, `"reviewing"`}) {
		t.Errorf("the phase's history is %v, want A's planning, C's implementing, B's read's testing and B's event's reviewing, and no merging", got)
	}
	if claim := currentValues(t, rig.database, "INFRA")["INFRA-1/claim.tester"]; claim != `"working"` {
		t.Errorf("the tester's claim is %q, want B's event's working", claim)
	}
	requireLastSeq(t, rig.database, "INFRA", 32)
	if held := rig.logRecords(heldLine); len(held) != 0 {
		t.Errorf("the messages sent back = %v, want none", held)
	}
}

func TestTheMarksOfStoresThatAreNoDaemonOfTheProjectKeepTheNewestEight(t *testing.T) {
	t.Parallel()
	const senders = 9
	stores := make([]string, senders)
	for i := range stores {
		stores[i] = fmt.Sprintf("%08d-6b1e-4c2a-9d3f-5e7a0b4c8d21", i+1)
	}
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	send := func(store string) {
		t.Helper()
		rig.clock.advance(ReadRetryAfter + time.Second)
		rig.publishIn("INFRA", rig.run, store, time.Now().UTC().Truncate(time.Microsecond), false, change(11, "INFRA-1", moved("phase", "merging")))
		rig.settled()
	}

	for i, store := range stores {
		send(store)
		if served := daemon.served(); served != i+2 {
			t.Fatalf("INFRA's daemon served %d reads after the message of sender %d, want its starting read and one store read for each sender", served, i+1)
		}
	}
	if c := cursorOf(t, rig.database, "INFRA"); !slices.Equal(c.foreignStateIDs, stores[1:]) {
		t.Fatalf("INFRA's cursor marks %v after %d senders, want the newest 8 stores %v", c.foreignStateIDs, senders, stores[1:])
	}

	send(stores[4])
	rig.drained("INFRA")
	if served := daemon.served(); served != 10 {
		t.Errorf("INFRA's daemon served %d reads after a message of a store still marked, want 10: that message made a read", served)
	}
	send(stores[0])
	if served := daemon.served(); served != 11 {
		t.Errorf("INFRA's daemon served %d reads after the first sender's next message, want 11: one store read again, once its mark went", served)
	}
	reads := wholeReadsOf(t, rig.database, "INFRA")
	requireWholeRead(t, reads[len(reads)-1], ReadReasonStore, true)
	if c, want := cursorOf(t, rig.database, "INFRA"), append(slices.Clone(stores[2:]), stores[0]); !slices.Equal(c.foreignStateIDs, want) || c.readOwed {
		t.Errorf("INFRA's cursor is %s, want the stores %v marked, the first sender's newest, and nothing owed", c, want)
	}
	if held := rig.logRecords(heldLine); len(held) != 0 {
		t.Errorf("the messages sent back = %v, want none", held)
	}
	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); slices.Contains(got, `"merging"`) {
		t.Errorf("the phase's history is %v: a sender's message was applied", got)
	}
}
