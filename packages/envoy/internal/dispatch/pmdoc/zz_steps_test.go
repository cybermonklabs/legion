package pmdoc

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestZZSynthMoved(t *testing.T) {
	for _, size := range strings.Split(os.Getenv("ZZ_SIZES"), ",") {
		tasks, _ := strconv.Atoi(strings.Split(size, ":")[0])
		kept, _ := strconv.Atoi(strings.Split(size, ":")[1])
		liveText, nextText := zzSynth(tasks, kept, true)
		parsed, _ := Parse(liveText)
		_, _, live := writeLiveDocument(t, parsed)
		live = StripAnchorMarks(live)
		next, _ := parseUnstamped(nextText, NewWriteBudget())
		for round := range 4 {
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
				zzMoves = [3]int{}
				zzTime, zzUnits = [4]time.Duration{}, [4]int{}
				left := alignBudget
				started := time.Now()
				_, ok := r.moved(part, &left)
				took := time.Since(started)
				units := alignBudget - left
				t.Logf("size %s round %d: moved ok=%t units=%d time=%v ns/unit=%.2f places=%d tables=%d profiles=%d; links %v/%d table %v/%d choice %v/%d", size, round, ok, units, took, float64(took.Nanoseconds())/float64(max(units, 1)), zzMoves[0], zzMoves[1], zzMoves[2], zzTime[0], zzUnits[0], zzTime[1], zzUnits[1], zzTime[2], zzUnits[2])
			}
		}
	}
}
