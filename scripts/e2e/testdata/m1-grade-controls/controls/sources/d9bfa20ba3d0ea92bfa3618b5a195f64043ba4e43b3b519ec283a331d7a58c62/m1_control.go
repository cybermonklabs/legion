//go:build linux

package testwait

// A private overlay of INFRA-8089's M1 proof, never committed. go's -overlay lays this file over
// the base tree and over the head tree, the same bytes at each, with three edits of this package's
// own readers that call into it (giveUpAt, teardownDeadlineOf and Bounded; deadlineOf is a
// variable, which the init below sets). It holds what the three test packages of the proof share:
//
//   - the forcing of one selected budget read. A read is selected by the reader that makes it and
//     by the frames that call that reader, innermost first, each by its function, its file and
//     its line, and by how many such reads came before it. Every other read keeps its real
//     deadline: an earlier setup read, a database's drop, the launcher's nonfatal cleanup bound.
//     A selected read is forced only once its package's gate has seen the case's worker enter;
//   - the m1-ownership-events v1 record, one JSON object a line, each written and synced before
//     the call that wrote it returns, so a field is on disk before the channel its writer then
//     closes can be read;
//   - the parent's side of a control: it starts the child, keeps what the child printed and how it
//     ended, reads the events once the child has ended, and fails with the named
//     missing-ownership assertion, passes, or fails as unknown.
//
// Nothing here runs outside a child a control parent started: every hook answers the real
// deadline until M1Begin has run.

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"golang.org/x/sys/unix"
)

// The variables a control parent hands its child. Each is a LEGION_TEST_ name, which
// fixtureenv.Guard keeps, so it reaches a child whose TestMain runs the guard (the daemon's and
// intake's) as it reaches one whose TestMain does not (the launcher's helper children).
const (
	// M1ChildEnv marks the child: the control parent re-entered, which runs its selected original.
	M1ChildEnv = "LEGION_TEST_M1_CHILD"
	// M1EventsEnv names the file the child writes its ownership events to.
	M1EventsEnv = "LEGION_TEST_M1_EVENTS"
	// M1ObservationEnv and M1RunEnv name the observation and its run, 1 to 3: the producer's.
	M1ObservationEnv = "LEGION_TEST_M1_OBSERVATION"
	M1RunEnv         = "LEGION_TEST_M1_RUN"
	// M1EvidenceEnv names the directory, the producer's and empty, where the parent keeps what its
	// child printed, how it ended and the events file.
	M1EvidenceEnv = "LEGION_TEST_M1_EVIDENCE"
	// M1ParentPIDNamespaceEnv is the parent's own PID namespace, as /proc/self/ns/pid names it,
	// which a child that must be PID 1 of a namespace of its own holds itself against.
	M1ParentPIDNamespaceEnv = "LEGION_TEST_M1_PARENT_PIDNS"

	// M1EventsName is the events file's name in the evidence directory.
	M1EventsName = "m1-ownership-events.v1.jsonl"
	// M1ChildStdoutName, M1ChildStderrName and M1ChildRecordName are the child's own records there.
	M1ChildStdoutName = "child-stdout.log"
	M1ChildStderrName = "child-stderr.log"
	M1ChildRecordName = "child.json"

	m1Schema  = "m1-ownership-events"
	m1Version = 1
)

// The readers a read is selected by.
const (
	// M1Remaining is Remaining's read of deadlineOf, and M1Receive is Receive's.
	M1Remaining = "Remaining"
	M1Receive   = "Receive"
	// M1GiveUpAt is poll's read of giveUpAt, which Eventually and Until wait under.
	M1GiveUpAt = "giveUpAt"
	// M1Bounded is Bounded's own read of t.Deadline.
	M1Bounded = "Bounded"
	// M1Teardown is TeardownContext's read of teardownDeadlineOf.
	M1Teardown = "teardownDeadlineOf"
)

// The four places this package reads the test binary's deadline, as the hooks name them.
const (
	m1SiteDeadlineOf = "deadlineOf"
	m1SiteGiveUpAt   = "giveUpAt"
	m1SiteBounded    = "Bounded"
	m1SiteTeardown   = "teardownDeadlineOf"
)

// The verdicts of an audit, and of the parent that reads it.
const (
	M1Owned   = "owned"
	M1Missing = "missing-ownership"
	M1Unknown = "unknown"
)

// The states an audit reads a resource in.
const (
	// M1Live is a resource the case's end left as it acquired it: running, open or unreaped.
	M1Live = "live"
	// M1Completed is one that returned, was closed or was reaped.
	M1Completed = "completed"
	// M1Absent is one the case never acquired.
	M1Absent = "absent"
)

// m1ForcedAhead is how far ahead of the read a forced deadline of the 30 s readers lies: inside
// their margin, so Remaining fails at its own check, and poll and Receive give up at once.
const m1ForcedAhead = 29 * time.Second

// m1RealMargin is how long before the test binary's real deadline a wait of the observer gives up:
// twice the margin, so it ends ahead of the case's own real waits.
const m1RealMargin = 2 * margin

// m1RealPoll is how often a wait of the observer asks again.
const m1RealPoll = 5 * time.Millisecond

// M1Frame is one frame that calls a selected read.
type M1Frame struct {
	// Function is the function's name after its package path's last slash, "launcher.awaitPass":
	// a closure in it and an instance of it with type arguments match too.
	Function string
	// File is the frame's file, by its base name; empty for any.
	File string
	// Line is the frame's line; 0 for any.
	Line int
}

// M1Read selects one budget read.
type M1Read struct {
	Reader string
	// Chain is the frames that call the reader, innermost first, from the first frame outside this
	// package.
	Chain []M1Frame
	// Ordinal is which read of that reader through that chain is selected, from 1.
	Ordinal int
	// SameDeadlineAs is, from 1, the read of the selection whose forced deadline this read takes,
	// and 0 for a deadline of its own. A read that names one is forced only once that one was.
	SameDeadlineAs int
}

// M1Selection is one tree's one variant, as the transform wrote it for the overlay that selects it.
type M1Selection struct {
	Tree    string
	Parent  string
	Case    string
	Variant string
	// Original is the original top-level test, and Subtests its selected subtest's path, each as
	// the source writes it.
	Original string
	Subtests []string
	// Kind names the observer the package runs for the case.
	Kind string
	// PIDOne is a child that runs as PID 1 of a PID namespace of its own.
	PIDOne bool
	// Acquire is where this tree acquires the case's resource: "before-read", or "never" for a
	// tree whose read fails before the acquisition.
	Acquire string
	// Reads are the selected reads; the first is the case's own, the one its failure is.
	Reads []M1Read
	// Lines are source lines the observer holds a witness to, by name.
	Lines map[string]int
	// Options are the observer's settings of the case, by name.
	Options map[string]string
}

// m1Record is one line of the events file: exactly the fields of m1-ownership-events v1.
type m1Record struct {
	Observation string         `json:"observation"`
	Tree        string         `json:"tree"`
	Case        string         `json:"case"`
	Variant     string         `json:"variant"`
	Run         int            `json:"run"`
	Seq         int            `json:"seq"`
	Event       string         `json:"event"`
	MonoNS      int64          `json:"mono_ns"`
	Frame       string         `json:"frame"`
	Deadline    string         `json:"deadline"`
	Detail      map[string]any `json:"detail"`
}

// m1StackFrame is one frame of a stack this file read.
type m1StackFrame struct {
	Function string
	File     string
	Line     int
}

func (f m1StackFrame) String() string {
	return fmt.Sprintf("%s %s:%d", f.Function, filepath.Base(f.File), f.Line)
}

// m1 is the child's state: what it selects, what it wrote and what it forced.
var m1 struct {
	mu          sync.Mutex
	active      bool
	selection   M1Selection
	observation string
	run         int
	file        *os.File
	seq         int
	// matched is, for each read of the selection, how many reads have come through its chain.
	matched []int
	// forced is each read's forced deadline, the zero time until it is forced.
	forced []time.Time
	// gateFailed is the reason a gate refused a selected read, which then kept its real deadline.
	gateFailed string
	gate       func(t testing.TB, read int) (map[string]any, error)
	onForced   func(read int, deadline time.Time)
}

func init() {
	deadlineOf = m1DeadlineOf
}

// m1DeadlineOf is deadlineOf under the overlay: the forced deadline for a selected read of
// Remaining or Receive, and t's own for every other.
func m1DeadlineOf(t *testing.T) (time.Time, bool) {
	if forced, ok := m1Forced(m1SiteDeadlineOf, t, 0); ok {
		return forced, true
	}
	return t.Deadline()
}

// m1BoundedDeadline is Bounded's read of t.Deadline under the overlay.
func m1BoundedDeadline(t *testing.T, spare time.Duration) (time.Time, bool) {
	if forced, ok := m1Forced(m1SiteBounded, t, spare); ok {
		return forced, true
	}
	return t.Deadline()
}

// M1Active is whether this process is a child whose control has begun.
func M1Active() bool {
	m1.mu.Lock()
	defer m1.mu.Unlock()
	return m1.active
}

// M1Selected is the selection the child began with.
func M1Selected() M1Selection {
	m1.mu.Lock()
	defer m1.mu.Unlock()
	return m1.selection
}

// M1SetGate names the package's gate: it runs on the goroutine of a selected read, before the
// read is forced, waits for the case's worker to have entered, and answers what it saw, which is
// written as the entry event. An error leaves the read its real deadline and is written as
// gate.failed, which the parent reads as unknown.
func M1SetGate(gate func(t testing.TB, read int) (map[string]any, error)) {
	m1.mu.Lock()
	defer m1.mu.Unlock()
	m1.gate = gate
}

// M1SetOnForced names what the package does at the moment a read is forced, after its event.
func M1SetOnForced(onForced func(read int, deadline time.Time)) {
	m1.mu.Lock()
	defer m1.mu.Unlock()
	m1.onForced = onForced
}

// M1ForcedDeadline is the deadline read was forced to, from 0, and false while it was not.
func M1ForcedDeadline(read int) (time.Time, bool) {
	m1.mu.Lock()
	defer m1.mu.Unlock()
	if read < 0 || read >= len(m1.forced) || m1.forced[read].IsZero() {
		return time.Time{}, false
	}
	return m1.forced[read], true
}

// M1GateFailure is why a gate refused a selected read, and "" when none did.
func M1GateFailure() string {
	m1.mu.Lock()
	defer m1.mu.Unlock()
	return m1.gateFailed
}

// M1Begin starts the child's control in t, the control parent re-entered: it opens the events
// file, which must be new, and writes the schema and the selection.
func M1Begin(t *testing.T, selection M1Selection) {
	t.Helper()
	observation, path := os.Getenv(M1ObservationEnv), os.Getenv(M1EventsEnv)
	run, err := strconv.Atoi(os.Getenv(M1RunEnv))
	if observation == "" || path == "" || err != nil || run < 1 {
		t.Fatalf("M1 unknown: the child was started without its observation, its run or its events file")
	}
	deadline, bounded := t.Deadline()
	if !bounded {
		t.Fatalf("M1 unknown: the child has no -test.timeout, and its forced reads and its waits are placed by one")
	}
	for _, read := range selection.Reads {
		if len(read.Chain) == 0 || read.Ordinal < 1 || read.SameDeadlineAs < 0 || read.SameDeadlineAs > len(selection.Reads) {
			t.Fatalf("M1 unknown: the selection's read %+v names no frame, no ordinal or no read to take its deadline from", read)
		}
	}
	if len(selection.Reads) == 0 {
		t.Fatalf("M1 unknown: the selection names no read")
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatalf("M1 unknown: the events file: %v", err)
	}
	m1.mu.Lock()
	m1.active, m1.selection, m1.observation, m1.run, m1.file = true, selection, observation, run, file
	m1.matched, m1.forced = make([]int, len(selection.Reads)), make([]time.Time, len(selection.Reads))
	m1.mu.Unlock()
	M1Emit("schema", map[string]any{"schema": m1Schema, "version": m1Version})
	reads := make([]any, 0, len(selection.Reads))
	for _, read := range selection.Reads {
		chain := make([]any, 0, len(read.Chain))
		for _, frame := range read.Chain {
			chain = append(chain, map[string]any{"function": frame.Function, "file": frame.File, "line": frame.Line})
		}
		reads = append(reads, map[string]any{"reader": read.Reader, "ordinal": read.Ordinal, "same_deadline_as": read.SameDeadlineAs, "chain": chain})
	}
	M1EmitFrame("child.selected", "", deadline, map[string]any{
		"pid": os.Getpid(), "ppid": os.Getppid(), "parent": selection.Parent, "original": selection.Original,
		"subtests": selection.Subtests, "kind": selection.Kind, "pid_one": selection.PIDOne, "acquire": selection.Acquire,
		"reads": reads, "lines": selection.Lines, "options": selection.Options, "test": t.Name(), "argv": os.Args,
		"go": runtime.Version(), "pid_namespace": M1PIDNamespace(),
	})
}

// M1PIDNamespace is this process's PID namespace, as /proc/self/ns/pid names it.
func M1PIDNamespace() string {
	name, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		return ""
	}
	return name
}

// m1MonoNS is the monotonic clock's reading, in nanoseconds.
func m1MonoNS() int64 {
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts); err != nil {
		panic(fmt.Sprintf("M1: read the monotonic clock: %v", err))
	}
	return ts.Nano()
}

// M1Emit writes one event with no frame and no deadline.
func M1Emit(event string, detail map[string]any) {
	M1EmitFrame(event, "", time.Time{}, detail)
}

// M1EmitFrame writes one event and syncs it. An event that cannot be written ends the process:
// a record with a hole in it would be read as a run that passed over the event.
func M1EmitFrame(event, frame string, deadline time.Time, detail map[string]any) {
	m1.mu.Lock()
	defer m1.mu.Unlock()
	if !m1.active {
		return
	}
	if detail == nil {
		detail = map[string]any{}
	}
	m1.seq++
	record := m1Record{Observation: m1.observation, Tree: m1.selection.Tree, Case: m1.selection.Case, Variant: m1.selection.Variant,
		Run: m1.run, Seq: m1.seq, Event: event, MonoNS: m1MonoNS(), Frame: frame, Detail: detail}
	if !deadline.IsZero() {
		record.Deadline = deadline.UTC().Format(time.RFC3339Nano)
	}
	line, err := json.Marshal(record)
	if err == nil {
		_, err = m1.file.Write(append(line, '\n'))
	}
	if err == nil {
		err = m1.file.Sync()
	}
	if err != nil {
		panic(fmt.Sprintf("M1: write the event %s: %v", event, err))
	}
}

// m1Stack is the stack of the goroutine that called it, from its caller outward.
func m1Stack() []m1StackFrame {
	pcs := make([]uintptr, 96)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	var stack []m1StackFrame
	for {
		frame, more := frames.Next()
		if frame.Function != "" {
			stack = append(stack, m1StackFrame{Function: m1ShortFunction(frame.Function), File: frame.File, Line: frame.Line})
		}
		if !more {
			return stack
		}
	}
}

// m1ShortFunction is a function's name after its package path's last slash, with each list of type
// arguments taken out: "launcher.(*trimmer).run", "daemon.underWay.func2".
func m1ShortFunction(name string) string {
	var short strings.Builder
	depth := 0
	for _, r := range name {
		switch {
		case r == '[':
			depth++
		case r == ']' && depth > 0:
			depth--
		case depth == 0:
			short.WriteRune(r)
		}
	}
	plain := short.String()
	return plain[strings.LastIndexByte(plain, '/')+1:]
}

// m1FunctionMatches is whether short is want, a closure in it or a wrapper the compiler made in it.
func m1FunctionMatches(short, want string) bool {
	return short == want || strings.HasPrefix(short, want+".")
}

func (f M1Frame) matches(frame m1StackFrame) bool {
	return m1FunctionMatches(frame.Function, f.Function) &&
		(f.File == "" || filepath.Base(frame.File) == f.File) && (f.Line == 0 || frame.Line == f.Line)
}

// m1ReaderOf is the reader a read at site came through, by this package's own frames above it, and
// "" for a read no case selects (Context's read of giveUpAt).
func m1ReaderOf(site string, own map[string]bool) string {
	switch site {
	case m1SiteDeadlineOf:
		if own["testwait.Remaining"] {
			return M1Remaining
		}
		if own["testwait.Receive"] {
			return M1Receive
		}
	case m1SiteGiveUpAt:
		if own["testwait.poll"] {
			return M1GiveUpAt
		}
	case m1SiteBounded:
		return M1Bounded
	case m1SiteTeardown:
		if own["testwait.TeardownContext"] {
			return M1Teardown
		}
	}
	return ""
}

// m1Forced is the forced deadline of the read at site by the goroutine that called it, and false
// for a read that keeps its real deadline: every read outside a child, every read no chain of the
// selection matches, every read before or after the selected ordinal, and a selected read whose
// gate refused it. spare is Bounded's, whose forced deadline lies half of it ahead, inside it.
func m1Forced(site string, t testing.TB, spare time.Duration) (time.Time, bool) {
	if !M1Active() {
		return time.Time{}, false
	}
	stack := m1Stack()
	own := map[string]bool{}
	var testwaitFrames []string
	at := 0
	for at < len(stack) && strings.HasPrefix(stack[at].Function, "testwait.") {
		own[stack[at].Function] = true
		testwaitFrames = append(testwaitFrames, stack[at].String())
		at++
	}
	callers := stack[at:]
	reader := m1ReaderOf(site, own)
	if reader == "" {
		return time.Time{}, false
	}

	m1.mu.Lock()
	selected := -1
	for index, read := range m1.selection.Reads {
		if read.Reader != reader || len(callers) < len(read.Chain) {
			continue
		}
		matches := true
		for i, frame := range read.Chain {
			matches = matches && frame.matches(callers[i])
		}
		if !matches {
			continue
		}
		m1.matched[index]++
		if m1.matched[index] == read.Ordinal {
			selected = index
		}
		break
	}
	var read M1Read
	var borrowed time.Time
	if selected >= 0 {
		read = m1.selection.Reads[selected]
		if read.SameDeadlineAs > 0 {
			borrowed = m1.forced[read.SameDeadlineAs-1]
		}
	}
	gate, onForced := m1.gate, m1.onForced
	m1.mu.Unlock()
	if selected < 0 || (read.SameDeadlineAs > 0 && borrowed.IsZero()) {
		return time.Time{}, false
	}

	if gate != nil {
		entered, err := gate(t, selected)
		if err != nil {
			m1.mu.Lock()
			m1.gateFailed = err.Error()
			m1.mu.Unlock()
			M1Emit("gate.failed", map[string]any{"read": selected + 1, "reader": reader, "reason": err.Error()})
			return time.Time{}, false
		}
		if entered != nil {
			M1Emit("entry", entered)
		}
	}

	now := time.Now()
	deadline, ahead := borrowed, time.Duration(0)
	switch {
	case read.SameDeadlineAs > 0:
		ahead = time.Until(borrowed)
	case reader == M1Bounded:
		ahead = spare / 2
		deadline = now.Add(ahead)
	default:
		ahead = m1ForcedAhead
		deadline = now.Add(ahead)
	}
	trace := make([]string, 0, len(callers))
	for _, frame := range callers {
		trace = append(trace, frame.String())
	}
	detail := map[string]any{
		"reader": reader, "read": selected + 1, "primary": selected == 0, "ordinal": read.Ordinal, "ahead_ns": int64(ahead),
		"spare_ns": int64(spare), "same_deadline_as": read.SameDeadlineAs, "stack": trace, "testwait": testwaitFrames,
		"forced_at": now.UTC().Format(time.RFC3339Nano),
	}
	if real, bounded := M1RealDeadline(t); bounded {
		detail["real_deadline"] = real.UTC().Format(time.RFC3339Nano)
	}
	m1.mu.Lock()
	m1.forced[selected] = deadline
	m1.mu.Unlock()
	M1EmitFrame("forced.read", callers[len(read.Chain)-1].String(), deadline, detail)
	if onForced != nil {
		onForced(selected, deadline)
	}
	return deadline, true
}

// M1RealDeadline is the test binary's own deadline, read from t and never through a hook.
func M1RealDeadline(t testing.TB) (time.Time, bool) {
	if named, ok := t.(interface{ Deadline() (time.Time, bool) }); ok {
		return named.Deadline()
	}
	return flagDeadline()
}

// M1WaitReal asks holds until it answers true, and answers false once m1RealMargin before the test
// binary's real deadline has come with holds still false.
func M1WaitReal(t testing.TB, holds func() bool) bool {
	deadline, bounded := M1RealDeadline(t)
	for {
		if holds() {
			return true
		}
		if bounded && time.Until(deadline) <= m1RealMargin {
			return false
		}
		time.Sleep(m1RealPoll)
	}
}

// M1RealContext is a context that ends m1RealMargin before the test binary's real deadline.
func M1RealContext(t testing.TB) (context.Context, context.CancelFunc) {
	if deadline, bounded := M1RealDeadline(t); bounded {
		return context.WithDeadline(context.Background(), deadline.Add(-m1RealMargin))
	}
	return context.WithCancel(context.Background())
}

// M1Closed is whether done is closed, or holds a value: one receive that does not wait.
func M1Closed(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}

// M1Goroutine is one goroutine of this process, as the runtime's own dump of every stack shows it.
type M1Goroutine struct {
	ID    int
	State string
	// Frames are its frames, innermost first, each "function file:line".
	Frames []string
}

// Detail is the goroutine as an event's detail holds it.
func (g M1Goroutine) Detail() map[string]any {
	frames := g.Frames
	if len(frames) > 12 {
		frames = frames[:12]
	}
	return map[string]any{"goroutine": g.ID, "state": g.State, "frames": frames}
}

// M1GoroutinesIn is every goroutine whose stack holds a frame of function, named as M1Frame's
// Function is: a goroutine that is inside that function now, by the runtime's own reading and not
// by a mark the function left.
func M1GoroutinesIn(function string) []M1Goroutine {
	dump := make([]byte, 1<<20)
	for {
		n := runtime.Stack(dump, true)
		if n < len(dump) {
			dump = dump[:n]
			break
		}
		dump = make([]byte, 2*len(dump))
	}
	var found []M1Goroutine
	for _, block := range strings.Split(string(dump), "\n\n") {
		lines := strings.Split(strings.Trim(block, "\n"), "\n")
		header := lines[0]
		if !strings.HasPrefix(header, "goroutine ") {
			continue
		}
		g := M1Goroutine{}
		fields := strings.Fields(header)
		if len(fields) > 1 {
			g.ID, _ = strconv.Atoi(fields[1])
		}
		if open, end := strings.IndexByte(header, '['), strings.LastIndexByte(header, ']'); open >= 0 && end > open {
			g.State, _, _ = strings.Cut(header[open+1:end], ",")
		}
		inside := false
		for i := 1; i < len(lines); i++ {
			call := lines[i]
			if strings.HasPrefix(call, "\t") {
				continue
			}
			if strings.HasPrefix(call, "created by ") {
				break
			}
			name := call
			if args := strings.LastIndexByte(call, '('); args > 0 {
				name = call[:args]
			}
			short := m1ShortFunction(name)
			where := ""
			if i+1 < len(lines) && strings.HasPrefix(lines[i+1], "\t") {
				where, _, _ = strings.Cut(strings.TrimSpace(lines[i+1]), " ")
			}
			g.Frames = append(g.Frames, short+" "+filepath.Base(where))
			inside = inside || m1FunctionMatches(short, function)
		}
		if inside {
			found = append(found, g)
		}
	}
	return found
}

// M1ProcessStat is one process as the /proc of this process's PID namespace holds it: its state,
// its parent and the clock ticks since boot at which it started, which with its number is what
// tells it from a later process of the same number.
type M1ProcessStat struct {
	Found      bool
	State      string
	PPID       int
	StartTicks uint64
}

// M1ProcessStatOf reads pid's stat. The fields are read from after the command's last `)`: the
// state is the first of them and the start time the twentieth.
func M1ProcessStatOf(pid int) M1ProcessStat {
	body, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return M1ProcessStat{}
	}
	end := strings.LastIndexByte(string(body), ')')
	if end < 0 {
		return M1ProcessStat{}
	}
	fields := strings.Fields(string(body[end+1:]))
	if len(fields) < 20 {
		return M1ProcessStat{}
	}
	ppid, errParent := strconv.Atoi(fields[1])
	start, errStart := strconv.ParseUint(fields[19], 10, 64)
	if errParent != nil || errStart != nil {
		return M1ProcessStat{}
	}
	return M1ProcessStat{Found: true, State: fields[0], PPID: ppid, StartTicks: start}
}

// Detail is the stat as an event's detail holds it.
func (s M1ProcessStat) Detail(pid int) map[string]any {
	return map[string]any{"pid": pid, "found": s.Found, "state": s.State, "ppid": s.PPID, "start_time_ticks": s.StartTicks}
}

// M1Resource is one resource as an audit read it.
type M1Resource struct {
	Resource string
	Kind     string
	State    string
	Evidence map[string]any
}

// M1Audit writes the audit at boundary and its verdict, and answers the verdict: unknown where a
// premise of the control did not hold (problems), missing-ownership where a resource is live, and
// owned otherwise. The assertion names each live resource. It decides nothing by the tree.
func M1Audit(boundary string, resources []M1Resource, problems []string) string {
	listed := make([]any, 0, len(resources))
	var live []string
	for _, resource := range resources {
		listed = append(listed, map[string]any{"resource": resource.Resource, "kind": resource.Kind, "state": resource.State, "evidence": resource.Evidence})
		if resource.State == M1Live {
			live = append(live, fmt.Sprintf("%s (%s)", resource.Resource, resource.Kind))
		}
	}
	M1Emit("audit", map[string]any{"boundary": boundary, "resources": listed})
	selection := M1Selected()
	verdict, assertion := M1Owned, ""
	switch {
	case len(problems) > 0:
		verdict = M1Unknown
	case len(live) > 0:
		verdict = M1Missing
		assertion = fmt.Sprintf("%s, variant %q: the case's end, after its fatal budget read, left %s live: nothing of the case closed, joined or reaped it",
			selection.Case, selection.Variant, strings.Join(live, ", "))
	}
	M1Emit("audit.verdict", map[string]any{"verdict": verdict, "assertion": assertion, "reasons": problems, "live": live, "boundary": boundary})
	return verdict
}

// M1Done writes the observer's last event: whether everything the case left was ended, and what
// was not.
func M1Done(left []M1Resource, notes map[string]any) {
	names := make([]string, 0, len(left))
	for _, resource := range left {
		names = append(names, resource.Resource)
	}
	detail := map[string]any{"clean": len(left) == 0, "left": names}
	for key, value := range notes {
		detail[key] = value
	}
	M1Emit("child.observer.done", detail)
}

// M1TestName is a test's name as go test prints it and matches it: each space an underscore.
func M1TestName(levels ...string) string {
	rewritten := make([]string, 0, len(levels))
	for _, level := range levels {
		rewritten = append(rewritten, strings.Map(func(r rune) rune {
			if unicode.IsSpace(r) {
				return '_'
			}
			return r
		}, level))
	}
	return strings.Join(rewritten, "/")
}

// M1Pattern is the -test.run pattern that selects exactly the test of those levels.
func M1Pattern(levels ...string) string {
	anchored := make([]string, 0, len(levels))
	for _, level := range levels {
		anchored = append(anchored, "^"+regexp.QuoteMeta(M1TestName(level))+"$")
	}
	return strings.Join(anchored, "/")
}

// M1ChildEnd is when a child a parent starts now must end: margin before the parent's own
// deadline. A parent with no deadline fails as unknown: its child's timeout is derived from it.
func M1ChildEnd(t *testing.T, margin time.Duration) time.Time {
	t.Helper()
	deadline, bounded := t.Deadline()
	if !bounded {
		t.Fatalf("M1 unknown: the control has no -test.timeout, and its child's is derived from it")
	}
	return deadline.Add(-margin)
}

// M1ChildTimeout is the -test.timeout of a child that must end by end: whole seconds, one at least.
func M1ChildTimeout(end time.Time) time.Duration {
	return max(time.Until(end).Truncate(time.Second), time.Second)
}

// M1ChildArgs are the arguments that run this test binary for exactly the test pattern names,
// under that timeout.
func M1ChildArgs(pattern string, timeout time.Duration) []string {
	return []string{"-test.run=" + pattern, "-test.timeout=" + timeout.String(), "-test.count=1", "-test.v"}
}

// m1ParentInputs are the producer's three inputs of a parent: the observation, its run and the
// evidence directory, which holds no events file yet.
func m1ParentInputs(t *testing.T) (observation string, run int, evidence string) {
	t.Helper()
	observation, evidence = os.Getenv(M1ObservationEnv), os.Getenv(M1EvidenceEnv)
	run, err := strconv.Atoi(os.Getenv(M1RunEnv))
	if observation == "" || evidence == "" || !filepath.IsAbs(evidence) || err != nil || run < 1 {
		t.Fatalf("M1 unknown: the control needs %s, %s and an absolute %s", M1ObservationEnv, M1RunEnv, M1EvidenceEnv)
	}
	if info, err := os.Stat(evidence); err != nil || !info.IsDir() {
		t.Fatalf("M1 unknown: the evidence directory %s: %v", evidence, err)
	}
	if _, err := os.Lstat(filepath.Join(evidence, M1EventsName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("M1 unknown: %s already holds an events file (%v): an observation runs once", evidence, err)
	}
	return observation, run, evidence
}

// M1ChildEnviron is what a parent adds to its child's environment, read before the child starts.
func M1ChildEnviron(t *testing.T) []string {
	t.Helper()
	return m1ChildEnviron(m1ParentInputs(t))
}

func m1ChildEnviron(observation string, run int, evidence string) []string {
	return []string{
		M1ChildEnv + "=1", M1ObservationEnv + "=" + observation, M1RunEnv + "=" + strconv.Itoa(run),
		M1EventsEnv + "=" + filepath.Join(evidence, M1EventsName), M1ParentPIDNamespaceEnv + "=" + M1PIDNamespace(),
	}
}

// M1ParentRun is one parent's child and what the parent holds it to.
type M1ParentRun struct {
	Selection M1Selection
	// Command is the child, built by the package as its own conventions start a copy of the test
	// binary, with M1ChildEnviron in its environment, and not started. Its output is set here.
	Command *exec.Cmd
	// ChildFail is the test the child fails by name: its selected original, under the parent.
	ChildFail string
	// Timeout is the child's own -test.timeout.
	Timeout time.Duration
}

// M1Parent runs the parent's side of a control. The child fails at its forced read in both trees,
// and that is not this test's verdict: the child's exit and output are kept apart, in the evidence
// directory, and this test's log names them only by size and SHA-256. This test fails with
// "M1 missing ownership:" where the child's audit read a resource live after the case's end, passes
// where every resource the case acquired was completed or none was acquired, and fails with
// "M1 unknown:" for anything else: a child that did not fail by name, its alarm, a skip, a read that
// was not forced at its frame, a gate that refused it, events that are not the whole record, or an
// observer that did not end what was left.
func M1Parent(t *testing.T, run M1ParentRun) {
	t.Helper()
	observation, number, evidence := m1ParentInputs(t)
	// What the package's parent added to the child's environment, read while the events file is
	// still absent: m1ParentInputs refuses an evidence directory that already holds one.
	added := m1ChildEnviron(observation, number, evidence)
	selection := run.Selection
	t.Logf("M1CONTROL observation=%s tree=%s case=%q variant=%q run=%d", observation, selection.Tree, selection.Case, selection.Variant, number)
	stdout, err := os.OpenFile(filepath.Join(evidence, M1ChildStdoutName), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		t.Fatalf("M1 unknown: %v", err)
	}
	defer stdout.Close()
	stderr, err := os.OpenFile(filepath.Join(evidence, M1ChildStderrName), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		t.Fatalf("M1 unknown: %v", err)
	}
	defer stderr.Close()
	run.Command.Stdin, run.Command.Stdout, run.Command.Stderr = nil, stdout, stderr
	t.Logf("M1CONTROL child argv=%q timeout=%s", run.Command.Args, run.Timeout)
	started := time.Now()
	err = run.Command.Run()
	ended := time.Now()
	exit, launch := 0, ""
	var failed *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &failed):
		exit = failed.ExitCode()
	default:
		exit, launch = -1, err.Error()
	}
	record := map[string]any{
		"path": run.Command.Path, "argv": run.Command.Args, "dir": run.Command.Dir, "environment_added": added,
		"timeout": run.Timeout.String(), "exit": exit, "launch_error": launch,
		"started_at": started.UTC().Format(time.RFC3339Nano), "ended_at": ended.UTC().Format(time.RFC3339Nano),
		"wall_ns": int64(ended.Sub(started)), "child_fail": run.ChildFail,
	}
	if state := run.Command.ProcessState; state != nil {
		record["pid"], record["process_state"] = state.Pid(), state.String()
	}
	body, err := json.MarshalIndent(record, "", "  ")
	if err == nil {
		err = os.WriteFile(filepath.Join(evidence, M1ChildRecordName), append(body, '\n'), 0o644)
	}
	if err != nil {
		t.Fatalf("M1 unknown: the child's record: %v", err)
	}
	output, errOut := os.ReadFile(filepath.Join(evidence, M1ChildStdoutName))
	said, errSaid := os.ReadFile(filepath.Join(evidence, M1ChildStderrName))
	if errOut != nil || errSaid != nil {
		t.Fatalf("M1 unknown: the child's output: %v, %v", errOut, errSaid)
	}
	// The child's output stays in its own files, which the producer keeps: written into this test's
	// log it would put the child's own "--- FAIL:" lines into the parent's stream, where
	// forced-go.sh v3 reads every status line of the run.
	t.Logf("M1CONTROL child exit=%d wall=%s launch_error=%q stdout=%s (%d bytes, sha256 %x) stderr=%s (%d bytes, sha256 %x)",
		exit, ended.Sub(started).Round(time.Millisecond), launch, M1ChildStdoutName, len(output), sha256.Sum256(output),
		M1ChildStderrName, len(said), sha256.Sum256(said))

	records, err := m1ReadEvents(filepath.Join(evidence, M1EventsName))
	if err != nil {
		t.Fatalf("M1 unknown: the child's events: %v", err)
	}
	verdict, assertion, reasons := m1Judge(records, selection, observation, number, string(output)+"\n"+string(said), exit, launch, run.ChildFail)
	t.Logf("M1CONTROL verdict=%s events=%d child_exit=%d", verdict, len(records), exit)
	switch verdict {
	case M1Owned:
	case M1Missing:
		t.Fatalf("M1 missing ownership: %s", assertion)
	default:
		t.Fatalf("M1 unknown: %s", strings.Join(reasons, "; "))
	}
}

// m1ReadEvents reads the events file whole: every line one record of exactly the schema's fields.
func m1ReadEvents(path string) ([]m1Record, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var records []m1Record
	for number, line := range strings.Split(strings.TrimSuffix(string(body), "\n"), "\n") {
		decoder := json.NewDecoder(strings.NewReader(line))
		decoder.DisallowUnknownFields()
		var record m1Record
		if err := decoder.Decode(&record); err != nil {
			return nil, fmt.Errorf("line %d: %w", number+1, err)
		}
		records = append(records, record)
	}
	return records, nil
}

// m1Judge is the parent's verdict from the child's events, output and exit.
func m1Judge(records []m1Record, selection M1Selection, observation string, run int, output string, exit int, launch, childFail string) (verdict, assertion string, reasons []string) {
	if launch != "" {
		reasons = append(reasons, "the child did not run: "+launch)
	}
	if exit != 1 {
		reasons = append(reasons, fmt.Sprintf("the child exited %d, want 1: it fails at its forced read in both trees", exit))
	}
	for _, refused := range []string{"panic: test timed out", "--- SKIP", "testing: warning: no tests to run", "[build failed]", "[setup failed]"} {
		if strings.Contains(output, refused) {
			reasons = append(reasons, fmt.Sprintf("the child printed %q", refused))
		}
	}
	if !strings.Contains(output, "--- FAIL: "+childFail+" (") {
		reasons = append(reasons, "the child printed no --- FAIL: "+childFail)
	}
	if len(records) == 0 || records[0].Event != "schema" || records[0].Detail["schema"] != m1Schema || records[0].Detail["version"] != float64(m1Version) {
		reasons = append(reasons, "the events do not begin with the schema "+m1Schema+" v"+strconv.Itoa(m1Version))
	}
	count := map[string]int{}
	var primary, audit, done *m1Record
	for index := range records {
		record := &records[index]
		if record.Observation != observation || record.Tree != selection.Tree || record.Case != selection.Case ||
			record.Variant != selection.Variant || record.Run != run || record.Seq != index+1 {
			reasons = append(reasons, fmt.Sprintf("event %d is not this observation's, or is out of sequence", index+1))
			break
		}
		count[record.Event]++
		switch record.Event {
		case "forced.read":
			if record.Detail["primary"] == true {
				if primary != nil {
					reasons = append(reasons, "the selected read was forced more than once")
				}
				primary = record
			}
		case "audit.verdict":
			audit = record
		case "child.observer.done":
			done = record
		case "gate.failed":
			reasons = append(reasons, fmt.Sprintf("a gate refused the selected read: %v", record.Detail["reason"]))
		}
	}
	if count["child.selected"] != 1 {
		reasons = append(reasons, "the events hold no single child.selected")
	}
	if len(selection.Reads) == 0 {
		return M1Unknown, "", append(reasons, "the selection names no read")
	}
	want := selection.Reads[0]
	outer := want.Chain[len(want.Chain)-1]
	switch {
	case primary == nil:
		reasons = append(reasons, "the selected read was not forced")
	case primary.Detail["reader"] != want.Reader:
		reasons = append(reasons, fmt.Sprintf("the forced read came through %v, want %s", primary.Detail["reader"], want.Reader))
	case !strings.HasSuffix(primary.Frame, fmt.Sprintf(" %s:%d", outer.File, outer.Line)) ||
		!m1FunctionMatches(strings.SplitN(primary.Frame, " ", 2)[0], outer.Function):
		reasons = append(reasons, fmt.Sprintf("the forced read's frame is %q, want %s at %s:%d", primary.Frame, outer.Function, outer.File, outer.Line))
	}
	switch {
	case count["audit.verdict"] != 1 || audit == nil:
		reasons = append(reasons, "the events hold no single audit.verdict")
	case primary != nil && audit.Seq < primary.Seq:
		reasons = append(reasons, "the audit came before the forced read")
	}
	switch {
	case done == nil || count["child.observer.done"] != 1:
		reasons = append(reasons, "the observer did not write its end")
	case done.Detail["clean"] != true:
		reasons = append(reasons, fmt.Sprintf("the observer left %v behind", done.Detail["left"]))
	case done.Seq != len(records):
		reasons = append(reasons, "events follow the observer's end")
	}
	if audit != nil {
		verdict, _ = audit.Detail["verdict"].(string)
		assertion, _ = audit.Detail["assertion"].(string)
		if problems, _ := audit.Detail["reasons"].([]any); len(problems) > 0 {
			for _, problem := range problems {
				reasons = append(reasons, fmt.Sprintf("the audit: %v", problem))
			}
		}
	}
	if len(reasons) > 0 || (verdict != M1Owned && verdict != M1Missing) {
		if len(reasons) == 0 {
			reasons = append(reasons, fmt.Sprintf("the audit's verdict is %q", verdict))
		}
		return M1Unknown, "", reasons
	}
	return verdict, assertion, nil
}
