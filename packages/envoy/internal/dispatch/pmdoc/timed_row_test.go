// This row is pmdoc's one exception to the rule that no test's verdict reads a clock.
// No counter sees inside the standard library's strings.IndexByte. The old entityReference
// searched the rest of the text for ';' at a call site that no longer exists. The counted leaf
// a_b&/Render covers the same fault written as pmdoc code.

package pmdoc

import (
	"fmt"
	"os"
	"runtime/debug"
	"strings"
	"testing"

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

type timedRow struct {
	shape, name string
	full        int
	input       func(int) func() (string, error)
}

var timedRows = map[string]timedRow{
	"TestParseAndRenderAreLinearOnDelimiterAndOpenerHeavyText": {
		shape: timedRenderShape,
		name:  `rendering "` + timedRenderShape + `"`,
		full:  timedRenderTarget / len(timedRenderShape) * len(timedRenderShape),
		input: func(size int) func() (string, error) {
			tree := &Node{Type: "doc", Children: []*Node{paragraph(strings.Repeat(timedRenderShape, size/len(timedRenderShape)))}}
			return func() (string, error) { return rendered(Render(tree)) }
		},
	},
}

// rendered is a render's answer: the bytes it wrote.
func rendered(markdown string, err error) (string, error) {
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d bytes written", len(markdown)), nil
}

func (row timedRow) marker() string {
	return fmt.Sprintf("linear row ran: %s %d %q: timed", timedMode, row.full, row.name)
}

// runTimedRow measures the row in its own process with one processor.
func runTimedRow(t *testing.T, testName string) {
	t.Helper()
	row, ok := timedRows[testName]
	if !ok {
		return
	}
	t.Run(row.shape+"/Render CPU time", func(t *testing.T) {
		t.Parallel()
		out, stderr, err := testwait.RunChild(t, os.Args[0], 0, "^TestHeavyBodiesCountedHelper$",
			countedModeEnv+"="+timedMode, countedRowEnv+"="+testName, countedShapeEnv+"="+row.shape, "GOMAXPROCS=1")
		if err != nil || !strings.Contains(out, row.marker()) {
			t.Fatalf("%s, held by its CPU time since its walk would be the renderer's strings.IndexByte for the closer over the rest of the text (%v):\n%s%s", row.name, err, out, stderr)
		}
		for line := range strings.SplitSeq(out, "\n") {
			if line = strings.TrimSpace(line); strings.Contains(line, " times, ") {
				t.Log(line)
			}
		}
	})
}

func runTimedRowChild(t *testing.T) {
	t.Helper()
	testName, shape := os.Getenv(countedRowEnv), os.Getenv(countedShapeEnv)
	row, ok := timedRows[testName]
	if !ok || row.shape != shape {
		t.Fatalf("%s has no timed shape %q", testName, shape)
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

// sizeText is size, a count of bytes, in KiB or MiB.
func sizeText(size int) string {
	if size >= 1<<20 && size%(1<<20) == 0 {
		return fmt.Sprintf("%d MiB", size>>20)
	}
	return fmt.Sprintf("%d KiB", size>>10)
}
