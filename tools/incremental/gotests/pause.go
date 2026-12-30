package main

// MEASURE only: when this program stands still.

import (
	"fmt"
	"os"
	"runtime/debug"
	"sync"
	"time"
)

const long = 300 * time.Millisecond

var pauses = struct {
	sync.Mutex
	to *os.File
}{}

func noted(form string, args ...any) {
	pauses.Lock()
	defer pauses.Unlock()
	if pauses.to != nil {
		fmt.Fprintf(pauses.to, form+"\n", args...)
	}
}

func when(t time.Time) float64 { return float64(t.UnixNano()) / 1e9 }

func watchPauses() {
	f, err := os.OpenFile(fmt.Sprintf("/work/evidence/pause/%d.log", os.Getpid()), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	pauses.to = f
	if _, err := os.Stat("/work/evidence/pause/no-gc"); err == nil {
		debug.SetGCPercent(-1)
	}
	noted("begin %.3f", when(time.Now()))
	// A look that the recorder has to answer.
	go func() {
		for {
			time.Sleep(20 * time.Millisecond)
			begun := time.Now()
			_, _ = os.Stat("/work/evidence/pause/probe")
			if took := time.Since(begun); took > long {
				noted("probe %.3f %.3f", when(begun), took.Seconds())
			}
		}
	}()
	go func() {
		last, ticks := time.Now(), 0
		for {
			time.Sleep(5 * time.Millisecond)
			now := time.Now()
			ticks++
			if now.Sub(last) > long {
				var s debug.GCStats
				debug.ReadGCStats(&s)
				gc := 0.0
				for i, end := range s.PauseEnd {
					if i < len(s.Pause) && end.After(last.Add(-time.Second)) {
						gc = max(gc, s.Pause[i].Seconds())
					}
				}
				noted("still %.3f %.3f gc=%.3f collections=%d", when(last), now.Sub(last).Seconds(), gc, s.NumGC)
			}
			if ticks%2000 == 0 {
				noted("ticks %.3f %d", when(now), ticks)
			}
			last = now
		}
	}()
}
