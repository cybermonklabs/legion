//go:build linux && !race && testhooks

package docs

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The rig reads the machine's load as the machine's, not as the code's gap (xidwindowtest.XidGap):
// the gap after the write is spent giving up its turn on a CPU that other processes crowd, so it
// lasts several times the bound on the clock while the code makes a fraction of it, and the
// window keeps D6. The same crowding with a sleep in the gap still breaks D6: a gap the code
// makes is caught however busy the machine is. Each arm first holds that the crowding did open
// the gap on the clock past the bound, so a run that loaded nothing cannot pass for one that read
// the load away.
//
//nolint:paralleltest // its subject is the machine's load, which the package's other tests would add to.
func TestXidWindowRigReadsTheMachinesLoadAsTheMachines(t *testing.T) {
	xidwindowtest.RequireXidGapJudgment(t)
	for _, probe := range []struct {
		name  string
		sleep time.Duration
	}{
		{name: "a crowded CPU", sleep: 0},
		{name: "a crowded CPU and a " + rigInjectedGap.String() + " sleep", sleep: rigInjectedGap},
	} {
		t.Run(probe.name, func(t *testing.T) {
			_, database, tracer := xidService(t)
			crowded := crowdACPU(t)
			report := tracer.Measure(t, database.Pool, func() {
				defer crowded.hold(t)()
				runRigTransactionDoing(t, database, func() {
					crowded.run(t)
					time.Sleep(probe.sleep)
				})
			})
			crowded.stop()
			if len(report.Problems) > 0 || len(report.Windows) != 1 {
				t.Fatalf("the rig judged %d windows with problems %v, want the one transaction judged", len(report.Windows), report.Problems)
			}
			window := report.Windows[0]
			if !strings.Contains(window.Statements[0].SQL, "insert into projects") {
				t.Fatalf("the window starts at %q, want the insert that gave the transaction its xid:\n%s", window.Statements[0].SQL, window.Detail())
			}
			if gap := window.Gaps[0]; gap.Clock <= xidwindowtest.XidMaxGap || gap.Runnable <= 0 {
				t.Fatalf("the crowded gap took %s on the clock, %s of it waiting for a CPU: the crowding did not open a gap past %s, so this run read no load\n%s",
					xidwindowtest.XidMillis(gap.Clock), xidwindowtest.XidMillis(gap.Runnable), xidwindowtest.XidMillis(xidwindowtest.XidMaxGap), window.Detail())
			}
			err := report.Err()
			switch {
			case probe.sleep == 0 && err != nil:
				t.Fatalf("a gap the machine's load opened broke D6: %v", err)
			case probe.sleep > 0 && (err == nil || !strings.Contains(err.Error(), "XID WINDOW VIOLATION") ||
				!strings.Contains(err.Error(), "follows statement 0: insert into projects")):
				t.Fatalf("a %s sleep in a crowded gap: verdict %v, want a D6 violation after the insert\n%s", probe.sleep, err, window.Detail())
			}
			t.Logf("%s\n%s", window.Summary(), window.Detail())
		})
	}
}

// The rig does not read a wait for the Go runtime to run the window's goroutine again as the
// code's gap (xidwindowtest.XidGap.GoRunnable), and does not pass it either when it cannot say whose
// it was. With one P, the goroutine yields behind a goroutine that spins: it is runnable, not
// running, until the runtime preempts the spinner, which it does after the spinner has run 10 ms,
// and its locked thread sleeps all that time. Read off the thread's clocks alone, that sleep is
// time the code made, over the bound. Read off the execution trace it is the runtime's wait, but
// whose the rig cannot tell: the spinner is the operation's own goroutine, and no wait on the
// runtime can be laid to the machine (xidwindowtest.XidGap.Made), so the window is never judged a
// pass: it keeps D6 only as UNKNOWN, a rig problem, or breaks D6 by the rig's own rules, which
// count as the code's what the rig cannot place - under load, the thread's queue for its CPU
// outside the runtime's wait. The arm takes either, logs which, and fails by name on a pass and on
// any other rig problem, beside a violation too. The decision itself, xidRuntimeWaitProblem, is
// proven with no clock or load by xidwindowtest's TestAWindowThatKeepsD6OnlyOnARuntimeWaitIsUnknown
// and TestAWaitOnAPHandedToALockedThreadDecidesNothing; that analyzeXidWindows applies it is shown
// only by this arm's runs that reach the UNKNOWN branch, which log it: docs_alone_test
// (BUILD.bazel) runs this file's tests with -v, alone on its runner, so its log says which branch
// ran. A receive on a channel the code waits on
// for as long is a wait the code
// asked for (GoWaiting), and breaks D6. Each arm
// first holds that the wait happened: its gap, read off the thread's clocks alone, is over the
// bound, and in the spinner arm the goroutine waited on the runtime past that 5 ms bound too. The
// one P is set inside the measured operation, since Measure runs its operation with idle Ps beside
// it.
//
//nolint:paralleltest // it measures with the xid window rig (XidTracer.Measure), which sets the whole process's GOMAXPROCS and collector for its operation and fails a test that called t.Parallel (requireMeasuredAlone) It also sets GOMAXPROCS to 1 inside the operation itself.
func TestXidWindowRigReadsTheRuntimesWaitAsTheRuntimes(t *testing.T) {
	xidwindowtest.RequireXidGapJudgment(t)
	for _, probe := range []struct {
		name   string
		wait   func()
		breaks bool
	}{
		{name: "the runtime runs another goroutine first", wait: yieldBehindASpinner},
		{name: "a channel receive the code waits on", wait: func() { receiveAfter(rigInjectedGap) }, breaks: true},
	} {
		t.Run(probe.name, func(t *testing.T) {
			_, database, tracer := xidService(t)
			report := tracer.Measure(t, database.Pool, func() {
				defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
				runRigTransactionDoing(t, database, probe.wait)
			})
			if len(report.Windows) != 1 {
				t.Fatalf("the rig judged %d windows with problems %v, want the one transaction", len(report.Windows), report.Problems)
			}
			window := report.Windows[0]
			gap := window.Gaps[0]
			if gap.Clock-gap.Runnable <= xidwindowtest.XidMaxGap {
				t.Fatalf("the gap read %s off its thread's clocks alone, not past %s: the wait did not happen, so this run proves nothing\n%s",
					xidwindowtest.XidMillis(gap.Clock-gap.Runnable), xidwindowtest.XidMillis(xidwindowtest.XidMaxGap), window.Detail())
			}
			if !probe.breaks && gap.GoRunnable <= xidwindowtest.XidMaxGap {
				t.Fatalf("the goroutine waited %s runnable on the runtime (traced %t, rig problems %v), not past %s: the spinner did not hold the P, or the trace did not show the gap, so this run proves nothing\n%s",
					xidwindowtest.XidMillis(gap.GoRunnable), gap.Traced, report.Problems, xidwindowtest.XidMillis(xidwindowtest.XidMaxGap), window.Detail())
			}
			err := report.Err()
			switch {
			case !probe.breaks && err == nil:
				t.Fatalf("a wait for the runtime while the operation's own spinner held the one P was judged a pass, want the window UNKNOWN or a D6 violation\n%s", window.Detail())
			case !probe.breaks && strings.Contains(err.Error(), "XID WINDOW VIOLATION") && len(report.Problems) == 0:
				t.Logf("not a pass: the window broke D6 by the rig's rules\n%v", err)
			case !probe.breaks && len(report.Problems) == 1 && strings.Contains(report.Problems[0], "UNKNOWN: backend") &&
				strings.Contains(report.Problems[0], "keeps D6 only if its goroutine's waits on the runtime"):
				t.Logf("not a pass: the window is UNKNOWN")
			case !probe.breaks:
				t.Fatalf("a wait for the runtime while the operation's own spinner held the one P: verdict %v, want the window UNKNOWN or a D6 violation, and no other rig problem\n%s", err, window.Detail())
			case len(report.Problems) > 0 || err == nil || !strings.Contains(err.Error(), "XID WINDOW VIOLATION") ||
				!strings.Contains(err.Error(), "follows statement 0: insert into projects"):
				t.Fatalf("a %s wait on a channel: verdict %v, want a D6 violation after the insert\n%s", rigInjectedGap, err, window.Detail())
			}
			t.Logf("%s\n%s", window.Summary(), window.Detail())
		})
	}
}

// A system call the code makes after the runtime hands its goroutine back is the code's time, and
// no wait for a CPU around it is taken out of it. With one P, the window's goroutine yields behind
// a spinning goroutine while its thread is pinned to a CPU other processes crowd, so when the
// runtime hands the goroutine back the woken thread waits its turn on that CPU, at niceness
// xidHandoffNice, all of it runnable on the runtime too; then the goroutine sleeps 8 ms in a system
// call (nanosleep). The gap must read at least the 8 ms made, and break D6. A formula that took a
// run-queue wait out of the gap wherever the clocks put it read one such gap at 0.225 ms made (a
// tester's run, 2026-11-21), a D6 break unseen: the wait the trace tied to no handoff came out of
// the system call. Made takes no wait for a CPU out of the thread's sleep (xidwindowtest.XidGap.Made).
// One run, which fails if the thread and the runtime did not both wait 1 ms in the gap, as a run
// that planted no wait proves nothing. The window runs on a goroutine of its own that ends locked
// to its thread, so the runtime ends that thread and none of the process's later work runs at that
// niceness; that goroutine reports its failures to the test's, which alone may stop the test. The
// one P is set inside the measured operation, since Measure runs its operation with idle Ps beside
// it.
//
//nolint:paralleltest // it measures with the xid window rig (XidTracer.Measure), which sets the whole process's GOMAXPROCS and collector for its operation and fails a test that called t.Parallel (requireMeasuredAlone) It also sets GOMAXPROCS to 1 inside the operation itself.
func TestXidWindowRigReadsASleepAfterAHandoffAsTheCodes(t *testing.T) {
	xidwindowtest.RequireXidGapJudgment(t)
	_, database, tracer := xidService(t)
	crowded := crowdACPU(t)
	report := tracer.Measure(t, database.Pool, func() {
		defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
		failed := make(chan error, 1)
		go func() {
			// Never unlocked: the goroutine ends locked, and the runtime ends its thread with it.
			runtime.LockOSThread()
			failed <- rigTransactionDoing(database, func() error {
				if err := crowded.pinThread(); err != nil {
					return err
				}
				if err := unix.Setpriority(unix.PRIO_PROCESS, 0, xidHandoffNice); err != nil {
					return fmt.Errorf("lower this thread to niceness %d: %w", xidHandoffNice, err)
				}
				yieldBehindASpinner()
				sleep := unix.NsecToTimespec(int64(xidPlantedSleep))
				if err := unix.Nanosleep(&sleep, nil); err != nil {
					return fmt.Errorf("sleep %s: %w", xidPlantedSleep, err)
				}
				return nil
			})
		}()
		if err := testwait.Receive(t, "the window's goroutine to end its transaction", failed); err != nil {
			t.Fatal(err)
		}
	})
	crowded.stop()
	if len(report.Problems) > 0 || len(report.Windows) != 1 {
		t.Fatalf("the rig judged %d windows with problems %v, want the one transaction judged", len(report.Windows), report.Problems)
	}
	window := report.Windows[0]
	gap := window.Gaps[0]
	if queued := min(gap.GoRunnable, gap.Runnable); queued < time.Millisecond {
		t.Fatalf("the thread waited %s for a CPU and its goroutine %s for the runtime, not 1 ms each: the plant made no long runtime queue, so this run proves nothing\n%s",
			xidwindowtest.XidMillis(gap.Runnable), xidwindowtest.XidMillis(gap.GoRunnable), window.Detail())
	}
	if made := gap.Made(); made < xidPlantedSleep {
		t.Fatalf("a %s sleep after a handoff read %s made, want at least the sleep\n%s", xidPlantedSleep, xidwindowtest.XidMillis(made), window.Detail())
	}
	if err := report.Err(); err == nil || !strings.Contains(err.Error(), "XID WINDOW VIOLATION") ||
		!strings.Contains(err.Error(), "follows statement 0: insert into projects") {
		t.Fatalf("a %s sleep after a handoff: verdict %v, want a D6 violation after the insert\n%s", xidPlantedSleep, err, window.Detail())
	}
	t.Logf("%s\n%s", window.Summary(), window.Detail())
}
