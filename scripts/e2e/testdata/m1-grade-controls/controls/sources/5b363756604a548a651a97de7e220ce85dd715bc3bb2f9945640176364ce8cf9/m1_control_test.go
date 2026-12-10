//go:build linux

package launcher

// A private overlay of INFRA-8089's M1 proof, never committed: go's -overlay lays this file over
// the base tree and over the head tree, the same bytes at each, beside one generated file that
// names the tree's one selected variant (m1Selected) and the observation edits of that variant's
// own source files. It holds this package's three control parents and what their child observes.
//
// A parent starts a copy of this test binary for itself alone. In that copy the parent is the
// child: it runs the selected original test as its subtest, by the function itself, so the
// original's own reads, cleanups and assertions run as they are. The overlay forces the one
// selected budget read (internal/testwait's m1_control.go), the original fails there in both
// trees, and once the original and its cleanups have returned the child reads what the case
// acquired: the goroutine by the runtime's own stacks and its completion channel, the process by
// its /proc entry and its start time, the descriptor through its own handle. It writes that as
// m1-ownership-events, and only then ends what the case left, so nothing outlives the child. A
// child that must be PID 1 reads its namespace while it still is PID 1 of it.
//
// The parent reads the events once the child has ended. It fails by name where a resource was
// live after the case's end, and passes where each was completed or none was acquired; the
// child's own failure and exit are kept apart from that verdict (testwait.M1Parent).

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

// The child's marker is registered as every helper child's of this package is: TestMain leaves
// such a child the environment its starter hands it (helperChildVariables).
func init() {
	helperChildVariables = append(helperChildVariables, testwait.M1ChildEnv)
}

// m1Originals are the original tests a child of these controls runs, each the function itself.
var m1Originals = map[string]func(*testing.T){
	"TestAClockPassKeepsALockAProcessHoldsOpen":                      TestAClockPassKeepsALockAProcessHoldsOpen,
	"TestARemovalOfADirectoryStillBeingWrittenInEnds":                TestARemovalOfADirectoryStillBeingWrittenInEnds,
	"TestARemovalOfADirectoryStillBeingWrittenInNamesTheErrorItMet":  TestARemovalOfADirectoryStillBeingWrittenInNamesTheErrorItMet,
	"TestARemovalNamesASiblingsErrorBeforeASubdirectoryStillFilling": TestARemovalNamesASiblingsErrorBeforeASubdirectoryStillFilling,
	"TestTheTrimmerRefusesSettingsOutsideItsRangesAndStaysOff":       TestTheTrimmerRefusesSettingsOutsideItsRangesAndStaysOff,
	"TestTheWalkEndsOnItsBudgetAgainstAWalkerThatBlocks":             TestTheWalkEndsOnItsBudgetAgainstAWalkerThatBlocks,
	"TestMemoryGuardDropsTheNextOldestWhileTheOldestIsBeingWritten":  TestMemoryGuardDropsTheNextOldestWhileTheOldestIsBeingWritten,
	"TestTheReaperLeavesTheSweepsDeleterToItsOwnWait":                TestTheReaperLeavesTheSweepsDeleterToItsOwnWait,
	"TestControllerDrainRunningHeldPIDOneHelper":                     TestControllerDrainRunningHeldPIDOneHelper,
	"TestGuardReapsAHeldGroupsOrphanPIDOneHelper":                    TestGuardReapsAHeldGroupsOrphanPIDOneHelper,
	"TestTheReaperSparesEveryManagersGenerationAndReapsTheRest":      TestTheReaperSparesEveryManagersGenerationAndReapsTheRest,
	"TestTheGuardsReapLeavesItsChildrenToTheirWaits":                 TestTheGuardsReapLeavesItsChildrenToTheirWaits,
	"TestControllerDrainPIDOneHelper":                                TestControllerDrainPIDOneHelper,
}

// The sweep's first-read pass, left in its hour's recheck by a row that failed at awaitPass's
// budget read, is cancelled and joined by the row's own end.
func TestSweepPassCleanupJoinsInsideDeadlineMargin(t *testing.T) {
	// Not parallel: it starts a copy of this test binary and waits for it, and in that copy it is
	// the selected original's own process, whose goroutines and children it reads whole.
	m1Control(t, "TestSweepPassCleanupJoinsInsideDeadlineMargin")
}

// A removal whose hang guard's budget read fails leaves no descriptor of its own on the entry's
// directory and no removal behind.
func TestRemovalDiagnosticBudgetDoesNotLeaveItsFD(t *testing.T) {
	// Not parallel: it starts a copy of this test binary and waits for it, and in that copy it is
	// the selected original's own process, whose descriptors it reads.
	m1Control(t, "TestRemovalDiagnosticBudgetDoesNotLeaveItsFD")
}

// The launcher's other owners (the trimmer's loop, the size walk, the report's sender, the
// sweep's deleter, the drain and what a generation left, a held group's orphan, PID 1's reaper and
// each child a reap case starts) are ended by the case's own end after a fatal budget read.
func TestAdditionalLauncherOwnersCleanUpAfterBudgetFailure(t *testing.T) {
	// Not parallel: it starts a copy of this test binary and waits for it, and in that copy it is
	// the selected original's own process, whose goroutines and children it reads whole.
	m1Control(t, "TestAdditionalLauncherOwnersCleanUpAfterBudgetFailure")
}

// m1Control is the body of each control: the child's side in a process a parent started, and the
// parent's side in any other. The overlay selects one variant, so the command that names another
// parent than the overlay's fails as unknown rather than passing on nothing.
func m1Control(t *testing.T, parent string) {
	selection := m1Selected
	if selection.Parent != parent {
		t.Fatalf("M1 unknown: this overlay selects %s, and the command ran %s", selection.Parent, parent)
	}
	if os.Getenv(testwait.M1ChildEnv) != "" {
		m1Child(t, selection)
		return
	}
	if key, keyed := strings.CutPrefix(selection.Case, parent+"/"); keyed {
		t.Run(key, func(t *testing.T) { m1Parent(t, selection) })
		return
	}
	m1Parent(t, selection)
}

// m1Parent starts the child as this package starts a copy of its test binary: for the one test
// its -test.run names, under a -test.timeout that ends reentryMargin before this process's own
// deadline, or helperDeadlineGap before it for a child that is PID 1 (runAsPIDOne's argv, which
// cannot be reused as it is: it names no subtest and takes a failed helper as its own failure).
func m1Parent(t *testing.T, selection testwait.M1Selection) {
	if err := helperCopyRefusal(); err != nil {
		t.Fatalf("M1 unknown: %v", err)
	}
	if _, known := m1Originals[selection.Original]; !known {
		t.Fatalf("M1 unknown: the selection names %s, which is no original of these controls", selection.Original)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("M1 unknown: %v", err)
	}
	levels := append([]string{selection.Parent, selection.Original}, selection.Subtests...)
	pattern := testwait.M1Pattern(levels...)
	added := testwait.M1ChildEnviron(t)
	var command *exec.Cmd
	var timeout time.Duration
	if selection.PIDOne {
		prefix := pidNamespace(t)
		end := testwait.M1ChildEnd(t, helperDeadlineGap)
		if left := time.Until(end); left < helperLeastTime {
			t.Fatalf("M1 unknown: the child as PID 1 would have %s before its own deadline, less than the %s it needs", left.Round(time.Millisecond), helperLeastTime)
		}
		timeout = testwait.M1ChildTimeout(end)
		args := append(append([]string{}, prefix...), "/usr/bin/env", "-i", "PATH="+os.Getenv("PATH"), pidOneHelperEnv+"=1")
		args = append(append(append(args, added...), self), testwait.M1ChildArgs(pattern, timeout)...)
		// The wait for sudo ends 30 s before this test's deadline at the latest, as runAsPIDOne's does.
		ctx, cancel := context.WithTimeout(context.Background(), testwait.Bounded(t, 3*365*24*time.Hour, 30*time.Second))
		t.Cleanup(cancel)
		command = exec.CommandContext(ctx, "sudo", args...)
		command.Cancel = func() error { return command.Process.Signal(syscall.SIGTERM) }
		command.WaitDelay = 10 * time.Second
	} else {
		timeout = testwait.M1ChildTimeout(testwait.M1ChildEnd(t, reentryMargin))
		command = exec.Command(self, testwait.M1ChildArgs(pattern, timeout)...)
		command.Env = append(os.Environ(), added...)
	}
	testwait.M1Parent(t, testwait.M1ParentRun{Selection: selection, Command: command, ChildFail: testwait.M1TestName(levels...), Timeout: timeout})
}

// m1Child runs the selected original as this test's subtest and reads what it left once it and its
// cleanups have returned: the read is in a cleanup of this test, registered before the original
// starts, so an original that calls t.Parallel is read after it too.
func m1Child(t *testing.T, selection testwait.M1Selection) {
	original, known := m1Originals[selection.Original]
	if !known {
		t.Fatalf("M1 unknown: the selection names %s, which is no original of these controls", selection.Original)
	}
	if selection.PIDOne {
		if err := m1PrivatePIDNamespace(); err != nil {
			t.Fatalf("M1 unknown: %v", err)
		}
	}
	m1Watch.started, m1Watch.parked = make(chan struct{}), make(chan struct{})
	m1Watch.release, m1Watch.answered = make(chan struct{}), make(chan struct{})
	m1Watch.reached = make(chan struct{})
	testwait.M1Begin(t, selection)
	testwait.M1SetGate(m1Gate)
	t.Cleanup(func() { m1AfterOriginal(t, selection) })
	t.Run(selection.Original, original)
}

// m1PrivatePIDNamespace is nil only in a process that is PID 1 of a PID namespace other than its
// parent's: the one place the observer may signal every process (kill(-1)).
func m1PrivatePIDNamespace() error {
	parent, own := os.Getenv(testwait.M1ParentPIDNamespaceEnv), testwait.M1PIDNamespace()
	if os.Getpid() != 1 || os.Getenv(pidOneHelperEnv) != "1" || parent == "" || own == "" || parent == own {
		return fmt.Errorf("the child is pid %d in PID namespace %q, its parent's is %q: it is not PID 1 of a namespace of its own", os.Getpid(), own, parent)
	}
	return nil
}

// m1WorkerState is one goroutine a case starts and owns.
type m1WorkerState struct {
	name string
	// function is the function the goroutine is inside for as long as it runs.
	function string
	// done is the case's own completion channel, nil in a tree whose case has none.
	done <-chan struct{}
	// end ends a worker the case left running, once the verdict is written; nil where the
	// observer ends it another way.
	end       func()
	entered   chan struct{}
	returned  chan struct{}
	enterOnce sync.Once
	leaveOnce sync.Once
}

// m1WorkerFunctions is, for each worker, the function a goroutine that still runs it is inside.
var m1WorkerFunctions = map[string]string{
	"pass":    "launcher.(*gitLockSweep).decide",
	"trimmer": "launcher.(*trimmer).run",
	"walk":    "launcher.sizeWalk.run",
	"report":  "launcher.(*manager).openMemoryReports",
	"reaper":  "launcher.reapOrphans",
	"drain":   "launcher.(*manager).cleanExitedGeneration",
}

// m1ProcessState is one process a case starts and owns, with what /proc said of it when the case
// handed it over: its number and its start time together are its identity.
type m1ProcessState struct {
	name     string
	pid      int
	cmd      *exec.Cmd
	acquired testwait.M1ProcessStat
}

// m1Watch is what the observation edits handed the observer.
var m1Watch struct {
	mu        sync.Mutex
	workers   []*m1WorkerState
	processes []*m1ProcessState

	// The sweep's pass runs under outer in both trees: the base's pass directly, the head's under
	// a context of the row's own derived from it. The observer cancels it after its verdict.
	outer       context.Context
	outerCancel context.CancelFunc

	// The removal's own descriptor, and the hold of the removal between a name's unlink and its
	// open (betweenUnlinkAndOpen), which keeps the base's removal where the audit can read it.
	own        *os.File
	ownFD      int
	ownDevice  uint64
	ownInode   uint64
	armed      bool
	started    chan struct{}
	parked     chan struct{}
	release    chan struct{}
	answered   chan struct{}
	startOnce  sync.Once
	parkOnce   sync.Once
	freeOnce   sync.Once
	answerOnce sync.Once

	conn      *heldConn
	ticks     *fakeTicks
	reached   chan struct{}
	reachOnce sync.Once
	remover   *containedRemover

	// guard is the case's pidGuard. guardHeld is the observer holding its lock, which parks the
	// drain at its next pass until the head's cleanup begins its join or the verdict is written.
	guard      *pidGuard
	guardHeld  bool
	orphanFile string
}

func m1WorkerNamed(name string) *m1WorkerState {
	m1Watch.mu.Lock()
	defer m1Watch.mu.Unlock()
	for _, worker := range m1Watch.workers {
		if worker.name == name {
			return worker
		}
	}
	worker := &m1WorkerState{name: name, function: m1WorkerFunctions[name], entered: make(chan struct{}), returned: make(chan struct{})}
	m1Watch.workers = append(m1Watch.workers, worker)
	return worker
}

// m1Worker hands over a worker's own completion channel and what ends it.
func m1Worker(name string, done <-chan struct{}, end func()) {
	if !testwait.M1Active() {
		return
	}
	worker := m1WorkerNamed(name)
	m1Watch.mu.Lock()
	worker.done, worker.end = done, end
	m1Watch.mu.Unlock()
}

// m1WorkerEntered is called by the worker's own goroutine as it starts its work.
func m1WorkerEntered(name string) {
	if !testwait.M1Active() {
		return
	}
	worker := m1WorkerNamed(name)
	worker.enterOnce.Do(func() {
		testwait.M1Emit("resource.acquired", map[string]any{"resource": name, "kind": "goroutine", "function": worker.function})
		close(worker.entered)
	})
}

// m1WorkerReturned is called by the worker's own goroutine once its work has returned, before it
// closes or sends on the case's channel.
func m1WorkerReturned(name string) {
	if !testwait.M1Active() {
		return
	}
	worker := m1WorkerNamed(name)
	worker.leaveOnce.Do(func() {
		testwait.M1Emit("resource.completed", map[string]any{"resource": name, "kind": "goroutine", "how": "returned"})
		close(worker.returned)
	})
}

// m1SweepOuter is the observer's own context, which the sweep's pass runs under in both trees.
func m1SweepOuter() context.Context {
	m1Watch.mu.Lock()
	defer m1Watch.mu.Unlock()
	if m1Watch.outer == nil {
		m1Watch.outer, m1Watch.outerCancel = context.WithCancel(context.Background())
	}
	return m1Watch.outer
}

// m1RemovalAcquired hands over the removal's own descriptor, just duplicated.
func m1RemovalAcquired(own, held *os.File, fd int) {
	if !testwait.M1Active() {
		return
	}
	var stat unix.Stat_t
	statErr := unix.Fstat(fd, &stat)
	heldInfo, heldErr := held.Stat()
	ownInfo, ownErr := own.Stat()
	m1Watch.mu.Lock()
	m1Watch.own, m1Watch.ownFD, m1Watch.ownDevice, m1Watch.ownInode = own, fd, uint64(stat.Dev), stat.Ino
	m1Watch.mu.Unlock()
	testwait.M1Emit("resource.acquired", map[string]any{
		"resource": "removal-descriptor", "kind": "descriptor", "fd": fd, "device": uint64(stat.Dev), "inode": stat.Ino,
		"fstat_error": m1ErrorText(statErr), "names": held.Name(),
		"same_directory_as_held": heldErr == nil && ownErr == nil && os.SameFile(heldInfo, ownInfo),
	})
}

// m1RemovalStarted is called by the removal's goroutine before it removes anything.
func m1RemovalStarted() {
	if !testwait.M1Active() {
		return
	}
	m1Watch.startOnce.Do(func() {
		testwait.M1Emit("resource.acquired", map[string]any{"resource": "removal", "kind": "goroutine", "function": "launcher.removeEntryAt"})
		close(m1Watch.started)
	})
}

// m1RemovalAnswered is called by the removal's goroutine once it has closed its descriptor, before
// it sends its answer.
func m1RemovalAnswered(removal error) {
	if !testwait.M1Active() {
		return
	}
	m1Watch.answerOnce.Do(func() {
		testwait.M1Emit("resource.completed", map[string]any{"resource": "removal", "kind": "goroutine", "how": "returned", "answer": m1ErrorText(removal)})
		close(m1Watch.answered)
	})
}

// m1RemovalHold parks the removal at the next of the writer's names it reaches once the hold is
// armed, until the observer lets it go. The removal holds its descriptor open there.
func m1RemovalHold(name string) {
	if !testwait.M1Active() || !isFillingName(name) {
		return
	}
	m1Watch.mu.Lock()
	armed := m1Watch.armed
	m1Watch.mu.Unlock()
	if !armed {
		return
	}
	m1Watch.parkOnce.Do(func() {
		testwait.M1Emit("hold.parked", map[string]any{"hold": "betweenUnlinkAndOpen", "resource": "removal", "name": name})
		close(m1Watch.parked)
	})
	<-m1Watch.release
}

func m1ReportConn(conn *heldConn) {
	m1Watch.mu.Lock()
	defer m1Watch.mu.Unlock()
	m1Watch.conn = conn
}

func m1WalkTicks(ticks *fakeTicks) {
	m1Watch.mu.Lock()
	defer m1Watch.mu.Unlock()
	m1Watch.ticks = ticks
}

// m1WalkReached is called by the walk's measure as it reaches the directory it blocks in.
func m1WalkReached() {
	if !testwait.M1Active() {
		return
	}
	m1Watch.reachOnce.Do(func() { close(m1Watch.reached) })
}

// m1Process hands over a process the case just started.
func m1Process(name string, cmd *exec.Cmd) {
	if !testwait.M1Active() || cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	stat := testwait.M1ProcessStatOf(pid)
	m1Watch.mu.Lock()
	for _, process := range m1Watch.processes {
		if process.cmd == cmd {
			m1Watch.mu.Unlock()
			return
		}
	}
	resource := name
	if name == "child" {
		resource = "child-" + strconv.Itoa(len(m1Watch.processes)+1)
	}
	m1Watch.processes = append(m1Watch.processes, &m1ProcessState{name: resource, pid: pid, cmd: cmd, acquired: stat})
	m1Watch.mu.Unlock()
	detail := stat.Detail(pid)
	detail["resource"], detail["kind"], detail["argv"] = resource, "process", cmd.Args
	testwait.M1Emit("resource.acquired", detail)
}

// m1DeleterStarted hands over the sweep's deleter and the guard that holds its pid.
func m1DeleterStarted(remover *containedRemover, guard *pidGuard) {
	if !testwait.M1Active() {
		return
	}
	m1Watch.mu.Lock()
	m1Watch.remover, m1Watch.guard = remover, guard
	m1Watch.mu.Unlock()
	m1Process("deleter", remover.cmd)
}

func m1DrainGuard(guard *pidGuard) {
	m1Watch.mu.Lock()
	defer m1Watch.mu.Unlock()
	m1Watch.guard = guard
}

func m1OrphanFile(path string) {
	m1Watch.mu.Lock()
	defer m1Watch.mu.Unlock()
	m1Watch.orphanFile = path
}

// m1OwnerCleanup is called by the head's own cleanup as it begins to wait for the case's workers:
// a worker the observer holds is let go here, where the real wait begins.
func m1OwnerCleanup(step string) {
	if !testwait.M1Active() {
		return
	}
	released := m1ReleaseGuard("the case's own cleanup began its wait")
	testwait.M1Emit("owner.cleanup", map[string]any{"step": step, "released_hold": released})
}

// m1ReleaseGuard gives the guard's lock back where the observer holds it.
func m1ReleaseGuard(reason string) bool {
	m1Watch.mu.Lock()
	held, guard := m1Watch.guardHeld, m1Watch.guard
	m1Watch.guardHeld = false
	m1Watch.mu.Unlock()
	if !held {
		return false
	}
	guard.mu.Unlock()
	testwait.M1Emit("hold.released", map[string]any{"hold": "pidGuard.mu", "resource": "drain", "reason": reason})
	return true
}

func m1ErrorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// m1Gate runs before the case's selected read is forced, on the test's goroutine: it waits, under
// the test binary's real deadline, for the case's worker to be inside its work, by the runtime's
// own stacks, and answers what it saw. A case whose resource is a process has it by then: the
// case started it before the read, and the read's own line handed it over.
func m1Gate(t testing.TB, read int) (map[string]any, error) {
	if read != 0 {
		return nil, nil
	}
	selection := testwait.M1Selected()
	switch selection.Kind {
	case "sweep":
		detail, err := m1WorkerGate(t, "pass", "select")
		if err != nil {
			return nil, err
		}
		// The pass waits in decide's one select, the recheck between its two reads.
		recheck := selection.Lines["recheck"]
		line := m1FrameLine(detail, "launcher.(*gitLockSweep).decide")
		if recheck == 0 || line < recheck-3 || line > recheck {
			return nil, fmt.Errorf("the pass waits in decide at line %d, and the recheck's wait is at line %d", line, recheck)
		}
		detail["recheck_line"], detail["waits_at_line"] = recheck, line
		return detail, nil
	case "trimmer":
		return m1WorkerGate(t, "trimmer", "")
	case "reaper":
		return m1WorkerGate(t, "reaper", "")
	case "report":
		m1Watch.mu.Lock()
		conn := m1Watch.conn
		m1Watch.mu.Unlock()
		if conn == nil || !testwait.M1WaitReal(t, func() bool { return testwait.M1Closed(conn.writing) }) {
			return nil, errors.New("the role's sender never began to write the oldest report")
		}
		detail, err := m1WorkerGate(t, "report", "")
		if err != nil {
			return nil, err
		}
		detail["write_began"] = true
		return detail, nil
	case "walk":
		worker := m1WorkerNamed("walk")
		if !testwait.M1Closed(worker.entered) {
			return nil, nil
		}
		if !testwait.M1WaitReal(t, func() bool { return testwait.M1Closed(m1Watch.reached) }) {
			return nil, errors.New("the walk never reached the directory its measure blocks in")
		}
		return m1WorkerGate(t, "walk", "")
	case "removal":
		m1Watch.mu.Lock()
		own := m1Watch.own
		m1Watch.mu.Unlock()
		if own == nil {
			return nil, nil
		}
		if !testwait.M1WaitReal(t, func() bool { return testwait.M1Closed(m1Watch.started) }) {
			return nil, errors.New("the removal's goroutine never started")
		}
		m1Watch.mu.Lock()
		m1Watch.armed = true
		m1Watch.mu.Unlock()
		testwait.M1Emit("hold.armed", map[string]any{"hold": "betweenUnlinkAndOpen", "resource": "removal"})
		if !testwait.M1WaitReal(t, func() bool { return testwait.M1Closed(m1Watch.parked) }) {
			return nil, errors.New("the removal never reached another of the writer's names: it could not be held")
		}
		if testwait.M1Closed(m1Watch.answered) {
			return nil, errors.New("the removal answered before the read")
		}
		return map[string]any{"resource": "removal", "what": "the removal entered and is held between a name's unlink and its open",
			"goroutines": m1GoroutineDetails("launcher.removeEntryAt", "")}, nil
	case "drain":
		detail, err := m1WorkerGate(t, "drain", "")
		if err != nil {
			return nil, err
		}
		m1Watch.mu.Lock()
		guard := m1Watch.guard
		m1Watch.mu.Unlock()
		if guard == nil {
			return nil, errors.New("the case handed over no guard to hold the drain by")
		}
		guard.mu.Lock()
		m1Watch.mu.Lock()
		m1Watch.guardHeld = true
		m1Watch.mu.Unlock()
		testwait.M1Emit("hold.armed", map[string]any{"hold": "pidGuard.mu", "resource": "drain"})
		if testwait.M1Closed(m1WorkerNamed("drain").returned) {
			m1ReleaseGuard("the drain had returned before it could be held")
			return nil, errors.New("the drain returned before the read")
		}
		detail["held_by"] = "pidGuard.mu"
		return detail, nil
	}
	m1Watch.mu.Lock()
	started := len(m1Watch.processes)
	m1Watch.mu.Unlock()
	if started == 0 {
		return nil, errors.New("the case handed over no process before the read")
	}
	return map[string]any{"what": "the case's processes were started before the read", "processes": started}, nil
}

// m1GoroutineDetails is every goroutine inside function whose state begins with state.
func m1GoroutineDetails(function, state string) []any {
	var details []any
	for _, goroutine := range testwait.M1GoroutinesIn(function) {
		if strings.HasPrefix(goroutine.State, state) {
			details = append(details, goroutine.Detail())
		}
	}
	return details
}

// m1WorkerGate waits for the worker's goroutine to have entered and to be inside its function, in
// a state that begins with state, and refuses a worker that has already returned.
func m1WorkerGate(t testing.TB, name, state string) (map[string]any, error) {
	worker := m1WorkerNamed(name)
	var seen []any
	if !testwait.M1WaitReal(t, func() bool {
		if !testwait.M1Closed(worker.entered) {
			return false
		}
		seen = m1GoroutineDetails(worker.function, state)
		return len(seen) > 0
	}) {
		return nil, fmt.Errorf("no goroutine of %s was inside %s before the test binary's real deadline", name, worker.function)
	}
	if testwait.M1Closed(worker.returned) {
		return nil, fmt.Errorf("%s returned before the read", name)
	}
	return map[string]any{"resource": name, "what": "the worker is inside its work", "function": worker.function, "goroutines": seen}, nil
}

// m1FrameLine is the line the first goroutine of a gate's detail is at in function.
func m1FrameLine(detail map[string]any, function string) int {
	goroutines, _ := detail["goroutines"].([]any)
	if len(goroutines) == 0 {
		return 0
	}
	first, _ := goroutines[0].(map[string]any)
	frames, _ := first["frames"].([]string)
	for _, frame := range frames {
		name, where, found := strings.Cut(frame, " ")
		if !found || name != function {
			continue
		}
		line, _ := strconv.Atoi(where[strings.LastIndexByte(where, ':')+1:])
		return line
	}
	return 0
}

// m1GuardHolds is the pids the case's guard still holds, read under its lock, which the observer
// may hold itself.
func m1GuardHolds() []int {
	m1Watch.mu.Lock()
	guard, held := m1Watch.guard, m1Watch.guardHeld
	m1Watch.mu.Unlock()
	if guard == nil {
		return nil
	}
	if !held {
		guard.mu.Lock()
		defer guard.mu.Unlock()
	}
	pids := guard.held()
	slices.Sort(pids)
	return pids
}

// m1Read reads every resource the case handed over as it stands now, and how many of them the
// case acquired at all.
func m1Read(selection testwait.M1Selection) (resources []testwait.M1Resource, acquired int, problems []string) {
	m1Watch.mu.Lock()
	workers, processes := slices.Clone(m1Watch.workers), slices.Clone(m1Watch.processes)
	own, orphanFile := m1Watch.own, m1Watch.orphanFile
	m1Watch.mu.Unlock()
	guarded := m1GuardHolds()

	for _, worker := range workers {
		entered, returned := testwait.M1Closed(worker.entered), testwait.M1Closed(worker.returned)
		evidence := map[string]any{"entered": entered, "returned": returned, "function": worker.function,
			"goroutines_inside": m1GoroutineDetails(worker.function, "")}
		closed := true
		if worker.done != nil {
			closed = testwait.M1Closed(worker.done)
			evidence["case_channel_closed"] = closed
		}
		state := testwait.M1Live
		switch {
		case !entered:
			state = testwait.M1Absent
		case returned && closed:
			state = testwait.M1Completed
		}
		if entered {
			acquired++
		}
		resources = append(resources, testwait.M1Resource{Resource: worker.name, Kind: "goroutine", State: state, Evidence: evidence})
	}

	for _, process := range processes {
		now := testwait.M1ProcessStatOf(process.pid)
		same := now.Found && now.StartTicks == process.acquired.StartTicks
		evidence := map[string]any{"acquired": process.acquired.Detail(process.pid), "now": now.Detail(process.pid),
			"same_process_still_there": same, "guard_holds": slices.Contains(guarded, process.pid)}
		if state := process.cmd.ProcessState; state != nil {
			evidence["own_wait_returned"], evidence["exit_code"], evidence["process_state"] = true, state.ExitCode(), state.String()
		} else {
			evidence["own_wait_returned"] = false
		}
		if !process.acquired.Found {
			problems = append(problems, fmt.Sprintf("%s, pid %d, had no /proc entry when the case handed it over: it has no identity to be read by", process.name, process.pid))
		}
		state := testwait.M1Completed
		if same || (selection.Kind == "deleter" && (process.cmd.ProcessState == nil || slices.Contains(guarded, process.pid))) {
			state = testwait.M1Live
		}
		acquired++
		resources = append(resources, testwait.M1Resource{Resource: process.name, Kind: "process", State: state, Evidence: evidence})
	}

	if own != nil {
		acquired++
		evidence := map[string]any{"fd": m1Watch.ownFD, "device": m1Watch.ownDevice, "inode": m1Watch.ownInode}
		state := testwait.M1Live
		info, err := own.Stat()
		switch {
		case err == nil:
			if now, ok := info.Sys().(*syscall.Stat_t); ok {
				evidence["device_now"], evidence["inode_now"] = uint64(now.Dev), now.Ino
				evidence["same_inode"] = uint64(now.Dev) == m1Watch.ownDevice && now.Ino == m1Watch.ownInode
			}
			evidence["handle"] = "open"
		case errors.Is(err, os.ErrClosed):
			state = testwait.M1Completed
			evidence["handle"] = "closed"
		default:
			evidence["handle"] = err.Error()
			problems = append(problems, fmt.Sprintf("the removal's own descriptor could not be read: %v", err))
		}
		resources = append(resources, testwait.M1Resource{Resource: "removal-descriptor", Kind: "descriptor", State: state, Evidence: evidence})
	}
	if testwait.M1Closed(m1Watch.started) {
		acquired++
		state := testwait.M1Live
		if testwait.M1Closed(m1Watch.answered) {
			state = testwait.M1Completed
		}
		resources = append(resources, testwait.M1Resource{Resource: "removal", Kind: "goroutine", State: state,
			Evidence: map[string]any{"goroutines_inside": m1GoroutineDetails("launcher.removeEntryAt", ""), "parked": testwait.M1Closed(m1Watch.parked)}})
	}

	if selection.PIDOne {
		evidence := map[string]any{"guard_holds": guarded}
		state := testwait.M1Completed
		pids, err := procPIDs("/proc")
		if err != nil {
			problems = append(problems, fmt.Sprintf("the namespace's /proc could not be listed: %v", err))
		}
		var others []any
		for _, pid := range pids {
			if pid != 1 {
				others = append(others, testwait.M1ProcessStatOf(pid).Detail(pid))
			}
		}
		if len(others) > 0 {
			state = testwait.M1Live
		}
		evidence["pids"], evidence["other_processes"] = pids, others
		if orphanFile != "" {
			body, err := os.ReadFile(orphanFile)
			orphan, convErr := strconv.Atoi(strings.TrimSpace(string(body)))
			if err == nil && convErr == nil {
				evidence["orphan"] = testwait.M1ProcessStatOf(orphan).Detail(orphan)
			} else {
				evidence["orphan"] = "its pid was not written when the case ended"
			}
		}
		resources = append(resources, testwait.M1Resource{Resource: "pid-namespace", Kind: "pid-namespace", State: state, Evidence: evidence})
	}
	return resources, acquired, problems
}

// m1AfterOriginal runs once the original and its cleanups have returned. It reads what the case
// left, writes the audit and its verdict, and only then ends what was left.
func m1AfterOriginal(t *testing.T, selection testwait.M1Selection) {
	resources, acquired, problems := m1Read(selection)
	if _, forced := testwait.M1ForcedDeadline(0); !forced {
		reason := testwait.M1GateFailure()
		if reason == "" {
			reason = "no read came through its frames at its ordinal"
		}
		problems = append(problems, "the selected read was not forced: "+reason)
	}
	switch {
	case selection.Acquire == "before-read" && acquired == 0:
		problems = append(problems, "the case handed over nothing it acquired")
	case selection.Acquire == "never" && acquired > 0:
		problems = append(problems, fmt.Sprintf("this tree's read is declared before the acquisition, and the case acquired %d resources", acquired))
	case selection.Acquire != "before-read" && selection.Acquire != "never":
		problems = append(problems, fmt.Sprintf("the selection's acquisition %q is neither before-read nor never", selection.Acquire))
	}
	verdict := testwait.M1Audit("after-original", resources, problems)
	notes := m1Dispose(t, selection)
	notes["verdict"] = verdict
	after, _, _ := m1Read(selection)
	var left []testwait.M1Resource
	for _, resource := range after {
		if resource.State == testwait.M1Live {
			left = append(left, resource)
		}
	}
	testwait.M1Done(left, notes)
}

// m1Dispose ends what the case left, after the verdict: it lets go each hold, cancels the
// observer's own context, ends and joins each worker that still runs, and waits for each process
// through the case's own handle. A child that is PID 1 of its own namespace kills every process of
// that namespace first (kill(-1)) and reaps until it is alone; no other child signals anything.
func m1Dispose(t *testing.T, selection testwait.M1Selection) map[string]any {
	notes := map[string]any{}
	m1ReleaseGuard("the verdict is written")
	m1Watch.mu.Lock()
	armed, cancel, conn, ticks, remover := m1Watch.armed, m1Watch.outerCancel, m1Watch.conn, m1Watch.ticks, m1Watch.remover
	workers, processes := slices.Clone(m1Watch.workers), slices.Clone(m1Watch.processes)
	m1Watch.mu.Unlock()
	if armed {
		m1Watch.freeOnce.Do(func() { close(m1Watch.release) })
		testwait.M1Emit("hold.released", map[string]any{"hold": "betweenUnlinkAndOpen", "resource": "removal", "reason": "the verdict is written"})
	}
	if cancel != nil {
		cancel()
		testwait.M1Emit("dispose", map[string]any{"resource": "outer-context", "action": "cancelled the observer's context"})
	}

	if selection.PIDOne {
		if err := m1PrivatePIDNamespace(); err != nil {
			notes["kill_refused"] = err.Error()
		} else if pids, _ := procPIDs("/proc"); len(pids) > 1 {
			err := signalGeneration(0, syscall.SIGKILL)
			testwait.M1Emit("dispose", map[string]any{"resource": "pid-namespace", "action": "kill(-1, SIGKILL) as PID 1 of its own namespace", "pids": pids, "error": m1ErrorText(err)})
		}
	}

	for _, worker := range workers {
		if !testwait.M1Closed(worker.entered) || testwait.M1Closed(worker.returned) {
			continue
		}
		action := "joined"
		switch {
		case worker.end != nil:
			worker.end()
			action = "ended through the case's own cancel, and joined"
		case worker.name == "walk" && ticks != nil:
			deadline, _ := testwait.M1RealDeadline(t)
			if !ticks.offer(t, 0, time.Until(deadline)-2*time.Minute) {
				action = "the walk took no tick of its budget's clock"
			} else {
				action = "ended by a tick of its budget's clock, and joined"
			}
		case worker.name == "report" && conn != nil:
			func() {
				defer func() { _ = recover() }()
				close(conn.release)
			}()
			action = "the held write was let go, and the sender joined"
		}
		joined := testwait.M1WaitReal(t, func() bool { return testwait.M1Closed(worker.returned) })
		testwait.M1Emit("dispose", map[string]any{"resource": worker.name, "action": action, "joined": joined})
	}

	if remover != nil && remover.cmd.ProcessState == nil {
		remover.close()
		testwait.M1Emit("dispose", map[string]any{"resource": "deleter", "action": "the remover's own close, which waits for the deleter and has the guard forget it",
			"exit_code": remover.cmd.ProcessState.ExitCode()})
	}
	for _, process := range processes {
		if process.cmd.ProcessState != nil || (remover != nil && process.cmd == remover.cmd) {
			continue
		}
		err := process.cmd.Wait()
		detail := map[string]any{"resource": process.name, "action": "the case's own handle's wait", "error": m1ErrorText(err)}
		if state := process.cmd.ProcessState; state != nil {
			detail["exit_code"], detail["process_state"] = state.ExitCode(), state.String()
		}
		testwait.M1Emit("dispose", detail)
	}
	if selection.PIDOne && notes["kill_refused"] == nil {
		var reapErr error
		alone := testwait.M1WaitReal(t, func() bool {
			var left bool
			left, reapErr = reapNamespace()
			return reapErr == nil && !left
		})
		pids, _ := procPIDs("/proc")
		testwait.M1Emit("dispose", map[string]any{"resource": "pid-namespace", "action": "reaped until PID 1 is alone", "alone": alone, "pids": pids, "error": m1ErrorText(reapErr)})
	}
	if testwait.M1Closed(m1Watch.started) {
		answered := testwait.M1WaitReal(t, func() bool { return testwait.M1Closed(m1Watch.answered) })
		testwait.M1Emit("dispose", map[string]any{"resource": "removal", "action": "let go and joined", "joined": answered})
	}
	return notes
}
