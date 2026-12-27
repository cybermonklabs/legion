package roleepoch_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

type imClock struct {
	at     []time.Time
	frames map[int64]time.Time
	copies map[int64]time.Time
}

func imTimes(states []importTraceState) (imClock, error) {
	var c lrClock
	steps := make([]int, len(states))
	for k := range states {
		steps[k] = c.newVar()
		if k > 0 {
			c.atLeast(steps[k], steps[k-1], 0)
		}
	}
	frames, copies := map[int64]int{}, map[int64]int{}
	prepared := map[int64]int{}
	var turn int
	age := func(now, stored int, n int64) {
		c.atLeast(now, stored, 0)
		if n < 2 {
			c.atMost(now, stored, rolelease.CopyWindow-time.Second)
		} else {
			c.atLeast(now, stored, rolelease.CopyWindow)
		}
		if n >= 3 {
			c.atLeast(now, stored, 2*rolelease.CopyWindow+time.Second)
		}
	}
	for k, state := range states {
		s := state.Imports
		for seq, f := range s.Frames {
			v, found := frames[seq]
			if !found {
				if k == 0 {
					v = c.newVar()
				} else {
					v = steps[k]
				}
				frames[seq] = v
			}
			age(steps[k], v, f.Age)
		}
		for id, copy := range s.Copies {
			v, found := copies[id]
			if !found {
				if k == 0 {
					v = c.newVar()
				} else {
					v = steps[k]
				}
				copies[id] = v
			}
			age(steps[k], v, copy.Stored)
		}
		if s.Job.Kind == "move" {
			v, found := prepared[s.Job.ID]
			if !found {
				v = steps[k]
				prepared[s.Job.ID] = v
			}
			if s.Job.Expired {
				c.atLeast(steps[k], v, rolelease.ActivationWindow)
			} else {
				c.atMost(steps[k], v, rolelease.ActivationWindow-time.Second)
			}
		}
		if k > 0 && state.Outcome.Name == "importOldTurn" && state.Outcome.Result == "stored" {
			turn = steps[k]
		}
		if s.Live {
			c.atMost(steps[k], turn, time.Minute-time.Second)
		}
		if k > 0 && state.Outcome.Name == "importLapse" && state.Outcome.Result == "turn" {
			c.atLeast(steps[k], turn, time.Minute)
		}
		if k > 0 && state.Outcome.Name == "importLoseStream" {
			c.atLeast(steps[k], steps[k-1], time.Second)
		}
	}
	dist, err := c.solve()
	if err != nil {
		return imClock{}, fmt.Errorf("import timeline: %w", err)
	}
	low := int64(0)
	for _, d := range dist {
		low = min(low, d)
	}
	at := func(v int) time.Time { return lrBase.Add(time.Duration(dist[v]-low) * time.Second) }
	out := imClock{at: make([]time.Time, len(states)), frames: map[int64]time.Time{}, copies: map[int64]time.Time{}}
	for k, v := range steps {
		out.at[k] = at(v)
	}
	for k, v := range frames {
		out.frames[k] = at(v)
	}
	for k, v := range copies {
		out.copies[k] = at(v)
	}
	return out, nil
}

func TestImportReplayClockUsesOriginalDeadline(t *testing.T) {
	states := []importTraceState{{Imports: importState{Frames: map[int64]importFrame{1: {Age: 0}}}}, {Imports: importState{Frames: map[int64]importFrame{1: {Age: 2}}}}}
	clock, err := imTimes(states)
	if err != nil {
		t.Fatal(err)
	}
	if got := clock.at[1].Sub(clock.frames[1]); got != rolelease.CopyWindow {
		t.Fatalf("original age %s, want %s", got, rolelease.CopyWindow)
	}
	states[1].Imports.Frames[1] = importFrame{Age: 0}
	states[0].Imports.Frames[1] = importFrame{Age: 2}
	if _, err := imTimes(states); err == nil {
		t.Fatal("accepted an original that becomes younger")
	}
}
