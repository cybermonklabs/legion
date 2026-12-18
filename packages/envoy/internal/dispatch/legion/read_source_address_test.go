package legion

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// This file holds the tests of a read made for a project's typed address after its daemon takes
// the release that answers the snapshot request (takeOverAfterTheRelease): one deferred inside the
// minute of the last read, one answered busy, and one the intake cuts short for the messages behind
// it (cutCrowded, cutReadLine), with the schema read cut the same way.

// TestAnAddressReadInsideTheMinuteOfTheLastReadIsDeferredAndMade: the read of a typed address is
// deferred, never dropped, where it comes inside ReadRetryAfter of the project's last read. INFRA's
// address is typed, and the first intake reads it (its daemon answers no request). The intake stops,
// INFRA's daemon takes the release that answers, and a second intake takes over at once, inside the
// minute of that read: its call for the address read finds it not due and defers one call for when
// it is (readAnswer.later). INFRA publishes nothing. Once the intake's clock passes the minute, the
// deferred call makes the read, which retires the address.
func TestAnAddressReadInsideTheMinuteOfTheLastReadIsDeferredAndMade(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedTypedProject(t, rig.database, "INFRA", daemon.URL)
	daemons := rig.snapshotDaemons()
	rig.start()
	rig.awaitWholeReads(1)
	requireWholeRead(t, wholeReadsOf(t, rig.database, "INFRA")[0], ReadReasonStart, true)
	rig.stop()

	daemons.answer("INFRA", wholeAnswer(t, daemonState("INFRA", 10, planning("INFRA")), 10, 1))
	rig.acceptBound = 20 * time.Second
	deferred := rig.clock.deferredCalls()
	rig.start()
	rig.awaitDeferredCalls(deferred+1, "the take-over, inside the minute of INFRA's read,")
	rig.drained("INFRA")
	if reads := wholeReadsOf(t, rig.database, "INFRA"); len(reads) != 1 {
		t.Fatalf("INFRA's whole reads inside the minute are %v, want the starting read alone", reads)
	}

	rig.clock.advance(ReadRetryAfter + time.Second)
	reads := rig.awaitWholeReadsOf("INFRA", 2)
	requireWholeRead(t, reads[1], ReadReasonAddress, true)
	if retiredAt(t, rig.database, "INFRA") == nil {
		t.Errorf("INFRA's address is typed after the deferred read took its daemon's snapshot, want it retired")
	}
}

// heldAnswer is a daemon's answer that accepts a snapshot request (part 0) and holds its body back,
// for the test to publish (rig.mustPublishSnapshot) or never.
func heldAnswer(request snapshotRequestSeen) []map[string]any {
	return []map[string]any{partZero(request, rigRun)}
}

// busyAnswer is a daemon's answer to a snapshot request that is the error busy
// (contracts.LegionStateSnapshotBusy): another snapshot of the daemon is in flight.
func busyAnswer(request snapshotRequestSeen) []map[string]any {
	return []map[string]any{errorAnswer(request, rigRun, contracts.LegionStateSnapshotBusy)}
}

// takeOverAfterTheRelease opens a rig whose INFRA address is typed, which a first intake reads at
// 10 (planning) while INFRA's daemon answers no snapshot request. That intake stops, and the daemon
// takes the release that answers the request: it answers each request from then on with answers
// in turn, and every request past them with the last. A second intake then takes over, a minute
// after the starting read, and its take-over calls for the address read. It answers the rig, the
// responder, the fake daemon behind INFRA's address and the rows the starting read stored.
func takeOverAfterTheRelease(t *testing.T, answers ...snapshotAnswer) (*intakeRig, *snapshotDaemons, *fakeDaemon, []string) {
	t.Helper()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedTypedProject(t, rig.database, "INFRA", daemon.URL)
	daemons := rig.snapshotDaemons()
	rig.start()
	rig.awaitStartingRead("INFRA")
	read := storedRows(t, rig.database, "INFRA")
	rig.stop()

	var mu sync.Mutex
	daemons.answer("INFRA", func(request snapshotRequestSeen) []map[string]any {
		mu.Lock()
		answer := answers[0]
		if len(answers) > 1 {
			answers = answers[1:]
		}
		mu.Unlock()
		return answer(request)
	})
	rig.acceptBound = 20 * time.Second
	rig.start()
	return rig, daemons, daemon, read
}

// requireOneCut fails unless the rig logged one cut of INFRA's read (cutReadLine), for reasons, with
// waiting messages and request, "none" for a read cut as it registered.
func (r *intakeRig) requireOneCut(reasons string, waiting int, request string) {
	r.t.Helper()
	if cut := r.logRecords(cutReadLine); len(cut) != 1 || cut[0]["project"] != "INFRA" || cut[0]["reasons"] != reasons ||
		cut[0]["waiting"] != float64(waiting) || cut[0]["request"] != request {
		r.t.Errorf("the cut lines are %v, want one naming INFRA, %s, %d messages waiting and the request %s", cut, reasons, waiting, request)
	}
}

// TestABurstPastTheCapDuringACutAddressReadLosesNoMove: a burst of moves past the cap while an
// address read is in flight loses no move. An address read is made where no sequence gap stands,
// so each move the stream holds past the cursor is recorded as its own change, the read is cut
// short once stateKeepWaiting of its project's messages are keyed to its runner, the answer the
// daemon serves to it is recorded once it comes, and the moves that pass the cap all the same are
// taken from the stream by the fill they queue. INFRA's address is typed and read at 10, and its
// daemon takes the release that answers the snapshot request (takeOverAfterTheRelease): the
// take-over's address read is in flight, the daemon accepting the request and holding its answer
// back. Work the test queues holds INFRA's runner behind the read (holdRunner), so the runner falls
// behind the moves as a busy one does. INFRA publishes 22 moves back to back, 11 to 32, each to a
// phase of its own. The read is cut short at the eighth, its request named in cutReadLine, and owes
// the address read again; 16 moves wait on the runner and the rest pass the cap, the first of them
// holding the read and the others acknowledged beside the runner (crowdedLine). The runner is let
// go: the moves run in their order and the fill takes those past the cap from the stream, which
// fillLine says. The daemon's answer then comes, whole at 32, and is recorded as the late read: a
// good address read, logged as late, that retires the address and keeps nothing pending, since the
// cursor stands at its sequence already. Once the minute passes, the move that held the read comes
// back, finds nothing owed and is acknowledged. Every move is in the stored history in order, only
// the take-over's request was published after the starting read's, the address retired with no
// read beyond the late one, and the cursor stands at 32 owing nothing, with no holder. Without the
// fill, the moves past the cap would have been acknowledged unapplied and left a gap read owed,
// whose snapshot records their last value alone.
func TestABurstPastTheCapDuringACutAddressReadLosesNoMove(t *testing.T) {
	t.Parallel()
	rig, daemons, _, read := takeOverAfterTheRelease(t, heldAnswer)
	held := rig.awaitRequests(daemons.taken, 2)[1]
	letRunner := rig.holdRunner("INFRA")

	want := append(slices.Clone(read), rig.publishMoves(11, 32)...)
	rig.awaitPastTheCap()
	letRunner()
	rig.waitFor(20*time.Second, func() bool {
		return lastSeqOf(t, rig, "INFRA") == 32
	}, func() string {
		return fmt.Sprintf("INFRA's cursor is %s, want every move of the burst taken, through 32", cursorOf(t, rig.database, "INFRA"))
	})
	body := daemonState("INFRA", 32, inPhase("move 32"))
	rig.mustPublishSnapshot("INFRA", bodyMessages(held, rigRun, gzipPieces(t, strings.NewReader(body), 1), len(body), 32)...)
	reads := rig.awaitWholeReadsOf("INFRA", 2)
	requireWholeRead(t, reads[1], ReadReasonAddress, true)
	rig.clock.advance(ReadRetryAfter + time.Second)
	rig.settled()
	rig.drained("INFRA")

	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("INFRA's stored rows are\n%v\nwant\n%v", got, want)
	}
	if reads := wholeReadsOf(t, rig.database, "INFRA"); len(reads) != 2 {
		t.Errorf("INFRA's whole reads are %v, want the starting read and the late address read alone", reads)
	}
	if requests := daemons.requestsOf("INFRA"); len(requests) != 2 {
		t.Errorf("INFRA's daemon was asked %d times, want the starting read's request and the take-over's alone", len(requests))
	}
	rig.requireFilledLast()
	rig.requireOneCut(ReadReasonAddress, stateKeepWaiting, held.id)
	if late := rig.wholeReadLinesOf("INFRA", 2)[1]; late["late"] != true || late["pending"] != false || late["request"] != held.id {
		t.Errorf("the late read's line = %v, want it late, keeping nothing pending, naming the request %s", late, held.id)
	}
	if retiredAt(t, rig.database, "INFRA") == nil {
		t.Errorf("INFRA's address is typed after its daemon's late answer, want it retired")
	}
	if seq, found := pendingSeqOf(t, rig.database, "INFRA"); found {
		t.Errorf("INFRA's snapshot is pending at %d, want none: the cursor stood at the late answer's sequence", seq)
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.lastSeq == nil || *c.lastSeq != 32 || c.readOwed || c.readHolder != nil {
		t.Errorf("INFRA's cursor is %s, want it at 32 with nothing owed and no holder", c)
	}
}

// TestAnAddressReadThatStartsBehindAFullRunnerIsCutAsItRegisters: a read made where no sequence
// gap stands that starts with stateKeepWaiting of its project's messages keyed to its runner
// already, the message that makes it among them, is cut as it registers, before its fetch
// publishes any request (cutCrowded, reads). INFRA's address is typed and read at 10. Its runner is
// held while INFRA's daemon boots at 11, which calls for the address read, and moves from 12 to
// 19, so nine messages wait there; then the runner is let go. The boot's read is cut at once: no
// snapshot request is published, the cut line names nine messages and no request, no message
// reaches the crowded key, every move is stored, and the cursor owes the address read, held by the
// boot. Once the minute passes the boot makes it: INFRA's daemon answers whole at 20, past the
// cursor, so the read keeps the cursor and retires the address, and the move at 20 records the
// snapshot after itself. A read cut only for each message keyed after it began would hold the
// runner its whole length with the runner full, and a message past the cap would be skipped.
func TestAnAddressReadThatStartsBehindAFullRunnerIsCutAsItRegisters(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedTypedProject(t, rig.database, "INFRA", daemon.URL)
	daemons := rig.snapshotDaemons()
	rig.start()
	rig.awaitStartingRead("INFRA")
	read := storedRows(t, rig.database, "INFRA")
	daemons.answer("INFRA", wholeAnswer(t, daemonState("INFRA", 20, inPhase("move 20")), 20, 1))

	release := rig.holdRunner("INFRA")
	rig.publish("INFRA", booted(11, stateSchema, 2))
	boot := rig.storedSeq()
	want := slices.Clone(read)
	for seq := 12; seq <= 19; seq++ {
		want = append(want, rig.publishMove(seq))
	}
	rig.waitFor(20*time.Second, func() bool { return rig.waitingOn("INFRA") == 9 }, func() string {
		return fmt.Sprintf("%d of INFRA's messages wait on its held runner, want the boot and the eight moves", rig.waitingOn("INFRA"))
	})
	release()
	// Every message has run: each one the durable has not acknowledged is parked, the boot holding
	// the owed read where its read was cut.
	rig.waitFor(20*time.Second, func() bool {
		_, judged := rig.judgedOrWaiting("INFRA")
		return judged && rig.waitingOn("INFRA") == 0 && !rig.intake.readsNow("INFRA")
	}, func() string {
		read, _ := rig.judgedOrWaiting("INFRA")
		return fmt.Sprintf("INFRA's messages have not all run once its runner was let go: %s", read)
	})

	if requests := daemons.requestsOf("INFRA"); len(requests) != 1 {
		t.Errorf("INFRA's daemon was asked %d times, want the starting read's request alone: a read cut as it registers publishes none", len(requests))
	}
	rig.requireOneCut(ReadReasonAddress, 9, "none")
	if crowded := rig.logRecords(crowdedLine); len(crowded) != 0 {
		t.Errorf("messages acknowledged unapplied beside INFRA's runner: %v, want none", crowded)
	}
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("INFRA's stored rows are\n%v\nwant\n%v", got, want)
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.lastSeq == nil || *c.lastSeq != 19 || !slices.Equal(c.readReasons, []string{ReadReasonAddress}) ||
		c.readHolder == nil || uint64(*c.readHolder) != boot {
		t.Errorf("INFRA's cursor is %s, want it at 19 owing the address read, held by the boot (stream sequence %d)", c, boot)
	}

	rig.clock.advance(ReadRetryAfter + time.Second)
	reads := rig.awaitWholeReadsOf("INFRA", 2)
	requireWholeRead(t, reads[1], ReadReasonAddress, true)
	want = append(want, rig.publishMove(20))
	rig.settled()
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("INFRA's stored rows after the address read are\n%v\nwant\n%v", got, want)
	}
	if retiredAt(t, rig.database, "INFRA") == nil {
		t.Errorf("INFRA's address is typed after its daemon answered, want it retired")
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.lastSeq == nil || *c.lastSeq != 20 || c.readOwed || c.readHolder != nil {
		t.Errorf("INFRA's cursor is %s, want it at 20 with nothing owed and no holder", c)
	}
}

// TestACutAddressReadNoDaemonAnswersIsOwedNoMore: a read made for the address alone that the
// intake cut short, and whose snapshot request no daemon answers within the accept bound of its
// start, leaves the address read owed no more: no daemon of a release that answers the request
// runs, and the read would only be cut again while INFRA's messages keep coming. INFRA's address
// is typed and read at 10, and its daemon still answers no request: the take-over calls for the
// address read, and INFRA's eight moves cut it short.
//   - Cut within the accept bound: the read waits for an answer when the moves cut it, and reads
//     no address. The cursor owes the address read again until the intake's clock passes the
//     accept bound.
//   - Cut while the address is read: the accept bound has passed with no answer, and the read
//     reads the address in the request's place, which INFRA's daemon holds, when the moves cut it.
//
// Then the cursor owes nothing and names no holder, the address served no read but the starting
// read's and the one the cut ended, and the line that says so is logged once, naming INFRA.
func TestACutAddressReadNoDaemonAnswersIsOwedNoMore(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// reading is whether the moves cut the read while it reads the address, and served how many
		// reads the address serves in all.
		reading bool
		served  int
	}{
		{name: "cut within the accept bound", served: 1},
		{name: "cut while the address is read", reading: true, served: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIntakeRig(t)
			daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
			seedTypedProject(t, rig.database, "INFRA", daemon.URL)
			daemons := rig.snapshotDaemons()
			rig.start()
			rig.awaitStartingRead("INFRA")
			rig.stop()
			if tc.reading {
				daemon.holds(t)
			} else {
				// The daemon answers nothing, and the cut comes while the read waits for its answer:
				// the test moves the rig's clock past the accept bound itself, once the read is cut.
				daemons.answer("INFRA", silentAnswer)
				rig.acceptBound = 20 * time.Second
			}
			rig.start()
			request := rig.awaitRequests(daemons.taken, 2)[1]
			if tc.reading {
				daemon.awaitServed(t, "the take-over's read to read INFRA's address once no daemon accepted its request", 2)
			}
			rig.publishMoves(11, 10+stateKeepWaiting)
			rig.settledHolding(1)
			rig.requireOneCut(ReadReasonAddress, stateKeepWaiting, request.id)
			if !tc.reading {
				if c := cursorOf(t, rig.database, "INFRA"); !slices.Equal(c.readReasons, []string{ReadReasonAddress}) {
					t.Fatalf("control: INFRA's cursor after the cut is %s, want it owing the address read again", c)
				}
				rig.clock.advance(rig.acceptBound)
			}

			var c cursorRow
			rig.waitFor(20*time.Second, func() bool {
				c = cursorOf(t, rig.database, "INFRA")
				return !c.readOwed && c.readHolder == nil
			}, func() string {
				return fmt.Sprintf("INFRA's cursor is %s, want nothing owed and no holder once no daemon answered within the accept bound", c)
			})
			if served := daemon.served(); served != tc.served {
				t.Errorf("INFRA's address served %d reads, want %d: the starting read's, and the cut read's where the cut ended its address read", served, tc.served)
			}
			if lines := rig.awaitLogRecords(unansweredLine, 1); len(lines) != 1 || lines[0]["project"] != "INFRA" {
				t.Errorf("the lines of an unanswered cut read are %v, want one naming INFRA", lines)
			}
			if reads := wholeReadsOf(t, rig.database, "INFRA"); len(reads) != 1 {
				t.Errorf("INFRA's whole reads are %v, want the starting read alone", reads)
			}
		})
	}
}

// TestACutSchemaReadAnsweredLateKeepsItsSnapshotWhereTheCursorHasNotPassedIt: the late answer of a
// schema read the intake cut short is kept pending where its snapshot is still past the cursor, so
// what the migration rewrote lands after the moves at or below it, and keeps nothing where the
// cursor has passed it. INFRA's address is retired and its daemon answers the snapshot request: its
// starting read takes the snapshot at 10. The daemon then boots at 11 under a new schema version,
// whose migration rewrote INFRA-1's tree outside any event, and the boot's schema read is in flight,
// its answer held back, while INFRA moves from 12 to 18: the read is cut short once
// stateKeepWaiting messages are keyed to INFRA's runner, the boot among them, and the moves are
// applied, so the cursor stands at 18, owing the schema read, held by the boot.
//   - At 20, past the cursor: the late answer is kept pending at 20 and owes the schema read no
//     more; the moves at 19 and 20 then come, and the batch that reaches 20 records the rewritten
//     tree after them.
//   - At 15, which the cursor has passed: the late answer keeps nothing, owes the schema read no
//     more, and its line says it kept nothing pending; the tree is never recorded.
func TestACutSchemaReadAnsweredLateKeepsItsSnapshotWhereTheCursorHasNotPassedIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		seq     int
		pending bool
	}{
		{name: "past the cursor", seq: 20, pending: true},
		{name: "passed by the cursor", seq: 15},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIntakeRig(t)
			rig.acceptBound = 20 * time.Second
			daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
			seedLegionProject(t, rig.database, "INFRA", daemon.URL)
			daemons := rig.snapshotDaemons()
			daemons.answer("INFRA", wholeAnswer(t, daemonState("INFRA", 10, planning("INFRA")), 10, 1))
			rig.start()
			rig.awaitStartingRead("INFRA")
			want := storedRows(t, rig.database, "INFRA")

			daemons.answer("INFRA", heldAnswer)
			rig.publish("INFRA", booted(11, stateSchema+1, 2))
			held := rig.awaitRequests(daemons.taken, 2)[1]
			want = append(want, rig.publishMoves(12, 18)...)
			rig.settledHolding(1)
			rig.requireOneCut(ReadReasonSchema, stateKeepWaiting, held.id)
			if c := cursorOf(t, rig.database, "INFRA"); c.lastSeq == nil || *c.lastSeq != 18 || !slices.Equal(c.readReasons, []string{ReadReasonSchema}) {
				t.Fatalf("control: INFRA's cursor after the cut is %s, want it at 18 owing the schema read", c)
			}

			migrated := strings.Replace(daemonState("INFRA", tc.seq,
				strings.Replace(inPhase(fmt.Sprintf("move %d", tc.seq)), `"tree":"INFRA-1"`, `"tree":"INFRA-root"`, 1)),
				fmt.Sprintf(`"schemaVersion":%d`, stateSchema), fmt.Sprintf(`"schemaVersion":%d`, stateSchema+1), 1)
			rig.mustPublishSnapshot("INFRA", bodyMessages(held, rigRun, gzipPieces(t, strings.NewReader(migrated), 1), len(migrated), tc.seq)...)
			reads := rig.awaitWholeReadsOf("INFRA", 2)
			requireWholeRead(t, reads[1], ReadReasonSchema, true)
			if late := rig.wholeReadLinesOf("INFRA", 2)[1]; late["late"] != true || late["pending"] != tc.pending {
				t.Errorf("the late read's line = %v, want it late, with pending %t", late, tc.pending)
			}
			seq, found := pendingSeqOf(t, rig.database, "INFRA")
			if found != tc.pending || (found && seq != int64(tc.seq)) {
				t.Errorf("INFRA's pending snapshot is at %d (found %t), want one at %d: %t", seq, found, tc.seq, tc.pending)
			}
			if c := cursorOf(t, rig.database, "INFRA"); c.readOwed || c.readHolder != nil {
				t.Errorf("INFRA's cursor after the late answer is %s, want the schema read owed no more and no holder", c)
			}

			if tc.pending {
				want = append(want, rig.publishMove(19), rig.publishMove(20), `INFRA-1/tree="INFRA-root"`)
			}
			rig.clock.advance(ReadRetryAfter + time.Second)
			rig.settled()
			if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
				t.Errorf("INFRA's stored rows are\n%v\nwant\n%v", got, want)
			}
			if seq, found := pendingSeqOf(t, rig.database, "INFRA"); found {
				t.Errorf("INFRA's snapshot is still pending at %d, want it recorded and gone", seq)
			}
		})
	}
}

// TestACutReadDuringAWriteOfAnotherURLOwesNothingOnTheResetCursor: a write of the setting that
// names another daemon while a read made for the address is in flight resets the cursor, and the
// cut of that read then owes nothing on it, since the read the reset calls for is the starting
// read; the read's late answer, of the daemon the setting no longer names, records nothing. INFRA's
// address is typed and read at 10, and its daemon takes the release that answers the snapshot
// request (takeOverAfterTheRelease): the take-over's address read is in flight, its answer held
// back, when a PUT names another address. INFRA's eight moves then cut the read short, each a
// message of the store the setting named before. The cursor owes no address read, the late answer
// is not recorded, which the line of a read whose source moved says, and the new address stays
// typed.
func TestACutReadDuringAWriteOfAnotherURLOwesNothingOnTheResetCursor(t *testing.T) {
	t.Parallel()
	rig, daemons, _, _ := takeOverAfterTheRelease(t, heldAnswer)
	held := rig.awaitRequests(daemons.taken, 2)[1]
	other := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", other.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
		t.Fatalf("point INFRA at another daemon: %v", err)
	}
	rig.publishMoves(11, 10+stateKeepWaiting)
	rig.settled()
	rig.requireOneCut(ReadReasonAddress, stateKeepWaiting, held.id)

	body := daemonState("INFRA", 18, inPhase("move 18"))
	rig.mustPublishSnapshot("INFRA", bodyMessages(held, rigRun, gzipPieces(t, strings.NewReader(body), 1), len(body), 18)...)
	moved := rig.awaitLogRecords(sourceMovedLine, 1)
	rig.drained("INFRA")
	if c := cursorOf(t, rig.database, "INFRA"); slices.Contains(c.readReasons, ReadReasonAddress) {
		t.Errorf("INFRA's cursor is %s, want no address read owed on the cursor the write reset", c)
	}
	if moved[0]["project"] != "INFRA" {
		t.Errorf("the line of a read whose source moved = %v, want it naming INFRA", moved[0])
	}
	if reads := wholeReadsOf(t, rig.database, "INFRA"); len(reads) != 1 {
		t.Errorf("INFRA's whole reads are %v, want the starting read alone: the late answer is of the daemon the setting named before", reads)
	}
	if retiredAt(t, rig.database, "INFRA") != nil {
		t.Errorf("INFRA's new address retired at the late answer of the daemon the setting named before")
	}
}

// TestAnAddressReadAnsweredBusyIsOwedAgainAndItsRetryKeepsTheCursor: a failed address read is owed
// again for the address, not for retry, so the read after it is made where no sequence gap stands
// too, and records each move the stream holds past the cursor as its own change. INFRA's address is
// typed and read at 10, and its daemon takes the release that answers the snapshot request
// (takeOverAfterTheRelease): it answers the take-over's address read busy, a failed read, after
// which the cursor owes the address read and nothing else, and no message holds it. A minute on,
// INFRA's move at 11 makes the owed read, and the daemon accepts it and holds its answer back while
// INFRA moves at 12, 13 and 14, each to a phase of its own; it then answers whole at 14. The read
// keeps the cursor at 10 and retires the address, and the four moves are applied after it: the
// stored history is the starting read's rows, then each move, and nothing else. A read owed for
// retry would have recorded its snapshot at 14 and moved the cursor there, so the history would
// hold the last move alone.
func TestAnAddressReadAnsweredBusyIsOwedAgainAndItsRetryKeepsTheCursor(t *testing.T) {
	t.Parallel()
	rig, daemons, _, read := takeOverAfterTheRelease(t, busyAnswer, heldAnswer)
	reads := rig.awaitWholeReadsOf("INFRA", 2)
	requireWholeRead(t, reads[1], ReadReasonAddress, false)
	requireFailedWith(t, "the take-over's address read", reads[1], ErrSnapshotBusy)
	rig.drained("INFRA")
	if c := cursorOf(t, rig.database, "INFRA"); c.lastSeq == nil || *c.lastSeq != 10 ||
		!slices.Equal(c.readReasons, []string{ReadReasonAddress}) || c.readHolder != nil {
		t.Errorf("INFRA's cursor after the busy answer is %s, want it at 10 owing the address read again, not a retry, with no holder", c)
	}
	if retiredAt(t, rig.database, "INFRA") != nil {
		t.Fatalf("INFRA's address retired at a read its daemon answered busy")
	}

	rig.clock.advance(ReadRetryAfter + time.Second)
	want := append(slices.Clone(read), rig.publishMove(11))
	retry := rig.awaitRequests(daemons.taken, 3)[2]
	for seq := 12; seq <= 14; seq++ {
		want = append(want, rig.publishMove(seq))
	}
	rig.waitFor(20*time.Second, func() bool { return rig.waitingOn("INFRA") == 4 }, func() string {
		return fmt.Sprintf("%d of INFRA's messages wait on its runner, want the move at 11, whose read is in flight, and the three behind it", rig.waitingOn("INFRA"))
	})
	body := daemonState("INFRA", 14, inPhase("move 14"))
	rig.mustPublishSnapshot("INFRA", bodyMessages(retry, rigRun, gzipPieces(t, strings.NewReader(body), 1), len(body), 14)...)
	rig.settled()

	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("INFRA's stored rows are\n%v\nwant\n%v", got, want)
	}
	reads = wholeReadsOf(t, rig.database, "INFRA")
	if len(reads) != 3 {
		t.Fatalf("INFRA's whole reads are %v, want the starting read, the busy address read and its retry", reads)
	}
	requireWholeRead(t, reads[2], ReadReasonAddress, true)
	if retiredAt(t, rig.database, "INFRA") == nil {
		t.Errorf("INFRA's address is typed after its daemon answered the retry, want it retired")
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.lastSeq == nil || *c.lastSeq != 14 || c.readOwed || c.readHolder != nil {
		t.Errorf("INFRA's cursor is %s, want it at 14 with nothing owed and no holder", c)
	}
	if seq, found := pendingSeqOf(t, rig.database, "INFRA"); found {
		t.Errorf("INFRA's snapshot is still pending at %d after the move that reached it, want it recorded and gone", seq)
	}
}

// TestAnAddressReadAGapJoinsIsNotCutShortAndIsOwedForRetry: a read is cut short for the messages
// behind it, and owed again for its own reasons when it fails, only where every reason it is made
// for is one made where no sequence gap stands; one that a gap joins is the catch-up the gap calls
// for. INFRA's address is typed and read at 10, and its daemon answers the take-over's address
// read busy (takeOverAfterTheRelease), so the cursor owes the address read. A minute on, INFRA's
// message at 13 comes past a gap and makes the read, for the address and the gap; the daemon
// accepts it and holds its answer back while stateKeepWaiting+2 more messages wait on INFRA's
// runner behind it, and then answers busy. The read is recorded, failed, under the address with
// both its reasons, and no cut is logged: it was in flight until the answer. The cursor owes it for
// retry, and the gap the messages behind it call for after that, and the message at 13 holds it.
func TestAnAddressReadAGapJoinsIsNotCutShortAndIsOwedForRetry(t *testing.T) {
	t.Parallel()
	rig, daemons, _, _ := takeOverAfterTheRelease(t, busyAnswer, heldAnswer)
	rig.awaitWholeReadsOf("INFRA", 2)
	rig.drained("INFRA")
	if c := cursorOf(t, rig.database, "INFRA"); !slices.Equal(c.readReasons, []string{ReadReasonAddress}) {
		t.Fatalf("control: INFRA's cursor after the busy answer is %s, want it owing the address read", c)
	}

	rig.clock.advance(ReadRetryAfter + time.Second)
	rig.publishMove(13)
	request := rig.awaitRequests(daemons.taken, 3)[2]
	behind := stateKeepWaiting + 2
	for seq := 14; seq < 14+behind; seq++ {
		rig.publishMove(seq)
	}
	rig.waitFor(20*time.Second, func() bool { return rig.waitingOn("INFRA") == 1+behind }, func() string {
		return fmt.Sprintf("%d of INFRA's messages wait on its runner, want the message at 13, whose read is in flight, and the %d behind it", rig.waitingOn("INFRA"), behind)
	})
	rig.mustPublishSnapshot("INFRA", busyAnswer(request)...)
	reads := rig.awaitWholeReadsOf("INFRA", 3)
	rig.settledHolding(1)

	requireWholeRead(t, reads[2], ReadReasonAddress, false)
	requireFailedWith(t, "the read the address and the gap joined", reads[2], ErrSnapshotBusy)
	if line := rig.wholeReadLinesOf("INFRA", 3)[2]; line["reasons"] != ReadReasonAddress+","+ReadReasonGap {
		t.Errorf("the read's line = %v, want it made for the address and the gap", line)
	}
	if cut := rig.logRecords(cutReadLine); len(cut) != 0 {
		t.Errorf("the cut lines are %v, want none: a read a gap joins is never cut short", cut)
	}
	if c := cursorOf(t, rig.database, "INFRA"); !slices.Equal(c.readReasons, []string{ReadReasonRetry, ReadReasonGap}) || c.readHolder == nil {
		t.Errorf("INFRA's cursor is %s, want it owing the read for retry, then the gap the messages behind it call for, held by the message at 13", c)
	}
}
