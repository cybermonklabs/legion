package legion

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// lastSeqOf is project's cursor's last_seq, 0 for none.
func lastSeqOf(t *testing.T, rig *intakeRig, project string) int64 {
	t.Helper()
	var last int64
	if err := rig.database.Pool.QueryRow(context.Background(),
		`select coalesce(max(last_seq), 0) from legion_event_cursors where project = $1`, project).Scan(&last); err != nil {
		t.Fatalf("read the cursor of %s: %v", project, err)
	}
	return last
}

// TestFifteenProjectsInSlowReadsLeaveTheWindowAMessageOfAnotherProject: R3 holds back no project
// behind another project's read, and each project that owes a read holds at most one message of
// the consumer's window. A project keeps at most stateMaxWaiting messages waiting on its runner,
// the one in a read included; past that, one message holds the read it owes and goes back to the
// stream, and the others are acknowledged (judgeCrowded). So a project in a slow read holds
// stateMaxWaiting+1 messages of the durable's window of stateMaxAckPending, 17 of 256, and fifteen
// such projects hold 255. Fifteen projects each make a gap read that their daemon holds, and each
// publishes stateMaxWaiting+2 more messages while that read is held. The test waits until every
// one of them has been delivered and judged: each slow project's first message past the cap has
// gone back to the stream holding the read after the one in flight, and the slow projects hold
// exactly that share of the window. A message of a sixteenth project is then applied in its usual
// time, and no slow project's daemon is asked for another read.
func TestFifteenProjectsInSlowReadsLeaveTheWindowAMessageOfAnotherProject(t *testing.T) {
	t.Parallel()
	const slow = 15
	const usual = 3 * time.Second
	window := slow * (stateMaxWaiting + 1)
	rig := newIntakeRig(t)
	projects := make([]string, slow)
	daemons := make([]*fakeDaemon, slow)
	for i := range slow {
		projects[i] = fmt.Sprintf("SLOW%02d", i+1)
		daemons[i] = newFakeDaemon(t, daemonState(projects[i], 10, planning(projects[i])))
		seedLegionProject(t, rig.database, projects[i], daemons[i].URL)
	}
	quick := newFakeDaemon(t, daemonState("QUICK", 10, planning("QUICK")))
	seedLegionProject(t, rig.database, "QUICK", quick.URL)
	rig.start()
	rig.awaitWholeReads(slow + 1)
	// Each starting read's minute passes, so each project's gap read is due at once.
	rig.clock.advance(ReadRetryAfter + time.Second)

	releases := make([]func(), slow)
	for i, daemon := range daemons {
		releases[i] = daemon.holds(t)
	}
	for _, project := range projects {
		rig.publish(project, change(12, project+"-1", moved("phase", "testing")))
	}
	rig.waitFor(30*time.Second, func() bool {
		return !slices.ContainsFunc(daemons, func(daemon *fakeDaemon) bool { return daemon.served() < 2 })
	}, func() string { return "a slow project's gap read never began" })
	for _, project := range projects {
		for seq := 13; seq < 13+stateMaxWaiting+2; seq++ {
			rig.publish(project, change(seq, project+"-1", moved("phase", "testing")))
		}
	}
	last := rig.lastStreamSeq()
	testwait.Until(t, fmt.Sprintf("the slow projects' messages to reach the intake: every message through stream sequence %d delivered, one of each slow project's gone back to the stream (%d in all) and %d held of the window (the last read is the lines sent back and the consumer)",
		last, slow, window), func() (string, bool) {
		info := rig.consumerInfo()
		holds := len(rig.logRecords(heldLine))
		return fmt.Sprintf("%d sent back, %+v", holds, info), info.Delivered.Stream >= last && holds == slow && info.NumAckPending == window
	})

	published := time.Now()
	rig.publish("QUICK", change(11, "QUICK-1", moved("phase", "implementing")))
	if !testwait.Holds(usual, 25*time.Millisecond, func() bool { return lastSeqOf(t, rig, "QUICK") >= 11 }) {
		t.Errorf("QUICK's message was not applied within %s of its publish while fifteen projects were in slow reads: the window is full: %+v",
			usual, rig.consumerInfo())
	} else {
		t.Logf("QUICK's message was applied %s after its publish", time.Since(published).Round(time.Millisecond))
	}
	// The intake acknowledges QUICK's message after applyMessage commits QUICK's cursor (deliver), so
	// the window can still count that message when the cursor reads 11: the test waits for the count.
	testwait.Until(t, fmt.Sprintf("the slow projects to hold %d messages of the window, %d waiting on each runner and one held each (the last read is the count held)",
		window, stateMaxWaiting), func() (int, bool) {
		held := rig.consumerInfo().NumAckPending
		return held, held == window
	})
	// The window counts a held message from its delivery, and the intake logs heldLine only once
	// its hand-back is made (deliver): the count can be in place a moment before the line is.
	if holds := rig.awaitLogRecords(heldLine, slow); len(holds) != slow {
		t.Errorf("%d messages went back to the stream, want one for each slow project: %v", len(holds), holds)
	}
	for i, daemon := range daemons {
		if served := daemon.served(); served != 2 {
			t.Errorf("%s's daemon served %d reads, want its starting read and its gap read alone", projects[i], served)
		}
	}
	for _, release := range releases {
		release()
	}
}

// TestAProjectPastTheCapDuringAGoodReadThatGoesQuietIsReadWithinTheMinute: R3 keeps a project that
// goes quiet at most one minute behind while its reads succeed. INFRA's gap read at 12 is in flight,
// held by its daemon, which serves 30. Near the end of that read's minute on the intake's clock,
// INFRA publishes 15 messages at or below 30, 13 to 27, which wait on INFRA's runner behind the
// read, and then 31 to 33, past the read's snapshot and past the cap of 16 messages waiting
// (stateMaxWaiting, read-rule-cases row 8.1): each owes a gap read, which the read in flight does
// not clear (recordWhole), the first of them holds it and goes back to the stream until the minute
// ends, and the other two join it and are acknowledged. So while 31 holds the read, gone back
// once, INFRA holds 17 messages of the window: 16 waiting on its runner, 12 to 27, and 31. The
// read succeeds at 30, and INFRA goes quiet. Within the time left of the minute and a few seconds,
// a gap read is made, and INFRA-1's phase reaches 33's reviewing.
//
// 31 goes back for no more than the time left of the minute, on the intake's clock. Its hand-back
// is armed on the rig's clock, which moves to its end once INFRA has gone quiet (runUntil), by no
// more than that time left: the read 31's redelivery makes begins no sooner than a minute after
// the gap read at 30 began. Once every message is acknowledged and INFRA's runner has run what was
// queued on it, INFRA's daemon has served three reads.
//
// The test catches a cap other than 16. It reads the window while the first message past the cap
// has gone back once: that message goes back again each holdAtLeast once the minute is over, and
// is let go after stateMaxHolds hand-backs, after which INFRA holds one message fewer. With a cap
// of 15 INFRA holds 16 messages while that message has gone back once, and with a cap of 17, 18.
//
// It reads the window once the durable has delivered every message the rig stored and each one not
// acknowledged waits on INFRA's runner or is parked (goodReadPastTheCap.window, judgedOrWaiting),
// so 32 and 33 have joined 31's hold by then. The durable counts no message pending before the
// stream signals it of the message (rigState.received), so the counts alone read 17 held with 32
// and 33 not yet delivered. A test that let the read at 30 land then would have it land before
// either is judged: no message would have skipped past its snapshot, so it would clear 31's hold,
// and 32 would take the hold of the next read and go back to the stream too. The redelivery of one
// of the two makes that read, runUntil stops there, and the other stays parked on the rig's clock
// and is never acknowledged. TestForcedOrderTheWindowOfAProjectPastTheCapWaitsForItsLastMessages
// holds the stream's signals of 32 and 33 and checks that the window read waits for them.
func TestAProjectPastTheCapDuringAGoodReadThatGoesQuietIsReadWithinTheMinute(t *testing.T) {
	t.Parallel()
	read := startGoodReadPastTheCap(t)
	for seq := 31; seq <= 33; seq++ {
		read.publishPastCap(seq)
	}
	read.awaitWindow()
	read.finish()
}

// pastTheCapLeft is what is left of the gap read's minute, on the intake's clock, when the messages
// past the cap of goodReadPastTheCap arrive.
const pastTheCapLeft = 5 * time.Second

// goodReadPastTheCap is the scenario of
// TestAProjectPastTheCapDuringAGoodReadThatGoesQuietIsReadWithinTheMinute, which
// TestForcedOrderTheWindowOfAProjectPastTheCapWaitsForItsLastMessages runs with the stream's
// signal of 32 and 33 held: INFRA's gap read at 12 in flight, which its daemon holds until release,
// and minuteEnds, the end of that read's minute on the intake's clock. The test publishes the
// messages past the cap (publishPastCap).
type goodReadPastTheCap struct {
	t          *testing.T
	rig        *intakeRig
	daemon     *fakeDaemon
	release    func()
	minuteEnds time.Time
}

// startGoodReadPastTheCap takes the scenario to its messages past the cap: INFRA's gap read at 12
// begins and its daemon holds it, serving 30, every later read serves 33, the intake's clock moves
// to pastTheCapLeft short of the read's minute, and 13 to 27 wait on INFRA's runner behind the read.
func startGoodReadPastTheCap(t *testing.T) *goodReadPastTheCap {
	t.Helper()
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
	// The gap read at 30 began as the daemon was called: the read after it is due a minute on, on
	// the intake's clock.
	minuteEnds := lastReadStartedAt(t, rig, "INFRA").Add(ReadRetryAfter)
	// The read in flight serves the state at 30, which it took as it began; any later read serves 33.
	daemon.serves(daemonState("INFRA", 33, inPhase("reviewing")))
	rig.clock.advance(ReadRetryAfter - pastTheCapLeft)
	for seq := 13; seq <= 27; seq++ {
		rig.publish("INFRA", change(seq, "INFRA-1", moved("phase", "implementing")))
	}
	return &goodReadPastTheCap{t: t, rig: rig, daemon: daemon, release: release, minuteEnds: minuteEnds}
}

// publishPastCap publishes INFRA's message at seq, past the gap read's snapshot: 31 moves INFRA-1
// to testing, 32 to merging and 33 to reviewing.
func (g *goodReadPastTheCap) publishPastCap(seq int) {
	g.t.Helper()
	phase := map[int]string{31: "testing", 32: "merging", 33: "reviewing"}[seq]
	g.rig.publish("INFRA", change(seq, "INFRA-1", moved("phase", phase)))
}

// window reads INFRA's share of the durable's window while the first message past the cap has gone
// back once, and reports whether it is the one the test wants: every message the rig stored is
// delivered and each one not acknowledged waits on INFRA's runner or is parked (judgedOrWaiting),
// one message has gone back (heldLine), and 17 messages wait for their acknowledgement, 16 on
// INFRA's runner and the one gone back. So 32 and 33 have been judged beside the runner and
// acknowledged. It answers what it read, for a failure to print.
func (g *goodReadPastTheCap) window() (string, bool) {
	g.t.Helper()
	read, judged := g.rig.judgedOrWaiting("INFRA")
	holds, held := len(g.rig.logRecords(heldLine)), g.rig.consumerInfo().NumAckPending
	return fmt.Sprintf("%s; %d gone back, %d held", read, holds, held), judged && holds == 1 && held == 17
}

// awaitWindow waits for the window the test wants (window), and fails the test unless the message
// that went back is 31, the first message past the cap, holding the gap read for what is left of the
// read's minute on the intake's clock.
func (g *goodReadPastTheCap) awaitWindow() {
	g.t.Helper()
	var read string
	g.rig.waitFor(20*time.Second, func() bool {
		var wanted bool
		read, wanted = g.window()
		return wanted
	}, func() string {
		return fmt.Sprintf("INFRA's window while the first message past the cap has gone back once is %s, want every message delivered and 17 held: 16 waiting on its runner and that message (%+v)",
			read, g.rig.consumerInfo())
	})
	if holds := g.rig.logRecords(heldLine); holds[0]["seq"] != float64(31) || holds[0]["reason"] != ReadReasonGap {
		g.t.Errorf("the message sent back = %v, want 31, the first message past the cap, holding the gap read", holds)
	} else if delay, _ := holds[0]["delay"].(float64); time.Duration(delay) < holdAtLeast || time.Duration(delay) > pastTheCapLeft {
		g.t.Errorf("31 went back for %s, want the %s or less left of the minute of the gap read at 30 on the intake's clock", time.Duration(delay), pastTheCapLeft)
	}
}

// finish lets the gap read at 30 land, with INFRA quiet after it, and fails the test unless a gap
// read made once that read's minute has ended moves INFRA-1's phase to 33's reviewing, every message
// is acknowledged, and INFRA's daemon has served three reads.
func (g *goodReadPastTheCap) finish() {
	g.t.Helper()
	t, rig := g.t, g.rig
	g.release()
	read := time.Now()
	// 31's hand-back is armed on the rig's clock for what is left of the minute: runUntil moves the
	// clock to it once INFRA has gone quiet, by no more than pastTheCapLeft.
	if !rig.runUntil(func() bool {
		return currentValues(t, rig.database, "INFRA")["INFRA-1/phase"] == `"reviewing"`
	}, pastTheCapLeft, pastTheCapLeft+15*time.Second) {
		t.Fatalf("%s after the read at 30, with INFRA quiet, INFRA-1's phase is %s and INFRA's cursor is %s: the events past the cap were never read",
			time.Since(read).Round(time.Second), currentValues(t, rig.database, "INFRA")["INFRA-1/phase"], cursorOf(t, rig.database, "INFRA"))
	}
	rig.awaitWholeReads(3)
	reads := wholeReadsOf(t, rig.database, "INFRA")
	if len(reads) != 3 {
		t.Fatalf("INFRA's whole reads are %v, want the starting read, the gap read at 30 and one more", reads)
	}
	requireWholeRead(t, reads[1], ReadReasonGap, true)
	requireWholeRead(t, reads[2], ReadReasonGap, true)
	if started := lastReadStartedAt(t, rig, "INFRA"); started.Before(g.minuteEnds) {
		t.Errorf("the read after the gap read at 30 began at %s, want it once that read's minute ended, at %s",
			started.Format(time.RFC3339Nano), g.minuteEnds.Format(time.RFC3339Nano))
	}
	// Each message is acknowledged once its read has landed (settled), and a barrier on INFRA's
	// runner runs after whatever was queued there: the count of reads is final.
	rig.settled()
	rig.drained("INFRA")
	if served := g.daemon.served(); served != 3 {
		t.Errorf("INFRA's daemon served %d reads, want the starting read and two gap reads", served)
	}
}

// TestMessagesPastTheCapOfAProjectWithNoCursorHoldOneMessageAndAreReadOnTheRunner: row 8.1 for a
// project whose setting was written while no settings wake reached the intake, so it has no cursor
// yet. Its first message makes the starting read on the project's runner, and INFRA's daemon holds
// the answer, a state at 30. While that read is held, near the end of its minute on the intake's
// clock, INFRA publishes 15 more messages at or below 30, which wait on the runner behind it, and
// then 31 to 33, past the read's snapshot and past the cap of stateMaxWaiting. Those make no read
// beside the runner: the project is given a cursor that follows no daemon, which records the gap
// read they owe, the first of them holds that read and the other two are acknowledged, so INFRA
// holds stateMaxWaiting+1 messages of the window. Once the starting read lands, the gap read is
// made on the runner too, and INFRA-1's phase reaches 33's reviewing; once every message is
// acknowledged and INFRA's runner has run what was queued on it, INFRA's daemon has served those
// two reads alone.
func TestMessagesPastTheCapOfAProjectWithNoCursorHoldOneMessageAndAreReadOnTheRunner(t *testing.T) {
	t.Parallel()
	// left is what is left of the starting read's minute when the messages past the cap arrive.
	const left = 5 * time.Second
	rig := newIntakeRig(t)
	rig.start()
	daemon := newFakeDaemon(t, daemonState("INFRA", 30, inPhase("implementing")))
	release := daemon.holds(t)
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	var cursors int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from legion_event_cursors where project = 'INFRA'`).Scan(&cursors); err != nil || cursors != 0 {
		t.Fatalf("INFRA has %d cursors before its first message (%v), want none", cursors, err)
	}

	rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "implementing")))
	rig.waitFor(20*time.Second, func() bool { return daemon.served() >= 1 }, func() string {
		return "INFRA's first message never made the starting read"
	})
	// The read in flight serves the state at 30, which it took as it began; any later read serves 33.
	daemon.serves(daemonState("INFRA", 33, inPhase("reviewing")))
	rig.clock.advance(ReadRetryAfter - left)
	for seq := 12; seq < 12+stateMaxWaiting-1; seq++ {
		rig.publish("INFRA", change(seq, "INFRA-1", moved("phase", "implementing")))
	}
	for seq, past := range []string{"testing", "merging", "reviewing"} {
		rig.publish("INFRA", change(31+seq, "INFRA-1", moved("phase", past)))
	}
	last := rig.lastStreamSeq()
	// JetStream can deliver the messages before Dispatch commits the hold and handles the drops.
	testwait.Until(t, fmt.Sprintf("INFRA to have every message through stream sequence %d delivered, %d messages waiting on its runner and one held, with a message gone back and a drop past the cap logged (the last read is the consumer, the lines sent back and the drops)",
		last, stateMaxWaiting), func() (string, bool) {
		info := rig.consumerInfo()
		holds, drops := len(rig.logRecords(heldLine)), len(rig.logRecords(crowdedLine))
		return fmt.Sprintf("%+v, %d sent back, %d drops", info, holds, drops),
			info.Delivered.Stream >= last && info.NumAckPending == stateMaxWaiting+1 && holds >= 1 && drops >= 1
	})
	if served := daemon.served(); served != 1 {
		t.Errorf("INFRA's daemon served %d reads while its starting read was held, want that read alone: a message past the cap made a read beside the runner", served)
	}
	// The window counted 31 from its delivery; heldLine follows its hand-back (deliver).
	if holds := rig.awaitLogRecords(heldLine, 1); len(holds) != 1 || holds[0]["seq"] != float64(31) || holds[0]["reason"] != ReadReasonGap {
		t.Errorf("the messages sent back = %v, want the first message past the cap, at 31, once, holding the gap read", holds)
	}
	if c := cursorOf(t, rig.database, "INFRA"); !slices.Equal(c.readReasons, []string{ReadReasonGap}) || c.readHolder == nil || c.readHolds != 1 ||
		c.lastSeq != nil || c.stateID != nil {
		t.Errorf("INFRA's cursor while its starting read is held is %s, want one that follows no daemon, owes the gap read and names its holder once", c)
	}
	if drops := rig.awaitLogRecords(crowdedLine, 1); drops[0]["project"] != "INFRA" || drops[0]["reason"] != ReadReasonGap {
		t.Errorf("the drops logged = %v, want one naming INFRA and the gap", drops)
	}

	release()
	// 31's hand-back is armed on the rig's clock for left: runUntil moves the clock to it once the
	// rig is quiet.
	if !rig.runUntil(func() bool {
		return currentValues(t, rig.database, "INFRA")["INFRA-1/phase"] == `"reviewing"`
	}, left, left+15*time.Second) {
		t.Fatalf("after the starting read at 30 INFRA-1's phase is %s and INFRA's cursor is %s: the events past the cap were never read",
			currentValues(t, rig.database, "INFRA")["INFRA-1/phase"], cursorOf(t, rig.database, "INFRA"))
	}
	rig.settled()
	reads := wholeReadsOf(t, rig.database, "INFRA")
	if len(reads) != 2 {
		t.Fatalf("INFRA's whole reads are %v, want the starting read and the gap read", reads)
	}
	requireWholeRead(t, reads[0], ReadReasonStart, true)
	requireWholeRead(t, reads[1], ReadReasonGap, true)
	// Every message is acknowledged once its read has landed (settled), and a barrier on INFRA's
	// runner runs after whatever was queued there: the count of reads is final.
	rig.drained("INFRA")
	if served := daemon.served(); served != 2 {
		t.Errorf("INFRA's daemon served %d reads, want the starting read and the gap read", served)
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.readOwed || c.readHolder != nil || c.lastSeq == nil || *c.lastSeq != 33 {
		t.Errorf("INFRA's cursor is %s, want it at the gap read's 33 with nothing owed and no holder", c)
	}
}

// TestAMessageATakeOverDeliversBeforeItsCallbackIsCountedAgainstTheCap: stateMaxWaiting for the
// messages a take-over delivers at once. A take-over creates the durable at the ack floor the
// process before it left, and the server delivers it the messages past that floor at once, so the
// intake can key them before the take-over records its subject and runs its callback (takenOver).
// Each such message waits on its project's runner as any other, so it is counted among the
// messages that wait there from its keying on: each subscription starts its counts before the
// server can deliver it a message (subscribing).
//
// INFRA's take-over read is good at 10, and the intake stops. INFRA's daemon then holds the answer
// to its next read, a state at 30, and INFRA publishes 12, past a gap, while no intake runs. The
// next intake's take-over delivers 12 at once, and 12 makes the gap read on INFRA's runner. Near
// the end of that read's minute, 13 to 27 wait on the runner behind it, and 31 to 33 arrive past
// the read's snapshot and past the cap: 31, the first, holds the next gap read and goes back to the
// stream, and 32 and 33 join it and are acknowledged, so INFRA holds stateMaxWaiting+1 messages of
// the window. Once the read at 30 lands, INFRA-1's phase reaches 33's reviewing.
//
// The test does not hold the take-over: it relies on the order a take-over that replays a message
// takes, in which the intake keys 12 while the database write that records the subject is under
// way. A take-over that started the counts in its callback, after that write, would count 12 in
// none: 31 would wait on the runner as the 16th message, 32 would hold the gap read, and INFRA
// would hold stateMaxWaiting+2 messages of the window.
func TestAMessageATakeOverDeliversBeforeItsCallbackIsCountedAgainstTheCap(t *testing.T) {
	t.Parallel()
	// left is what is left of the gap read's minute when the messages past the cap arrive.
	const left = 5 * time.Second
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	rig.stop()

	release := daemon.holds(t)
	daemon.serves(daemonState("INFRA", 30, inPhase("implementing")))
	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "implementing")))
	backlog := rig.lastStreamSeq()
	rig.start()
	if start := rig.consumerInfo().Config.OptStartSeq; start != backlog {
		t.Fatalf("control: the take-over's durable starts at %d, want %d, the message at 12 the stopped intake never delivered", start, backlog)
	}
	rig.waitFor(20*time.Second, func() bool { return daemon.served() >= 2 }, func() string {
		return "control: the gap read of the message at 12 never began"
	})

	// The read in flight serves the state at 30, which it took as it began; any later read serves 33.
	daemon.serves(daemonState("INFRA", 33, inPhase("reviewing")))
	rig.clock.advance(ReadRetryAfter - left)
	for seq := 13; seq < 13+stateMaxWaiting-1; seq++ {
		rig.publish("INFRA", change(seq, "INFRA-1", moved("phase", "implementing")))
	}
	for seq, past := range []string{"testing", "merging", "reviewing"} {
		rig.publish("INFRA", change(31+seq, "INFRA-1", moved("phase", past)))
	}
	if held := rig.awaitLogRecords(heldLine, 1)[0]; held["seq"] != float64(31) || held["reason"] != ReadReasonGap || held["handBack"] != float64(1) {
		t.Errorf("the first message sent back = %v, want 31, the first message past the cap, holding the gap read once: the message the take-over delivered at once is counted among no messages waiting on INFRA's runner", held)
	}
	// The window is read once every message is delivered (intakeRig.storedSeq), so the 17 it wants
	// is read with 32 and 33 delivered and judged beside the runner, not before the durable counts
	// them.
	var window int
	var delivered, stored uint64
	if !testwait.Holds(3*time.Second, 25*time.Millisecond, func() bool {
		info := rig.consumerInfo()
		window, delivered, stored = info.NumAckPending, info.Delivered.Stream, rig.storedSeq()
		return info.NumPending == 0 && delivered >= stored && window == stateMaxWaiting+1
	}) {
		t.Errorf("INFRA holds %d messages of the window while 31 holds the gap read, with the durable delivered through stream sequence %d of %d stored, want %d, every message delivered: %d waiting on its runner and 31",
			window, delivered, stored, stateMaxWaiting+1, stateMaxWaiting)
	}
	if served := daemon.served(); served != 2 {
		t.Errorf("INFRA's daemon served %d reads while its gap read was held, want the starting read and that read alone", served)
	}

	release()
	// 31's hand-back is armed on the rig's clock for left: runUntil moves the clock to it once the
	// rig is quiet.
	if !rig.runUntil(func() bool {
		return currentValues(t, rig.database, "INFRA")["INFRA-1/phase"] == `"reviewing"`
	}, left, left+15*time.Second) {
		t.Fatalf("after the gap read at 30 INFRA-1's phase is %s and INFRA's cursor is %s: the events past the cap were never read",
			currentValues(t, rig.database, "INFRA")["INFRA-1/phase"], cursorOf(t, rig.database, "INFRA"))
	}
}

// TestABootOfADroppedStorePastTheCapFindsTheSettingsDaemonAgain: read-rule-cases rows 3.5 and
// 8.1. A boot of a store the cursor drops - a store
// marked as no daemon of the project, or the recorded old store - while the cursor follows the
// setting's URL in another store a read verified, is judged as a message of another store, on the
// project's runner and past the cap of stateMaxWaiting alike: it owes the store read and holds
// it, and its redelivery makes that read. So a daemon that a redeploy started behind the setting's
// URL in that store is found again within about a minute, even where its boot is the project's
// 17th waiting message and no read is in flight.
//
// Each case sets INFRA's setting as TestABootOfAMarkedOrOldStoreWhoseReadFindsTheCursorsStoreUnchangedAppliesNothing
// does: A read well in the rig's store, B whose starting read fails, then C read well in a store of
// its own, so A's store is the recorded old store; for the marked store, B's message marks B's
// store. C's URL comes to serve the dropped store at 41, with no write of the setting, and the
// intake's clock moves ReadRetryAfter and a second on. Work queued on INFRA's runner keeps it busy
// with no read in flight, 16 messages of C's store wait behind that work, and the dropped store's
// boot at 41 arrives past the cap. The test holds the boot to owing the store read and holding it:
// the boot goes back to the stream holding that read, at its hold's first hand-back (heldLine), and
// INFRA's cursor owes the store read alone and names the boot as its holder, while no read is in
// flight. The runner is then let go, and within 75 s of wall-clock time INFRA's cursor follows the
// dropped store at 41. The boot's hand-back is armed on the rig's clock, which runUntil moves on
// to its end once the rig is quiet, a minute of such moves at the most.
//
// C serves the store at the boot's sequence, as a daemon that published the boot does: a daemon
// commits each event before it publishes it. So the cursor reaches 41 whichever delivery makes
// the store read the boot owes: the boot's redelivery, or the first message that waited on the
// runner, which makes a read the cursor owes once it is due, whatever message holds it, none
// included (cursor.readFor). The cursor at 41 so does not show the hold, and the test checks the
// hold before it lets the runner go.
//
// A judgeCrowded that finished the boot as a message of a dropped store (cursor.forgets) while no
// read is in flight would have it owe nothing, and INFRA would stay on C's store.
func TestABootOfADroppedStorePastTheCapFindsTheSettingsDaemonAgain(t *testing.T) {
	t.Parallel()
	const bootRun = "4b8e1d6a-2c7f-4a93-b5e0-9d3c6f1a8e24"
	for _, tc := range []struct {
		name  string
		store string // the store that boots
		marks bool
	}{
		{name: "a store marked as no daemon of the project", store: bStore, marks: true},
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
			if tc.marks {
				rig.publishIn("INFRA", bRun, bStore, time.Now().UTC().Truncate(time.Microsecond), false, change(20, "INFRA-1", moved("phase", "merging")))
				rig.settled()
			}
			if cur := cursorOf(t, rig.database, "INFRA"); cur.stateID == nil || *cur.stateID != cStore || cur.previousStateID == nil ||
				*cur.previousStateID != rigStateID || slices.Contains(cur.foreignStateIDs, bStore) != tc.marks || cur.readOwed {
				t.Fatalf("control: INFRA's cursor before the redeploy is %s, want C's store %s, A's store %s recorded, B's store marked %v and nothing owed",
					cur, cStore, rigStateID, tc.marks)
			}

			// The redeploy: C's URL serves the dropped store, with no write of the setting.
			c.serves(daemonStateIn("INFRA", 41, inPhase("reviewing"), tc.store, bootRun))
			rig.clock.advance(ReadRetryAfter + time.Second)
			release := make(chan struct{})
			let := sync.OnceFunc(func() { close(release) })
			t.Cleanup(let)
			if !rig.intake.durable.Queue("INFRA", func(ctx context.Context) {
				select {
				case <-release:
				case <-ctx.Done():
				}
			}) {
				t.Fatal("control: the intake took no work on INFRA's runner")
			}
			at := time.Now().UTC().Truncate(time.Microsecond)
			for seq := 6; seq < 6+stateMaxWaiting; seq++ {
				rig.publishIn("INFRA", cRun, cStore, at, false, change(seq, "INFRA-1", moved("phase", "implementing")))
			}
			rig.waitFor(20*time.Second, func() bool {
				info := rig.consumerInfo()
				return info.NumPending == 0 && info.NumAckPending >= stateMaxWaiting
			}, func() string {
				return fmt.Sprintf("control: INFRA holds %+v, want %d messages waiting on its runner", rig.consumerInfo(), stateMaxWaiting)
			})
			rig.publishIn("INFRA", bootRun, tc.store, at, false, booted(41, stateSchema, 2))
			boot := rig.lastStreamSeq()
			rig.waitFor(20*time.Second, func() bool { return rig.consumerInfo().NumPending == 0 }, func() string {
				return fmt.Sprintf("control: the boot past the cap was not delivered: %+v", rig.consumerInfo())
			})
			var held map[string]any
			rig.waitFor(20*time.Second, func() bool {
				for _, record := range rig.logRecords(heldLine) {
					if record["streamSeq"] == float64(boot) && record["reason"] == ReadReasonStore {
						held = record
						return true
					}
				}
				return false
			}, func() string {
				return fmt.Sprintf("the boot of %s past the cap (stream sequence %d) never went back to the stream holding the store read: the messages sent back = %v, and INFRA's cursor is %s",
					tc.store, boot, rig.logRecords(heldLine), cursorOf(t, rig.database, "INFRA"))
			})
			if cur := cursorOf(t, rig.database, "INFRA"); held["handBack"] != float64(1) || cur.readHolder == nil || *cur.readHolder != int64(boot) ||
				!slices.Equal(cur.readReasons, []string{ReadReasonStore}) {
				t.Fatalf("the boot went back as %v with INFRA's cursor %s, want its hold's first hand-back, and the cursor owing the store read alone with the boot (stream sequence %d) as its holder",
					held, cur, boot)
			}
			if rig.intake.readsNow("INFRA") {
				t.Fatal("control: a whole read of INFRA is in flight while the boot past the cap is judged")
			}
			let()
			// The boot's hand-back is armed on the rig's clock, and so is any hand-back a message
			// makes once the runner is let go, for ReadRetryAfter at the most (cursor.readFor):
			// runUntil moves the clock on to it once the rig is quiet, a minute of such moves at the
			// most.
			if !rig.runUntil(func() bool {
				cur := cursorOf(t, rig.database, "INFRA")
				return cur.stateID != nil && *cur.stateID == tc.store && cur.lastSeq != nil && *cur.lastSeq == 41
			}, ReadRetryAfter, 75*time.Second) {
				t.Errorf("75 s after the boot of %s past the cap, with no read in flight, INFRA's cursor is %s and C's URL served %d reads: the store read the boot held never found the daemon behind the setting's URL in that store",
					tc.store, cursorOf(t, rig.database, "INFRA"), c.served())
			}
		})
	}
}

// readsLockWaiters counts the statements of the rig's database that wait for a lock on
// legion_reads.
func readsLockWaiters(t *testing.T, rig *intakeRig) int {
	t.Helper()
	var waiters int
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select count(*) from pg_locks
		where not granted and relation = 'legion_reads'::regclass
			and database = (select oid from pg_database where datname = current_database())
	`).Scan(&waiters); err != nil {
		t.Fatalf("count the waits for a lock on legion_reads: %v", err)
	}
	return waiters
}

// cursorWaitersBehindARecord counts the statements of the rig's database that wait for a lock
// (lockwaittest.Waiting) as the readiness of a project's cursor row (positionReadiness[1], the
// select of the row for update that awaitPosition makes outside any transaction), each blocked
// (pg_blocking_pids) by a statement that waits for a lock on legion_reads: a message past the cap
// whose judgeCrowded found its project's cursor row held by a whole read's record (lockCursor,
// without waiting), rolled back, and waits for the row behind that record, which holds it
// (recordWhole, lockCursor) while its insert of the read's row waits (readsLockWaiters).
func cursorWaitersBehindARecord(t *testing.T, rig *intakeRig) int {
	t.Helper()
	var waiters int
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select count(*) from pg_stat_activity waiter
		where waiter.datname = current_database() and `+lockwaittest.Waiting+` and waiter.query = $1
			and exists (
				select from pg_locks record
				where not record.granted and record.relation = 'legion_reads'::regclass
					and record.database = (select oid from pg_database where datname = current_database())
					and record.pid = any(pg_blocking_pids(waiter.pid))
			)
	`, positionReadiness[1]).Scan(&waiters); err != nil {
		t.Fatalf("count the waits for a cursor row behind a whole read's record: %v", err)
	}
	return waiters
}

// TestEventsPastTheCapWhileTheFirstReadOfAProjectWithNoCursorIsRecordedAreApplied: R3-h and the
// second invariant of read-rule-cases. A project with no cursor row is given one that follows no
// daemon by its starting read, before the read calls the daemon (Intake.readWhole, read-rule-cases
// row 7.6). Messages past the cap of stateMaxWaiting that judgeCrowded judges while that read's
// record is written record on that row the gap read they owe, its holder and the sequences they
// skipped. The record, which locks the row (lockCursor), must neither write over them nor miss
// them.
//
// INFRA has a setting and no cursor. Its first message makes the starting read, which serves 30,
// and the test holds the read's record in the database: a lock on legion_reads keeps the insert of
// the read's row waiting, after the record has read INFRA's position. Meanwhile 15 more messages
// at or below 30 wait on INFRA's runner, and 31 to 33 arrive past the cap, past the read's
// snapshot, near the end of the read's minute. The first of them is judged while the record is
// held: its lockCursor finds INFRA's cursor row held by the record, rolls back, and waits for the
// row outside any transaction (awaitPosition, positionReadiness), blocked by the record. The
// lock is let go. INFRA then goes quiet: within the time left of the minute and 15 s, INFRA-1's
// phase reaches 33's reviewing.
//
// 31 goes back for no more than the time left of the minute, on the intake's clock. Its hand-back
// is armed on the rig's clock, which moves to its end once INFRA has gone quiet (runUntil), by no
// more than that time left: the gap read 31's redelivery makes begins no sooner than a minute
// after the starting read began.
//
// A record that read no cursor and upserted one computed from none would clear the gap read, its
// holder and the skipped sequences that judgeCrowded recorded meanwhile: the holder at 31 would
// then be applied at its redelivery, and 32 and 33 would never be read.
func TestEventsPastTheCapWhileTheFirstReadOfAProjectWithNoCursorIsRecordedAreApplied(t *testing.T) {
	t.Parallel()
	// left is what is left of the starting read's minute when the messages past the cap arrive.
	const left = 5 * time.Second
	rig := newIntakeRig(t)
	rig.start()
	daemon := newFakeDaemon(t, daemonState("INFRA", 30, inPhase("implementing")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	var cursors int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from legion_event_cursors where project = 'INFRA'`).Scan(&cursors); err != nil || cursors != 0 {
		t.Fatalf("control: INFRA has %d cursors before its first message (%v), want none", cursors, err)
	}
	lock, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("open the transaction that holds the read's record: %v", err)
	}
	t.Cleanup(func() { _ = lock.Rollback(context.Background()) })
	if _, err := lock.Exec(t.Context(), `lock table legion_reads in share mode`); err != nil {
		t.Fatalf("lock legion_reads: %v", err)
	}

	rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "implementing")))
	rig.waitFor(20*time.Second, func() bool { return daemon.served() >= 1 && readsLockWaiters(t, rig) > 0 }, func() string {
		return fmt.Sprintf("control: the starting read's record does not wait on legion_reads: INFRA's daemon served %d reads", daemon.served())
	})
	// The starting read began as the daemon was called: the read after it is due a minute on, on the
	// intake's clock.
	minuteEnds := lastReadStartedAt(t, rig, "INFRA").Add(ReadRetryAfter)
	// Any later read serves 33.
	daemon.serves(daemonState("INFRA", 33, inPhase("reviewing")))
	rig.clock.advance(ReadRetryAfter - left)
	for seq := 12; seq < 12+stateMaxWaiting-1; seq++ {
		rig.publish("INFRA", change(seq, "INFRA-1", moved("phase", "implementing")))
	}
	for seq, past := range []string{"testing", "merging", "reviewing"} {
		rig.publish("INFRA", change(31+seq, "INFRA-1", moved("phase", past)))
	}
	rig.waitFor(20*time.Second, func() bool {
		info := rig.consumerInfo()
		return info.NumPending == 0 && info.NumAckPending > stateMaxWaiting
	}, func() string {
		return fmt.Sprintf("control: INFRA holds %+v, want %d messages waiting on its runner and the messages past the cap", rig.consumerInfo(), stateMaxWaiting)
	})
	// The first message past the cap is judged beside the runner while the record is held: it waits
	// on INFRA's cursor row outside its transaction, behind the record, which holds the row while
	// its insert waits on legion_reads. A judgement that goes back to the stream (heldLine) before
	// that wait is seen did not wait behind the record, and fails the test at once.
	seen := time.NewTimer(20 * time.Second)
	defer seen.Stop()
	sample := time.NewTicker(25 * time.Millisecond)
	defer sample.Stop()
	for cursorWaitersBehindARecord(t, rig) < 1 {
		if holds := rig.logRecords(heldLine); len(holds) > 0 {
			t.Fatalf("a message past the cap went back to the stream (%v) before any waited on INFRA's cursor row behind the starting read's record", holds)
		}
		select {
		case <-seen.C:
			t.Fatalf("no message past the cap waited on INFRA's cursor row (%q) behind the starting read's record within 20s; the rig holds %+v", positionReadiness[1], rig.consumerInfo())
		case <-sample.C:
		}
	}
	if err := lock.Rollback(t.Context()); err != nil {
		t.Fatalf("let the read's record go: %v", err)
	}
	// 31's hand-back is armed on the rig's clock for what is left of the minute: runUntil moves the
	// clock to it once INFRA has gone quiet, by no more than left.
	if !rig.runUntil(func() bool {
		return currentValues(t, rig.database, "INFRA")["INFRA-1/phase"] == `"reviewing"`
	}, left, left+15*time.Second) {
		t.Fatalf("after the starting read at 30, INFRA-1's phase is %s, INFRA's cursor is %s and its daemon served %d reads: the events past the cap were never read",
			currentValues(t, rig.database, "INFRA")["INFRA-1/phase"], cursorOf(t, rig.database, "INFRA"), daemon.served())
	}
	if holds := rig.logRecords(heldLine); len(holds) != 1 || holds[0]["seq"] != float64(31) || holds[0]["reason"] != ReadReasonGap {
		t.Errorf("the messages sent back = %v, want 31, the first message past the cap, once, holding the gap read", holds)
	} else if delay, _ := holds[0]["delay"].(float64); time.Duration(delay) < holdAtLeast || time.Duration(delay) > left {
		t.Errorf("31 went back for %s, want the %s or less left of the starting read's minute on the intake's clock", time.Duration(delay), left)
	}
	if started := lastReadStartedAt(t, rig, "INFRA"); started.Before(minuteEnds) {
		t.Errorf("the gap read 31 held began at %s, want it once the starting read's minute ended, at %s",
			started.Format(time.RFC3339Nano), minuteEnds.Format(time.RFC3339Nano))
	}
}

// heldTakeOver sets in's take-over hook so that the body of its first take-over is not run but
// handed to the channel it answers, for the test to run where its schedule says, and the body of
// any later take-over runs at once. A test calls it in startHeld's set, before that first take-over.
func heldTakeOver(in *Intake) <-chan func() {
	bodies := make(chan func(), 1)
	var held atomic.Bool
	in.takeOverHook = func(body func()) {
		if held.CompareAndSwap(false, true) {
			bodies <- body
			return
		}
		body()
	}
	return bodies
}

// queuedCalls sets in's call-queued hook to count each starting point callRead queues, and answers
// that count.
func queuedCalls(in *Intake) *atomic.Int32 {
	calls := new(atomic.Int32)
	in.callQueued = func(string) { calls.Add(1) }
	return calls
}

// awaitWaiting waits for the running intake to count want of project's messages waiting on the
// project's runner (intakeRig.waitingOn).
func awaitWaiting(t *testing.T, rig *intakeRig, project string, want int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d of %s's messages to wait on its runner", want, project), func() (int, bool) {
		waiting := rig.waitingOn(project)
		return waiting, waiting == want
	})
}

// keyedThrough publishes a message of project, which has no Legion setting, and waits for the
// intake to drop it (droppedLine). The durable delivers the stream's messages in order, and the
// subscription's callback keys each of them before it takes the next (nats.go runs one
// subscription's callbacks one at a time), so once that message has been handled, every message
// published before it has been keyed. droppedLine is logged once per project per dropLogEvery, so
// each call names a project of its own.
func keyedThrough(t *testing.T, rig *intakeRig, project string) {
	t.Helper()
	rig.publish(project, change(1, project+"-1", moved("phase", "planning")))
	testwait.Until(t, fmt.Sprintf("the intake to drop the message of %s, which has no setting", project), func() (int, bool) {
		dropped := 0
		for _, record := range rig.logRecords(droppedLine) {
			if record["project"] == project {
				dropped++
			}
		}
		return dropped, dropped >= 1
	})
}

// oweTheReadForRetry waits for INFRA's starting read (awaitStartingRead), then writes INFRA's
// setting naming a second daemon, named, which refuses every read, and moves the intake's clock
// past the minute of named's failed starting read (pointAt): INFRA's read is owed for retry and
// due, with the store INFRA followed before recorded, and no message holds it. It fails the test
// where INFRA's cursor is not so, and answers named.
func oweTheReadForRetry(t *testing.T, rig *intakeRig) *fakeDaemon {
	t.Helper()
	rig.awaitStartingRead("INFRA")
	named := newFakeDaemon(t, "")
	named.refuses(http.StatusServiceUnavailable)
	rig.pointAt(named, 2)
	if c := cursorOf(t, rig.database, "INFRA"); !slices.Equal(c.readReasons, []string{ReadReasonRetry}) || c.stateID != nil || c.readHolder != nil ||
		c.previousStateID == nil || *c.previousStateID != rigStateID {
		t.Fatalf("control: INFRA's cursor after the failed starting read is %s, want the read owed for retry, no store, no holder and the store %s recorded", c, rigStateID)
	}
	return named
}

// holdTwoMessages publishes two messages of INFRA in the rig's store, at 11 and 12, each behind
// work it queues on INFRA's runner that holds the runner (holdRunner), and waits for the first to
// be queued on the runner before it queues the second's hold: the second waits on the runner before
// any call the first queues behind itself once let go. The count of messages waiting on a runner
// does not say a message is queued there: messageKey counts it before the subscription's callback
// queues it, so a hold queued at that count can go before it. A message of a project with no setting
// published after it does (keyedThrough), since the callback queues each message before it takes the
// next. It answers the releases of the two holds, in that order.
func holdTwoMessages(t *testing.T, rig *intakeRig) (letFirst, letSecond func()) {
	t.Helper()
	letFirst = rig.holdRunner("INFRA")
	rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "merging")))
	keyedThrough(t, rig, "AFTER11")
	awaitWaiting(t, rig, "INFRA", 1)
	letSecond = rig.holdRunner("INFRA")
	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "merging")))
	keyedThrough(t, rig, "AFTER12")
	awaitWaiting(t, rig, "INFRA", 2)
	return letFirst, letSecond
}

// TestAMessageKeyedBeforeTheTakeOversCallbackRanCountsTowardTheCap: a project keeps at most
// stateMaxWaiting messages waiting on its runner, the messages a take-over's subscription keys
// before the take-over's callback runs included. A take-over subscribes and creates the durable,
// so its subscription is delivered messages and keys them, before it records its deliver subject
// and calls takenOver (delivery's finishTakeOver). The test holds takenOver's body back
// (Intake.takeOverHook) until INFRA's first message, INFRA having no cursor yet, has been keyed to
// its runner and makes the starting read, which INFRA's daemon holds; then the body runs. INFRA
// publishes 15 more messages at or below the read's 30, which wait on the runner behind it, and 31
// to 33 past it: 31, the 17th message the subscription keyed, is the first past the cap, holds the
// gap read and goes back to the stream once, the cursor names it as the read's holder, no read is
// made beside the runner, and INFRA holds stateMaxWaiting+1 messages of the window.
//
// At a869784c takenOver started the counts again at 0, so the first message was counted in none:
// 31 waited on the runner as its 17th message and 32 was the first past the cap, as one CI run of
// TestMessagesPastTheCapOfAProjectWithNoCursorHoldOneMessageAndAreReadOnTheRunner found
// (dispatch://INFRA-3904/comment/47d7a6b4-9f56-485d-98fc-d2434980b987).
func TestAMessageKeyedBeforeTheTakeOversCallbackRanCountsTowardTheCap(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	var bodies <-chan func()
	rig.startHeld(func(in *Intake) { bodies = heldTakeOver(in) })
	daemon := newFakeDaemon(t, daemonState("INFRA", 30, inPhase("implementing")))
	daemon.holds(t)
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)

	rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "implementing")))
	daemon.awaitServed(t, "INFRA's first message to make the starting read", 1)
	body := testwait.Receive(t, "the take-over's body", bodies)
	body()
	for seq := 12; seq < 12+stateMaxWaiting-1; seq++ {
		rig.publish("INFRA", change(seq, "INFRA-1", moved("phase", "implementing")))
	}
	rig.publish("INFRA", change(31, "INFRA-1", moved("phase", "testing")))
	past := rig.lastStreamSeq()
	rig.publish("INFRA", change(32, "INFRA-1", moved("phase", "merging")))
	rig.publish("INFRA", change(33, "INFRA-1", moved("phase", "reviewing")))

	holds := testwait.Until(t, "a message past INFRA's cap to go back to the stream holding the gap read", func() ([]map[string]any, bool) {
		holds := rig.logRecords(heldLine)
		return holds, len(holds) >= 1
	})
	if len(holds) != 1 || holds[0]["streamSeq"] != float64(past) || holds[0]["seq"] != float64(31) || holds[0]["reason"] != ReadReasonGap ||
		holds[0]["handBack"] != float64(1) {
		t.Fatalf("the messages sent back = %v, want one: the first message past the cap, 31 at stream sequence %d, the 17th INFRA's new subscription keyed, holding the gap read once; a message keyed before the take-over's callback ran was counted in none",
			holds, past)
	}
	if c := cursorOf(t, rig.database, "INFRA"); !slices.Equal(c.readReasons, []string{ReadReasonGap}) || c.readHolder == nil || *c.readHolder != int64(past) ||
		c.readHolds != 1 || c.lastSeq != nil || c.stateID != nil {
		t.Errorf("INFRA's cursor while its starting read is held is %s, want one that follows no daemon, owes the gap read and names 31 (stream sequence %d) its holder once", c, past)
	}
	if served := daemon.served(); served != 1 {
		t.Errorf("INFRA's daemon served %d reads while its starting read was held, want that read alone: a message past the cap made a read beside the runner", served)
	}
	// The messages past the cap behind the holder are judged beside the runner: they are
	// acknowledged.
	testwait.Until(t, "every message past INFRA's cap to be judged beside its runner or to wait on it", func() (string, bool) {
		return rig.judgedOrWaiting("INFRA")
	})
	if held := rig.consumerInfo().NumAckPending; held != stateMaxWaiting+1 {
		t.Errorf("INFRA holds %d messages of the window, want %d: %d waiting on its runner and the one holding the gap read",
			held, stateMaxWaiting+1, stateMaxWaiting)
	}
}

// TestACallForTheOwedReadQueuedBeforeTheTakeOversCallbackRanIsQueuedOnce: at most one call for a
// project's owed read waits on its runner (callRead, calling), the call a take-over's subscription
// queues before the take-over's callback runs included. INFRA's setting names a second daemon,
// whose starting read fails, so the read is owed for retry with the store INFRA followed before
// recorded; its minute passes, so the read is due and no message holds it. A second intake takes
// the durable over, and the test holds its takenOver's body back (Intake.takeOverHook). Two
// messages of the store recorded reach INFRA's runner, with work the test holds in front of each,
// so the second waits on the runner before the call the first queues behind itself. The first is
// let go, and calls for the owed read: callRead queues INFRA's starting point (Intake.callQueued
// counts it). The take-over's body then runs, and the second is let go: it calls for the same read
// while that starting point still waits behind it, and queues none. Once the starting point has
// made its read, callRead has queued one call.
//
// At a869784c takenOver emptied calling, so the second message found no call waiting and queued
// another.
func TestACallForTheOwedReadQueuedBeforeTheTakeOversCallbackRanIsQueuedOnce(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	named := oweTheReadForRetry(t, rig)
	rig.stop()

	var bodies <-chan func()
	var calls *atomic.Int32
	rig.startHeld(func(in *Intake) { bodies, calls = heldTakeOver(in), queuedCalls(in) })
	letFirst, letSecond := holdTwoMessages(t, rig)

	letFirst()
	testwait.Until(t, "the first message to queue the call for INFRA's owed read", func() (int32, bool) {
		queued := calls.Load()
		return queued, queued >= 1
	})
	body := testwait.Receive(t, "the take-over's body", bodies)
	body()
	letSecond()
	// The starting point waits behind the second message, so once it has called the daemon the
	// second message has made its call.
	named.awaitServed(t, "the starting point the first message queued to read the daemon the setting names", 2)
	if queued := calls.Load(); queued != 1 {
		t.Errorf("callRead queued %d calls for INFRA's owed read, want 1: the second message called for the read the first had queued while that call still waited behind it, and the take-over's callback, which ran between them, emptied the record of it",
			queued)
	}
}

// TestAReplacedConnectionKeepsTheCountsAndTheCallOfTheSubscriptionItBindsAgain: a connection that
// the bus client replaces binds the intake's subscription again on a handle of its own at the same
// deliver subject, and calls no takenOver (bus.Client's restoreSubscriptions): the messages keyed
// before still wait on their runners, and the call queued before still waits on its runner, so the
// project's cap and its one waiting call hold across it. LINUX, with no cursor, makes its starting
// read at its first message, which its daemon holds, and 15 more messages wait behind it. INFRA's
// read is owed for retry and due, as in
// TestACallForTheOwedReadQueuedBeforeTheTakeOversCallbackRanIsQueuedOnce, and two messages of the
// store it followed before wait on its runner behind work the test holds in front of each; the
// first is let go and queues the call for the owed read. The intake's connection is then closed,
// and its client dials another and binds the subscription again, with no take-over. LINUX's 31 to
// 33 arrive past the read's snapshot: 31, its 17th message, goes past the cap and holds the gap
// read. INFRA's second message is let go, and queues no call: one is waiting.
//
// Counts or calls that began again at each subscription handle would hold LINUX's 31 to 33 on its
// runner, and have INFRA's second message queue a second call.
func TestAReplacedConnectionKeepsTheCountsAndTheCallOfTheSubscriptionItBindsAgain(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	var takeOvers atomic.Int32
	var calls *atomic.Int32
	rig.startWith(func(in *Intake) {
		calls = queuedCalls(in)
		in.takeOverHook = func(body func()) {
			takeOvers.Add(1)
			body()
		}
	})
	named := oweTheReadForRetry(t, rig)

	linux := newFakeDaemon(t, daemonState("LINUX", 30, planning("LINUX")))
	linux.holds(t)
	seedLegionProject(t, rig.database, "LINUX", linux.URL)
	rig.publish("LINUX", change(11, "LINUX-1", moved("phase", "implementing")))
	linux.awaitServed(t, "LINUX's first message to make the starting read", 1)
	for seq := 12; seq < 12+stateMaxWaiting-1; seq++ {
		rig.publish("LINUX", change(seq, "LINUX-1", moved("phase", "implementing")))
	}
	letFirst, letSecond := holdTwoMessages(t, rig)
	awaitWaiting(t, rig, "LINUX", stateMaxWaiting)
	letFirst()
	testwait.Until(t, "INFRA's first message to queue the call for INFRA's owed read", func() (int32, bool) {
		queued := calls.Load()
		return queued, queued >= 1
	})

	replaced := rig.client.Connection()
	replaced.Close()
	testwait.Until(t, "the intake's client to bind its subscription again on a new connection, at the same deliver subject", func() (string, bool) {
		info := rig.consumerInfo()
		bound := rig.client.Connection() != replaced && rig.client.SubOK() && rig.client.SubSubject() == rig.subject &&
			info.PushBound && info.Config.DeliverSubject == rig.subject
		return fmt.Sprintf("the client's subscription delivers on %q (ok %t), the durable is bound %t to %q, want %q",
			rig.client.SubSubject(), rig.client.SubOK(), info.PushBound, info.Config.DeliverSubject, rig.subject), bound
	})
	// The wait above can pass before the server has read the new connection's SUB: the server keeps
	// the replaced connection's subscription until its read loop meets the closed socket (nats-server
	// v2.15.1, server/client.go:1566-1569), and the durable reads as bound while it does. A message
	// published then goes into the closed socket alone and comes back only after the ack wait, so 32,
	// not 31, would be the first message past the cap. A round trip on the new connection returns
	// once the server has read its SUB.
	if err := rig.client.Connection().FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the intake's new connection: %v", err)
	}
	if taken := takeOvers.Load(); taken != 1 {
		t.Fatalf("control: the intake was taken over %d times, want its first take-over alone: the connection replaced is no take-over", taken)
	}

	rig.publish("LINUX", change(31, "LINUX-1", moved("phase", "testing")))
	past := rig.lastStreamSeq()
	rig.publish("LINUX", change(32, "LINUX-1", moved("phase", "merging")))
	rig.publish("LINUX", change(33, "LINUX-1", moved("phase", "reviewing")))
	keyedThrough(t, rig, "QUIET")
	if waiting := rig.waitingOn("LINUX"); waiting != stateMaxWaiting {
		t.Fatalf("%d of LINUX's messages wait on its runner once 31 to 33 are keyed, want %d: the subscription bound again on the new connection counted the messages keyed before it in none, so its 17th went on the runner",
			waiting, stateMaxWaiting)
	}
	holds := testwait.Until(t, "LINUX's message past the cap to go back to the stream holding the gap read", func() ([]map[string]any, bool) {
		holds := rig.logRecords(heldLine)
		return holds, len(holds) >= 1
	})
	if len(holds) != 1 || holds[0]["project"] != "LINUX" || holds[0]["streamSeq"] != float64(past) || holds[0]["seq"] != float64(31) ||
		holds[0]["reason"] != ReadReasonGap || holds[0]["handBack"] != float64(1) {
		t.Errorf("the messages sent back = %v, want one: LINUX's 17th message, 31 at stream sequence %d, past the cap, holding the gap read once", holds, past)
	}
	if c := cursorOf(t, rig.database, "LINUX"); !slices.Equal(c.readReasons, []string{ReadReasonGap}) || c.readHolder == nil || *c.readHolder != int64(past) ||
		c.readHolds != 1 {
		t.Errorf("LINUX's cursor while its starting read is held is %s, want it owing the gap read and naming 31 (stream sequence %d) its holder once", c, past)
	}

	letSecond()
	// The starting point waits behind INFRA's second message, so once it has called the daemon the
	// second message has made its call.
	named.awaitServed(t, "the starting point INFRA's first message queued to read the daemon the setting names", 2)
	if queued := calls.Load(); queued != 1 {
		t.Errorf("callRead queued %d calls for INFRA's owed read, want 1: INFRA's second message called for the read the first had queued before the connection was replaced, while that call still waited behind it",
			queued)
	}
	if taken := takeOvers.Load(); taken != 1 {
		t.Errorf("the intake was taken over %d times, want its first take-over alone", taken)
	}
}

// takeOverAgain stops the running intake (intakeRig.stop), which hands back each message that
// waits on a runner and drops each call queued there, moves the rig's clock by move, and runs the
// same Intake again (intakeRig.runIntake), as a process does that lost the durable's hold and takes
// it again: the durable's bound callback (takenOver) runs at each take-over by the process, its
// first creation and every one after it (delivery.NewHeldDurable), and the intake keeps what it
// counted before. It returns once the second take-over has run that callback's body with the
// durable bound at a deliver subject other than the first. The run hands the intake's messages
// back on the rig's clock (park) and wraps the take-over hook the test set, as the first run did,
// and stops at rig.stop or at the test's end. The test sets the rig's stop budget below 0, so the
// stop gives up the work that holds a runner at once.
func takeOverAgain(t *testing.T, rig *intakeRig, move time.Duration) {
	t.Helper()
	in, first := rig.intake, rig.subject
	rig.stop()
	rig.clock.advance(move)
	rig.runIntake(in, rig.client)
	testwait.Receive(t, "the same intake's second take-over to run its callback", rig.current.tookOver)
	if info := rig.consumerInfo(); !info.PushBound || info.Config.DeliverSubject == first {
		t.Fatalf("control: the durable after the same intake's second take-over is bound %t at %q, want it bound at a deliver subject other than its first, %q",
			info.PushBound, info.Config.DeliverSubject, first)
	}
}

// TestATakeOverByTheSameIntakeStartsTheCountsOfItsNewSubscriptionAgain: a process that takes the
// durable over again delivers at a deliver subject of its own, and the stop of the subscription
// before handed back every message that still waited on a runner, which never reaches deliver, so
// the counts of the subscription before count none of the new one's messages. INFRA, with no
// cursor, makes its starting read at its first message, which its daemon holds, and 15 more wait
// behind it. The same intake stops and runs again past the minute of the read the stop cut short
// (takeOverAgain): the 16 messages come back and wait on INFRA's runner behind the starting read
// again, and 31, the 17th, is the first past the cap: it holds the gap read and goes back to the
// stream once.
//
// Counts that went on across the take-over would count the messages the stop handed back as still
// waiting, so a message redelivered before 31 would go past the cap.
func TestATakeOverByTheSameIntakeStartsTheCountsOfItsNewSubscriptionAgain(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	rig.stopBudget = -1
	rig.start()
	daemon := newFakeDaemon(t, daemonState("INFRA", 30, inPhase("implementing")))
	daemon.holds(t)
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "implementing")))
	daemon.awaitServed(t, "INFRA's first message to make the starting read", 1)
	for seq := 12; seq < 12+stateMaxWaiting-1; seq++ {
		rig.publish("INFRA", change(seq, "INFRA-1", moved("phase", "implementing")))
	}
	awaitWaiting(t, rig, "INFRA", stateMaxWaiting)

	takeOverAgain(t, rig, ReadRetryAfter+time.Second)
	daemon.awaitServed(t, "the second take-over to make INFRA's starting read again", 2)
	// The second take-over's subscription delivers the 16 messages again from the durable's ack
	// floor, before a message published now, so once that message is dropped each of them has been
	// keyed (keyedThrough). Each message the intake counts must then be one that subscription
	// delivered: counts of the subscription before still hold INFRA's 16 messages from before the
	// stop, so the wait below could pass on those.
	keyedThrough(t, rig, "QUIET")
	rig.intake.mu.Lock()
	counted, earlier := len(rig.intake.waiting.keyed), map[string]int{}
	for msg := range rig.intake.waiting.keyed {
		if msg.Sub.Subject != rig.subject {
			earlier[msg.Sub.Subject]++
		}
	}
	rig.intake.mu.Unlock()
	if counted == 0 || len(earlier) > 0 {
		t.Fatalf("control: once the 16 messages came back, the intake counts %d messages, of which these deliver subjects other than the second take-over's, %q, delivered: %v; want each counted message delivered at %q: it started no counts of the new subscription's own",
			counted, rig.subject, earlier, rig.subject)
	}
	awaitWaiting(t, rig, "INFRA", stateMaxWaiting)
	rig.publish("INFRA", change(31, "INFRA-1", moved("phase", "testing")))
	past := rig.lastStreamSeq()
	rig.publish("INFRA", change(32, "INFRA-1", moved("phase", "merging")))
	rig.publish("INFRA", change(33, "INFRA-1", moved("phase", "reviewing")))
	holds := testwait.Until(t, "a message past INFRA's cap to go back to the stream holding the gap read", func() ([]map[string]any, bool) {
		holds := rig.logRecords(heldLine)
		return holds, len(holds) >= 1
	})
	if len(holds) != 1 || holds[0]["streamSeq"] != float64(past) || holds[0]["seq"] != float64(31) || holds[0]["reason"] != ReadReasonGap ||
		holds[0]["handBack"] != float64(1) {
		t.Fatalf("the messages sent back = %v, want one: the first message past the cap, 31 at stream sequence %d, the 17th of the window INFRA's runner holds once the same intake took the durable over again; the messages the stop handed back were counted as still waiting",
			holds, past)
	}
	if served := daemon.served(); served != 2 {
		t.Errorf("INFRA's daemon served %d reads, want the starting read of each take-over alone: a message past the cap made a read beside the runner", served)
	}
	// The messages past the cap behind the holder are judged beside the runner: they are
	// acknowledged.
	testwait.Until(t, "every message past INFRA's cap to be judged beside its runner or to wait on it", func() (string, bool) {
		return rig.judgedOrWaiting("INFRA")
	})
	if held := rig.consumerInfo().NumAckPending; held != stateMaxWaiting+1 {
		t.Errorf("INFRA holds %d messages of the window, want %d: %d waiting on its runner and the one holding the gap read",
			held, stateMaxWaiting+1, stateMaxWaiting)
	}
}

// TestACallTheStopDroppedIsCalledAgainOnceTheSameIntakeTakesTheDurableOverAgain: a call for a
// project's owed read that the stop of a subscription drops never runs, so the project waits on no
// call of the new subscription. INFRA's setting names a second daemon, whose starting read fails,
// so the read is owed for retry and due, with the store INFRA followed before recorded. A message
// of that store, 11, queues the call for the owed read behind work the test holds on INFRA's runner
// in front of 12, a message of the same store, and the same intake stops, which drops the call and
// hands 12 back, and runs again (takeOverAgain). The take-over creates the durable before its
// callback queues the settings read (delivery's finishTakeOver), so the redelivered 12 and the
// take-over's starting point both reach INFRA's runner, and the owed read, which fails again, is
// made in one of three orders:
//   - the starting point is queued before 12 and makes the read, and 12 finds it made and calls
//     for none;
//   - 12 is judged first and calls for the read, and the starting point, queued while 12 was
//     judged, runs before 12's call and makes the read, and 12's call finds it made;
//   - 12's call is queued before the starting point and makes the read, and the starting point
//     finds it made and defers no call: the owed read is the retry, and a starting point defers a
//     call only for the starting read (readAnswer.later).
//
// Once INFRA's runner has run them all and the minute has passed, 13, a message of the store
// recorded, calls for the read in each order, and its call makes it: callRead queues that one
// call once the minute has passed, and one or two, 12's included, under the new subscription.
//
// A record of the dropped call that went on across the take-over (calling) would have callRead take
// the call for one still waiting, and queue none: the owed read would wait for another way to be
// made.
func TestACallTheStopDroppedIsCalledAgainOnceTheSameIntakeTakesTheDurableOverAgain(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	rig.stopBudget = -1
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	var calls *atomic.Int32
	rig.startWith(func(in *Intake) { calls = queuedCalls(in) })
	named := oweTheReadForRetry(t, rig)
	letFirst, _ := holdTwoMessages(t, rig)
	letFirst()
	testwait.Until(t, "the first message to queue the call for INFRA's owed read", func() (int32, bool) {
		queued := calls.Load()
		return queued, queued >= 1
	})
	failed, called := named.served(), calls.Load()

	takeOverAgain(t, rig, 0)
	named.awaitServed(t, "the second take-over's settings read to make INFRA's owed read, which is due", failed+1)
	rig.settled()
	// The take-over's settings read, queued once takeOverAgain returns, has queued its starting
	// point on INFRA's runner, and that starting point and 12's call, where 12 queued one, have run
	// by then, so none of them reads after the move.
	rig.drained(settingsKey)
	rig.drained("INFRA")
	made := named.served()
	queued := calls.Load()
	rig.clock.advance(ReadRetryAfter + time.Second)
	rig.publish("INFRA", change(13, "INFRA-1", moved("phase", "merging")))
	named.awaitServed(t, "a message of the store INFRA followed before to call for the owed read once its minute has passed, and the call to make it", made+1)
	// callRead counts each call it queues (Intake.callQueued) before that call runs, so the count
	// is final once the call's read is served.
	if after := calls.Load() - queued; after != 1 {
		t.Errorf("once INFRA's minute had passed, callRead queued %d calls for its owed read, want 1: 13's, whose call makes the read (callRead queued %d before the minute under the new subscription, 12's included where 12 was judged before the take-over's starting point made the read)",
			after, queued-called)
	}
	if c := cursorOf(t, rig.database, "INFRA"); !slices.Equal(c.readReasons, []string{ReadReasonRetry}) || c.stateID != nil || c.readHolder != nil {
		t.Errorf("INFRA's cursor after the read the call made is %s, want the read owed for retry, no store and no holder: the daemon the setting names refuses every read", c)
	}
}
