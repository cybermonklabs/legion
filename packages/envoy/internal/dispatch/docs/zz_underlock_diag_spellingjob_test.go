//go:build spellingjob

package docs

// INFRA-7437 throwaway, never merged: the races row's crafted request (TestJobRowARequestForcedToSpellUnderItsLock,
// "a crafted document") once, printing what the row does not: each try's start and its run's place
// (taken, deadline), each kept spelling's end, Work, Bound, Stopped, Held and form, the owner-lock
// holds, the spelling events and the under-lock line's duration. Ids, numbers and forms only.

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

func TestZZUnderLockDiag(t *testing.T) {
	record := recordJob(t)
	service, artifactID, logs, registry := craftedService(t)
	seedRoom(t, service, artifactID, "Start.\n", pmdoctest.CopiesDocument(underLockCopies()))
	forgotten := service.ForgetSpellingsForTest(3)
	record.take()
	ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
	started := time.Now()
	var last *spellRun
	tries := editRequest(t, service, artifactID, insertOneBlock, func(try int, run *spellRun) {
		last = run
		run.mu.Lock()
		spelled := len(run.spelled)
		place := run.place
		run.mu.Unlock()
		line := fmt.Sprintf("ZZUL try=%d at_ms=%.1f spelled_so_far=%d", try, ms(time.Since(started)), spelled)
		if place != nil {
			line += fmt.Sprintf(" place_taken_ms=%.1f place_deadline_ms=%.1f", ms(place.taken.Sub(started)), ms(place.deadline.Sub(started)))
		}
		fmt.Println(line)
	})
	took := time.Since(started)
	holds, spellings := record.take()
	fmt.Printf("ZZUL copies=%d tries=%d forgotten=%d took_ms=%.1f spellings=%d holds=%d events=%v under_lock_ms=%s\n",
		underLockCopies(), tries, forgotten(), ms(took), len(spellings), len(holds), spellingEventCounts(t, registry),
		lossField(strings.TrimSpace(linesHolding(logs.String(), underLockMessage)), "duration_ms"))
	previous := started
	for i, s := range spellings {
		held := "-"
		if s.spelling.Held != nil {
			held = fmt.Sprintf("blocks=%d,passes=%d,base=%t", len(s.spelling.Held.Blocks), s.spelling.Held.Passes, s.spelling.Held.Base)
		}
		fmt.Printf("ZZUL spelling=%d path=%s ended_ms=%.1f since_previous_ms=%.1f work=%d bound=%d stopped=%t held=%s fits=%t fitted=%t goroutine=%d\n",
			i+1, s.path, ms(s.at.Sub(started)), ms(s.at.Sub(previous)), s.spelling.Work, s.spelling.Bound, s.spelling.Stopped, held, s.spelling.Fits, s.spelling.Fitted, s.goroutine)
		previous = s.at
	}
	if last != nil {
		last.mu.Lock()
		for i, s := range last.spelled {
			fmt.Printf("ZZUL run_spelled=%d path=%s form=%+v work=%d stopped=%t held=%t\n", i+1, s.path, s.form, s.spelling.Work, s.spelling.Stopped, s.spelling.Held != nil)
		}
		last.mu.Unlock()
	}
	for i, h := range holds {
		fmt.Printf("ZZUL hold=%d start_ms=%.1f end_ms=%.1f\n", i+1, ms(h.start.Sub(started)), ms(h.end.Sub(started)))
	}
}
