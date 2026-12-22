//go:build !race

package docs

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/testcleanup"
)

// xidCrowdedTurns is how many times the crowded gap gives up its turn on the CPU: each time it
// waits runnable while the crowding processes run their slices, so the gap lasts several of the
// scheduler's slices on the clock. The gap does no work of its own beyond its turns. Work there is
// the code's own gap, which rule 2 holds against the statements, and the rig transaction's four
// statements make as little as 0.35 ms on the crowded CPU: a quarter of a millisecond of work read
// 0.385 ms made against statements of 0.347 ms once in 1,000 forced runs, and a millisecond 1.176
// against 1.140 ms once in 1,200, on a 288-CPU machine at a load of about 500, 2026-11-20.
const xidCrowdedTurns = 4

// xidCrowdingProcesses is how many processes crowd the CPU.
const xidCrowdingProcesses = 8

// xidCrowdingStart is the longest crowdACPU waits for its shells to spin on the crowded CPU.
const xidCrowdingStart = 10 * time.Second

// crowdedCPU is one CPU that xidCrowdingProcesses processes spin on until stop.
type crowdedCPU struct {
	cpu      unix.CPUSet
	spinners []*exec.Cmd
}

// crowdACPU starts the crowding: a CPU this thread may run on, and xidCrowdingProcesses shells,
// each pinned to that CPU and spinning in a loop of its own builtins. They are processes of their
// own, as a loaded machine's other work is, and not goroutines of this one: a goroutine that spins
// is preempted by the runtime every 10 ms, and each preemption of a goroutine locked to its thread
// is a handoff between threads of this process, which crowding goroutines turned into a storm of
// handoffs the measured thread's own had to wait in (traced at a load of about 300 on a 288-CPU
// machine, 2026-11-20: a measured thread parked 7 ms for a P that one of them, itself waiting for
// the crowded CPU, was to hand back). Each shell spins only while this test process lives: its
// loop tests the test's pid with kill -0, a builtin, so a test process that dies, killed or
// panicking past its cleanups, leaves no busy loop pinned to a CPU of a shared machine. All of it
// is done before the measured transaction begins, and stop undoes it after, so none of it is
// inside a window. crowdACPU returns only once each shell has run on the crowded CPU since its pin
// and is runnable there (spinningOn), at most xidCrowdingStart: a shell not yet spinning leaves a
// gap that gives up its turn no one to give it to, and in 1,000 forced runs one such gap took
// 15.877 us on the clock, a run that proved nothing.
func crowdACPU(t *testing.T) *crowdedCPU {
	t.Helper()
	var own unix.CPUSet
	if err := unix.SchedGetaffinity(0, &own); err != nil {
		t.Fatalf("read this thread's CPUs: %v", err)
	}
	crowded := &crowdedCPU{}
	cpu := -1
	for c := range len(own) * 64 {
		if own.IsSet(c) {
			cpu = c
			crowded.cpu.Set(c)
			break
		}
	}
	if cpu < 0 {
		t.Fatalf("this thread may run on no CPU of %v", own)
	}
	testcleanup.Add(t, crowded.stop)
	pinned := make([]time.Duration, 0, xidCrowdingProcesses)
	for range xidCrowdingProcesses {
		spinner := exec.Command("sh", "-c", fmt.Sprintf("while kill -0 %d 2>/dev/null; do :; done", os.Getpid()))
		if err := spinner.Start(); err != nil {
			t.Fatalf("start a crowding process: %v", err)
		}
		crowded.spinners = append(crowded.spinners, spinner)
		if err := unix.SchedSetaffinity(spinner.Process.Pid, &crowded.cpu); err != nil {
			t.Fatalf("pin a crowding process: %v", err)
		}
		ran, _, _, _ := procRunState(spinner.Process.Pid)
		pinned = append(pinned, ran)
	}
	deadline := time.Now().Add(xidCrowdingStart)
	for i, spinner := range crowded.spinners {
		for !spinningOn(spinner.Process.Pid, cpu, pinned[i]) {
			if time.Now().After(deadline) {
				ran, state, on, _ := procRunState(spinner.Process.Pid)
				t.Fatalf("crowding process %d is not spinning on CPU %d %s after it was started (it has run %s, is in state %c, on CPU %d), so a gap would not be crowded",
					spinner.Process.Pid, cpu, xidCrowdingStart, ran, state, on)
			}
			time.Sleep(time.Millisecond)
		}
	}
	return crowded
}

// spinningOn reports whether process pid has run more than pinned, the CPU time it had run when it
// was pinned to cpu - so it has run on cpu since - and is runnable on cpu now.
func spinningOn(pid, cpu int, pinned time.Duration) bool {
	ran, state, on, ok := procRunState(pid)
	return ok && ran > pinned && state == 'R' && on == cpu
}

// procRunState is the CPU time process pid has run (the first field of its schedstat), its state
// and the CPU it is on (the third and 39th fields of its stat); ok is false when either is unread.
func procRunState(pid int) (ran time.Duration, state byte, cpu int, ok bool) {
	schedstat, err := os.ReadFile(fmt.Sprintf("/proc/%d/schedstat", pid))
	if err != nil {
		return 0, 0, 0, false
	}
	runNs, _, _ := strings.Cut(string(schedstat), " ")
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, 0, 0, false
	}
	_, rest, found := strings.Cut(string(stat), ") ")
	fields := strings.Fields(rest)
	if !found || len(fields) < 37 || len(fields[0]) != 1 {
		return 0, 0, 0, false
	}
	ns, err1 := strconv.ParseInt(runNs, 10, 64)
	on, err2 := strconv.Atoi(fields[36])
	if err1 != nil || err2 != nil {
		return 0, 0, 0, false
	}
	return time.Duration(ns), fields[0][0], on, true
}

// pin pins this thread to the crowded CPU, and answers what gives it back its own CPUs.
func (crowded *crowdedCPU) pin(t *testing.T) (unpin func()) {
	t.Helper()
	var own unix.CPUSet
	if err := unix.SchedGetaffinity(0, &own); err != nil {
		t.Fatalf("read this thread's CPUs: %v", err)
	}
	if err := crowded.pinThread(); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := unix.SchedSetaffinity(0, &own); err != nil {
			t.Errorf("give this thread back its CPUs: %v", err)
		}
	}
}

// pinThread pins this thread to the crowded CPU for good, for a goroutine other than the test's.
func (crowded *crowdedCPU) pinThread() error {
	if err := unix.SchedSetaffinity(0, &crowded.cpu); err != nil {
		return fmt.Errorf("pin this thread to the crowded CPU: %w", err)
	}
	return nil
}

// hold locks the calling goroutine to its thread and pins the thread to the crowded CPU, and
// answers what lets it go with its own CPUs. Called before a transaction's BEGIN, it puts the
// whole transaction on the crowded CPU, so the rig, which pins a held thread to the CPU it is on at
// BEGIN, counts the softirqs of the CPU the gap's work runs on (xidwindowtest.XidGap.Softirqs).
func (crowded *crowdedCPU) hold(t *testing.T) (release func()) {
	t.Helper()
	runtime.LockOSThread()
	unpin := crowded.pin(t)
	return func() {
		unpin()
		runtime.UnlockOSThread()
	}
}

// run gives up this thread's turn on the crowded CPU xidCrowdedTurns times, as a thread the
// scheduler preempts gives it up, so it waits runnable behind the crowding processes however the
// scheduler placed it. The thread is already on the crowded CPU alone: hold pinned it there before
// the transaction's BEGIN, at which the rig locked the calling goroutine to it.
func (crowded *crowdedCPU) run(t *testing.T) {
	t.Helper()
	for range xidCrowdedTurns {
		if _, _, errno := unix.Syscall(unix.SYS_SCHED_YIELD, 0, 0, 0); errno != 0 {
			t.Fatalf("yield this thread's turn: %v", errno)
		}
	}
}

// stop ends the crowding processes; a second call does nothing.
func (crowded *crowdedCPU) stop() {
	for _, spinner := range crowded.spinners {
		_ = spinner.Process.Kill()
		_ = spinner.Wait()
	}
	crowded.spinners = nil
}

// threadCPU is the CPU time this thread has run.
func threadCPU(t *testing.T) time.Duration {
	t.Helper()
	var cpu unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_THREAD_CPUTIME_ID, &cpu); err != nil {
		t.Fatalf("read this thread's CPU time: %v", err)
	}
	return time.Duration(cpu.Nano())
}

// xidPlantedSleep is the sleep the code asks for after a handoff, in
// TestXidWindowRigReadsASleepAfterAHandoffAsTheCodes: past the bound, so it breaks D6.
const xidPlantedSleep = 8 * time.Millisecond

// xidHandoffNice is the niceness the window's thread takes beside the crowding processes in
// TestXidWindowRigReadsASleepAfterAHandoffAsTheCodes: a weight low enough that, woken, it cannot
// take the CPU from them, so it waits its turn on the run queue. SCHED_IDLE is lower still, and
// needs no privilege either. The weight sets how long that turn takes, and the row asserts a wait
// of 1 ms: at niceness 19 the handoffs waited 622 to 1,206 ms in 20 of 20 runs (2026-11-21), about
// a thousand times that, and most of the row's time. So it is the lowest niceness of 5, 10 and 15
// whose 20 runs at -count=20 all passed with the thread's and the runtime's waits each at least
// 10 ms, ten times the row's floor: on a 4-CPU amd64 build-cluster pod at main (AMD EPYC 9B45, Job
// legion-ci-infra6340-6pnvk, 2026-11-28), the smaller of the two waits was 23.966 to 57.752 ms at
// niceness 5, 53.973 to 162.228 ms at 10, 168.316 to 551.988 ms at 15 and 216.972 to 1,368.981 ms
// at 19, every run passing at each; at niceness 0 it fell to 9.812 ms.
const xidHandoffNice = 5

// yieldBehindASpinner starts a goroutine that spins until told to stop and yields to it until it
// has started: the runtime may run the yielding goroutine first, as it does every 61st schedule,
// when it reads the global run queue before its own, and then the next yield is the one that
// waits. With one P, once the spinner runs it holds the P until the runtime preempts it, 10 ms
// into its time slice, and only then runs the yielding goroutine again. The spinner must start a
// slice of its own. A goroutine just started is the next to run, and runs in the rest of the
// slice of the goroutine that started it: that slice may already be most of the way to 10 ms old
// on the clock (on a loaded machine, the thread waits on a run queue as it runs), and once the
// spinner was preempted after 2.096 ms, a run that proved nothing. So a second goroutine, which
// does nothing, takes the next place, and the spinner runs after it from the run queue, in a new
// slice.
func yieldBehindASpinner() {
	var started, stop atomic.Bool
	go func() {
		started.Store(true)
		for !stop.Load() {
		}
	}()
	go func() {}()
	for !started.Load() {
		runtime.Gosched()
	}
	stop.Store(true)
}

// receiveAfter waits on a channel another goroutine closes after d.
func receiveAfter(d time.Duration) {
	done := make(chan struct{})
	time.AfterFunc(d, func() { close(done) })
	<-done
}
