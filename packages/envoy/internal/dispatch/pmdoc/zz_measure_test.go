package pmdoc

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestZZMeasure(t *testing.T) {
	for _, pair := range strings.Split(os.Getenv("ZZ_PAIRS"), ",") {
		paths := strings.Split(pair, "|")
		first, err := os.ReadFile(paths[0])
		if err != nil {
			t.Fatal(err)
		}
		second, err := os.ReadFile(paths[1])
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := Parse(string(first))
		if err != nil {
			t.Fatal(err)
		}
		_, _, live := writeLiveDocument(t, parsed)
		next, err := parseUnstamped(LineFeeds(string(second)), NewWriteBudget())
		if err != nil {
			t.Fatal(err)
		}
		live = StripAnchorMarks(live)
		written := writtenBlockIDs(next)
		for round := range 2 {
			var lines []string
			say := func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
			started := time.Now()
			a := newAligner(live, next, written, alignBudget)
			say("classify %v", time.Since(started))
			mark := time.Now()
			parts := 0
			probe := readingProbe{
				preparation: func(complete bool, share, spent int) {
					took := time.Since(mark)
					say("parts+prepare complete=%t units=%d time=%v", complete, spent, took)
					mark = time.Now()
				},
				phase: func(r *readings, part *readingPart, phase string, complete bool, share, spent int) {
					took := time.Since(mark)
					ns := 0.0
					if spent > 0 {
						ns = float64(took.Nanoseconds()) / float64(spent)
					}
					if took > 20*time.Millisecond || spent > 1<<20 {
						say("part %d live=%d next=%d %s complete=%t units=%d time=%v ns/unit=%.1f", part.id, len(part.live), len(part.next), phase, complete, spent, took, ns)
					}
					mark = time.Now()
				},
				part: func(*readings, *readingPart, *readingSet, bool, int, int) {
					parts++
					mark = time.Now()
				},
			}
			r := a.newReadings(live, next, probe)
			r.force()
			say("newReadings+force %v", time.Since(mark))
			mark = time.Now()
			r.decide()
			applied := time.Now()
			r.apply()
			say("apply %v; parts %d; total %v; budget left %d", time.Since(applied), parts, time.Since(started), a.budget)
			if round == 1 {
				t.Logf("%s:\n  %s", paths[1], strings.Join(lines, "\n  "))
			}
		}
	}
}
