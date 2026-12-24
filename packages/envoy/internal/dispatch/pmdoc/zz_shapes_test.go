package pmdoc

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func zzPhases(t *testing.T, name, liveText, uploadText string) {
	parsed, err := Parse(liveText)
	if err != nil {
		t.Fatal(err)
	}
	_, _, live := writeLiveDocument(t, parsed)
	live = StripAnchorMarks(live)
	next, err := parseUnstamped(LineFeeds(uploadText), NewWriteBudget())
	if err != nil {
		t.Fatal(err)
	}
	written := writtenBlockIDs(next)
	for round := range 3 {
		var lines []string
		say := func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
		started := time.Now()
		a := newAligner(live, next, written, alignBudget)
		say("classify %v", time.Since(started))
		mark := time.Now()
		probe := readingProbe{
			preparation: func(complete bool, share, spent int) {
				say("parts+prepare complete=%t units=%d time=%v", complete, spent, time.Since(mark))
				mark = time.Now()
			},
			phase: func(r *readings, part *readingPart, phase string, complete bool, share, spent int) {
				took := time.Since(mark)
				if took > 5*time.Millisecond || spent > 1<<20 {
					say("part %d live=%d next=%d %s complete=%t units=%d time=%v ns/unit=%.1f", part.id, len(part.live), len(part.next), phase, complete, spent, took, float64(took.Nanoseconds())/float64(max(spent, 1)))
				}
				mark = time.Now()
			},
			part: func(*readings, *readingPart, *readingSet, bool, int, int) { mark = time.Now() },
		}
		r := a.newReadings(live, next, probe)
		r.force()
		say("newReadings+force %v", time.Since(mark))
		mark = time.Now()
		r.decide()
		applied := time.Now()
		r.apply()
		say("apply %v; total %v", time.Since(applied), time.Since(started))
		if round > 0 {
			t.Logf("%s round %d:\n  %s", name, round, strings.Join(lines, "\n  "))
		}
	}
}

func TestZZShapes(t *testing.T) {
	repeated := func(count int, block func(int) string) string {
		var markdown strings.Builder
		for index := range count {
			markdown.WriteString(block(index) + "\n\n")
		}
		return markdown.String()
	}
	most := mostShortParagraphs(t)
	short := func(index int) string { return fmt.Sprintf("Short-%05d.", index) }
	tbd := func(index int) string {
		if index%10 == 9 {
			return "TBD."
		}
		return short(index)
	}
	halfReversed := firstHalfReversed(most, tbd, "TBD.")
	zzPhases(t, "tbd", repeated(most, tbd), repeated(most, func(index int) string { return halfReversed[index] }))
	keptTable, editedTable := "| A | B |\n| --- | --- |\n| 0 | 0 |\n\n", "| A | B |\n| --- | --- |\n| 0 | 1 |\n\n"
	zzPhases(t, "nine tables", "Alpha unique.\n\n"+strings.Repeat(keptTable, 9)+"Omega unique.\n", "Omega unique.\n\n"+keptTable+strings.Repeat(editedTable, 8)+"Alpha unique.\n")
}

func TestZZShapeSteps(t *testing.T) {
	repeated := func(count int, block func(int) string) string {
		var markdown strings.Builder
		for index := range count {
			markdown.WriteString(block(index) + "\n\n")
		}
		return markdown.String()
	}
	most := mostShortParagraphs(t)
	short := func(index int) string { return fmt.Sprintf("Short-%05d.", index) }
	tbd := func(index int) string {
		if index%10 == 9 {
			return "TBD."
		}
		return short(index)
	}
	halfReversed := firstHalfReversed(most, tbd, "TBD.")
	parsed, _ := Parse(repeated(most, tbd))
	_, _, live := writeLiveDocument(t, parsed)
	live = StripAnchorMarks(live)
	next, _ := parseUnstamped(repeated(most, func(index int) string { return halfReversed[index] }), NewWriteBudget())
	for round := range 6 {
		a := newAligner(live, next, writtenBlockIDs(next), 1<<40)
		r := a.newReadings(live, next)
		r.force()
		parts := r.parts()
		if !r.prepareScopes() {
			t.Fatal("prepare")
		}
		for _, part := range parts {
			if len(part.live)+len(part.next) < 50 {
				continue
			}
			step := func(name string, run func(left *int) bool) {
				zzTime, zzUnits = [4]time.Duration{}, [4]int{}
				left := alignBudget
				started := time.Now()
				ok := run(&left)
				took := time.Since(started)
				t.Logf("round %d part %d/%d %s ok=%t units=%d time=%v ns/unit=%.1f; links %v/%d, table %v/%d, choice %v/%d (chooser %v)", round, len(part.live), len(part.next), name, ok, alignBudget-left, took, float64(took.Nanoseconds())/float64(max(alignBudget-left, 1)), zzTime[0], zzUnits[0], zzTime[1], zzUnits[1], zzTime[2], zzUnits[2], zzTime[3])
			}
			step("certify", func(left *int) bool { r.certifyNoEdits(part, left); return part.editFree })
			step("sorted", func(left *int) bool { _, ok := r.sorted(part, left); return ok })
			step("suffix", func(left *int) bool { _, ok := r.suffixStrict(part, left); return ok })
			step("moved", func(left *int) bool { _, ok := r.moved(part, left); return ok })
		}
	}
}
