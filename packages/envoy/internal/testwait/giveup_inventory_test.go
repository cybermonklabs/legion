package testwait

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// This file holds every exported function and method of the package in one table, which says of
// each whether it gives up and prints the goroutine stacks, whether it hands out a bound the watch
// reads, or why it is neither, and a row of a child for each that gives up or hands out such a
// bound, which reads in the child's output that the stacks really print. It uses only what the
// package had before the stacks, and go/parser, so the same file run at a commit without them
// fails by name.

// inventoryRowEnv names, to TestGiveUpInventoryChild, the row it runs.
const inventoryRowEnv = "TESTWAIT_INVENTORY_ROW"

// inventoryFile is this file, whose lines a watched row's dump names.
const inventoryFile = "giveup_inventory_test.go"

// inventoryChild is the test the rows' children run, whose name their output carries.
const inventoryChild = "TestGiveUpInventoryChild"

// boundEnds is the -timeout of a watched row's child whose bound ends at the test binary's
// deadline less the margin: the margin and two seconds, so the bound ends two seconds after the
// child began its tests, whenever the machine runs it.
const boundEnds = margin + 2*time.Second

// spentTimeout is the -timeout of the spent row's child: less than the margin, so Remaining finds no
// span left to wait as soon as the child asks it.
const spentTimeout = margin / 3

// inventoryKind is what an entry of the table says of its member.
type inventoryKind int

const (
	// entryGivesUp is a member whose wait gives up through the shared tail, which prints the
	// goroutine stacks after its failure, or, for a wait begun past its end, the collateral line
	// (remaining_spent's, which prints no stacks of its own); its row is a give-up row.
	entryGivesUp inventoryKind = iota
	// entryWatched is a member that hands its caller a bound the watch reads, which prints the
	// stacks when a wait of the caller's own that took it fails; its row is a watched row.
	entryWatched
	// entryNeither is a member that does neither, for the reason its why gives.
	entryNeither
)

// inventoryEntry is what the table says of one exported function, or of one exported method of an
// exported type (Type.Method). A member that gives up and also hands out a bound, or that gives up
// on one path and refuses a misuse on another, has an entry for each.
type inventoryEntry struct {
	member string
	kind   inventoryKind
	// row is the member's row in inventoryRows, for a give-up or a watched entry.
	row string
	// why says why the member neither gives up nor hands out a watched bound.
	why string
}

// giveUpInventory is the table: every exported function and method of the package
// (TestTheGiveUpTableNamesEveryExportedFunction).
var giveUpInventory = []inventoryEntry{
	{member: "Until", kind: entryGivesUp, row: "until"},
	{member: "UntilPolling", kind: entryGivesUp, row: "until_polling"},
	{member: "UntilChanged", kind: entryGivesUp, row: "until_changed"},
	{member: "Receive", kind: entryGivesUp, row: "receive"},
	{member: "Returns", kind: entryGivesUp, row: "returns"},
	{member: "Next", kind: entryGivesUp, row: "next"},
	{member: "Span", kind: entryGivesUp, row: "span"},
	{member: "Span", kind: entryNeither, why: "its refusal of an empty why is a misuse refused (requireWhy), not a wait that gives up"},
	{member: "Quiet", kind: entryGivesUp, row: "quiet"},
	{member: "Quiet", kind: entryNeither, why: "its refusal of an empty why is a misuse refused, and a value that comes within its span is the verdict it holds, not a give-up"},
	{member: "Eventually", kind: entryGivesUp, row: "eventually"},
	{member: "Remaining", kind: entryGivesUp, row: "remaining_spent"},
	{member: "Remaining", kind: entryWatched, row: "remaining"},
	{member: "Bounded", kind: entryWatched, row: "bounded_clamp"},
	{member: "Bounded", kind: entryWatched, row: "bounded_span"},
	{member: "Context", kind: entryWatched, row: "context"},
	{member: "Left", kind: entryWatched, row: "left"},
	{member: "RunChild", kind: entryWatched, row: "run_child"},
	{member: "UntilGiveUp", kind: entryWatched, row: "until_give_up"},
	{member: "HeldBeforeGiveUp", kind: entryWatched, row: "held_before_give_up"},
	{member: "Received", kind: entryWatched, row: "received"},
	{member: "EndsByItsDeadline", kind: entryWatched, row: "ends_by_its_deadline"},
	{member: "Now", kind: entryNeither, why: "reads the clock the waits read, and waits for nothing"},
	{member: "WallTime", kind: entryNeither, why: "turns a moment of the waits' clock into the wall clock's, and waits for nothing"},
	{member: "Stepped", kind: entryNeither, why: "reports whether the waits read a step clock, and waits for nothing"},
	{member: "Within", kind: entryNeither, why: "a fixture's own span on the waits' clock, not a test's wait: it answers whether a value came and fails nothing, and on a step clock a span past the binary's deadline panics as go test's own alarm does"},
	{member: "Pause", kind: entryNeither, why: "Within with no channel, a stand-in's own latency: as Within, it fails nothing, and on a step clock past the binary's deadline it panics as go test's own alarm does"},
	{member: "GiveUpAt", kind: entryNeither, why: "hands its caller the moment the waits give up, not a bound: a caller that waits by it and fails with its own text prints no stacks"},
	{member: "MainGiveUpAt", kind: entryNeither, why: "GiveUpAt for TestMain: it hands the moment, not a bound"},
	{member: "Holds", kind: entryNeither, why: "answers whether its condition held within the caller's bound and pace, and fails nothing: its caller fails with a text of its own"},
	{member: "InMain", kind: entryNeither, why: "has no testing.TB: its give-up returns an error to TestMain, which has no test to print the stacks to"},
	{member: "InHelper", kind: entryNeither, why: "has no testing.TB: its give-up returns an error to a helper whose callers hand it none"},
	{member: "ReceiveInHelper", kind: entryNeither, why: "has no testing.TB: its give-up returns an error to a helper whose callers hand it none"},
	{member: "NoteGaveUp", kind: entryNeither, why: "writes to stderr that a wait gave up, and fails nothing: its caller fails with a text of its own"},
	{member: "OnTimeWithin", kind: entryNeither, why: "a verdict on how late code that has already ended was, not a wait for a fact"},
	{member: "SetUpDone", kind: entryNeither, why: "refuses a child with no deadline, a misuse, and otherwise puts the waits on a step clock: it waits for nothing"},
	{member: "Idle", kind: entryNeither, why: "its refusal of an empty why is a misuse refused, and its span passes on a bubble's clock, where a wait takes the bubble's t (Bubble)"},
	{member: "Bubble", kind: entryNeither, why: "runs a testing/synctest bubble: each wait inside it takes the t Bubble hands it, and gives up as that wait's own entry says"},
	{member: "WithinPolling", kind: entryNeither, why: "keeps its own fixed bound and fails with its own text, \"timed out waiting for\""},
	{member: "StartStallMeter", kind: entryNeither, why: "its cleanup waits for the meter's goroutine through Receive, whose row is Receive's"},
	{member: "StallMeter.HeldUp", kind: entryNeither, why: "reads the meter, and waits for nothing"},
	{member: "StallMeter.HeldAround", kind: entryNeither, why: "reads the meter, and waits for nothing"},
	{member: "Stream.Add", kind: entryNeither, why: "adds an item and wakes a Next, and waits for nothing"},
}

// inventoryRow is one row of the child, TestGiveUpInventoryChild.
type inventoryRow struct {
	// run is what the child runs: a wait whose fact never comes.
	run func(t *testing.T)
	// waiter is the function of this file that waits, which the first stack of the dump names. A
	// watched row's waiter is also where it calls its member, at the line the dump names, which the
	// child logs (atThisLine).
	waiter string
	// failure is what the line the wait fails with holds.
	failure string
	// bound is, for a watched row, the function whose bound the watch names (testwait.<bound> gave
	// at): the member, or the member of this package the member takes its bound from.
	bound string
	// timeout is the child's -timeout: boundEnds or spentTimeout where the row needs it, and the
	// parent's hang guard (childTimeout) where it is 0.
	timeout time.Duration
	// spent says the row's give-up begins after its own end: its child gives up once first, so that
	// give-up prints the stacks, and then the spent wait prints the collateral line and no stacks.
	spent bool
}

// inventoryRows is the child's list of rows, by name. never_ends is no row of the table: it is the
// grandchild run_child's RunChild runs.
var inventoryRows = map[string]inventoryRow{
	"until": {run: waitsInUntil, waiter: "waitsInUntil",
		failure: "testwait: " + inventoryChild + ": gave up waiting for a reading the margin ends 30s before the test binary's deadline; last read: 0"},
	"until_polling": {run: waitsInUntilPolling, waiter: "waitsInUntilPolling",
		failure: "testwait: " + inventoryChild + ": gave up waiting for a polled reading the margin ends 30s before the test binary's deadline; last read: 0"},
	"until_changed": {run: waitsInUntilChanged, waiter: "waitsInUntilChanged",
		failure: "testwait: " + inventoryChild + ": gave up waiting for a reading no change makes hold 30s before the test binary's deadline; last read: 0"},
	"receive": {run: waitsInReceive, waiter: "waitsInReceive",
		failure: "testwait: " + inventoryChild + ": gave up waiting for a send no one makes 30s before the test binary's deadline"},
	"returns": {run: waitsInReturns, waiter: "waitsInReturns",
		failure: "testwait: " + inventoryChild + ": gave up waiting for a function that returns only once the test ends 30s before the test binary's deadline"},
	"next": {run: waitsInNext, waiter: "waitsInNext",
		failure: "testwait: " + inventoryChild + ": gave up waiting for an item no one adds 30s before the test binary's deadline; last read: none"},
	"span": {run: waitsInSpan, waiter: "waitsInSpan",
		failure: "testwait: " + inventoryChild + ": gave up waiting for the end of a 2h0m0s span (" + spanWhy + ") 30s before the test binary's deadline"},
	"quiet": {run: waitsInQuiet, waiter: "waitsInQuiet",
		failure: "testwait: " + inventoryChild + ": gave up waiting for the end of a 2h0m0s quiet span of a channel no one sends on (" + quietWhy + ") 30s before the test binary's deadline"},
	"eventually": {run: waitsInEventually, waiter: "waitsInEventually",
		failure: "testwait: " + inventoryChild + ": gave up waiting for a condition that never holds after Eventually's one minute"},
	"remaining_spent": {run: waitsInASpentRemaining, waiter: "waitsInASpentRemaining", timeout: spentTimeout, spent: true,
		failure: "testwait: " + inventoryChild + "/spent: the test binary's -timeout is " + spentTimeout.String() + ", not more than the " + margin.String() + " this wait must leave its test"},
	"remaining": {run: waitsOnRemaining, waiter: "waitsOnRemaining", bound: "Remaining", timeout: boundEnds,
		failure: "the fact never came within the span Remaining gave the row"},
	"bounded_clamp": {run: waitsOnBoundedsClamp, waiter: "waitsOnBoundedsClamp", bound: "Bounded", timeout: boundEnds,
		failure: "the fact never came within the clamp Bounded gave the row"},
	"bounded_span": {run: waitsOnBoundedsSpan, waiter: "waitsOnBoundedsSpan", bound: "Bounded",
		failure: "the fact never came within the span of its own, 2s, Bounded gave the row"},
	"context": {run: waitsOnContext, waiter: "waitsOnContext", bound: "Context", timeout: boundEnds,
		failure: "the call under testwait.Context ended: context deadline exceeded"},
	"left": {run: waitsOnLeft, waiter: "waitsOnLeft", bound: "Left", timeout: boundEnds,
		failure: "the fact never came within the span Left gave the row"},
	"run_child": {run: waitsOnRunChild, waiter: "waitsOnRunChild", bound: "Context", timeout: boundEnds,
		failure: "was still running where this test's waits give up, so it was killed"},
	"until_give_up": {run: waitsOnUntilGiveUp, waiter: "waitsOnUntilGiveUp", bound: "Bounded", timeout: boundEnds,
		failure: "the fact never came within the span UntilGiveUp gave the row"},
	"held_before_give_up": {run: waitsOnHeldBeforeGiveUp, waiter: "waitsOnHeldBeforeGiveUp", bound: "Bounded", timeout: boundEnds,
		failure: "the condition never held before the moment HeldBeforeGiveUp waits to"},
	"received": {run: waitsOnReceived, waiter: "waitsOnReceived", bound: "Bounded", timeout: boundEnds,
		failure: "no value came before the moment Received waits to"},
	"ends_by_its_deadline": {run: waitsOnEndsByItsDeadline, waiter: "waitsOnEndsByItsDeadline", bound: "Bounded", timeout: boundEnds,
		failure: "the code the row started had not ended "},
	"never_ends": {run: neverEnds},
}

// The package lists every exported function and every exported method of an exported type in its
// non-test files, and the table says of each whether it gives up and prints the stacks, whether it
// hands out a watched bound, or why it is neither. A member the table does not hold, an entry whose
// member the package no longer has, a give-up or watched entry whose row the child does not hold,
// and an entry that is neither with no reason each fail this test by name, so a wait a later change
// adds is in the table before it merges, and in a row of TestEachWaitThatGivesUpPrintsTheStacks
// where it gives up or hands out a watched bound.
func TestTheGiveUpTableNamesEveryExportedFunction(t *testing.T) {
	exported := exportedMembers(t)
	held := make(map[string]bool, len(giveUpInventory))
	for _, entry := range giveUpInventory {
		held[entry.member] = true
		if _, ok := exported[entry.member]; !ok {
			t.Errorf("the table holds %s, which the package no longer has", entry.member)
		}
		switch entry.kind {
		case entryGivesUp, entryWatched:
			if _, ok := inventoryRows[entry.row]; !ok || entry.row == "" {
				t.Errorf("the table's entry for %s names the row %q, which %s does not hold", entry.member, entry.row, inventoryChild)
			}
		case entryNeither:
			if strings.TrimSpace(entry.why) == "" {
				t.Errorf("the table says %s neither gives up nor hands out a watched bound, and not why", entry.member)
			}
		}
	}
	for _, member := range slices.Sorted(maps.Keys(exported)) {
		if !held[member] {
			t.Errorf("%s (%s) is exported, and the table does not say whether it gives up and prints the stacks, hands out a watched bound, or why it is neither", member, exported[member])
		}
	}
}

// exportedMembers is every exported function, and every exported method of an exported type as
// Type.Method, of the package's non-test files, each with where it is declared.
func exportedMembers(t *testing.T) map[string]string {
	t.Helper()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	members := make(map[string]string)
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || !fn.Name.IsExported() {
				continue
			}
			member := fn.Name.Name
			if fn.Recv != nil {
				receiver := receiverType(fn.Recv.List[0].Type)
				if !ast.IsExported(receiver) {
					continue
				}
				member = receiver + "." + member
			}
			members[member] = fset.Position(fn.Pos()).String()
		}
	}
	if len(members) == 0 {
		t.Fatal("the package's non-test files declare no exported function: the test runs outside the package's directory")
	}
	return members
}

// receiverType is the name of a method's receiver type: T of T, *T, T[P] and *T[P].
func receiverType(expr ast.Expr) string {
	for {
		switch e := expr.(type) {
		case *ast.StarExpr:
			expr = e.X
		case *ast.IndexExpr:
			expr = e.X
		case *ast.IndexListExpr:
			expr = e.X
		case *ast.ParenExpr:
			expr = e.X
		case *ast.Ident:
			return e.Name
		default:
			return ""
		}
	}
}

// Each wait of the table that gives up prints the goroutine stacks, and each bound it hands out is
// watched, read in a child of this binary that runs that row alone (TestGiveUpInventoryChild).
//
// A give-up row's fact never comes, and the moment its wait gives up passes at a step of a clock
// the child moves (useStepClock), so the row reads no span of the machine's time: its output holds,
// in this order and before the child's --- FAIL line, the wait's failure line, the stacks as the
// wait gave up, whose first stack is the waiting goroutine's and names the function of this file
// that waited, and the stacks' last line. The spent row's wait begins after its own end: its child
// gives up once before it, which prints the stacks, and the spent wait then prints the collateral
// line, which names that earlier give-up, and no stacks of its own.
//
// A watched row's wait has a failure text of its own and takes its bound from the member; the fact
// never comes, and the wait fails with its own text when the bound ends. Its output holds, after
// that failure and before the --- FAIL line, the watch's dump: a first line naming the bound and the
// line of this file that called the member, which the child logs as it calls it (atThisLine), and
// for UntilGiveUp, HeldBeforeGiveUp, Received and EndsByItsDeadline, which take their bound from
// Bounded inside the package, not a line of stall.go; a first stack naming the row's waiting
// function; and the stacks' last line. Where the bound ends at the test binary's deadline less the
// margin the child runs under -timeout boundEnds, so each such row ends two seconds after its child
// began. RunChild's row runs a grandchild that never ends, whose goroutines are in another process:
// the dump holds the child's own stacks.
//
// Remaining and Left read the binary's deadline themselves, not the clock the child moves, so their
// rows run under a short -timeout (spentTimeout, boundEnds). Each child's whole output is logged.
// The row reads its lines from the child, not from this file, which a run through an overlay does
// not hold on disk. The rows run in parallel: each runs a child of its own and reads only its
// output.
func TestEachWaitThatGivesUpPrintsTheStacks(t *testing.T) {
	guard := childTimeout(t)
	if guard < boundEnds {
		t.Fatalf("this test's deadline leaves its children %s, less than the %s a watched row's child runs under", guard, boundEnds)
	}
	for _, entry := range giveUpInventory {
		if entry.kind == entryNeither {
			continue
		}
		t.Run(entry.row, func(t *testing.T) {
			t.Parallel()
			row, ok := inventoryRows[entry.row]
			if !ok {
				t.Fatalf("%s holds no row %q (TestTheGiveUpTableNamesEveryExportedFunction)", inventoryChild, entry.row)
			}
			timeout := row.timeout
			if timeout == 0 {
				timeout = guard
			}
			out := runInventoryChild(t, entry.row, timeout)
			switch {
			case row.spent:
				requireCollateralAfterAnEarlierDump(t, out, row)
			case entry.kind == entryGivesUp:
				requireInventoryDump(t, out, row, "testwait: "+inventoryChild+": the goroutine stacks as the wait gave up: ")
			default:
				site := "testwait." + row.bound + " gave at " + loggedSite(t, out) + " at "
				requireInventoryDump(t, out, row, "testwait: "+inventoryChild+": the goroutine stacks read at ", site)
			}
		})
	}
}

// runInventoryChild runs row in a child of this binary under -timeout timeout, logs its whole
// output, and returns what it wrote to stdout. It fails t unless the child failed, with exit status
// 1, before its alarm and with no report of the race detector.
func runInventoryChild(t *testing.T, row string, timeout time.Duration) string {
	t.Helper()
	child := exec.Command(os.Args[0], "-test.run=^"+inventoryChild+"$", "-test.timeout="+timeout.String(), "-test.v")
	child.Env = append(os.Environ(), inventoryRowEnv+"="+row)
	var stdout, stderr bytes.Buffer
	child.Stdout, child.Stderr = &stdout, &stderr
	err := child.Run()
	t.Logf("the %s child's output under -timeout %s (%v):\n%s\nits stderr:\n%s", row, timeout, err, &stdout, &stderr)
	requireNoRace(t, stdout.String(), stderr.String())
	if strings.Contains(stdout.String()+stderr.String(), "panic: test timed out") {
		t.Fatalf("the %s child ran into its -timeout %s rather than failing at its wait", row, timeout)
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("the %s child = %v, want exit status 1: its wait never sees its fact", row, err)
	}
	return stdout.String()
}

// requireInventoryDump fails t unless out holds, in this order, a line holding row's failure, a
// line holding each of header, the last line of the stacks of the child's test, and that test's
// --- FAIL line, and the first stack after that first line names row's waiter.
func requireInventoryDump(t *testing.T, out string, row inventoryRow, header ...string) {
	t.Helper()
	lines := strings.Split(out, "\n")
	at := inOrder(lines,
		func(line string) bool { return strings.Contains(line, row.failure) },
		func(line string) bool {
			return !slices.ContainsFunc(header, func(part string) bool { return !strings.Contains(line, part) })
		},
		func(line string) bool {
			return strings.Contains(line, "testwait: "+inventoryChild+": end of the goroutine stacks: ")
		},
		func(line string) bool {
			return strings.HasPrefix(strings.TrimSpace(line), "--- FAIL: "+inventoryChild+" (")
		},
	)
	if slices.Contains(at, -1) {
		t.Fatalf("the child's output holds no stacks whose first line holds %q after its failure %q and before its --- FAIL line: the failure at line %d, the first line of the stacks at %d, their last at %d, --- FAIL at %d",
			header, row.failure, at[0], at[1], at[2], at[3])
	}
	if waiting := firstStack(lines[at[1]+1 : at[2]]); !strings.Contains(waiting, "."+row.waiter+"(") {
		t.Errorf("the first stack of the dump, the waiting goroutine's, names no %s:\n%s", row.waiter, waiting)
	}
}

// requireCollateralAfterAnEarlierDump fails t unless out, the spent row's output, holds the stacks
// of the child's first give-up, then the spent wait's failure, then its collateral line, which names
// that first give-up, then its --- FAIL line, and no stacks between the spent wait's failure and
// that line.
func requireCollateralAfterAnEarlierDump(t *testing.T, out string, row inventoryRow) {
	t.Helper()
	earlier, spent := inventoryChild+"/first", inventoryChild+"/spent"
	lines := strings.Split(out, "\n")
	at := inOrder(lines,
		func(line string) bool {
			return strings.Contains(line, "testwait: "+earlier+": the goroutine stacks as the wait gave up: ")
		},
		func(line string) bool { return strings.Contains(line, row.failure) },
		func(line string) bool {
			return strings.Contains(line, "testwait: "+spent+": this give-up is collateral: ")
		},
		func(line string) bool { return strings.HasPrefix(strings.TrimSpace(line), "--- FAIL: "+spent+" (") },
	)
	if slices.Contains(at, -1) {
		t.Fatalf("the child's output holds no collateral line after the spent wait's failure %q, after the stacks of an earlier give-up and before its --- FAIL line: the earlier stacks at line %d, the failure at %d, the collateral line at %d, --- FAIL at %d",
			row.failure, at[0], at[1], at[2], at[3])
	}
	failure, collateral, failed := at[1], at[2], at[3]
	if names := earlier + ", waiting for " + spentRowFirstWhat; !strings.Contains(lines[collateral], names) {
		t.Errorf("the collateral line does not name the earlier give-up, %q:\n%s", names, lines[collateral])
	}
	if stacks := slices.IndexFunc(lines[failure:failed], func(line string) bool { return strings.Contains(line, "the goroutine stacks") }); stacks >= 0 {
		t.Errorf("the spent wait, after an earlier give-up printed the stacks, printed stacks of its own: %s", lines[failure+stacks])
	}
}

// inOrder is, for each of holds in turn, the index of the first of lines after the line the one
// before it found that holds it, and -1 for it and for each after it once one is not found.
func inOrder(lines []string, holds ...func(string) bool) []int {
	at := make([]int, len(holds))
	from := 0
	for i, h := range holds {
		at[i] = -1
		if from < 0 {
			continue
		}
		found := slices.IndexFunc(lines[from:], h)
		if found < 0 {
			from = -1
			continue
		}
		at[i] = from + found
		from = at[i] + 1
	}
	return at
}

// firstStack is the first goroutine's stack of a dump's lines: those up to its first blank line.
func firstStack(lines []string) string {
	if end := slices.IndexFunc(lines, func(line string) bool { return strings.TrimSpace(line) == "" }); end >= 0 {
		lines = lines[:end]
	}
	return strings.Join(lines, "\n")
}

// inventorySiteLog begins the line a watched row's child logs as it calls its member (atThisLine).
const inventorySiteLog = "the row calls its member at "

// atThisLine logs the line of this file that calls it, the line of the member call it is an
// argument of, and returns t: the line a watched row's dump names as the one that took its bound.
func atThisLine(t *testing.T) *testing.T {
	t.Helper()
	_, file, line, _ := runtime.Caller(1)
	t.Logf("%s%s:%d", inventorySiteLog, filepath.Base(file), line)
	return t
}

// loggedSite is the line of this file a watched row's child logged as the one that called its
// member (atThisLine).
func loggedSite(t *testing.T, out string) string {
	t.Helper()
	for line := range strings.Lines(out) {
		if _, site, found := strings.Cut(strings.TrimSpace(line), inventorySiteLog); found && strings.HasPrefix(site, inventoryFile+":") {
			return site
		}
	}
	t.Fatalf("the child logged no line of %s at which it called its member", inventoryFile)
	return ""
}

// TestGiveUpInventoryChild is the child of TestEachWaitThatGivesUpPrintsTheStacks: it runs the row
// inventoryRowEnv names. It runs only when the parent re-executes this binary.
func TestGiveUpInventoryChild(t *testing.T) {
	name := os.Getenv(inventoryRowEnv)
	if name == "" {
		t.Skip(inventoryRowEnv + " is not set: this test is the child of TestEachWaitThatGivesUpPrintsTheStacks")
	}
	row, ok := inventoryRows[name]
	if !ok {
		t.Fatalf("no row %q", name)
	}
	row.run(t)
}

// inventoryStepClock gives the waits of a give-up row a clock the child moves (stepClock), an hour
// before the moment they give up, and returns it and that moment. A wait whose timer it arms moves
// it to that moment once the wait waits on the timer; a wait that reads it is moved by its reading.
func inventoryStepClock(t *testing.T) (*stepClock, time.Time) {
	t.Helper()
	end := childGiveUpAt(t)
	return useStepClock(t, end.Add(-time.Hour)), end
}

func waitsInUntil(t *testing.T) {
	stepped, end := inventoryStepClock(t)
	Until(t, "a reading the margin ends", func() (int, bool) {
		stepped.set(end)
		return 0, false
	})
}

func waitsInUntilPolling(t *testing.T) {
	stepped, end := inventoryStepClock(t)
	UntilPolling(t, Poll, "a polled reading the margin ends", func() (int, bool) {
		stepped.set(end)
		return 0, false
	})
}

func waitsInUntilChanged(t *testing.T) {
	inventoryStepClock(t)
	never := make(chan struct{})
	UntilChanged(t, "a reading no change makes hold", func() (int, bool, <-chan struct{}) { return 0, false, never })
}

func waitsInReceive(t *testing.T) {
	inventoryStepClock(t)
	Receive(t, "a send no one makes", make(chan int))
}

func waitsInReturns(t *testing.T) {
	inventoryStepClock(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	Returns(t, "a function that returns only once the test ends", func() { <-release })
}

func waitsInNext(t *testing.T) {
	inventoryStepClock(t)
	var stream Stream[string]
	Next(t, "an item no one adds", &stream, func(string) bool { return true })
}

// spanWhy and quietWhy are the why of the span row's Span and of the quiet row's Quiet.
const (
	spanWhy  = "the inventory's row of Span: its span outlasts the moment the waits give up"
	quietWhy = "the inventory's row of Quiet: its end passes the moment the waits give up"
)

func waitsInSpan(t *testing.T) {
	inventoryStepClock(t)
	Span(t, 2*time.Hour, spanWhy)
}

func waitsInQuiet(t *testing.T) {
	inventoryStepClock(t)
	Quiet(t, "a channel no one sends on", make(chan int), 2*time.Hour, quietWhy)
}

// waitsInEventually waits on a step clock an hour before the margin, so Eventually's minute comes
// first: its timer moves the clock there once the wait waits on it.
func waitsInEventually(t *testing.T) {
	inventoryStepClock(t)
	Eventually(t, "a condition that never holds", func() bool { return false })
}

// spentRowFirstWhat is what the spent row's first give-up waits for, which its collateral line names.
const spentRowFirstWhat = "a reading that never holds before the spent wait"

// waitsInASpentRemaining gives up once, on a step clock, and then asks Remaining for the margin
// under spentTimeout, which leaves less: that wait begins after its own end.
func waitsInASpentRemaining(t *testing.T) {
	t.Run("first", func(t *testing.T) {
		stepped, end := inventoryStepClock(t)
		Until(t, spentRowFirstWhat, func() (int, bool) {
			stepped.set(end)
			return 0, false
		})
	})
	t.Run("spent", func(t *testing.T) {
		Remaining(t, margin)
		t.Error("Remaining returned, though the deadline leaves less than the margin it was asked for")
	})
}

// failsWhenItEnds waits for a fact that never comes until bound ends, then fails t with its own text,
// naming what gave the bound.
func failsWhenItEnds(t *testing.T, bound time.Duration, gave string) {
	t.Helper()
	select {
	case <-make(chan struct{}):
	// A span of real time is the subject of the watched rows that wait here: the member's bound
	// must end on the wall clock the watch reads, for the stacks to print under it as the row fails.
	case <-time.After(bound):
		t.Fatalf("the fact never came within %s the row", gave)
	}
}

func waitsOnRemaining(t *testing.T) {
	failsWhenItEnds(t, Remaining(atThisLine(t), margin), "the span Remaining gave")
}

func waitsOnBoundedsClamp(t *testing.T) {
	failsWhenItEnds(t, Bounded(atThisLine(t), 1<<60, margin), "the clamp Bounded gave")
}

// waitsOnBoundedsSpan takes a span of its own, 2 s, which Bounded does not clamp under the parent's
// hang guard.
func waitsOnBoundedsSpan(t *testing.T) {
	failsWhenItEnds(t, Bounded(atThisLine(t), 2*time.Second, time.Second), "the span of its own, 2s, Bounded gave")
}

func waitsOnContext(t *testing.T) {
	ctx := Context(atThisLine(t))
	// A span of real time is this row's subject: the deadline of the context Context gave must
	// pass on the wall clock the watch reads, for the stacks to print under it as the row fails.
	<-ctx.Done()
	t.Fatalf("the call under testwait.Context ended: %v", ctx.Err())
}

func waitsOnLeft(t *testing.T) {
	left, err := Left(atThisLine(t), margin)
	if err != nil {
		t.Fatal(err)
	}
	failsWhenItEnds(t, left, "the span Left gave")
}

// waitsOnRunChild runs a grandchild that never ends under a guard of an hour, past the child's own
// deadline, so RunChild's Context, not the grandchild's alarm, ends it.
func waitsOnRunChild(t *testing.T) {
	// A span of real time is this row's subject: RunChild's Context must end on the wall clock the
	// watch reads, for the stacks to print under it as the row fails.
	RunChild(atThisLine(t), os.Args[0], time.Hour, "^"+inventoryChild+"$", inventoryRowEnv+"=never_ends")
	t.Error("RunChild returned, though its child never ends")
}

// neverEnds is run_child's grandchild: it waits for nothing that comes, until RunChild kills it.
func neverEnds(*testing.T) {
	<-make(chan struct{})
}

func waitsOnUntilGiveUp(t *testing.T) {
	failsWhenItEnds(t, UntilGiveUp(atThisLine(t)), "the span UntilGiveUp gave")
}

func waitsOnHeldBeforeGiveUp(t *testing.T) {
	// A span of real time is this row's subject: HeldBeforeGiveUp polls until its bound ends on the
	// wall clock the watch reads, for the stacks to print under it as the row fails.
	if !HeldBeforeGiveUp(atThisLine(t), func() bool { return false }) {
		t.Fatal("the condition never held before the moment HeldBeforeGiveUp waits to")
	}
}

func waitsOnReceived(t *testing.T) {
	// A span of real time is this row's subject: Received waits until its bound ends on the wall
	// clock the watch reads, for the stacks to print under it as the row fails.
	if _, ok := Received(atThisLine(t), make(chan int)); !ok {
		t.Fatal("no value came before the moment Received waits to")
	}
}

// waitsOnEndsByItsDeadline passes no meter: OnTimeWithin reads it only once the code has ended,
// which here it never does.
func waitsOnEndsByItsDeadline(t *testing.T) {
	// A span of real time is this row's subject: EndsByItsDeadline waits until its bound ends on the
	// wall clock the watch reads, for the stacks to print under it as the row fails.
	EndsByItsDeadline(atThisLine(t), nil, "the code the row started", time.Now(), time.Second, make(chan int))
}
