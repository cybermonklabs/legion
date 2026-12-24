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
	shape, operation, name string
	full                   int
	walk                   string
	input                  func(int) func() (string, error)
}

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

func runTimedRowChild(t *testing.T) {
	t.Helper()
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
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	defer debug.SetMemoryLimit(debug.SetMemoryLimit(min(debug.SetMemoryLimit(-1), windowMemoryLimit)))
	timeGrowsLinearly(t, row)
	t.Log(row.marker())
}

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

func sizeText(size int) string {
	if size >= 1<<20 && size%(1<<20) == 0 {
		return fmt.Sprintf("%d MiB", size>>20)
	}
	return fmt.Sprintf("%d KiB", size>>10)
}
