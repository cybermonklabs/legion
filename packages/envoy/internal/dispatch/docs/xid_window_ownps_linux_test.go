//go:build !race

package docs

import (
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
)

// A window whose own goroutines take every P is never judged a pass: Measure's idle Ps are idle
// only while the operation leaves them so, and a wait on the runtime may be the code's own work as
// well as the machine's. Here, after the window's first statement, xidOwnPsPerP goroutines for
// each P the operation has, and one more, spin, and the transaction's goroutine gives up its turn
// to them until xidOwnPsSpin has passed: it waits runnable on the runtime while they hold every P.
// The rig cannot tell whose wait that is, so the window keeps D6 only as UNKNOWN, a rig problem;
// or it breaks D6 by the rig's own rules, which count as the code's what the rig cannot place. The
// row takes either, and logs which, and fails by name on a pass, and on any other rig problem,
// beside a violation too. It does not ask for UNKNOWN alone: under load the rig's conservative
// rules can break D6 first - the window's thread may queue for its loaded CPU outside the
// runtime's wait, which Made's first reading counts as the code's, against statements whose own
// made time leaves their waits out - so UNKNOWN alone made the verdict depend on the load: 18 of
// 400 runs broke D6 so, the go test pinned to 8 CPUs with 8 busy loops on each (2026-11-21). The
// decision itself, xidRuntimeWaitProblem, is proven with no clock or load by xidwindowtest's
// TestAWindowThatKeepsD6OnlyOnARuntimeWaitIsUnknown and
// TestAWaitOnAPHandedToALockedThreadDecidesNothing; that analyzeXidWindows applies it is shown
// only by this row's runs that reach the UNKNOWN branch, which log it: envoy-go-alone's step "Test
// the xid window rows, the API's issue-list bound and the auth service's storm, alone" runs this
// file's tests with -v, so its log says which branch ran. Taking the wait out as the
// runtime's, the rig before this row read such a gap - a reviewer's forcing of 145 workers at
// 72 Ps, 50.125 ms on the clock and 1.826 ms of the thread's CPU - as 0.159 ms made, and the
// window kept D6 (2026-11-21).
//
// The spinners run on threads of their own kept off the CPU the window's thread is pinned to. On
// that CPU they made the window's thread queue for it outside the runtime's wait, where the rig
// cannot place a queue and reads it as the code's (xidwindowtest.XidGap.Made): 2 of 20 runs broke D6
// so, the thread queued up to 12.0 ms; kept off it, 0 of 20, at most 1.6 ms (a box load of
// about 970, 2026-11-21). Their threads are made, locked and pinned before the transaction begins,
// and each spinner waits on a channel until the gap: made in the gap, the 577 threads' creation
// ran on the window's thread too, which slept in the kernel while its goroutine read as running -
// a sleep the rig counts as the code's - and 1 of 100 runs broke D6 so, its gap 10.573 ms made
// (2026-11-21). The window's thread is pinned first, to the first CPU it may run on, so the
// spinners know the CPU to keep off before the transaction pins it there (xidwindowtest's
// lockTransaction pins a window's thread to the CPU it is on); and they are kept within the CPUs
// the thread had, so a run confined to a set of CPUs stays in it.
func TestXidWindowCannotJudgeAWaitWhileTheOperationsOwnGoroutinesHoldEveryP(t *testing.T) {
	// Not parallel: it measures with the xid window rig (XidTracer.Measure), which sets the whole
	// process's GOMAXPROCS and collector for its operation and fails a test that called t.Parallel
	// (requireMeasuredAlone) It also sets GOMAXPROCS to xidLoadProcs itself.
	xidwindowtest.RequireXidGapJudgment(t)
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(xidLoadProcs))
	_, database, tracer := xidService(t)
	var workers, ps int
	report := tracer.Measure(t, database.Pool, func() {
		ps = runtime.GOMAXPROCS(0)
		workers = xidOwnPsPerP*ps + 1
		var mine, here, away unix.CPUSet
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err := unix.SchedGetaffinity(0, &mine); err != nil {
			t.Fatalf("read the window thread's CPUs: %v", err)
		}
		defer unix.SchedSetaffinity(0, &mine)
		for cpu := range len(mine) * 64 {
			switch {
			case !mine.IsSet(cpu):
			case here.Count() == 0:
				here.Set(cpu)
			default:
				away.Set(cpu)
			}
		}
		if away.Count() == 0 {
			t.Fatalf("the window's thread may run on %d CPU(s), so no spinner can be kept off its CPU", mine.Count())
		}
		if err := unix.SchedSetaffinity(0, &here); err != nil {
			t.Fatalf("pin the window's thread: %v", err)
		}
		release := make(chan struct{})
		var released sync.Once
		let := func() { released.Do(func() { close(release) }) }
		var ready, spinning sync.WaitGroup
		var stop atomic.Bool
		var failed atomic.Value
		for range workers {
			ready.Add(1)
			spinning.Add(1)
			go func() {
				defer spinning.Done()
				// Never unlocked: the goroutine ends locked, and the runtime ends its thread with it.
				runtime.LockOSThread()
				if err := unix.SchedSetaffinity(0, &away); err != nil {
					failed.Store(err)
				}
				ready.Done()
				<-release
				for !stop.Load() {
				}
			}()
		}
		// The spinners stop, are let go and are waited for on every way out, a t.Fatal's too.
		defer spinning.Wait()
		defer let()
		defer stop.Store(true)
		ready.Wait()
		if err, _ := failed.Load().(error); err != nil {
			t.Fatalf("keep the spinners off the window's CPU: %v", err)
		}
		runRigTransactionDoing(t, database, func() {
			let()
			for until := time.Now().Add(xidOwnPsSpin); time.Now().Before(until); {
				runtime.Gosched()
			}
			stop.Store(true)
		})
	})
	if len(report.Windows) != 1 {
		t.Fatalf("the rig judged %d windows with problems %v, want the one transaction", len(report.Windows), report.Problems)
	}
	window := report.Windows[0]
	gap := window.Gaps[0]
	// The log reads no field the rig before this row lacks, so this row runs against that rig too,
	// and fails there.
	t.Logf("%d goroutines spun at %d Ps; the gap took %s on the clock, its goroutine %s runnable on the runtime\n%s",
		workers, ps, xidwindowtest.XidMillis(gap.Clock), xidwindowtest.XidMillis(gap.GoRunnable), window.Detail())
	if gap.GoRunnable < xidOwnPsSpin/2 {
		t.Fatalf("the transaction's goroutine waited %s runnable on the runtime (traced %t, rig problems %v), not half of the %s its own goroutines spun: they did not hold the Ps, or the trace did not show the gap, so this run proves nothing\n%s",
			xidwindowtest.XidMillis(gap.GoRunnable), gap.Traced, report.Problems, xidOwnPsSpin, window.Detail())
	}
	err := report.Err()
	switch {
	case err == nil:
		t.Fatalf("a gap whose goroutine waited while the operation's own goroutines held every P was judged a pass, want the window UNKNOWN or a D6 violation")
	case strings.Contains(err.Error(), "XID WINDOW VIOLATION") && len(report.Problems) == 0:
		t.Logf("not a pass: the window broke D6 by the rig's rules\n%v", err)
	case len(report.Problems) == 1 && strings.Contains(report.Problems[0], "UNKNOWN: backend") &&
		strings.Contains(report.Problems[0], "keeps D6 only if its goroutine's waits on the runtime"):
		t.Logf("not a pass: the window is UNKNOWN")
	default:
		t.Fatalf("a gap whose goroutine waited while the operation's own goroutines held every P: verdict %v, want the window UNKNOWN or a D6 violation, and no other rig problem", err)
	}
}

// xidOwnPsSpin is how long the transaction's goroutine gives up its turn in the gap, and
// xidOwnPsPerP how many of the operation's own goroutines spin for each P meanwhile. Each yield
// puts the goroutine at the back of the runtime's global queue, behind those that wait for a P,
// and costs its thread CPU of its own - a P handed off and taken back - which the rig reads as the
// code's. At 2 per P, the goroutine came back after a fraction of a millisecond and yielded 79 to
// 2,434 times in 50 ms, and the thread ran 0.7 to 6.7 ms of CPU (10 runs); in another 10 runs, one
// broke D6 on that alone, the gap 4.151 ms made against statements of 3.179 ms. At 8 per P, it
// waited 73 to 254 ms behind the queue, so it yielded once, and the thread ran 0.22 to 0.45 ms
// (10 runs, 72 Ps, 2026-11-21), under the window's first statement alone, 1.75 ms or more in those
// runs.
const (
	xidOwnPsSpin = 50 * time.Millisecond
	xidOwnPsPerP = 8
)
