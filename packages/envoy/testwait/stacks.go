package testwait

import (
	"cmp"
	"fmt"
	"io"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// stackBound is the most text a give-up prints of goroutine stacks after the waiting goroutine's
// own: enough to read one test's goroutines, and the closing line says what it cut.
const stackBound = 64 << 10

// oneLine keeps diagnostic text to one line.
var oneLine = strings.NewReplacer("\n", `\n`, "\r", `\r`)

// Wait is one wait that ended. Began, End and GaveUp are the caller's values, read on the clock its
// wait reads, and EndDescription says what its end means (the test deadline less a caller's spare,
// for example).
type Wait struct {
	// What is what the wait waited for. A wait that reached its end records it, for a later
	// collateral line to name, unless it began on a synctest bubble's clock (inBubble); a spent
	// wait records nothing and prints no What (its own failure line names what it waited for), so
	// a caller whose wait is always spent leaves What empty.
	What           string
	Began, End     time.Time
	EndDescription string
	// GaveUp is the caller's clock as the wait gave up, the clock Began was read on, so a clock a
	// test steps gives the span the wait waited as it gives the span it began late. Zero reads
	// time.Now() in its place, for a caller whose Began is the wall clock's.
	GaveUp time.Time
}

// DeadlineLess is the EndDescription of a Wait or a Bound that ends at the test binary's deadline
// less spare.
func DeadlineLess(spare time.Duration) string {
	return "the test binary's deadline less " + spare.String()
}

// waited is a completed wait that can explain a later one that begins after its end.
type waited struct {
	test, what string
	duration   time.Duration
}

// binary holds the state shared by every Envoy and daemon testwait package linked into this test
// binary. The longest completed wait is named in a collateral failure; a first spent wait with no
// completed wait does not make a false causal claim. A deadline bound that ended while its test
// ran counts as completed once its timer runs (endedBounds). A wait or a bound that began on a
// synctest bubble's clock is not recorded (inBubble).
// stacksPrinted says a give-up of the binary has printed the goroutine stacks, which a collateral
// give-up prints only where none has.
var binary struct {
	sync.Mutex
	longest       *waited
	stacksPrinted bool
}

// processStart is the real clock's time as the package was initialised, which runs outside every
// testing/synctest bubble. A bubble's clock starts at midnight UTC 2000-01-01, before any process
// began, so a time before processStart was read on a bubble's clock.
var processStart = time.Now()

// inBubble says began was read on a testing/synctest bubble's clock (processStart). That clock is
// not the one the test binary's deadline runs on, so the binary neither records a wait or a bound
// that began on it nor calls such a wait collateral: how long such a wait waited, or how far after
// its end it began, says nothing reliable of that deadline.
func inBubble(began time.Time) bool { return began.Before(processStart) }

// longer is whichever of a and b waited longer, a where they waited as long; nil is neither.
func longer(a, b *waited) *waited {
	if a == nil || (b != nil && b.duration > a.duration) {
		return b
	}
	return a
}

// record makes c the binary's longest completed wait where it waited longer than the one recorded.
// Its caller passes no wait that began on a synctest bubble's clock (inBubble).
func record(c *waited) {
	binary.Lock()
	binary.longest = longer(binary.longest, c)
	binary.Unlock()
}

// diagnostics is the stack text that follows the failure of wait in t, and whether that text holds
// the goroutine stacks. A wait whose Began was read on a synctest bubble's clock (inBubble) records
// nothing and prints a dump, whether or not it reached its end. Any other wait that reached its end
// records itself and prints a dump. A spent wait not read on a bubble's clock, one that began after
// its own end (Began is not before End), did not wait: its line says it is collateral, how long it
// waited, how far after its caller's end it began, and names the longest completed testwait wait
// recorded so far, a deadline bound of a test still running that has ended among them
// (endedBounds); it records nothing of its own. Where no give-up of the binary has printed the
// goroutine stacks yet, it prints them after that line, so a binary whose deadline a wait outside
// testwait used up still prints them once; otherwise it prints the line alone, as the earlier dump
// shows what the binary was doing. How long a wait waited runs from Began to GaveUp, or to
// time.Now() where GaveUp is zero. when says when the stacks were read; empty means as the wait
// gave up.
func diagnostics(t testing.TB, wait Wait, when string) (string, bool) {
	gaveUp := wait.GaveUp
	if gaveUp.IsZero() {
		gaveUp = time.Now()
	}
	duration := gaveUp.Sub(wait.Began)
	if when == "" {
		when = "as the wait gave up"
	}
	spent := !wait.Began.Before(wait.End) && !inBubble(wait.Began)
	if !spent {
		binary.Lock()
		// Only a wait longer than the one recorded allocates a waited record, reads t.Name, and escapes What.
		candidate := waited{duration: duration}
		if !inBubble(wait.Began) && longer(binary.longest, &candidate) == &candidate {
			binary.longest = &waited{test: t.Name(), what: oneLine.Replace(wait.What), duration: duration}
		}
		binary.stacksPrinted = true
		binary.Unlock()
		return dumpStacks(t.Name(), when), true
	}

	late := wait.Began.Sub(wait.End)
	// The bound's own timer establishes its end, even where this give-up reads another clock.
	ended := endedBounds()
	binary.Lock()
	binary.longest = longer(binary.longest, ended)
	cause := binary.longest
	first := !binary.stacksPrinted
	binary.stacksPrinted = true
	binary.Unlock()
	line := fmt.Sprintf("testwait: %s: this give-up is collateral: it began %s after %s and waited %s; ",
		t.Name(), late.Round(time.Millisecond), wait.EndDescription, duration.Round(time.Millisecond))
	if cause == nil {
		line += "no completed testwait give-up is recorded yet\n"
	} else {
		line += fmt.Sprintf("the longest completed testwait give-up recorded so far waited %s: %s, waiting for %s\n",
			cause.duration.Round(time.Millisecond), cause.test, cause.what)
	}
	if !first {
		return line, false
	}
	return line + dumpStacks(t.Name(), when), true
}

// traces is the trace of every goroutine, from one dump of them all. runtime.Stack writes the
// calling goroutine's trace first, so the waiting one leads.
func traces() []string {
	dump := make([]byte, 1<<20)
	for {
		n := runtime.Stack(dump, true)
		if n < len(dump) {
			return strings.Split(strings.TrimRight(string(dump[:n]), "\n"), "\n\n")
		}
		dump = make([]byte, 2*len(dump))
	}
}

// printStacks writes stacks to t's output, beside t's own log. go test -json files each line under
// t, and go test without -v prints them with t's failure.
func printStacks(t testing.TB, stacks string) {
	_, _ = io.WriteString(t.Output(), stacks)
}

// Fail fails t with text through t.Fatalf, for every testing.TB, so a double whose Fatalf fails no
// test reads a give-up's text at the moment it fails. Fatalf ends the goroutine (by runtime.Goexit,
// or for some doubles by a panic) or returns, and each runs the step Fail defers: where t.Failed
// then reports true, it marks t's watch explicit (markExplicit) and prints wait's diagnostics,
// which records a wait that reached its end in the binary's state (a spent wait records none, nor
// does one that began on a synctest bubble's clock, as inBubble says) and
// reads the stacks on the waiting goroutine inside Fatalf's exit, so that goroutine's stack is
// still first and still runs through the wait's frames. A test, or a double that keeps its test's
// Fatalf, so prints its failure line, then the stacks, then --- FAIL; a double's give-up in a test
// that has not failed prints no stacks and records nothing.
func Fail(t testing.TB, text string, wait Wait) {
	t.Helper()
	defer func() {
		if t.Failed() {
			markExplicit(t)
			stacks, _ := diagnostics(t, wait, "")
			printStacks(t, stacks)
		}
	}()
	t.Fatalf("%s", text)
}

// owner is whose goroutine a stack is, in the order a give-up prints them.
type owner int

const (
	ownedByWait owner = iota
	ownedByTest
	ownedByNone
	ownedByBinary
	ownedByOtherTest
)

type goroutine struct {
	id      int
	creator int
	trace   string
	test    bool
	runner  bool
	owner   owner
}

var (
	traceHeader  = regexp.MustCompile(`^goroutine (\d+) \[([^\]]*)\](?: \{.*\})?:$`)
	traceCreator = regexp.MustCompile(`^created by (.*) in goroutine (\d+)$`)
	waitedFor    = regexp.MustCompile(`, \d+ minutes?`)
	frameArgs    = regexp.MustCompile(`\([^()]*\)$`)
	frameOffset  = regexp.MustCompile(` \+0x[0-9a-f]+$`)
)

// readTrace reads a goroutine's id from its trace's header, its creator's id from the first creator
// line, and whether it runs a test (a testing.tRunner frame) or the test binary's runner (a
// testing.runTests frame). Only a goroutine that dumpStacks groups needs its stackKey.
func readTrace(trace string) *goroutine {
	g := &goroutine{trace: strings.TrimRight(trace, "\n")}
	lines := strings.Split(g.trace, "\n")
	if header := traceHeader.FindStringSubmatch(lines[0]); header != nil {
		g.id, _ = strconv.Atoi(header[1])
		lines = lines[1:]
	}
	creatorRead := false
	for _, line := range lines {
		switch {
		case strings.HasPrefix(line, "testing.tRunner("):
			g.test = true
		case strings.HasPrefix(line, "testing.runTests("):
			g.runner = true
		}
		if !creatorRead && strings.HasPrefix(line, "created by ") {
			if created := traceCreator.FindStringSubmatch(line); created != nil {
				g.creator, _ = strconv.Atoi(created[2])
				creatorRead = true
			}
		}
	}
	g.test = g.test && !g.runner
	return g
}

// stackKey is what goroutines of one stack share in g's trace: its state without the minutes it
// has waited, its frames without their argument values and offsets, and its creator line without
// the creator's id. The labels after the state are left out too.
func (g *goroutine) stackKey() string {
	lines := strings.Split(g.trace, "\n")
	key := make([]string, 0, len(lines))
	if header := traceHeader.FindStringSubmatch(lines[0]); header != nil {
		key = append(key, waitedFor.ReplaceAllString(header[2], ""))
		lines = lines[1:]
	}
	for _, line := range lines {
		if created := traceCreator.FindStringSubmatch(line); created != nil {
			line = "created by " + created[1]
		}
		key = append(key, frameOffset.ReplaceAllString(frameArgs.ReplaceAllString(line, "()"), ""))
	}
	return strings.Join(key, "\n")
}

func ownTraces(traces []string) []*goroutine {
	goroutines := make([]*goroutine, 0, len(traces))
	byID := make(map[int]*goroutine, len(traces))
	for _, trace := range traces {
		g := readTrace(trace)
		goroutines = append(goroutines, g)
		if g.id != 0 {
			byID[g.id] = g
		}
	}
	test := goroutines[0]
	for range len(goroutines) {
		parent, running := byID[test.creator]
		if !running || parent.runner || (test.test && !parent.test) {
			break
		}
		test = parent
	}
	for _, g := range goroutines[1:] {
		g.owner = ownerOf(g, test, byID)
	}
	return goroutines
}

func ownerOf(g, test *goroutine, byID map[int]*goroutine) owner {
	other, at := false, g
	for range len(byID) + 1 {
		if at == test {
			return ownedByTest
		}
		other = other || at.test
		parent, running := byID[at.creator]
		if !running {
			break
		}
		at = parent
	}
	switch {
	case other:
		return ownedByOtherTest
	case at.creator == 0 && at.id != 0:
		return ownedByBinary
	default:
		return ownedByNone
	}
}

type stackGroup struct {
	owner      owner
	goroutines []*goroutine
}

type groupKey struct {
	owner owner
	stack string
}

const groupIDs = 20

func dumpStacks(name, when string) string {
	goroutines := ownTraces(traces())
	counts := map[owner]int{}
	var groups []*stackGroup
	index := map[groupKey]*stackGroup{}
	for _, g := range goroutines[1:] {
		counts[g.owner]++
		if g.owner == ownedByOtherTest {
			continue
		}
		key := groupKey{owner: g.owner, stack: g.stackKey()}
		group, ok := index[key]
		if !ok {
			group = &stackGroup{owner: g.owner}
			index[key] = group
			groups = append(groups, group)
		}
		group.goroutines = append(group.goroutines, g)
	}
	slices.SortStableFunc(groups, func(a, b *stackGroup) int { return cmp.Compare(a.owner, b.owner) })

	var out strings.Builder
	fmt.Fprintf(&out, "testwait: %s: the goroutine stacks %s: %d goroutines: the waiting one, %d this test started, %d whose creator is no longer running, %d of the test binary, and %d other running tests started, which are not printed\n",
		name, when, len(goroutines), counts[ownedByTest], counts[ownedByNone], counts[ownedByBinary], counts[ownedByOtherTest])
	out.WriteString(goroutines[0].trace)
	out.WriteString("\n\n")
	printed, printedGoroutines, size := 1, 1, 0
	cutGroups, cutGoroutines := 0, 0
	for i, group := range groups {
		// A group prints a line naming its goroutines where it has more than one, then its first
		// goroutine's trace and a blank line. Its size is counted before any of it is written, so a
		// group past the bound is never copied.
		header := ""
		if n := len(group.goroutines); n > 1 {
			ids := make([]string, 0, min(n, groupIDs))
			for _, g := range group.goroutines[:min(n, groupIDs)] {
				ids = append(ids, strconv.Itoa(g.id))
			}
			more := ""
			if n > groupIDs {
				more = fmt.Sprintf(" and %d more", n-groupIDs)
			}
			header = fmt.Sprintf("testwait: the stack below is that of %d goroutines: %s%s\n", n, strings.Join(ids, " "), more)
		}
		stack := group.goroutines[0].trace
		length := len(header) + len(stack) + len("\n\n")
		if size+length > stackBound {
			// This group and every later one are cut, though a later one might fit: the stacks
			// printed stay the first groups in owner order.
			cutGroups = len(groups) - i
			for _, cut := range groups[i:] {
				cutGoroutines += len(cut.goroutines)
			}
			break
		}
		out.WriteString(header)
		out.WriteString(stack)
		out.WriteString("\n\n")
		size += length
		printed++
		printedGoroutines += len(group.goroutines)
	}
	fmt.Fprintf(&out, "testwait: %s: end of the goroutine stacks: %d stacks of %d goroutines printed, %d bytes after the waiting one's; %d stacks of %d goroutines not printed, past the %d KiB bound\n",
		name, printed, printedGoroutines, size, cutGroups, cutGoroutines, stackBound>>10)
	return out.String()
}
