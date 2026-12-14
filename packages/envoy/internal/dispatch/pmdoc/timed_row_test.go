// These rows use CPU time to detect work that grows faster than its input where no counter sees
// it: a search in the standard library over the remaining text from each opener, a whole Render
// of a run of touching marks or of marked spaces and tabs (timedRows), and the editor's engine,
// which runs in V8 behind the server's adapter (engineCostRows).

package pmdoc

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cputest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	growthScale       = 16
	growthBound       = 48
	growthSamples     = 5
	windowMemoryLimit = 3 << 30
	timedRenderTarget = 512 << 10
	timedMode         = "timed"
	timedRenderShape  = "a_b&"
)

// timedCommentTarget is the full size of the unclosed-comment rows (unclosedCommentCutRows): a
// mebibyte.
const timedCommentTarget = 1 << 20

// timedRow is one shape and operation held by its CPU time: name labels its runs, full is its
// largest size, walk is the work a fault would repeat over the rest of the text (a call no counter
// sees, or a whole Render's touching-mark check or marked-whitespace span walk), and input builds
// the call at a size.
type timedRow struct {
	shape, operation, name string
	full                   int
	walk                   string
	input                  func(int) func() (string, error)
}

// timedRows holds each test's timed rows, which the child finds by shape and operation.
var timedRows = map[string][]timedRow{
	"TestParseAndRenderAreLinearOnDelimiterAndOpenerHeavyText": {{
		shape:     timedRenderShape,
		operation: "Render",
		name:      `rendering "` + timedRenderShape + `"`,
		full:      timedRenderTarget / len(timedRenderShape) * len(timedRenderShape),
		walk:      "the renderer's strings.IndexByte for the closer over the rest of the text",
		input: func(size int) func() (string, error) {
			tree := &Node{Type: "doc", Children: []*Node{paragraph(strings.Repeat(timedRenderShape, size/len(timedRenderShape)))}}
			return func() (string, error) { return rendered(Render(tree)) }
		},
	}},
	"TestBalanceCutMarkdownAndHeadlineTagsAreLinearInUnclosedComments": unclosedCommentCutRows(),
	"TestRenderIsLinearOnTouchingMarkedEmoji":                          touchingMarkedEmojiRows(),
	"TestRenderIsLinearOnRunsOfMarkedWhitespace":                       markedWhitespaceRows(),
}

func rendered(markdown string, err error) (string, error) {
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d bytes written", len(markdown)), nil
}

func (row timedRow) marker() string {
	return fmt.Sprintf("linear row ran: %s %d %q: timed", timedMode, row.full, row.name)
}

// runTimedRow measures each of the test's timed rows in its own process with one processor.
func runTimedRow(t *testing.T, testName string) {
	t.Helper()
	for _, row := range timedRows[testName] {
		t.Run(row.shape+"/"+row.operation+" CPU time", func(t *testing.T) {
			t.Parallel()
			out, stderr, err := testwait.RunChild(t, os.Args[0], 0, "^TestHeavyBodiesCountedHelper$",
				countedModeEnv+"="+timedMode, countedRowEnv+"="+testName, countedShapeEnv+"="+row.shape,
				countedOpEnv+"="+row.operation, "GOMAXPROCS=1")
			if err != nil || !strings.Contains(out, row.marker()) {
				t.Fatalf("%s, held by its CPU time since its walk would be %s (%v):\n%s%s", row.name, row.walk, err, out, stderr)
			}
			for line := range strings.SplitSeq(out, "\n") {
				if line = strings.TrimSpace(line); strings.Contains(line, " times, ") {
					t.Log(line)
				}
			}
		})
	}
}

// runTimedRowChild runs one timed row, engine leaf or control in a child process of its own. The
// process's shared-read cache would answer a repeat of a warm call's Markdown without the parser,
// so the child keeps none (withoutSharedReads) and every measured parse reaches the engine.
func runTimedRowChild(t *testing.T) {
	t.Helper()
	withoutSharedReads(t)
	if mode := os.Getenv(countedSizeEnv); mode == "engine" || mode == "engine-control" {
		runEngineCostChild(t, mode == "engine-control")
		return
	}
	testName, shape, operation := os.Getenv(countedRowEnv), os.Getenv(countedShapeEnv), os.Getenv(countedOpEnv)
	var row timedRow
	for _, each := range timedRows[testName] {
		if each.shape == shape && each.operation == operation {
			row = each
		}
	}
	if row.input == nil {
		t.Fatalf("%s has no timed shape %q with operation %q", testName, shape, operation)
	}
	// Growth collects before each window. A collection inside the window would charge
	// the row's goroutine for assists that depend on when the collector runs.
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	defer debug.SetMemoryLimit(debug.SetMemoryLimit(min(debug.SetMemoryLimit(-1), windowMemoryLimit)))
	timeGrowsLinearly(t, row)
	t.Log(row.marker())
}

// timeGrowsLinearly checks both 16-fold steps in input size and stops at the first failure.
func timeGrowsLinearly(t *testing.T, row timedRow) {
	t.Helper()
	input := func(size int) func() func() {
		return func() func() {
			call := row.input(size)
			return func() {
				if _, err := call(); err != nil {
					t.Fatalf("%s at %s: %v", row.name, sizeText(size), err)
				}
			}
		}
	}
	for _, large := range []int{row.full / growthScale, row.full} {
		small := large / growthScale
		growth, smallWork, largeWork := cputest.Growth(growthSamples, growthScale, input(small), input(large))
		if growth >= growthBound {
			untimed := ""
			if large < row.full {
				untimed = fmt.Sprintf("; %s, the full size, is not timed", sizeText(row.full))
			}
			t.Errorf("%s: the CPU time grew %.1f times, from %v for %d runs of %s to %v for one run of %s, want less than %d times%s",
				row.name, growth, smallWork, growthScale, sizeText(small), largeWork, sizeText(large), growthBound, untimed)
			return
		}
		t.Logf("%s: %s %d times %v, %s once %v: %.1f times, at most %d", row.name, sizeText(small), growthScale, smallWork, sizeText(large), largeWork, growth, growthBound)
	}
}

// sizeText is size, a count of bytes: in MiB where it is a nonzero whole number of them, in KiB
// where it is a whole number of those, and in bytes otherwise.
func sizeText(size int) string {
	switch {
	case size > 0 && size%(1<<20) == 0:
		return fmt.Sprintf("%d MiB", size>>20)
	case size%(1<<10) == 0:
		return fmt.Sprintf("%d KiB", size>>10)
	}
	return fmt.Sprintf("%d bytes", size)
}

// engineCostGrowth is the most CPU time a doubling of an engine cost row's input may take, as a
// multiple of the CPU time of the size before it: about 2 for work in proportion to the input, and
// 4 for work for each pair of units.
const engineCostGrowth = 2.5

// engineCostSamples is how many times a doubling that grew past engineCostGrowth on its first
// measurement is measured again, both of its sizes, before it fails: a busy machine only adds to a
// sample, so the least of each side's re-measurements is its work.
const engineCostSamples = 3

// engineCostWindow is the least CPU time each window of an engine cost re-measurement lasts. A
// window must span the collector's cadence, so that each side of a doubling carries its mean
// share of collections; a fine clock alone does not make it do so, since there a window shrinks to
// one call, and the least of a few calls at the smaller size can miss a collection that every call
// at the larger size holds. gVisor's 10 ms clock steps already make windows this long. A first
// measurement keeps cputest's own window, so a series that stays within engineCostGrowth costs
// what it did; the longer windows and the young generation's spread (engineYoungGeneration) decide
// only a doubling that read past it.
const engineCostWindow = 500 * time.Millisecond

// engineYoungGeneration is the young generation an engine isolate grows to under the default heap
// limit: V8's --trace-gc-verbose reports a 32 MiB new space. Identical calls repeated at one size
// put the collector at the same point in every call, so a window would carry the cost of that one
// point, cheap or dear, rather than each call's expected share. So before each timed call of a
// re-measurement the window fills the young generation by an amount drawn from a sequence with a
// fixed seed (engineFillSeed), the same in every run, outside the call's time
// (cputest.MeasureThreadEach); a collection that starts inside a call stays in that call's time. A
// window of at most engineFillCalls calls draws each fill from the whole young generation. A
// longer window, whose calls each allocate less, draws from a share of it that keeps its fills
// together near engineFillCalls halves of the young generation, while the calls' own allocation
// carries the fill level around it.
const (
	engineYoungGeneration = 32 << 20
	engineFillCalls       = 16
	engineFillSeed        = 0x5eed
)

// engineCostRows holds each engine cost row's leaves, which its child finds by shape and
// operation. Each leaf's operation calls the editor's engine through the server's adapter.
var engineCostRows = map[string]func() []countedShape{
	"TestParseAndRenderAreLinearOnDelimiterAndOpenerHeavyText":                           delimiterAndOpenerShapes,
	"TestRenderIsLinearOnRunsFootnoteLabelsAndLineFeeds":                                 runsAndLabelsShapes,
	"TestParseIsLinearInATableOfEscapedPipes":                                            escapedPipeTableShapes,
	"TestParseIsLinearInFootnoteReferences":                                              footnoteReferenceShapes,
	"TestBareURLShapesParseAndRenderLinearly":                                            bareURLShapes,
	"TestUnclosedRawHTMLShapesParseAndRenderLinearly":                                    unclosedRawHTMLShapes,
	"TestDisplayBodyIsLinearInItsComments":                                               displayBodyCommentShapes,
	"TestSearchSnippetIsLinearInItsSource":                                               searchSnippetShapes,
	"TestHeavyBodiesAtTheBlockCapAreStoredOrRefusedWithinTheirStepsAndBytesPerCharacter": heavyBodyCapShapes,
	"TestHeavyBodiesAtTheBlockCapParseInWorkProportionalToTheirLength":                   heavyBodyParseShapes,
	"TestHeavyBodiesAtTheBodyCapParseAndEncodeInWorkProportionalToTheirLength":           heavyBodyWriteShapes,
}

// runEngineCostRow holds each leaf of the test's row by its CPU time (engineCostSeries), each in a
// process of its own with one processor, as runTimedRow does, and then a control that the same
// verdict must fail: the row's first leaf's operation called on its whole input once for each
// smallest size the input holds, work that grows with the square of the input even where each
// call's own fixed cost outweighs the cost of its input. A parse at the cap refuses or stops at
// its first doubling, so a row that starts with one takes its first rendering read for the
// control. The row, its leaves and its control run one at a time, never beside another test:
// children side by side read doublings past the bound that the same leaves alone did not.
func runEngineCostRow(t *testing.T) {
	t.Helper()
	row := t.Name()
	shapes := engineCostRows[row]()
	if len(shapes) == 0 {
		t.Fatalf("no engine cost shapes for %q", row)
	}
	control := shapes[0]
	for _, leaf := range shapes {
		if control.operation == "parse at the cap" && leaf.operation == "read" {
			control = leaf
		}
		name := strings.ReplaceAll(leaf.shape, "/", "∕")
		// Go changes spaces to underscores, which would merge two URL spellings.
		if strings.TrimSpace(name) != name {
			name = strings.ReplaceAll(name, " ", "␠")
		}
		t.Run(name+"/"+leaf.operation, func(t *testing.T) {
			runEngineCostChildOf(t, row, leaf, false)
		})
	}
	t.Run("a quadratic control repeating the whole input", func(t *testing.T) {
		runEngineCostChildOf(t, row, control, true)
	})
	runTimedRow(t, row)
}

// engineCostMark begins the line that proves the child judged its leaf.
const engineCostMark = "engine cost row ran: "

func runEngineCostChildOf(t *testing.T, row string, leaf countedShape, control bool) {
	t.Helper()
	out, stderr, err := testwait.RunChild(t, os.Args[0], 0, "^TestHeavyBodiesCountedHelper$",
		countedModeEnv+"="+timedMode, countedRowEnv+"="+row, countedShapeEnv+"="+leaf.shape,
		countedOpEnv+"="+leaf.operation, countedSizeEnv+"="+engineCostMode(control), "GOMAXPROCS=1")
	for line := range strings.SplitSeq(out, "\n") {
		if line = strings.TrimSpace(line); strings.Contains(line, "engine CPU: ") {
			t.Log(line)
		}
	}
	if err != nil || !strings.Contains(out, engineCostMark+engineCostMode(control)) {
		t.Fatalf("%s, held by its CPU time through the engine (%v):\n%s%s", leaf.name, err, out, stderr)
	}
}

func engineCostMode(control bool) string {
	if control {
		return "engine-control"
	}
	return "engine"
}

func runEngineCostChild(t *testing.T, control bool) {
	t.Helper()
	row, shape, operation := os.Getenv(countedRowEnv), os.Getenv(countedShapeEnv), os.Getenv(countedOpEnv)
	shapes, ok := engineCostRows[row]
	if !ok {
		t.Fatalf("%s = %q names no engine cost row", countedRowEnv, row)
	}
	for _, leaf := range shapes() {
		if leaf.shape != shape || leaf.operation != operation {
			continue
		}
		failure := engineCostSeries(t, leaf, control)
		switch {
		case control && failure == "":
			t.Fatalf("%s on its whole input once for each smallest size it holds: the CPU verdict passed work that grows with the square of the input", leaf.name)
		case control:
			t.Logf("engine CPU: the verdict caught the quadratic control: %s", failure)
		case failure != "":
			t.Fatal(failure)
		}
		if !control && (leaf.engineScanFloor > 0 || leaf.engineBytesCeiling > 0) {
			checkEnginePerUnitBounds(t, leaf)
		}
		t.Log(engineCostMark + engineCostMode(control))
		return
	}
	t.Fatalf("%s has no engine cost shape %q with operation %q", row, shape, operation)
}

// refusedAtItsBound reports whether err refuses the elements or the nesting a document makes: the
// bound of the operation itself, at which a size series stops.
func refusedAtItsBound(err error) bool {
	var nesting nestingError
	return errors.Is(err, ErrTooManyElements) || errors.As(err, &nesting)
}

// engineCostSeries measures the leaf's operation on the calling goroutine's thread clock, which
// counts the engine's work, since the adapter runs a call on its caller's thread, and the
// adapter's encoding and decoding of the call, and not another goroutine or a wait for a core
// (cputest.MeasureThread). It starts at the leaf's smallest recorded size and doubles it while the
// body stays within the most a document may hold (MaxDocumentBytes) and within the leaf's own end
// (countedShape.seriesEnd). A doubling whose first measurement cost more than engineCostGrowth
// times the CPU time of the first measurement of the size before it is measured again, both sizes,
// in windows of at least engineCostWindow with the young generation spread, and its verdict is the
// least of each side's re-measurements; the series answers the first doubling that fails so, or "".
// The next doubling compares with this size's first measurement. Each size's log line also holds
// the elapsed time of the same calls, which the verdict does not read. Each run checks its
// operation's outcome. A refusal for the elements or the nesting the document makes ends the
// series past the recorded sizes, and fails it within them. A control calls the operation on the
// whole input once for each smallest size it holds.
func engineCostSeries(t *testing.T, leaf countedShape, control bool) string {
	t.Helper()
	smallest := leaf.sizes[0]
	if smallest <= 0 || leaf.sizes[1] < smallest {
		t.Fatalf("%s: the recorded sizes %v must be positive and increasing", leaf.name, leaf.sizes)
	}
	// The first call starts the engine and compiles its code, which a cold reading of the
	// smallest size would count, so that the first doubling could not fail. Whether it read
	// through the engine says whether each measured call must.
	before := engineReads(t)
	_, _, warm := leaf.prepare(t, smallest)
	warm()
	reads := engineReads(t) > before
	measure := func(size int, spread bool) (time.Duration, time.Duration, error) {
		if control {
			return engineCPU(t, leaf, size, smallest, reads, spread)
		}
		return engineCPU(t, leaf, size, size, reads, spread)
	}
	var previous time.Duration
	previousSize := 0
	for size := smallest; leaf.seriesEnd == 0 || size <= leaf.seriesEnd; size *= 2 {
		_, characters, _ := leaf.prepare(t, size)
		if characters > MaxDocumentBytes {
			t.Logf("engine CPU: %s: the series ends before %d units, %d bytes, past the %d a document may hold", leaf.name, size, characters, MaxDocumentBytes)
			return ""
		}
		cpu, wall, capped := measure(size, false)
		if capped != nil {
			if size <= leaf.sizes[1] {
				t.Fatalf("%s at its recorded size of %d units: %v", leaf.name, size, capped)
			}
			t.Logf("engine CPU: %s: the operation's own bound ends the series at %d units, %d bytes: %v", leaf.name, size, characters, capped)
			return ""
		}
		verdictPrevious, verdict := previous, cpu
		if previousSize > 0 && float64(cpu) > float64(previous)*engineCostGrowth {
			for again := range engineCostSamples {
				before, _, _ := measure(previousSize, true)
				after, _, _ := measure(size, true)
				if again == 0 || before < verdictPrevious {
					verdictPrevious = before
				}
				if again == 0 || after < verdict {
					verdict = after
				}
				if float64(verdict) <= float64(verdictPrevious)*engineCostGrowth {
					break
				}
			}
			t.Logf("engine CPU: %s: %d units grew %.2f times on the first measurement; measured again, %v at %d units and %v at %d units",
				leaf.name, size, float64(cpu)/float64(previous), verdictPrevious, previousSize, verdict, size)
		}
		t.Logf("engine CPU: %s: %d units, %d bytes: %v, elapsed %v", leaf.name, size, characters, cpu, wall)
		if previousSize > 0 && verdict > time.Duration(float64(verdictPrevious)*engineCostGrowth) {
			return fmt.Sprintf("%s: the CPU time grew %.2f times, from %v at %d units to %v at %d units, want at most %.1f times",
				leaf.name, float64(verdict)/float64(verdictPrevious), verdictPrevious, previousSize, verdict, size, engineCostGrowth)
		}
		previous, previousSize = cpu, size
	}
	return ""
}

// engineCPU is the thread CPU time of size/step runs of the leaf's operation on its input of size
// units, one run where step is size, and the elapsed time of the same runs. A first measurement
// times them in the window cputest.MeasureThread keeps; a re-measurement (spread) in the window
// engineSpreadCPU keeps. It answers the refusal of the operation's own bound where one run met it.
// Where the operation reads, each measured call must have made an engine read.
func engineCPU(t *testing.T, leaf countedShape, size, step int, reads, spread bool) (time.Duration, time.Duration, error) {
	t.Helper()
	var capped error
	executed := 0
	var elapsed time.Duration
	calls := func(runs int) []func() countedResult {
		var calls []func() countedResult
		for range runs * (size / step) {
			_, _, call := leaf.prepare(t, size)
			calls = append(calls, call)
		}
		return calls
	}
	run := func(call func() countedResult) {
		if result := call(); result.capped != nil {
			capped = result.capped
		}
		executed++
	}
	before := engineReads(t)
	var cpu time.Duration
	if spread {
		cpu, elapsed = engineSpreadCPU(t, calls, run)
	} else {
		cpu = cputest.MeasureThread(func(runs int) func() {
			prepared := calls(runs)
			return func() {
				start := time.Now()
				for _, call := range prepared {
					run(call)
				}
				elapsed = time.Since(start) / time.Duration(runs)
			}
		})
	}
	if got := engineReads(t) - before; reads && got < uint64(executed) {
		t.Fatalf("%s at %d units: %d measured calls made %d engine reads, want at least one each", leaf.name, size, executed, got)
	}
	return cpu, elapsed, capped
}

// engineSpreadCPU is engineCPU's re-measurement: the thread CPU time of one run of the calls
// calls(runs) builds, and their elapsed time, in the window cputest.MeasureThreadEach keeps, at
// least engineCostWindow long, each call timed apart, with the young generation filled before each
// call as engineYoungGeneration says.
func engineSpreadCPU(t *testing.T, calls func(runs int) []func() countedResult, run func(func() countedResult)) (time.Duration, time.Duration) {
	t.Helper()
	e, err := engine()
	if err != nil {
		t.Fatal(err)
	}
	var fills *rand.Rand
	var wall time.Duration
	windowRuns := 0
	cpu := cputest.MeasureThreadEach(engineCostWindow, func(runs int) []func() {
		wall, windowRuns = 0, runs
		fills = rand.New(rand.NewPCG(engineFillSeed, engineFillSeed))
		prepared := calls(runs)
		timed := make([]func(), len(prepared))
		for index, call := range prepared {
			timed[index] = func() {
				start := time.Now()
				run(call)
				wall += time.Since(start)
			}
		}
		return timed
	}, func(count, _ int) {
		spread := engineYoungGeneration
		if count > engineFillCalls {
			spread = engineYoungGeneration * engineFillCalls / count
		}
		if err := e.FillYoungGenerationForTest(int(fills.Float64() * float64(spread))); err != nil {
			t.Fatal(err)
		}
	})
	return cpu, wall / time.Duration(windowRuns)
}

// checkEnginePerUnitBounds measures leaf across its two recorded sizes in this isolated child
// process and holds each added unit to leaf.engineScanFloor (proving the engine's scan read every
// byte) and leaf.engineBytesCeiling (Go heap bytes allocated by the adapter call).
func checkEnginePerUnitBounds(t *testing.T, leaf countedShape) {
	t.Helper()
	measure := func(size int) countedMeasurement {
		units, characters, run := leaf.prepare(t, size)
		return measureCountedOperation(t, countedMeasurement{Size: size, Units: units, Characters: characters}, run)
	}
	small := measure(leaf.sizes[0])
	large := measure(leaf.sizes[1])
	added := float64(large.Units - small.Units)
	if added <= 0 {
		t.Fatalf("%s: the recorded sizes %v must increase", leaf.name, leaf.sizes)
	}
	perUnit := func(small, large uint64) float64 { return (float64(large) - float64(small)) / added }
	scanPerUnit := perUnit(small.Stages.Scan, large.Stages.Scan)
	bytesPerUnit := perUnit(small.Bytes, large.Bytes)
	t.Logf("engine CPU: %s: %d -> %d %ss: %.2f scan bytes and %.2f Go bytes allocated per added %s (floor %.2f, ceiling %.2f)",
		leaf.name, small.Units, large.Units, leaf.unit, scanPerUnit, bytesPerUnit, leaf.unit,
		leaf.engineScanFloor, leaf.engineBytesCeiling)
	if leaf.engineScanFloor > 0 && scanPerUnit < leaf.engineScanFloor {
		t.Fatalf("%s: each %s past %d scanned %.2f bytes (%d -> %d), fewer than %.2f: the engine did not read every %s",
			leaf.name, leaf.unit, small.Units, scanPerUnit, small.Stages.Scan, large.Stages.Scan, leaf.engineScanFloor, leaf.unit)
	}
	if leaf.engineBytesCeiling > 0 && bytesPerUnit > leaf.engineBytesCeiling {
		t.Fatalf("%s: each %s past %d allocated %.2f Go bytes (%d -> %d), more than the ceiling of %.2f",
			leaf.name, leaf.unit, small.Units, bytesPerUnit, small.Bytes, large.Bytes, leaf.engineBytesCeiling)
	}
}
