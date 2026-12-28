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

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

func lastSeqOf(t *testing.T, rig *intakeRig, project string) int64 {
	t.Helper()
	var last int64
	if err := rig.database.Pool.QueryRow(context.Background(),
		`select coalesce(max(last_seq), 0) from legion_event_cursors where project = $1`, project).Scan(&last); err != nil {
		t.Fatalf("read the cursor of %s: %v", project, err)
	}
	return last
}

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
	testwait.Until(t, fmt.Sprintf("the slow projects to hold %d messages of the window, %d waiting on each runner and one held each (the last read is the count held)",
		window, stateMaxWaiting), func() (int, bool) {
		held := rig.consumerInfo().NumAckPending
		return held, held == window
	})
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

func TestAProjectPastTheCapDuringAGoodReadThatGoesQuietIsReadWithinTheMinute(t *testing.T) {
	t.Parallel()
	read := startGoodReadPastTheCap(t)
	for seq := 31; seq <= 33; seq++ {
		read.publishPastCap(seq)
	}
	read.awaitWindow()
	read.finish()
}

const pastTheCapLeft = 5 * time.Second

type goodReadPastTheCap struct {
	t          *testing.T
	rig        *intakeRig
	daemon     *fakeDaemon
	release    func()
	minuteEnds time.Time
}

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
	minuteEnds := lastReadStartedAt(t, rig, "INFRA").Add(ReadRetryAfter)
	daemon.serves(daemonState("INFRA", 33, inPhase("reviewing")))
	rig.clock.advance(ReadRetryAfter - pastTheCapLeft)
	for seq := 13; seq <= 27; seq++ {
		rig.publish("INFRA", change(seq, "INFRA-1", moved("phase", "implementing")))
	}
	return &goodReadPastTheCap{t: t, rig: rig, daemon: daemon, release: release, minuteEnds: minuteEnds}
}

func (g *goodReadPastTheCap) publishPastCap(seq int) {
	g.t.Helper()
	phase := map[int]string{31: "testing", 32: "merging", 33: "reviewing"}[seq]
	g.rig.publish("INFRA", change(seq, "INFRA-1", moved("phase", phase)))
}

func (g *goodReadPastTheCap) window() (string, bool) {
	g.t.Helper()
	read, judged := g.rig.judgedOrWaiting("INFRA")
	holds, held := len(g.rig.logRecords(heldLine)), g.rig.consumerInfo().NumAckPending
	return fmt.Sprintf("%s; %d gone back, %d held", read, holds, held), judged && holds == 1 && held == 17
}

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

func (g *goodReadPastTheCap) finish() {
	g.t.Helper()
	t, rig := g.t, g.rig
	g.release()
	read := time.Now()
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
	rig.settled()
	rig.drained("INFRA")
	if served := g.daemon.served(); served != 3 {
		t.Errorf("INFRA's daemon served %d reads, want the starting read and two gap reads", served)
	}
}

func TestMessagesPastTheCapOfAProjectWithNoCursorHoldOneMessageAndAreReadOnTheRunner(t *testing.T) {
	t.Parallel()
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
	daemon.serves(daemonState("INFRA", 33, inPhase("reviewing")))
	rig.clock.advance(ReadRetryAfter - left)
	for seq := 12; seq < 12+stateMaxWaiting-1; seq++ {
		rig.publish("INFRA", change(seq, "INFRA-1", moved("phase", "implementing")))
	}
	for seq, past := range []string{"testing", "merging", "reviewing"} {
		rig.publish("INFRA", change(31+seq, "INFRA-1", moved("phase", past)))
	}
	last := rig.lastStreamSeq()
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
	rig.drained("INFRA")
	if served := daemon.served(); served != 2 {
		t.Errorf("INFRA's daemon served %d reads, want the starting read and the gap read", served)
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.readOwed || c.readHolder != nil || c.lastSeq == nil || *c.lastSeq != 33 {
		t.Errorf("INFRA's cursor is %s, want it at the gap read's 33 with nothing owed and no holder", c)
	}
}

func TestAMessageATakeOverDeliversBeforeItsCallbackIsCountedAgainstTheCap(t *testing.T) {
	t.Parallel()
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
	if !rig.runUntil(func() bool {
		return currentValues(t, rig.database, "INFRA")["INFRA-1/phase"] == `"reviewing"`
	}, left, left+15*time.Second) {
		t.Fatalf("after the gap read at 30 INFRA-1's phase is %s and INFRA's cursor is %s: the events past the cap were never read",
			currentValues(t, rig.database, "INFRA")["INFRA-1/phase"], cursorOf(t, rig.database, "INFRA"))
	}
}

func TestABootOfADroppedStorePastTheCapFindsTheSettingsDaemonAgain(t *testing.T) {
	t.Parallel()
	const bootRun = "4b8e1d6a-2c7f-4a93-b5e0-9d3c6f1a8e24"
	for _, tc := range []struct {
		name  string
		store string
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

func TestAMessagePastTheCapWhoseStoreHoldsU0000IsFinished(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	rig.start()
	daemon := newFakeDaemon(t, daemonState("INFRA", 30, inPhase("implementing")))
	daemon.holds(t)
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "implementing")))
	rig.waitFor(20*time.Second, func() bool { return daemon.served() >= 1 }, func() string {
		return "control: INFRA's first message never made the starting read"
	})
	for seq := 12; seq < 12+stateMaxWaiting-1; seq++ {
		rig.publish("INFRA", change(seq, "INFRA-1", moved("phase", "implementing")))
	}
	rig.publish("INFRA", change(31, "INFRA-1", moved("phase", "testing")))
	rig.awaitLogRecords(heldLine, 1)

	rig.publishIn("INFRA", rig.run, rigStateID+"\x00", time.Now().UTC().Truncate(time.Microsecond), false,
		change(32, "INFRA-1", moved("phase", "merging")))
	last := rig.lastStreamSeq()
	rig.waitFor(20*time.Second, func() bool {
		info := rig.consumerInfo()
		return info.Delivered.Stream >= last && info.NumPending == 0 && info.NumAckPending == stateMaxWaiting+1
	}, func() string {
		return fmt.Sprintf("the message whose store holds U+0000 is not finished: %+v, and its database steps tried again: %v",
			rig.consumerInfo(), rig.logRecords("legion intake: a database step failed; trying it again"))
	})
	rig.awaitLogRecords("legion intake: decode a state message; acknowledging it", 1)
}

func TestABurstWhoseProjectHoldsU0000IsFinished(t *testing.T) {
	t.Parallel()
	const burst = 2 * stateMaxWaiting
	rig := newIntakeRig(t)
	rig.start()
	rig.stop()
	for seq := 1; seq <= burst; seq++ {
		rig.publishMessage("INFRA", map[string]any{
			"project": "INFRA\x00", "run": rig.run, "stateId": rigStateID, "firstSeq": seq, "seq": seq,
			"at":     time.Now().UTC().Format("2006-01-02T15:04:05.000000Z"),
			"events": []map[string]any{change(seq, "INFRA-1", moved("phase", "implementing"))},
		})
	}
	last := rig.lastStreamSeq()
	rig.start()
	rig.waitFor(20*time.Second, func() bool {
		info := rig.consumerInfo()
		return info.Delivered.Stream >= last && info.NumPending == 0 && info.NumAckPending == 0
	}, func() string {
		return fmt.Sprintf("a burst of %d messages whose project holds U+0000 is not finished: %+v", burst, rig.consumerInfo())
	})
	rig.awaitLogRecords("legion intake: decode a state message; acknowledging it", burst)
}

func wholeReadRecords(project string) *storetest.RunningStatements {
	return storetest.NewRunningStatementsWhere(func(sql string, args []any) bool {
		return sql == insertRead && len(args) == 7 && args[0] == project && args[5] == readKindRead
	})
}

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
	`, lockedCursorQuery).Scan(&waiters); err != nil {
		t.Fatalf("count the waits for a cursor row behind a whole read's record: %v", err)
	}
	return waiters
}

func TestEventsPastTheCapWhileTheFirstReadOfAProjectWithNoCursorIsRecordedAreApplied(t *testing.T) {
	t.Parallel()
	const left = 5 * time.Second
	rig := newIntakeRig(t)
	records := wholeReadRecords("INFRA")
	rig.startWith(func(in *Intake) { in.pool = storetest.Traced(t, rig.database.Pool, records, nil) })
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
	rig.waitFor(20*time.Second, func() bool {
		if daemon.served() < 1 {
			return false
		}
		_, queued, err := storetest.RunningQueuedBehind(t.Context(), lock, records)
		if err != nil {
			t.Fatalf("read whether the starting read's record waits on legion_reads: %v", err)
		}
		return queued
	}, func() string {
		return fmt.Sprintf("control: the starting read's record (backends %v) does not wait on legion_reads: INFRA's daemon served %d reads",
			records.Backends(), daemon.served())
	})
	minuteEnds := lastReadStartedAt(t, rig, "INFRA").Add(ReadRetryAfter)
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
	testwait.Until(t, "the first message past the cap to wait on INFRA's cursor row behind the starting read's record", func() (int, bool) {
		waiters := cursorWaitersBehindARecord(t, rig)
		return waiters, waiters >= 1
	})
	if err := lock.Rollback(t.Context()); err != nil {
		t.Fatalf("let the read's record go: %v", err)
	}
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

func queuedCalls(in *Intake) *atomic.Int32 {
	calls := new(atomic.Int32)
	in.callQueued = func(string) { calls.Add(1) }
	return calls
}

func awaitWaiting(t *testing.T, rig *intakeRig, project string, want int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d of %s's messages to wait on its runner", want, project), func() (int, bool) {
		waiting := rig.waitingOn(project)
		return waiting, waiting == want
	})
}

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
	testwait.Until(t, "every message past INFRA's cap to be judged beside its runner or to wait on it", func() (string, bool) {
		return rig.judgedOrWaiting("INFRA")
	})
	if held := rig.consumerInfo().NumAckPending; held != stateMaxWaiting+1 {
		t.Errorf("INFRA holds %d messages of the window, want %d: %d waiting on its runner and the one holding the gap read",
			held, stateMaxWaiting+1, stateMaxWaiting)
	}
}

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
	named.awaitServed(t, "the starting point the first message queued to read the daemon the setting names", 2)
	if queued := calls.Load(); queued != 1 {
		t.Errorf("callRead queued %d calls for INFRA's owed read, want 1: the second message called for the read the first had queued while that call still waited behind it, and the take-over's callback, which ran between them, emptied the record of it",
			queued)
	}
}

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
	named.awaitServed(t, "the starting point INFRA's first message queued to read the daemon the setting names", 2)
	if queued := calls.Load(); queued != 1 {
		t.Errorf("callRead queued %d calls for INFRA's owed read, want 1: INFRA's second message called for the read the first had queued before the connection was replaced, while that call still waited behind it",
			queued)
	}
	if taken := takeOvers.Load(); taken != 1 {
		t.Errorf("the intake was taken over %d times, want its first take-over alone", taken)
	}
}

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
	testwait.Until(t, "every message past INFRA's cap to be judged beside its runner or to wait on it", func() (string, bool) {
		return rig.judgedOrWaiting("INFRA")
	})
	if held := rig.consumerInfo().NumAckPending; held != stateMaxWaiting+1 {
		t.Errorf("INFRA holds %d messages of the window, want %d: %d waiting on its runner and the one holding the gap read",
			held, stateMaxWaiting+1, stateMaxWaiting)
	}
}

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
	rig.drained(settingsKey)
	rig.drained("INFRA")
	made := named.served()
	queued := calls.Load()
	rig.clock.advance(ReadRetryAfter + time.Second)
	rig.publish("INFRA", change(13, "INFRA-1", moved("phase", "merging")))
	named.awaitServed(t, "a message of the store INFRA followed before to call for the owed read once its minute has passed, and the call to make it", made+1)
	if after := calls.Load() - queued; after != 1 {
		t.Errorf("once INFRA's minute had passed, callRead queued %d calls for its owed read, want 1: 13's, whose call makes the read (callRead queued %d before the minute under the new subscription, 12's included where 12 was judged before the take-over's starting point made the read)",
			after, queued-called)
	}
	if c := cursorOf(t, rig.database, "INFRA"); !slices.Equal(c.readReasons, []string{ReadReasonRetry}) || c.stateID != nil || c.readHolder != nil {
		t.Errorf("INFRA's cursor after the read the call made is %s, want the read owed for retry, no store and no holder: the daemon the setting names refuses every read", c)
	}
}
