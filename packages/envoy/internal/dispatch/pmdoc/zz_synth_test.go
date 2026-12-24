package pmdoc

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func zzSynth(tasks, kept int, edit bool) (string, string) {
	var live, next strings.Builder
	for k := range tasks {
		var task strings.Builder
		fmt.Fprintf(&task, "## Task %d\n\nExact run:\n\n| Check | Surface | Phase | Result | Owner | Note |\n|---|---|---|---|---|---|\n", k)
		for row := range 5 {
			fmt.Fprintf(&task, "| step %d of %d | api | before_merge | pass | tester | n%d |\n", row, k, (k+row)%7)
		}
		task.WriteString("\nAssertions and native test placement:\n\n")
		live.WriteString(task.String())
		if k < kept {
			text := task.String()
			if edit {
				text = strings.ReplaceAll(text, "| pass |", "| passed |")
			}
			next.WriteString(text)
		}
	}
	return live.String(), next.String()
}

func TestZZSynth(t *testing.T) {
	tasks, _ := strconv.Atoi(os.Getenv("ZZ_TASKS"))
	kept, _ := strconv.Atoi(os.Getenv("ZZ_KEPT"))
	liveText, nextText := zzSynth(tasks, kept, true)
	parsed, err := Parse(liveText)
	if err != nil {
		t.Fatal(err)
	}
	_, _, live := writeLiveDocument(t, parsed)
	live = StripAnchorMarks(live)
	next, err := parseUnstamped(nextText, NewWriteBudget())
	if err != nil {
		t.Fatal(err)
	}
	for round := range 3 {
		var strict, units int
		var took time.Duration
		mark := time.Now()
		a := newAligner(live, next, writtenBlockIDs(next), alignBudget)
		r := a.newReadings(live, next, readingProbe{
			preparation: func(bool, int, int) { mark = time.Now() },
			phase: func(_ *readings, part *readingPart, phase string, complete bool, share, spent int) {
				if phase == "strict" && len(part.live) > strict {
					strict, units, took = len(part.live), spent, time.Since(mark)
				}
				mark = time.Now()
			},
			part: func(*readings, *readingPart, *readingSet, bool, int, int) { mark = time.Now() },
		})
		r.force()
		r.decide()
		t.Logf("round %d: tasks %d kept %d: largest part %d live, strict units %d in %v, %.1f ns/unit", round, tasks, kept, strict, units, took, float64(took.Nanoseconds())/float64(max(units, 1)))
	}
}
