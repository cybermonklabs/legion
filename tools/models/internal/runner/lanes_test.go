package runner

import (
	"io"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/tools/models/internal/report"
)

// A stage that ends reads the lane order, and a stage that records writes the session's results,
// so overlap builds every lane and every stage's copy of the session before any stage starts:
// with either made after an earlier stage began, go test -race reports a data race here.
func TestOverlapPreparesEveryStageBeforeAnyStarts(t *testing.T) {
	s := &session{Runner: Runner{Stdout: io.Discard}}
	stages := make([]func(*session) error, 64)
	for i := range stages {
		stages[i] = func(c *session) error {
			c.record(report.Row{Model: "m", Property: strconv.Itoa(i), Stage: "test"})
			return nil
		}
	}
	if err := s.overlap(stages...); err != nil {
		t.Fatal(err)
	}
	if len(s.results.Rows) != len(stages) {
		t.Fatalf("got %d rows, want %d", len(s.results.Rows), len(stages))
	}
	for i, row := range s.results.Rows {
		if row.Property != strconv.Itoa(i) {
			t.Fatalf("row %d is stage %s's: the rows are not in stage order", i, row.Property)
		}
	}
}
